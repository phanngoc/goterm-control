package bot

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/memory"
	"github.com/ngocp/goterm-control/internal/session"
)

// Keeping a chat's session fresh without making anyone wait for it.
//
// A session is rotated — its durable notes flushed to memory, then reset — at
// the daily boundary, after a long idle, or when it has simply grown too big.
// The flush is a model turn, and it used to run in front of the first message
// that happened to arrive afterwards: eleven to fifteen seconds of nothing
// before "Thinking…" every morning, measured from the gateway's own log. The
// other flush, the one that saves notes once a conversation passes the soft
// threshold, ran straight after the turn that crossed it, so the next message
// of a conversation in full flow queued behind it.
//
// Both are housekeeping, and housekeeping belongs to the moments nobody is
// waiting. The sweeper does them while a chat is quiet. The check in
// executeMessage stays, for the message that arrives before any sweep has.

const (
	// phaseQueue is the trace span for the wait between a message reaching
	// the turn engine and its turn starting.
	phaseQueue = "queue"

	rotationSweepEvery = time.Minute

	// flushQuiet is how long a chat must have been silent before the
	// threshold flush runs. Long enough that a person typing their next
	// message is not made to wait for it; short enough that the notes are
	// written while the provider's prompt cache for the conversation is still
	// warm, which is most of what the flush costs.
	flushQuiet = 2 * time.Minute

	// sizeRotateQuiet is how long a chat must have been silent before a
	// session over session.reset.max_context_tokens is rotated. Size is a
	// reason to start fresh, never a reason to do it mid-conversation.
	sizeRotateQuiet = 20 * time.Minute
)

// chatState is what the sweeper and a chat's turns agree on.
type chatState struct {
	// mu is held by the sweeper for as long as it works on the chat, flush
	// included, and taken briefly by every turn as it begins: a turn waits
	// out housekeeping already under way, and housekeeping never starts on a
	// chat that has a turn.
	mu     sync.Mutex
	active int // turns begun and not finished
}

func (h *Handler) chatState(chatID int64) *chatState {
	h.chatsMu.Lock()
	defer h.chatsMu.Unlock()
	if h.chats == nil {
		h.chats = map[int64]*chatState{}
	}
	st, ok := h.chats[chatID]
	if !ok {
		st = &chatState{}
		h.chats[chatID] = st
	}
	return st
}

// noteChat marks a chat as one whose session the sweeper looks after: a chat
// that Telegram messages arrive in.
func (h *Handler) noteChat(chatID int64) {
	h.chatsMu.Lock()
	defer h.chatsMu.Unlock()
	if h.swept == nil {
		h.swept = map[int64]bool{}
	}
	h.swept[chatID] = true
}

// beginTurn waits out any housekeeping on the chat and marks it busy until
// the returned function is called.
func (h *Handler) beginTurn(chatID int64) (done func()) {
	st := h.chatState(chatID)
	st.mu.Lock()
	st.active++
	st.mu.Unlock()
	return func() {
		st.mu.Lock()
		st.active--
		st.mu.Unlock()
	}
}

// rotateIfDue flushes and resets the chat's session when the schedule says
// so, and reports whether it did. Called from executeMessage, with the chat
// already marked busy.
func (h *Handler) rotateIfDue(chatID int64, now time.Time) bool {
	sess := h.sessions.Get(chatID)
	if sess.GetSessionID() == "" {
		return false
	}
	idle := time.Duration(h.cfg.Session.Reset.IdleMinutes) * time.Minute
	rotate, reason := memory.ShouldRotate(sess.LastActivity(), now, h.cfg.Session.Reset.DailyAt, idle)
	if !rotate {
		return false
	}
	log.Printf("session: rotating (chat=%d reason=%s)", chatID, reason)
	h.flushMemory(chatID, reason)
	h.sessions.Reset(chatID)
	return true
}

// thresholdFlushDue reports whether sess has grown past the soft threshold and
// has not yet had its notes saved.
func (h *Handler) thresholdFlushDue(sess *session.Session) bool {
	if !h.memory.Enabled() {
		return false
	}
	th := h.memory.SoftThresholdTokens()
	return th > 0 && sess.LastContextTokens() >= th && !sess.IsMemoryFlushed()
}

// StartSweeper runs session housekeeping in the background until ctx ends.
// seed names chats to look after from the start — the owner's private chats,
// which are known before any message arrives.
func (h *Handler) StartSweeper(ctx context.Context, seed []int64) {
	for _, id := range seed {
		h.noteChat(id)
	}
	if !h.sweeping.CompareAndSwap(false, true) {
		return
	}
	go func() {
		t := time.NewTicker(rotationSweepEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				h.sweeping.Store(false)
				return
			case now := <-t.C:
				h.sweep(now)
			}
		}
	}()
}

func (h *Handler) sweep(now time.Time) {
	h.chatsMu.Lock()
	ids := make([]int64, 0, len(h.swept))
	for id := range h.swept {
		ids = append(ids, id)
	}
	h.chatsMu.Unlock()
	for _, id := range ids {
		h.sweepChat(id, now)
	}
}

// sweepChat does whatever housekeeping one quiet chat is due.
func (h *Handler) sweepChat(chatID int64, now time.Time) {
	// A chat with no session yet has nothing to keep fresh, and asking the
	// manager for its session would create one.
	if h.sessions.ActiveSessionID(chatID) == "" {
		return
	}
	st := h.chatState(chatID)
	st.mu.Lock()
	defer st.mu.Unlock()

	sess := h.sessions.Get(chatID)
	// A goal's turn is a running turn; the check is spelled out because a
	// flush or a rotation in the middle of one is the failure that matters:
	// the flush would be taken over by the goal, the rotation would drop it.
	if st.active > 0 || sess.IsRunning() || sess.GetSessionID() == "" || h.goalRunningOn(sess.ID) {
		return
	}
	quiet := now.Sub(sess.LastActivity())

	idle := time.Duration(h.cfg.Session.Reset.IdleMinutes) * time.Minute
	rotate, reason := memory.ShouldRotate(sess.LastActivity(), now, h.cfg.Session.Reset.DailyAt, idle)
	if max := h.cfg.Session.Reset.MaxContextTokens; !rotate && max > 0 &&
		sess.LastContextTokens() >= max && quiet >= sizeRotateQuiet {
		rotate, reason = true, "context-size"
	}
	if rotate {
		log.Printf("session: rotating (chat=%d reason=%s context=%d, while idle)", chatID, reason, sess.LastContextTokens())
		// A flush that never got its turn — the lane was busy with something
		// that began after the check above — means this is not the quiet
		// moment it looked like; the next sweep looks again, and nothing was
		// spent. A flush that RAN and failed is different: retrying it is a
		// model turn on the whole session every minute, with every incoming
		// message waiting behind it, for notes that failed to save once
		// already. Then the session is reset regardless, as the inline
		// rotation always has — losing a flush must not block a rotation.
		if h.flushSession(chatID, sess, reason, h.currentModelID(chatID)) == flushNeverRan {
			return
		}
		// The session that was flushed, not whichever is active by now: a
		// /new during the flush must not get the fresh session wiped.
		sess.Reset()
		h.sessions.MarkDirty()
		return
	}

	if h.thresholdFlushDue(sess) && quiet >= flushQuiet {
		sess.MarkMemoryFlushed()
		h.flushSession(chatID, sess, "token-threshold", h.currentModelID(chatID))
	}
}
