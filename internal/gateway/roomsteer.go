package gateway

import (
	"fmt"
	"log"
	"strings"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/session"
)

// Steering a room turn.
//
// The watcher answers one mention at a time, so a line that arrived while it
// was answering waited for the whole turn to end and then got a turn of its
// own: the agent finished the job as first asked, and the correction ran
// afterwards. The only way to reach a running turn was to interrupt it, which
// throws away the step in flight.
//
// A person's line that belongs to the conversation being answered now goes
// into the running turn instead (TurnSteerer). "Belongs" is narrow on
// purpose:
//
//   - in a project room, a reply in the very thread the agent is answering;
//   - in the owner's Direct room, any line — that room is one conversation,
//     the same one Telegram is, whichever thread the line happens to open.
//
// A line from another agent is never steered in. An agent naming this one is
// asking for something of its own, and splicing it into a turn that is
// answering somebody else would answer neither.

// TurnSteerer is a TurnRunner that can hand a message to a turn already in
// flight on a session. It reports false when there is no such turn, and the
// message then needs a turn of its own.
type TurnSteerer interface {
	SteerTurn(sess *session.Session, text string) bool
}

// runningTurn is the turn the watcher is in the middle of.
type runningTurn struct {
	messageID string           // the line being answered
	thread    string           // its thread key
	channelID string           // its room
	sess      *session.Session // the conversation it runs on
	direct    bool             // the owner's Direct room
	turn      *RoomTurn
}

// steerInto offers m to the turn in flight and reports whether the turn took
// it. A taken line is marked read here, so no sweep answers it again.
func (w *MentionWatcher) steerInto(cur *runningTurn, m coord.ChannelMessage) bool {
	if cur == nil || m.ID == cur.messageID || m.AuthorKind != coord.MemberUser {
		return false
	}
	st, ok := w.deps.Turn.(TurnSteerer)
	if !ok {
		return false
	}
	// The owner asked to stop this turn. The line that came with that is the
	// start of the next turn, not a note for the one being killed: taken in
	// here it would be marked read, the turn would die a moment later, and
	// nothing would ever answer it.
	//
	// Two checks, because the interrupt is in one of two places: still queued,
	// or already taken by the turn's own watcher — which raises its flag
	// before taking it, so there is no moment when neither is true.
	if cur.turn.interrupted.Load() {
		return false
	}
	// A /goal line is a command for a turn of its own, never a note for this
	// one — wrapped as a remark, the CLI would not see it as a command at all.
	if _, isGoal := goalLine(m.Body); isGoal {
		return false
	}
	if task := cur.turn.Task(); task != nil && w.deps.Coord.WantsInterrupt(task.ID) {
		return false
	}
	text := strings.TrimSpace(m.Body)
	switch {
	case cur.direct && w.isOwnerDirect(m):
		// One conversation; the line is said as typed.
	case !cur.direct && m.ChannelID == cur.channelID && coord.ThreadKey(m) == cur.thread:
		text = fmt.Sprintf("[%s wrote this in the thread while you were working. Take it into account now.]\n%s",
			w.speaker(m), text)
	default:
		return false
	}
	if text == "" || !st.SteerTurn(cur.sess, text) {
		return false
	}
	w.steered.Store(m.ID, true)
	if _, err := w.deps.Coord.MarkMentionsRead(coord.MemberAgent, w.deps.AgentID, []string{m.ID}); err != nil {
		log.Printf("mentions: clear steered %s: %v", m.ID, err)
	}
	cur.turn.noteSteered(m)
	log.Printf("mentions: %s went into the turn answering %s", m.ID, cur.messageID)
	return true
}

// steerRunning looks at what arrived while a turn is in flight and hands over
// whatever belongs to it. Called on every doorbell; a no-op when the watcher
// is idle, when the sweep is what answers.
func (w *MentionWatcher) steerRunning() {
	cur := w.current.Load()
	if cur == nil {
		return
	}
	// One at a time, and never while a sweep is reading its list: a line
	// must be either steered or swept, not both.
	w.steerMu.Lock()
	defer w.steerMu.Unlock()
	if cur = w.current.Load(); cur == nil {
		return
	}
	msgs, err := w.deps.Coord.UnreadMentions(coord.MemberAgent, w.deps.AgentID, MentionsPerSweep)
	if err != nil {
		return
	}
	for i := len(msgs) - 1; i >= 0; i-- { // oldest first
		w.steerInto(cur, msgs[i])
	}
}

// noteSteered leaves a pointer under a line that went into a turn answering
// another thread, rather than silence. (The words themselves reach the turn's
// session log through its sink.)
func (t *RoomTurn) noteSteered(m coord.ChannelMessage) {
	if t == nil {
		return
	}
	// A line that opened a thread of its own would otherwise sit there with
	// nothing under it while its answer lands in another thread.
	if coord.ThreadKey(m) != t.threadRoot {
		if _, _, err := t.deps.Coord.PostMessage(coord.NewChannelMessage{
			ChannelID: m.ChannelID, ThreadRoot: coord.ThreadKey(m),
			AuthorKind: coord.MemberAgent, AuthorID: t.deps.AgentID, Mirror: true,
			Body: "↪️ _đã chuyển vào lượt đang chạy — câu trả lời nằm ở yêu cầu phía trên_",
		}); err != nil {
			log.Printf("room turn: note steered %s: %v", m.ID, err)
		}
	}
}
