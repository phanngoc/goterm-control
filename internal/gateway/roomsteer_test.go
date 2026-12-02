package gateway

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/execution"
	"github.com/ngocp/goterm-control/internal/session"
)

// steerableTurn is a recordingTurn whose turns can be handed a line while
// they run — the turn engine, as far as steering goes.
type steerableTurn struct {
	recordingTurn
	smu     sync.Mutex
	liveOn  string   // session id with a turn in flight, "" when idle
	steered []string // what was handed over
}

func (s *steerableTurn) RunTurn(ctx context.Context, sess *session.Session, chatID int64,
	modelID, userText string, sink TurnSink) (*execution.RunResult, error) {
	s.smu.Lock()
	s.liveOn = sess.ID
	s.smu.Unlock()
	defer func() {
		s.smu.Lock()
		s.liveOn = ""
		s.smu.Unlock()
	}()
	return s.recordingTurn.RunTurn(ctx, sess, chatID, modelID, userText, sink)
}

func (s *steerableTurn) SteerTurn(sess *session.Session, text string) bool {
	s.smu.Lock()
	defer s.smu.Unlock()
	if s.liveOn == "" || s.liveOn != sess.ID {
		return false
	}
	s.steered = append(s.steered, text)
	return true
}

func ownerSays(t *testing.T, cdb *coord.DB, channel, thread, body string) *coord.ChannelMessage {
	t.Helper()
	m, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: channel, ThreadRoot: thread, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID, Body: body,
	})
	if err != nil {
		t.Fatalf("post %q: %v", body, err)
	}
	return m
}

// What the owner adds to a thread while the agent is answering it used to
// wait for the whole turn and then get a turn of its own: the agent finished
// the job as first asked, and the correction ran afterwards. It goes into the
// running turn now, and is not answered a second time.
func TestAReplyInTheThreadGoesIntoTheTurnAnsweringIt(t *testing.T) {
	turn := &steerableTurn{}
	turn.reply, turn.newID = "đã deploy production", "sess-1"
	deps, cdb := mentionTestDeps(t, &turn.recordingTurn)
	deps.Turn = turn
	w := NewMentionWatcher(deps)

	ask := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 deploy lên staging")
	var correction *coord.ChannelMessage
	turn.duringTurn = func(TurnSink) {
		// Mid-turn, the owner changes their mind — in the same thread.
		correction = ownerSays(t, cdb, coord.GeneralChannelID, ask.ID, "nhầm, production chứ không phải staging")
		w.steerRunning() // what the doorbell does while a turn is in flight
	}

	w.sweep(context.Background())

	if len(turn.steered) != 1 || !strings.Contains(turn.steered[0], "production chứ không phải staging") {
		t.Fatalf("the running turn was handed %q, want the correction", turn.steered)
	}
	if !strings.Contains(turn.steered[0], "while you were working") {
		t.Errorf("the correction arrived without saying it was added mid-turn: %q", turn.steered[0])
	}
	if left, _ := cdb.UnreadMentions(coord.MemberAgent, "bomclaw2", 10); len(left) != 0 {
		t.Fatalf("the steered line is still an unread mention: %+v", left)
	}
	// And no later sweep answers it again.
	turn.duringTurn = nil
	w.sweep(context.Background())
	if turn.count() != 1 {
		t.Fatalf("the correction got a second turn of its own (%d turns)", turn.count())
	}
	_ = correction
}

// Steering is for the conversation being answered. A new request in another
// thread, and anything another agent says, each still get a turn of their own.
func TestOnlyThePersonsLinesInThatThreadAreSteered(t *testing.T) {
	turn := &steerableTurn{}
	turn.reply, turn.newID = "ok", "sess-1"
	deps, cdb := mentionTestDeps(t, &turn.recordingTurn)
	deps.Turn = turn
	w := NewMentionWatcher(deps)

	ask := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 xem log deploy")
	turn.duringTurn = func(TurnSink) {
		turn.duringTurn = nil // only during the first turn
		// A different request, at the top of the room.
		ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 việc khác: đổi tên repo")
		// A peer chiming in on the thread being answered.
		if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
			ChannelID: coord.GeneralChannelID, ThreadRoot: ask.ID, AuthorID: "bomclaw",
			Body: "@bomclaw2 mình vừa restart service, log sẽ có khoảng trống",
		}); err != nil {
			t.Fatal(err)
		}
		w.steerRunning()
	}

	w.sweep(context.Background())
	if len(turn.steered) != 0 {
		t.Fatalf("steered %q into a turn answering something else", turn.steered)
	}
	// Both are still waiting, and both get answered.
	w.sweep(context.Background())
	if turn.count() != 3 {
		t.Fatalf("turns = %d, want the original and one each for the other two lines", turn.count())
	}
}

// The owner's Direct room is the conversation Telegram is. A line typed there
// while a turn started from the phone is running joins that turn, instead of
// queueing behind it — and says where its answer will be.
func TestADirectLineJoinsATurnStartedOnAnotherChannel(t *testing.T) {
	turn := &steerableTurn{}
	deps, cdb := mentionTestDeps(t, &turn.recordingTurn)
	deps.Turn = turn
	deps.Sessions = session.NewManager(nil)
	conversation := deps.Sessions.Get(webConversation(deps))
	w := NewMentionWatcher(deps)

	// A turn the watcher did not start is in flight on the conversation.
	turn.liveOn = conversation.ID

	dm, err := cdb.EnsureOwnerDM("bomclaw2")
	if err != nil {
		t.Fatal(err)
	}
	line, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: dm.ID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "nhớ chạy cả test e2e", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	w.sweep(context.Background())

	if turn.count() != 0 {
		t.Fatalf("the line got a turn of its own (%d) although one was already running", turn.count())
	}
	if len(turn.steered) != 1 || turn.steered[0] != "nhớ chạy cả test e2e" {
		t.Fatalf("the running turn was handed %q, want the line as typed", turn.steered)
	}
	thread, err := cdb.ThreadMessages(line.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(thread) != 2 || !strings.Contains(thread[1].Body, "lượt đang chạy") {
		t.Fatalf("the line was left with nothing under it: %+v", thread)
	}
	if left, _ := cdb.UnreadMentions(coord.MemberAgent, "bomclaw2", 10); len(left) != 0 {
		t.Errorf("%d mention(s) left unread", len(left))
	}
}
