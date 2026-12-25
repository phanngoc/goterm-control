package gateway

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/ngocp/goterm-control/internal/billing"
	"github.com/ngocp/goterm-control/internal/router"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/coord"
)

// The owner's Direct room with this agent is the same conversation as the
// agent's Telegram chat — the bot copies every Telegram turn into the room
// (bot/directmirror.go), and this is the other half: a line the owner types in
// the room runs on the conversation's own session, the one Telegram is on,
// rather than opening a thread session of its own. Turn 2 typed on the
// dashboard remembers turn 1 typed on the phone.
//
// It is answered like any room line, though: in the thread of the line it
// answers, with a live progress card, a task on the board once it is work,
// and a session log to watch (roomturn.go). The top of the room reads as a
// list of requests, each with its answer under it — the same as a project
// room — and a reply inside one of those threads continues the same
// conversation.

// isOwnerDirect reports whether m belongs to the owner's conversation with
// this agent: the owner speaking in their Direct room, or the outcome of a
// deploy or a CI wait that conversation started, which the agent addresses to
// itself (handBackToThread).
func (w *MentionWatcher) isOwnerDirect(m coord.ChannelMessage) bool {
	return w.deps.Sessions != nil &&
		(m.AuthorKind == coord.MemberUser || m.AuthorID == w.deps.AgentID) &&
		m.ChannelID == coord.DMChannelID(coord.OwnerUserID, w.deps.AgentID)
}

// answerDirect runs one Direct-room line as a turn of the owner's conversation
// and answers it in the line's thread. key is the conversation (dispatch.go);
// resumed is the record of a turn on this line a restart cut off, or nil.
func (w *MentionWatcher) answerDirect(ctx context.Context, m coord.ChannelMessage, key string, resumed *coord.Task) {
	clear := func() {
		if _, err := w.deps.Coord.MarkMentionsRead(coord.MemberAgent, w.deps.AgentID, []string{m.ID}); err != nil {
			log.Printf("direct: clear %s: %v", m.ID, err)
		}
	}

	sess := w.deps.Sessions.Get(webConversation(w.deps))

	// The conversation may already be mid-turn — one the owner started from
	// Telegram, which this watcher knows nothing about. The line goes into
	// that turn rather than queueing behind it for a turn of its own.
	// Unless the owner queued it: then it waits behind that turn, on the
	// conversation's lane, and is answered as a turn of its own.
	if st, ok := w.deps.Turn.(TurnSteerer); ok && m.Deliver != coord.DeliverQueue && st.SteerTurn(sess, strings.TrimSpace(m.Body)) {
		if _, _, err := w.deps.Coord.PostMessage(coord.NewChannelMessage{
			ChannelID: m.ChannelID, ThreadRoot: coord.ThreadKey(m),
			AuthorKind: coord.MemberAgent, AuthorID: w.deps.AgentID, Mirror: true,
			Body: "↪️ _đã chuyển vào lượt đang chạy — agent đọc ngay sau bước hiện tại và trả lời ở lượt đó_",
		}); err != nil {
			log.Printf("direct: note steered %s: %v", m.ID, err)
		}
		clear()
		return
	}

	w.takeQueued(m)
	rt := OpenRoomTurn(w.deps, m, coord.ThreadKey(m), sess.CurrentTrace)

	// Marked so the engine does not copy this turn back into the room it came
	// from: the owner's line is already a row, and the answer is about to be.
	body := strings.TrimSpace(m.Body)
	goalText, isGoal := goalLine(body)
	if isGoal {
		body = goalText
	}
	turnCtx, cancel, endTurn := w.turnContext(chat.FromDirectRoom(ctx), isGoal)
	defer endTurn()
	rt.WatchInterrupts(cancel)
	rt.WatchStall(sess.PID, w.deps.StallNotice)
	rt.TrackSession(sessionRefOf(w.deps, sess))
	if resumed != nil {
		rt.Resume()
	}
	// The conversation's session is saved the moment the CLI names it, so a
	// restart resumes it rather than starting over.
	sess.OnSessionID(func(string) {
		w.deps.Sessions.SaveNow()
		rt.NoteSession()
	})
	defer sess.OnSessionID(nil)

	// The owner's own conversation: the default workspace, never refused for
	// credit, routed only as far as router.internal_mode says (or a keyword).
	bt, _ := w.deps.Billing.Plan(ctx, billing.Input{
		Kind: router.KindDirect, Workspace: coord.DefaultWorkspaceID, Session: sess.ID, Text: body,
		HasFiles: strings.Contains(m.Body, "/files/"), Goal: isGoal, Model: w.model(),
	})
	bt.Apply(sess)
	if !isGoal && bt.Decision.Keyword != router.KeyNone {
		body = bt.Text
	}
	if resumed != nil && !isGoal {
		body = resumeNote + body // a /goal must stay first to be a command
	}
	bt.Arm(sess, cancel)
	rt.Bill(bt, sess)
	// What this turn leaves waiting (deploy.sh, `bomclaw ci wait`) comes back
	// to this line's thread. Cleared after: the session is also Telegram's,
	// whose turns answer no line.
	sess.SetEnv("BOMCLAW_MENTION_ID", m.ID)
	defer sess.SetEnv("BOMCLAW_MENTION_ID", "")

	w.live.Store(m.ID, sess)
	w.running.Store(key, &runningTurn{messageID: m.ID, thread: coord.ThreadKey(m), channelID: m.ChannelID, sess: sess, direct: true, turn: rt})
	res, err := w.deps.Turn.RunTurn(turnCtx, sess, sess.ChatID, bt.Model, body, rt.Sink())
	w.running.Delete(key)
	w.live.Delete(m.ID)

	// Same rule as a room: a turn killed by shutdown is left unread so the
	// next gateway answers it.
	if cutByShutdown(ctx, res, err) {
		log.Printf("direct: %s interrupted by shutdown — leaving it unread for the next run", m.ID)
		rt.Abandon()
		return
	}
	if err != nil {
		if cause := context.Cause(turnCtx); errors.Is(cause, ErrRoomSteered) || errors.Is(cause, ErrRoomStopped) || errors.Is(cause, billing.ErrCreditCap) {
			err = cause
		}
		log.Printf("direct: turn for %s: %v", m.ID, err)
		w.dropCIWaits(m, err)
	}
	rt.Finish(rt.Sink().Text(), err)
	clear()
}
