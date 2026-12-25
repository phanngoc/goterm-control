package gateway

import (
	"context"
	"log"
	"strings"

	"github.com/ngocp/goterm-control/internal/config"
	"github.com/ngocp/goterm-control/internal/coord"
)

// Dispatching mentions: conversations side by side, each one in turn.
//
// The watcher used to answer one mention at a time under one lock, and every
// room thread shared one lane of the turn engine. That is why a reply was cut
// at eight minutes: past that, a long turn in one room held up every other
// question the agent had, the owner's Direct room included. A turn is not
// limited by time any more, so the waiting had to go instead
// (wiki plans/luot-tra-loi-khong-gioi-han.md, §3.3).
//
// A conversation is a room thread, or the owner's Direct room (which is the
// same conversation as their Telegram chat). dispatch looks at the unread
// lines and, oldest first, for each one:
//
//   - its conversation has a turn in flight and a person wrote it: it goes
//     into that turn (roomsteer.go), as before;
//   - its conversation has a turn in flight otherwise: it waits, unread, and
//     runs when that turn ends — which rings for the next dispatch, on the
//     same session, so it remembers the turn before;
//   - its conversation is idle: a turn starts in a goroutine of its own, as
//     long as the agent is answering fewer than turns.room_parallel room
//     threads. The Direct room does not count against that: the owner is
//     never kept waiting by the agent's work in rooms.
//
// The lock is held while deciding, never while a turn runs. In one thread the
// order is still oldest first; between threads there is no order, which is
// the point.

// directConversation is the owner's Direct room: one conversation whichever
// thread a line of it opens (roomsteer.go says why).
const directConversation = "direct"

// conversationOf names the conversation m belongs to, and whether it is a
// room thread (counted against room_parallel).
func (w *MentionWatcher) conversationOf(m coord.ChannelMessage) (key string, room bool) {
	if w.isOwnerDirect(m) {
		return directConversation, false
	}
	return "th:" + coord.ThreadKey(m), true
}

// roomParallel is how many room threads this agent answers at once.
func (w *MentionWatcher) roomParallel() int {
	if w.deps.RoomParallel > 0 {
		return w.deps.RoomParallel
	}
	return config.DefaultRoomParallel
}

// dispatch starts a turn for every unread line that can start now and
// returns without waiting for any of them.
func (w *MentionWatcher) dispatch(ctx context.Context) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// Held through the whole pass: a line steered here must not be steered
	// again by a doorbell's steerRunning, nor swept after being steered.
	w.steerMu.Lock()
	defer w.steerMu.Unlock()

	msgs, err := w.deps.Coord.UnreadMentionsExcept(coord.MemberAgent, w.deps.AgentID, MentionsPerSweep, w.inflight())
	if err != nil {
		log.Printf("mentions: read unread: %v", err)
		return
	}
	defer w.forgetYields(msgs)
	// Oldest first: a conversation answered backwards is not a conversation.
	for i := len(msgs) - 1; i >= 0; i-- {
		if ctx.Err() != nil {
			return
		}
		m := msgs[i]
		// Went into an earlier line's turn while that turn ran (roomsteer.go):
		// it has been answered there.
		if _, gone := w.steered.LoadAndDelete(m.ID); gone {
			continue
		}
		key, room := w.conversationOf(m)
		if cur := w.runningIn(m); cur != nil {
			w.steerInto(cur, m) // a person's line joins it; anything else waits for it
			continue
		}
		if w.heldForRun(m) {
			continue
		}
		if !w.claim(key, m.ID, room) {
			continue
		}
		w.turns.Add(1)
		go w.run(ctx, m, key, room)
	}
}

// heldForRun reports whether m is mail about a task this agent is running
// right now. That belongs to the run: the runner hands it to the turn in
// flight (taskrunner.steerTaskMail), and answering it here as well would be a
// second, separate conversation about the same line. Left unread — if the run
// ends before taking it, a later dispatch finds the task idle and answers it.
//
// Only mail — a line in a direct room between agents. A request in a project
// room that carries its task is a conversation of its own. Checked before a
// slot is taken: a line that will not run must not hold one.
func (w *MentionWatcher) heldForRun(m coord.ChannelMessage) bool {
	if m.TaskID == "" || !strings.HasPrefix(m.ChannelID, "dm_") {
		return false
	}
	t, err := w.deps.Coord.GetTask(m.TaskID)
	return err == nil && t.State == coord.TaskWorking && t.ClaimedBy == w.deps.AgentID
}

// claim marks conversation key as answering line id, or reports false when
// it already has a turn, or when it is a room thread and the agent is at its
// room_parallel, or when the line just gave its slot up (yield).
func (w *MentionWatcher) claim(key, id string, room bool) bool {
	w.cmu.Lock()
	defer w.cmu.Unlock()
	if w.yielded[id] {
		delete(w.yielded, id)
		return false
	}
	if _, busy := w.convs[key]; busy {
		return false
	}
	if room && w.roomBusy >= w.roomParallel() {
		if !w.waiting[id] {
			w.waiting[id] = true
			log.Printf("mentions: %s waits for a slot — %s is answering %d room threads (turns.room_parallel)",
				id, w.deps.AgentID, w.roomBusy)
		}
		return false
	}
	delete(w.waiting, id)
	w.convs[key] = id
	if room {
		w.roomBusy++
	}
	return true
}

func (w *MentionWatcher) unclaim(key string, room bool) {
	w.cmu.Lock()
	defer w.cmu.Unlock()
	delete(w.convs, key)
	if room {
		w.roomBusy--
	}
	if w.roomBusy < w.roomParallel() {
		clear(w.waiting) // nobody is waiting on a full house any more
	}
}

// yield lets the next dispatch pass over line id once. A line whose turn
// could not start (its workspace at its concurrent turns) gave its slot back
// a moment after taking it; without this it would take the same slot again on
// every look, ahead of a line that could run.
func (w *MentionWatcher) yield(id string) {
	w.cmu.Lock()
	defer w.cmu.Unlock()
	w.yielded[id] = true
}

// inflight is the lines a dispatched turn is answering. They stay unread until
// it ends, and are left out of the next look so they do not take up its
// window.
func (w *MentionWatcher) inflight() []string {
	w.cmu.Lock()
	defer w.cmu.Unlock()
	out := make([]string, 0, len(w.convs))
	for _, id := range w.convs {
		out = append(out, id)
	}
	return out
}

// forgetYields drops the yields of lines that are no longer unread: answered
// elsewhere, or steered, they will never come back to use them.
func (w *MentionWatcher) forgetYields(unread []coord.ChannelMessage) {
	w.cmu.Lock()
	defer w.cmu.Unlock()
	if len(w.yielded) == 0 {
		return
	}
	still := make(map[string]bool, len(unread))
	for _, m := range unread {
		still[m.ID] = true
	}
	for id := range w.yielded {
		if !still[id] {
			delete(w.yielded, id)
		}
	}
}

// run answers m in conversation key, then rings for the next dispatch: the
// line waiting behind it in the thread, or for its slot, starts now rather
// than at the next poll. A line that could not start yields its slot to the
// others on that dispatch, and is looked at again on the one after.
func (w *MentionWatcher) run(ctx context.Context, m coord.ChannelMessage, key string, room bool) {
	defer w.turns.Done()
	advanced := w.answer(ctx, m, key)
	if advanced {
		w.advanced.Add(1)
	} else {
		w.yield(m.ID)
	}
	w.unclaim(key, room)
	if ctx.Err() == nil {
		w.ring()
	}
}

// sweep dispatches and waits, again and again, until a look changes nothing:
// every turn it started has ended and the lines left are ones that cannot
// start. The gateway never waits like this — Start dispatches on every
// doorbell and every turn that ends rings it — but a test needs to see what a
// sweep came to.
func (w *MentionWatcher) sweep(ctx context.Context) {
	for range 100 {
		before := w.advanced.Load()
		w.dispatch(ctx)
		w.turns.Wait()
		if w.advanced.Load() == before || ctx.Err() != nil {
			return
		}
	}
}
