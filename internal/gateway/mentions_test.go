package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/execution"
	"github.com/ngocp/goterm-control/internal/session"
)

// recordingTurn answers every turn with a fixed reply and remembers what it was
// asked, including the session it ran under — which is how these tests see
// whether the thread's conversation was resumed.
type recordingTurn struct {
	mu       sync.Mutex
	calls    int
	prompts  []string
	sessions []string
	resumed  []string
	tags     [][]string // the trace tags each turn's session carried
	direct   []bool     // whether each turn was marked as typed in the Direct room
	reply    string
	newID    string
	err      error

	// duringTurn runs against the sink before the reply is written, so a test
	// can watch what the room sees while the turn is still going.
	duringTurn func(TurnSink)
}

func (r *recordingTurn) RunTurn(ctx context.Context, sess *session.Session, chatID int64,
	modelID, userText string, sink TurnSink) (*execution.RunResult, error) {
	if r.duringTurn != nil {
		r.duringTurn(sink)
	}
	r.mu.Lock()
	r.calls++
	r.prompts = append(r.prompts, userText)
	r.sessions = append(r.sessions, sess.ID)
	r.resumed = append(r.resumed, sess.GetSessionID())
	r.tags = append(r.tags, sess.GetTraceTags())
	r.direct = append(r.direct, chat.IsFromDirectRoom(ctx))
	reply, newID := r.reply, r.newID
	r.mu.Unlock()

	if newID != "" {
		sess.SetSessionID(newID) // the CLI hands back the session it just wrote
	}
	if r.err != nil {
		return nil, r.err
	}
	sink.Write(reply)
	return &execution.RunResult{SessionID: sess.ID, Status: execution.RunSuccess}, nil
}

func (r *recordingTurn) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func mentionTestDeps(t *testing.T, turn *recordingTurn) (Deps, *coord.DB) {
	t.Helper()
	cdb, err := coord.Open(filepath.Join(t.TempDir(), "coord.db"))
	if err != nil {
		t.Fatalf("coord: %v", err)
	}
	bg := new(sync.WaitGroup) // rings outliving a handler; see newWSFixture
	t.Cleanup(func() { bg.Wait(); cdb.Close() })
	for _, id := range []string{"bomclaw", "bomclaw2"} {
		if err := cdb.RegisterAgent(coord.Agent{ID: id, DisplayName: id, WSAddr: "ws://127.0.0.1:0/ws"}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	return Deps{Coord: cdb, Turn: turn, AgentID: "bomclaw2", ProviderName: "claude", Background: bg}, cdb
}

// TestMentionBecomesAChatTurn is the acceptance test of the whole feature:
// naming an agent must produce an answer in the room, not silence — and not a
// task, which is what the first attempt at this did.
func TestMentionBecomesAChatTurn(t *testing.T) {
	turn := &recordingTurn{reply: "chào, mình đây", newID: "sess-1"}
	deps, cdb := mentionTestDeps(t, turn)

	m, wake, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw2 chào bạn",
	})
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	if len(wake) != 1 || wake[0] != "bomclaw2" {
		t.Fatalf("expected bomclaw2 to be woken, got %v", wake)
	}

	NewMentionWatcher(deps).sweep(context.Background())

	if turn.count() != 1 {
		t.Fatalf("expected exactly one turn, got %d", turn.count())
	}
	if !strings.Contains(turn.prompts[0], "chào bạn") {
		t.Fatalf("prompt did not carry what was said:\n%s", turn.prompts[0])
	}

	// The reply is in the room, in a thread under the line that named it.
	thread, err := cdb.ThreadMessages(m.ID)
	if err != nil {
		t.Fatalf("thread: %v", err)
	}
	if len(thread) != 2 {
		t.Fatalf("expected the mention and one reply, got %d messages", len(thread))
	}
	if thread[1].Body != "chào, mình đây" || thread[1].AuthorID != "bomclaw2" {
		t.Fatalf("unexpected reply: %+v", thread[1])
	}

	// And the summons is cleared, or the next sweep answers it again forever.
	left, err := cdb.UnreadMentions(coord.MemberAgent, "bomclaw2", 10)
	if err != nil {
		t.Fatalf("unread: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("mention still unread after being answered: %v", left)
	}
}

// TestSecondTurnInAThreadResumesTheFirst is the difference between a
// conversation and two strangers: turn 2 must run on the session turn 1 left.
func TestSecondTurnInAThreadResumesTheFirst(t *testing.T) {
	turn := &recordingTurn{reply: "ừ", newID: "sess-1"}
	deps, cdb := mentionTestDeps(t, turn)
	w := NewMentionWatcher(deps)

	root, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw2 xem hộ log",
	})
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	w.sweep(context.Background())

	// A follow-up inside the same thread.
	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, ThreadRoot: root.ID,
		AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw2 thế còn dòng cuối?",
	}); err != nil {
		t.Fatalf("follow-up: %v", err)
	}
	w.sweep(context.Background())

	if turn.count() != 2 {
		t.Fatalf("expected two turns, got %d", turn.count())
	}
	if turn.sessions[0] != turn.sessions[1] {
		t.Fatalf("thread ran under two different sessions: %s then %s", turn.sessions[0], turn.sessions[1])
	}
	if turn.resumed[0] != "" {
		t.Fatalf("first turn resumed something: %q", turn.resumed[0])
	}
	if turn.resumed[1] != "sess-1" {
		t.Fatalf("second turn did not resume the first: %q", turn.resumed[1])
	}
}

// TestThreadStopsAtTheTurnCap: A names B, B answers naming A, and nothing in a
// conversation ever says stop. The cap is the stop.
func TestThreadStopsAtTheTurnCap(t *testing.T) {
	turn := &recordingTurn{reply: "vẫn đây", newID: "sess-1"}
	deps, cdb := mentionTestDeps(t, turn)
	w := NewMentionWatcher(deps)

	root, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw2 bắt đầu",
	})
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	for i := 0; i < MaxThreadTurns+3; i++ {
		if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
			ChannelID: coord.GeneralChannelID, ThreadRoot: root.ID,
			AuthorKind: coord.MemberAgent, AuthorID: "bomclaw",
			Body: "@bomclaw2 còn đó không",
		}); err != nil {
			t.Fatalf("post %d: %v", i, err)
		}
		w.sweep(context.Background())
	}
	if turn.count() != MaxThreadTurns {
		t.Fatalf("expected the thread to stop at %d turns, ran %d", MaxThreadTurns, turn.count())
	}
}

// TestStaleMentionIsClearedNotAnswered: answering yesterday's "are you there"
// is worse than not answering it.
func TestStaleMentionIsClearedNotAnswered(t *testing.T) {
	turn := &recordingTurn{reply: "muộn rồi"}
	deps, cdb := mentionTestDeps(t, turn)

	m, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw2 còn thức không",
	})
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	old := time.Now().Add(-StaleMention - time.Hour).UTC().Format(time.RFC3339Nano)
	if _, err := cdb.Conn().Exec(`UPDATE channel_messages SET created_at = ? WHERE id = ?`, old, m.ID); err != nil {
		t.Fatalf("age the message: %v", err)
	}

	NewMentionWatcher(deps).sweep(context.Background())

	if turn.count() != 0 {
		t.Fatalf("a day-old mention was answered")
	}
	left, err := cdb.UnreadMentions(coord.MemberAgent, "bomclaw2", 10)
	if err != nil {
		t.Fatalf("unread: %v", err)
	}
	if len(left) != 0 {
		t.Fatal("stale mention was left unread, so every sweep will look at it again")
	}
}

// TestPlainLineWakesNobody guards the shape of the feature: visibility and
// attention stay separate, so three agents in a room do not wake each other on
// every line.
func TestPlainLineWakesNobody(t *testing.T) {
	turn := &recordingTurn{reply: "không nên nói gì"}
	deps, cdb := mentionTestDeps(t, turn)

	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "hi bạn",
	}); err != nil {
		t.Fatalf("post: %v", err)
	}
	NewMentionWatcher(deps).sweep(context.Background())
	if turn.count() != 0 {
		t.Fatal("a line with no @ woke an agent")
	}
}

// TestTheChannelSessionIsRegistered: sessions built with session.New have no
// database row, and the messages table has a foreign key to it — so every
// channel turn logged "FOREIGN KEY constraint failed" and dropped both the
// question and the answer. The turn still worked, which is exactly why it went
// unnoticed: the only symptom was a conversation with nothing behind it.
func TestTheChannelSessionIsRegistered(t *testing.T) {
	turn := &recordingTurn{reply: "ừ", newID: "sess-1"}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)

	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw2 chào",
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	if turn.calls != 1 {
		t.Fatalf("expected one turn, got %d", turn.calls)
	}
	var found *session.Session
	for _, s := range deps.Sessions.List() {
		if s.ID == turn.sessions[0] {
			found = s
		}
	}
	if found == nil {
		t.Fatalf("the session the turn ran on (%s) was never registered", turn.sessions[0])
	}
	if found.ChatID != channelChatID {
		t.Errorf("channel session should sit on chat %d, got %d", channelChatID, found.ChatID)
	}
}

// TestAdoptingTwiceKeepsOneSession: the second turn in a thread must not
// register a second session under the same id, or the two halves of one
// conversation end up in different rows.
func TestAdoptingTwiceKeepsOneSession(t *testing.T) {
	turn := &recordingTurn{reply: "ừ", newID: "sess-1"}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)
	w := NewMentionWatcher(deps)

	root, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw2 lần một",
	})
	if err != nil {
		t.Fatal(err)
	}
	w.sweep(context.Background())
	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, ThreadRoot: root.ID,
		AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID, Body: "@bomclaw2 lần hai",
	}); err != nil {
		t.Fatal(err)
	}
	w.sweep(context.Background())

	n := 0
	for _, s := range deps.Sessions.List() {
		if s.ChatID == channelChatID {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("one thread produced %d sessions", n)
	}
}

// TestAddressingAnAgentWakesItWithoutTyping: picking an agent from a dropdown
// and then also having to write "@bomclaw2" is asking the same question twice,
// and forgetting the second half is silence — which is exactly what happened
// the first time somebody used the picker.
func TestAddressingAnAgentWakesItWithoutTyping(t *testing.T) {
	turn := &recordingTurn{reply: "ừ", newID: "s1"}
	deps, _ := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)

	raw, err := handleChannelPost(context.Background(), deps, json.RawMessage(
		`{"channel_id":"`+coord.GeneralChannelID+`","body":"về kinh tế VN 3 tháng qua","notify":["bomclaw2"]}`))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	var posted coord.ChannelMessage
	if err := json.Unmarshal(raw, &posted); err != nil {
		t.Fatal(err)
	}
	// The author is the person, not the agent they addressed.
	if posted.AuthorKind != coord.MemberUser || posted.AuthorID != coord.OwnerUserID {
		t.Fatalf("a dashboard post was attributed to %s/%s", posted.AuthorKind, posted.AuthorID)
	}
	// And the body is untouched: addressing is structure, not prose.
	if posted.Body != "về kinh tế VN 3 tháng qua" {
		t.Fatalf("the body was rewritten: %q", posted.Body)
	}

	NewMentionWatcher(deps).sweep(context.Background())
	if turn.count() != 1 {
		t.Fatalf("the addressed agent did not answer (%d turns)", turn.count())
	}
}

// Addressing nobody still leaves the room readable and nobody interrupted.
func TestAddressingNobodyWakesNobody(t *testing.T) {
	turn := &recordingTurn{reply: "không nên nói gì"}
	deps, _ := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)

	if _, err := handleChannelPost(context.Background(), deps, json.RawMessage(
		`{"channel_id":"`+coord.GeneralChannelID+`","body":"ghi chú cho cả phòng"}`)); err != nil {
		t.Fatalf("post: %v", err)
	}
	NewMentionWatcher(deps).sweep(context.Background())
	if turn.count() != 0 {
		t.Fatal("a line addressed to nobody woke an agent")
	}
}

// TestAnAgentBroughtIntoAThreadGetsAllOfIt is the case that matters when you
// switch who you are talking to mid-conversation: the second agent has no
// session for this thread, so the prompt is the only thing it will ever know
// about it.
func TestAnAgentBroughtIntoAThreadGetsAllOfIt(t *testing.T) {
	turn := &recordingTurn{reply: "đã đọc", newID: "s1"}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)

	root, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw tổng hợp kinh tế VN 3 tháng qua",
	})
	if err != nil {
		t.Fatal(err)
	}
	// The first agent works in the thread. Its analysis is long — the thing
	// the old 400-rune cut used to destroy.
	longAnswer := "GDP quý gần nhất tăng 6.9%. " + strings.Repeat("Chi tiết từng ngành và nguồn số liệu. ", 30)
	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, ThreadRoot: root.ID, AuthorID: "bomclaw", Body: longAnswer,
	}); err != nil {
		t.Fatal(err)
	}

	// Now the owner switches to the other agent, in the same thread.
	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, ThreadRoot: root.ID,
		AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body:   "bạn thấy sao?",
		Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	if turn.count() != 1 {
		t.Fatalf("the newly named agent did not answer (%d turns)", turn.count())
	}
	p := turn.prompts[0]
	// It must see the question that started the thread...
	if !strings.Contains(p, "tổng hợp kinh tế VN 3 tháng qua") {
		t.Error("the thread's opening question is missing from the prompt")
	}
	// ...and its colleague's answer, not a truncated stub of it.
	if !strings.Contains(p, "GDP quý gần nhất tăng 6.9%") {
		t.Error("the other agent's answer is missing")
	}
	if !strings.Contains(p, longAnswer[len(longAnswer)-40:]) {
		t.Error("the other agent's answer was cut off — a premise the question depends on")
	}
	// And it is told plainly that it is new here.
	if !strings.Contains(p, "not spoken here before") {
		t.Errorf("the prompt does not say it is new to the thread:\n%s", p)
	}
}

// An agent that has spoken here resumes its own session, so it needs what
// happened while it was away — not the whole thread pasted at it again.
func TestAReturningAgentGetsOnlyWhatItMissed(t *testing.T) {
	turn := &recordingTurn{reply: "ok", newID: "s1"}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)
	w := NewMentionWatcher(deps)

	root, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw2 câu hỏi mở đầu", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	w.sweep(context.Background()) // bomclaw2 answers once, into the thread

	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, ThreadRoot: root.ID, AuthorID: "bomclaw",
		Body: "một đồng nghiệp bổ sung dữ kiện mới",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, ThreadRoot: root.ID,
		AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID, Body: "còn giờ thì sao?",
		Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	}); err != nil {
		t.Fatal(err)
	}
	w.sweep(context.Background())

	if turn.count() != 2 {
		t.Fatalf("expected two turns, got %d", turn.count())
	}
	p := turn.prompts[1]
	if !strings.Contains(p, "while you were away") {
		t.Errorf("a returning agent was treated as new:\n%s", p)
	}
	if !strings.Contains(p, "một đồng nghiệp bổ sung dữ kiện mới") {
		t.Error("what happened while it was away is missing")
	}
	// Its own earlier line is not pasted back at it: it resumes and remembers.
	if strings.Count(p, "câu hỏi mở đầu") > 0 {
		t.Error("the thread was replayed to an agent that already remembers it")
	}
}

// TestTheRoomSeesWorkInProgress: a turn that reads six files takes long enough
// that a silent thread is indistinguishable from a broken one. The progress
// line is what tells them apart — and it must become the answer, not sit above
// it, or every reply ends up with a running commentary attached.
func TestTheRoomSeesWorkInProgress(t *testing.T) {
	var duringBody string
	turn := &recordingTurn{reply: "xong rồi, đây là kết quả", newID: "s1"}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)

	root, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "xem hộ log", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	turn.duringTurn = func(sink TurnSink) {
		// A tool reports immediately: which tool it reached for says more than
		// the half-sentence it has written.
		sink.NoteTool("Read")
		sink.NoteTool("Bash")
		thread, err := cdb.ThreadMessages(root.ID)
		if err != nil {
			t.Errorf("thread: %v", err)
			return
		}
		for _, m := range thread {
			if m.AuthorID == "bomclaw2" {
				duringBody = m.Body
			}
		}
	}

	NewMentionWatcher(deps).sweep(context.Background())

	if duringBody == "" {
		t.Fatal("the room saw nothing while the agent worked")
	}
	if !strings.Contains(duringBody, "đang làm") {
		t.Errorf("progress line does not say it is working: %q", duringBody)
	}
	for _, tool := range []string{"Read", "Bash"} {
		if !strings.Contains(duringBody, tool) {
			t.Errorf("progress line does not name %s: %q", tool, duringBody)
		}
	}

	// And when it is done, the progress is gone: one message, holding the
	// answer, in the place the progress line had.
	thread, err := cdb.ThreadMessages(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	var mine []coord.ChannelMessage
	for _, m := range thread {
		if m.AuthorID == "bomclaw2" {
			mine = append(mine, m)
		}
	}
	if len(mine) != 1 {
		t.Fatalf("expected one message from the agent, got %d — progress was left behind", len(mine))
	}
	// A turn that used tools was work, so the answer ends by naming the task
	// that records it (TestHandedOverWorkLandsOnTheBoard).
	if !strings.HasPrefix(mine[0].Body, "xong rồi, đây là kết quả") || !strings.Contains(mine[0].Body, "📋 task") {
		t.Fatalf("the answer did not replace the progress: %q", mine[0].Body)
	}
	if strings.Contains(mine[0].Body, "đang làm") {
		t.Error("the finished reply still carries progress text")
	}
}

// A turn that produces nothing must not leave an agent permanently about to
// speak.
func TestAnEmptyTurnLeavesNoProgressBehind(t *testing.T) {
	turn := &recordingTurn{reply: "   "}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)

	root, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "hỏi gì đó", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	thread, err := cdb.ThreadMessages(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range thread {
		if m.AuthorID == "bomclaw2" {
			t.Fatalf("a turn with nothing to say left %q in the thread", m.Body)
		}
	}
}

// TestThePromptNamesThePeers: the roster used to be a paragraph in each config,
// hand-copied — and it drifted exactly as that shape guarantees. Agent 1 said
// so out loud in a thread: "bomclaw3 là agent nào thì em vẫn chưa biết".
// Generated from the table that every gateway writes at startup, it cannot.
func TestThePromptNamesThePeers(t *testing.T) {
	turn := &recordingTurn{reply: "ok", newID: "s1"}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)
	// A third agent appears, and nobody edits a config file.
	if err := cdb.RegisterAgent(coord.Agent{
		ID: "bomclaw3", DisplayName: "Agent 3", Provider: "opencode",
		Model: "opencode/muse-spark-1.3-contributor-free", WSAddr: "ws://127.0.0.1:0/ws",
	}); err != nil {
		t.Fatal(err)
	}

	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "ai giúp mình việc này", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	if turn.count() != 1 {
		t.Fatalf("expected one turn, got %d", turn.count())
	}
	p := turn.prompts[0]
	for _, want := range []string{"bomclaw", "bomclaw3", "opencode", "muse-spark"} {
		if !strings.Contains(p, want) {
			t.Errorf("the roster does not mention %q:\n%s", want, p)
		}
	}
	// And it does not introduce the agent to itself.
	if strings.Contains(p, "**bomclaw2** —") {
		t.Error("the agent was listed among its own peers")
	}
}

// TestTheThreadsOutputIsInThePrompt: an agent asked to review "the report" has
// a filename at best and a guess at worst. The artifact index gives it an id
// that survives the file moving, and the next agent brought in gets the same.
func TestTheThreadsOutputIsInThePrompt(t *testing.T) {
	turn := &recordingTurn{reply: "đã xem", newID: "s1"}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)

	root, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "tổng hợp việc làm IT Đà Nẵng",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := cdb.CreateTask(coord.NewTask{CreatedBy: "bomclaw", Title: "tổng hợp"})
	if err != nil {
		t.Fatal(err)
	}
	if err := cdb.BindThreadToTask(root.ID, task.ID); err != nil {
		t.Fatal(err)
	}
	art, err := cdb.PutArtifact(coord.NewArtifact{
		TaskID: task.ID, Kind: coord.ArtifactDocument, Title: "index.html",
		Content: []byte("<html>báo cáo</html>"),
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, ThreadRoot: root.ID,
		AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "review giúp mình", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	if turn.count() != 1 {
		t.Fatalf("expected one turn, got %d", turn.count())
	}
	p := turn.prompts[0]
	if !strings.Contains(p, art.ID) {
		t.Errorf("the artifact id is not in the prompt:\n%s", p)
	}
	if !strings.Contains(p, "index.html") {
		t.Error("the artifact title is missing")
	}
	if !strings.Contains(p, "artifact get") {
		t.Error("the prompt does not say how to read it")
	}
}

// A thread with no task behind it has produced nothing, and must not claim to.
func TestAThreadWithNoTaskListsNoFiles(t *testing.T) {
	turn := &recordingTurn{reply: "ok", newID: "s1"}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)

	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "chào", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())
	if strings.Contains(turn.prompts[0], "has produced") {
		t.Error("a thread with no work behind it listed files")
	}
}

// TestTheAgentIsToldItCanSchedule: asked to "check the price every five
// minutes", an agent that has not been told about schedules either refuses or
// promises to remember — and then does not, because it does not run between
// turns. The command has existed since P1a; nothing ever said so in a prompt.
func TestTheAgentIsToldItCanSchedule(t *testing.T) {
	turn := &recordingTurn{reply: "ok", newID: "s1"}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)
	deps.SchedulesRun = true

	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body:   "tạo 1 schedule 5 phút 1 lần cho tôi nắm giá top 10 crypto",
		Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	p := turn.prompts[0]
	for _, want := range []string{"schedule add", "--every", "--agent-task"} {
		if !strings.Contains(p, want) {
			t.Errorf("the prompt does not offer %q:\n%s", want, p)
		}
	}
	// And the part that is easy to get wrong: the task it creates is claimed
	// by some other agent, which will not have this conversation.
	if !strings.Contains(p, "will not have this") {
		t.Error("the prompt does not warn that the claiming agent lacks this context")
	}
}

// A gateway that does not fire schedules must say so rather than let an agent
// promise something nothing will run.
func TestAGatewayThatDoesNotFireSchedulesSaysSo(t *testing.T) {
	turn := &recordingTurn{reply: "ok", newID: "s1"}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)
	deps.SchedulesRun = false

	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "mỗi sáng gửi tôi tóm tắt", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	p := turn.prompts[0]
	if !strings.Contains(p, "does not fire schedules") {
		t.Errorf("the prompt hides that nothing here would run it:\n%s", p)
	}
}

// TestShutdownDoesNotEatTheQuestion: a turn killed by a deploy is not an
// answered question. Marking the mention read would lose it for good — the
// person would have to notice and ask again.
func TestShutdownDoesNotEatTheQuestion(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	turn := &recordingTurn{reply: "không bao giờ tới"}
	turn.duringTurn = func(TurnSink) { cancel() }
	turn.err = context.Canceled

	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)

	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "câu hỏi quan trọng", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(ctx)

	// Still unread: the next gateway will answer it.
	left, err := cdb.UnreadMentions(coord.MemberAgent, "bomclaw2", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 {
		t.Fatalf("a question interrupted by shutdown was consumed anyway (%d unread)", len(left))
	}
	// And no half-finished progress line was left in the room.
	thread, _ := cdb.ChannelMessages(coord.GeneralChannelID, 10, time.Time{})
	for _, m := range thread {
		if strings.HasPrefix(m.Body, coord.ProgressPrefix) {
			t.Fatal("a progress line outlived the interrupted turn")
		}
	}
}

// TestAnAbandonedTurnStopsWriting: the engine stops WAITING for a turn when
// its deadline passes, but the turn keeps running in its lane. Its sink was
// still writing into the room afterwards, so a line this code had already
// closed came back to life saying "working" — and stayed that way, which is
// exactly what a thread showed after a three-minute timeout.
func TestAnAbandonedTurnStopsWriting(t *testing.T) {
	turn := &recordingTurn{err: context.DeadlineExceeded}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)

	// The turn keeps a handle on its sink and writes after giving the caller
	// back its error, the way a lane goroutine does.
	var escaped TurnSink
	turn.duringTurn = func(sink TurnSink) { escaped = sink }

	root, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "việc dài", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	// Whatever it says now must not reach the room.
	if escaped == nil {
		t.Fatal("the test never got hold of the sink")
	}
	escaped.NoteTool("Bash")
	escaped.Write(strings.Repeat("vẫn đang chạy đây. ", 20))

	thread, err := cdb.ThreadMessages(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range thread {
		if strings.HasPrefix(m.Body, coord.ProgressPrefix) {
			t.Fatalf("an abandoned turn revived its progress line: %q", m.Body)
		}
		if strings.Contains(m.Body, "vẫn đang chạy") {
			t.Fatalf("an abandoned turn published text: %q", m.Body)
		}
	}
}

// And a timeout says what to do about it: "deadline exceeded" is not something
// a person can act on.
func TestATimeoutSuggestsATask(t *testing.T) {
	turn := &recordingTurn{err: context.DeadlineExceeded}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)

	root, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "việc dài", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	thread, _ := cdb.ThreadMessages(root.ID)
	var said string
	for _, m := range thread {
		if m.AuthorID == "bomclaw2" {
			said = m.Body
		}
	}
	if !strings.Contains(said, "task") {
		t.Errorf("a timeout should point at the lane that can finish it: %q", said)
	}
	if strings.Contains(said, "deadline exceeded") {
		t.Errorf("the raw error is not an instruction: %q", said)
	}
}

// A turn that became work and then ran out of time is not a failed task: on
// 2026-11-15 a job cut off at eight minutes — tests passing, one route left to
// add — was closed as "failed", with the board still offering it attempts and
// runs it would never get. It goes to the queue instead, still pinned to the
// agent doing it, carrying the session it was working in.
func TestATimedOutTaskContinuesInTheQueue(t *testing.T) {
	turn := &recordingTurn{err: context.DeadlineExceeded, newID: "cli-long"}
	turn.duringTurn = func(sink TurnSink) {
		sink.NoteTool("Bash") // the turn reached for a tool: it is work now
		sink.Write("Logic thuần + test pass. Giờ thêm route vào Worker.")
	}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)
	poked := 0
	deps.PokeTasks = func() { poked++ }

	root, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "làm hẳn trang picks", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	tasks, err := cdb.ListTasks(coord.TaskFilter{})
	if err != nil || len(tasks) != 1 {
		t.Fatalf("want the one mention task, got %d (%v)", len(tasks), err)
	}
	task := tasks[0]
	if task.State != coord.TaskSubmitted || !task.HandedOff() {
		t.Fatalf("a timed-out task should be queued, not %s (continuations %d)", task.State, task.Continuations)
	}
	if task.AssignedTo != "bomclaw2" {
		t.Errorf("the session lives with bomclaw2, so the task must stay pinned there: %q", task.AssignedTo)
	}
	if ref := coord.ParseSessionRef(task.SessionRef); ref.SessionID != "cli-long" || ref.Provider != "claude" {
		t.Errorf("the next run must resume the turn's session, got %+v", ref)
	}
	if !strings.Contains(task.Checkpoint, "route vào Worker") {
		t.Errorf("the checkpoint should carry where the turn stopped: %q", task.Checkpoint)
	}
	if poked == 0 {
		t.Error("the task runner was not told there is work")
	}

	// The runner can now take it; the attempt the turn used was given back.
	claimed, err := cdb.ClaimTask("bomclaw2")
	if err != nil {
		t.Fatalf("a handed-off mention task must be claimable: %v", err)
	}
	if claimed.ID != task.ID || claimed.Attempts != 1 {
		t.Errorf("claimed %s at attempt %d, want %s at 1", claimed.ID, claimed.Attempts, task.ID)
	}

	// The thread says it continues, not that it failed.
	thread, _ := cdb.ThreadMessages(root.ID)
	var said string
	for _, m := range thread {
		if m.AuthorID == "bomclaw2" {
			said = m.Body
		}
	}
	if !strings.Contains(said, task.ID) || strings.Contains(said, "Giao việc") {
		t.Errorf("the thread should say the work carries on as %s: %q", task.ID, said)
	}
}

// A mention task still inside its turn is a record, never queue work.
func TestAMentionTaskInItsTurnIsNotClaimable(t *testing.T) {
	_, cdb := mentionTestDeps(t, &recordingTurn{})
	m, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw2 xem giúp",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cdb.OpenMentionTask(*m, "bomclaw2", ""); err != nil {
		t.Fatal(err)
	}
	if got, err := cdb.ClaimTask("bomclaw2"); !errors.Is(err, coord.ErrNoTask) {
		t.Fatalf("a mention turn's record was claimed: %+v, %v", got, err)
	}
}

// An agent working in a project's room should arrive knowing what the project
// is and where its files live — without being told again in every message.
func TestThePromptDescribesTheProject(t *testing.T) {
	turn := &recordingTurn{reply: "ok", newID: "s1"}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)

	proj, err := cdb.CreateProject("Trading", "Bot giao dịch", "bomclaw", t.TempDir(), []coord.Member{
		{Kind: coord.MemberAgent, ID: "bomclaw2"},
		{Kind: coord.MemberUser, ID: coord.OwnerUserID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: proj.ID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "bắt đầu đi", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	p := turn.prompts[0]
	for _, want := range []string{"Trading", "Bot giao dịch", proj.Workspace, coord.AgentsFile} {
		if !strings.Contains(p, want) {
			t.Errorf("the prompt does not carry %q:\n%s", want, p)
		}
	}
}

// A room that is only a room says nothing about projects — #general is where
// things too small to organise go, and describing it as a project would invite
// work into it.
func TestAPlainRoomDescribesNoProject(t *testing.T) {
	turn := &recordingTurn{reply: "ok", newID: "s1"}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)

	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "chào", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	if strings.Contains(turn.prompts[0], "Dự án:") {
		t.Errorf("#general was described as a project:\n%s", turn.prompts[0])
	}
}

// TestATurnInAProjectRunsInItsFolder: telling an agent where the project is
// and then running its tools somewhere else is the same as not telling it.
func TestATurnInAProjectRunsInItsFolder(t *testing.T) {
	turn := &recordingTurn{reply: "ok", newID: "s1"}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)

	proj, err := cdb.CreateProject("Trading", "", "bomclaw", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: proj.ID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "bắt đầu", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	sess := deps.Sessions.GetByID(turn.sessions[0])
	if sess == nil {
		t.Fatal("the session was not registered")
	}
	if got := sess.GetWorkspace(); got != proj.Workspace {
		t.Fatalf("the turn ran in %q, the project is at %q", got, proj.Workspace)
	}
}

// A room that is not a project must not redirect the agent anywhere.
func TestATurnInAPlainRoomKeepsTheAgentsWorkspace(t *testing.T) {
	turn := &recordingTurn{reply: "ok", newID: "s1"}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)

	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "chào", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	sess := deps.Sessions.GetByID(turn.sessions[0])
	if sess != nil && sess.GetWorkspace() != "" {
		t.Fatalf("#general redirected the agent to %q", sess.GetWorkspace())
	}
}

// A channel reply's trace had a session id and nothing tying it to the room, so
// from a line in a channel there was no way to open the trace it produced —
// the first thing anyone wants when a reply comes out wrong.
func TestAChannelTurnIsTaggedWithItsRoomAndLine(t *testing.T) {
	turn := &recordingTurn{reply: "xong"}
	deps, cdb := mentionTestDeps(t, turn)
	w := NewMentionWatcher(deps)

	m, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorID: "bomclaw",
		Body: "@bomclaw2 xem giúp cái này",
	})
	if err != nil {
		t.Fatal(err)
	}
	w.sweep(context.Background())

	turn.mu.Lock()
	if len(turn.tags) == 0 {
		turn.mu.Unlock()
		t.Fatal("no turn ran")
	}
	tags := turn.tags[0]
	turn.mu.Unlock()
	want := map[string]bool{
		"channel:" + coord.GeneralChannelID: false,
		"message:" + m.ID:                   false,
	}
	for _, tag := range tags {
		if _, ok := want[tag]; ok {
			want[tag] = true
		}
	}
	for tag, found := range want {
		if !found {
			t.Errorf("the turn is not tagged %q — its trace cannot be found from the room\n"+
				"or from the line that summoned it. got %v", tag, tags)
		}
	}
}

// The natural entry point is a person asking an agent in a room. If that turn
// opens a task with no criteria, none of the goal machinery ever fires: the bar
// is what the agent re-reads between waves and what a peer checks at the end.
func TestAChannelTurnAsksForCriteriaWhenItOpensWork(t *testing.T) {
	deps, cdb := mentionTestDeps(t, &recordingTurn{reply: "ừ"})
	w := NewMentionWatcher(deps)
	m, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser,
		AuthorID: coord.OwnerUserID, Body: "@bomclaw2 dựng cho tôi cái viewer",
	})
	if err != nil {
		t.Fatal(err)
	}
	p := w.prompt(*m, &coord.ThreadSession{}, m.ID)

	if !strings.Contains(p, "--acceptance") {
		t.Fatal("a request in a room opens a task with no bar on it, so it finishes when\n" +
			"somebody says it is finished and nothing else in the goal loop ever runs")
	}
	if !strings.Contains(p, "--thread") {
		t.Error("the task would be detached from the conversation that asked for it")
	}
}

// A goal that stops waits for `bomclaw task unblock`, which is a terminal
// command — but the notification reaches a phone. The owner's natural move is
// to reply in the thread, and the agent woken by that reply has to know a task
// is sitting there waiting for exactly those words.
func TestAThreadWhoseTaskIsBlockedTellsTheAgentToUnblockIt(t *testing.T) {
	deps, cdb := mentionTestDeps(t, &recordingTurn{reply: "ừ"})
	w := NewMentionWatcher(deps)

	root, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser,
		AuthorID: coord.OwnerUserID, Body: "@bomclaw2 dựng viewer",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := cdb.CreateTask(coord.NewTask{CreatedBy: "bomclaw2", Title: "dựng viewer"})
	if err != nil {
		t.Fatal(err)
	}
	if err := cdb.BindThreadToTask(root.ID, task.ID); err != nil {
		t.Fatal(err)
	}

	// While it is merely running, the prompt says nothing about unblocking.
	reply, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, ThreadRoot: root.ID,
		AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID, Body: "dùng domain a.vn nhé",
	})
	if err != nil {
		t.Fatal(err)
	}
	if p := w.prompt(*reply, &coord.ThreadSession{}, root.ID); strings.Contains(p, "task unblock") {
		t.Fatal("a running task was offered up to be unblocked")
	}

	// Once it stops for a person, the answer in the thread is the way through.
	c, err := cdb.ClaimTask("bomclaw2")
	if err != nil {
		t.Fatal(err)
	}
	if err := cdb.BlockTask(c.ID, "bomclaw2", c.Attempts, coord.BlockedOnHuman, "dùng domain nào?"); err != nil {
		t.Fatal(err)
	}
	p := w.prompt(*reply, &coord.ThreadSession{}, root.ID)
	if !strings.Contains(p, "task unblock") {
		t.Fatal("the agent answering a stuck goal's thread was never told it could free it —\n" +
			"so the only way through is a terminal, and the notification that reached a phone\n" +
			"cannot be acted on from there")
	}
	if !strings.Contains(p, "dùng domain nào?") {
		t.Error("the prompt does not say what the task is actually waiting to know")
	}
	if !strings.Contains(p, task.ID) {
		t.Error("the unblock command does not name the task")
	}
}

// Work handed over with a mention must land on the board: a turn that reaches
// for a tool opens a task on the room's board, carried by the agent doing it,
// and closes it with the reply. ch_arcade had zero tasks after a whole
// research round assigned this way.
func TestHandedOverWorkLandsOnTheBoard(t *testing.T) {
	turn := &recordingTurn{reply: "Đây là 4 đề xuất cho Rumba và Queens…", newID: "s1"}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)
	turn.duringTurn = func(sink TurnSink) { sink.NoteTool("Bash(grep -r rules games/)") }

	_, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberAgent, AuthorID: "bomclaw",
		Body: "@bomclaw2 — PUZZLE: nghiên cứu luật Rumba + Queens\nNguồn: r/puzzles",
	})
	if err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	tasks, err := cdb.ListTasks(coord.TaskFilter{ChannelID: coord.GeneralChannelID})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("expected one task for the handed-over work, got %d", len(tasks))
	}
	tk := tasks[0]
	if tk.Kind != coord.KindMention || tk.State != coord.TaskCompleted || tk.ClaimedBy != "bomclaw2" || tk.CreatedBy != "bomclaw" {
		t.Errorf("task record: %+v", tk)
	}
	if strings.Contains(tk.Title, "@") || !strings.Contains(tk.Title, "Rumba") {
		t.Errorf("title = %q", tk.Title)
	}
	if !strings.Contains(tk.Result, "4 đề xuất") {
		t.Errorf("result = %q", tk.Result)
	}
	// Its reply lands in the thread; Telegram must not hear it a second time.
	if tk.ReportedAt == "" {
		t.Error("a mention task would be reported again")
	}
	// No runner may pick a mention task up.
	if c, err := cdb.ClaimTask("bomclaw2"); err == nil {
		t.Errorf("a runner claimed %s", c.ID)
	}
}

// A quick answer is not work: no tool, no task.
func TestAQuickAnswerLeavesTheBoardAlone(t *testing.T) {
	turn := &recordingTurn{reply: "có, ở cổng 8090"}
	deps, cdb := mentionTestDeps(t, turn)
	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw2 arcade chạy cổng nào?",
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())
	tasks, _ := cdb.ListTasks(coord.TaskFilter{ChannelID: coord.GeneralChannelID})
	if len(tasks) != 0 {
		t.Fatalf("a quick answer became a task: %+v", tasks)
	}
}

// While the turn runs, the CLI and the turn agree on one task for one mention.
func TestOneMentionOneTask(t *testing.T) {
	turn := &recordingTurn{reply: "ok"}
	deps, cdb := mentionTestDeps(t, turn)
	root, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw2 viết báo cáo",
	})
	if err != nil {
		t.Fatal(err)
	}
	var fromCLI, fromTurn string
	turn.duringTurn = func(sink TurnSink) {
		// The agent files an artifact before its first tool call is parsed.
		t1, err := cdb.EnsureMentionTask(root.ID, "bomclaw2")
		if err != nil {
			t.Errorf("ensure: %v", err)
			return
		}
		fromCLI = t1.ID
		sink.NoteTool("Bash(cat report.md)")
	}
	NewMentionWatcher(deps).sweep(context.Background())
	tasks, _ := cdb.ListTasks(coord.TaskFilter{ChannelID: coord.GeneralChannelID})
	if len(tasks) != 1 {
		t.Fatalf("expected one task, got %d", len(tasks))
	}
	fromTurn = tasks[0].ID
	if fromCLI != fromTurn || tasks[0].State != coord.TaskCompleted {
		t.Errorf("CLI task %s, turn task %s (%s)", fromCLI, fromTurn, tasks[0].State)
	}
	_ = deps
}

// The board's "open the conversation" of a mention task is its thread in the
// room, not a private chat that holds nothing.
func TestAMentionTaskOpensItsThread(t *testing.T) {
	turn := &recordingTurn{reply: "xong"}
	deps, cdb := mentionTestDeps(t, turn)
	turn.duringTurn = func(sink TurnSink) { sink.NoteTool("Bash(ls)") }
	root, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "kiểm tra giúp",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Asked inside the thread, not on its root: the thread is still the root's.
	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, ThreadRoot: root.ID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw2 làm phần này",
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())
	tasks, _ := cdb.ListTasks(coord.TaskFilter{ChannelID: coord.GeneralChannelID})
	if len(tasks) != 1 {
		t.Fatalf("tasks: %+v", tasks)
	}
	raw, err := handleTaskGet(deps, json.RawMessage(`{"id":"`+tasks[0].ID+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		ThreadRoot string `json:"thread_root"`
		SessionID  string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if d.ThreadRoot != root.ID || d.SessionID != "" {
		t.Errorf("detail points at thread %q / session %q, want thread %s and no session", d.ThreadRoot, d.SessionID, root.ID)
	}
}

// The repos a room links are in the prompt of every turn in it, primary
// first, so an agent does not rediscover where the code is.
func TestTheRoomsReposAreInThePrompt(t *testing.T) {
	turn := &recordingTurn{reply: "ok"}
	deps, cdb := mentionTestDeps(t, turn)
	c, err := cdb.CreateProject("arcade", "games", "bomclaw", t.TempDir(), []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}})
	if err != nil {
		t.Fatal(err)
	}
	cdb.AddRepo(c.ID, "phanngoc/arcade-platform", "", "main", "", "bomclaw", false)
	cdb.AddRepo(c.ID, "phanngoc/rumba-puzzle", "", "", "game Rumba", "bomclaw", false)
	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: c.ID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID, Body: "@bomclaw2 sửa luật Rumba",
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())
	if turn.count() != 1 {
		t.Fatalf("turns = %d", turn.count())
	}
	p := turn.prompts[0]
	for _, want := range []string{"Repo GitHub của dự án", "**chính** `phanngoc/arcade-platform`", "phụ `phanngoc/rumba-puzzle`", "game Rumba"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	raw, err := handleChannelRepos(deps, "channels.repo_primary", json.RawMessage(`{"channel_id":"`+c.ID+`","repo":"phanngoc/rumba-puzzle"}`))
	if err != nil || !strings.Contains(string(raw), `"repo":"phanngoc/rumba-puzzle","url":"https://github.com/phanngoc/rumba-puzzle","role":"primary"`) {
		t.Errorf("rpc primary: %s %v", raw, err)
	}
}

// The handoff a room exists for: one agent answers and names another. The
// answer is written over the first agent's progress line, so the name was not
// in the room when that line was posted — and for months the second agent was
// rung with nothing to find. This drives it end to end: bomclaw2's answer
// names bomclaw, and bomclaw's own sweep must then find a mention to answer.
func TestAnAgentsAnswerCanSummonItsPeer(t *testing.T) {
	turn := &recordingTurn{reply: "phần API xong rồi. @bomclaw chạy giúp bộ e2e nhé", newID: "sess-1"}
	deps, cdb := mentionTestDeps(t, turn)

	m, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw2 làm phần API rồi nhờ bomclaw test",
	})
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	waiting, err := cdb.UnreadMentions(coord.MemberAgent, "bomclaw", 10)
	if err != nil {
		t.Fatalf("unread: %v", err)
	}
	if len(waiting) != 1 {
		t.Fatalf("bomclaw has %d unread mentions after being named in bomclaw2's answer, want 1", len(waiting))
	}
	if waiting[0].AuthorID != "bomclaw2" || !strings.Contains(waiting[0].Body, "chạy giúp bộ e2e") {
		t.Fatalf("the mention is not the answer that named it: %+v", waiting[0])
	}
	if coord.ThreadKey(waiting[0]) != m.ID {
		t.Fatalf("the summons left the thread it was made in: thread %q, want %q", coord.ThreadKey(waiting[0]), m.ID)
	}

	// The peer's own gateway answers it, in that thread.
	peerTurn := &recordingTurn{reply: "e2e 19/19 xanh", newID: "sess-2"}
	peer := deps
	peer.AgentID, peer.Turn = "bomclaw", peerTurn
	NewMentionWatcher(peer).sweep(context.Background())
	if peerTurn.count() != 1 {
		t.Fatalf("bomclaw ran %d turns for the summons, want 1", peerTurn.count())
	}
	thread, err := cdb.ThreadMessages(m.ID)
	if err != nil {
		t.Fatalf("thread: %v", err)
	}
	last := thread[len(thread)-1]
	if last.AuthorID != "bomclaw" || last.Body != "e2e 19/19 xanh" {
		t.Fatalf("the peer's answer did not land in the thread: %+v", last)
	}
}

// Three agents named in one line each used to answer as if asked alone — the
// incident that started docs/design/waking-and-teamwork.md was two of them
// announcing the same task. An agent woken alongside others is told who.
func TestAnAgentIsToldWhoElseWasNamed(t *testing.T) {
	turn := &recordingTurn{reply: "mình lo phần API", newID: "sess-1"}
	deps, cdb := mentionTestDeps(t, turn)
	if err := cdb.RegisterAgent(coord.Agent{ID: "bomclaw3", DisplayName: "bomclaw3", WSAddr: "ws://127.0.0.1:0/ws"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw @bomclaw2 @bomclaw3 tổng hợp kinh tế VN 3 tháng qua",
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())

	prompt := turn.prompts[0]
	if !strings.Contains(prompt, "Also named in that line") {
		t.Fatalf("bomclaw2 was not told it shares this ask:\n%s", prompt)
	}
	also := prompt[strings.Index(prompt, "Also named in that line"):]
	also = also[:strings.Index(also, "\n")]
	if !strings.Contains(also, "bomclaw3") || strings.Contains(also, "bomclaw2") {
		t.Errorf("the list should name the others and not the reader: %q", also)
	}

	// Named alone, nothing is said: there is nobody to divide the work with.
	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw2 một mình bạn thôi",
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())
	if strings.Contains(turn.prompts[1], "Also named in that line") {
		t.Errorf("an agent named alone was told it shares the ask:\n%s", turn.prompts[1])
	}
}

// The turn cap used to take effect in silence: the seventh mention got
// nothing, and nothing saying why. The thread is told once.
func TestReachingTheThreadCapIsSaidOnce(t *testing.T) {
	turn := &recordingTurn{reply: "ok", newID: "sess-1"}
	deps, cdb := mentionTestDeps(t, turn)
	w := NewMentionWatcher(deps)

	root, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw2 bắt đầu",
	})
	if err != nil {
		t.Fatal(err)
	}
	w.sweep(context.Background())
	for i := 0; i < MaxThreadTurns+2; i++ {
		if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
			ChannelID: coord.GeneralChannelID, ThreadRoot: root.ID,
			AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID, Body: "@bomclaw2 nữa",
		}); err != nil {
			t.Fatal(err)
		}
		w.sweep(context.Background())
	}
	if turn.count() != MaxThreadTurns {
		t.Fatalf("ran %d turns, want the cap of %d", turn.count(), MaxThreadTurns)
	}
	thread, err := cdb.ThreadMessages(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	notices := 0
	for _, m := range thread {
		if m.AuthorID == "bomclaw2" && strings.HasPrefix(m.Body, capNoticePrefix) {
			notices++
		}
	}
	if notices != 1 {
		t.Fatalf("the thread was told about the cap %d times, want exactly once", notices)
	}
}

// Mail about a task this agent is running belongs to that run, which takes it
// in mid-turn. The room watcher answering it as well made two conversations
// out of one line; it leaves the line alone until the task is no longer
// running.
func TestMailAboutARunningTaskIsLeftForItsRun(t *testing.T) {
	turn := &recordingTurn{reply: "ok", newID: "sess-1"}
	deps, cdb := mentionTestDeps(t, turn)
	task, err := cdb.CreateTask(coord.NewTask{CreatedBy: "bomclaw", AssignedTo: "bomclaw2", Title: "client cho API"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cdb.ClaimTask("bomclaw2"); err != nil {
		t.Fatal(err)
	}
	if _, err := cdb.SendMessage("bomclaw", "bomclaw2", task.ID, "API đã chuyển sang /v2"); err != nil {
		t.Fatal(err)
	}
	w := NewMentionWatcher(deps)
	w.sweep(context.Background())
	if turn.count() != 0 {
		t.Fatalf("the watcher answered mail that belongs to a running task (%d turns)", turn.count())
	}
	if left, _ := cdb.UnreadMentions(coord.MemberAgent, "bomclaw2", 10); len(left) != 1 {
		t.Fatalf("the line was consumed although nobody read it: %+v", left)
	}

	// The task ends without its run having taken the line: now it is the
	// watcher's to answer.
	c, _ := cdb.GetTask(task.ID)
	if err := cdb.FinishTask(task.ID, "bomclaw2", coord.TaskCompleted, "xong", c.Attempts); err != nil {
		t.Fatal(err)
	}
	w.sweep(context.Background())
	if turn.count() != 1 {
		t.Fatalf("once the task was over the line was still not answered (%d turns)", turn.count())
	}
}

// An agent choosing who to bring in is told which of the others is in the
// middle of something.
func TestTheRosterSaysWhoIsBusy(t *testing.T) {
	turn := &recordingTurn{reply: "ok", newID: "sess-1"}
	deps, cdb := mentionTestDeps(t, turn)
	if _, err := cdb.CreateTask(coord.NewTask{CreatedBy: "owner", AssignedTo: "bomclaw", Title: "dựng landing page"}); err != nil {
		t.Fatal(err)
	}
	if _, err := cdb.ClaimTask("bomclaw"); err != nil {
		t.Fatal(err)
	}
	if err := cdb.Heartbeat("bomclaw"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID, Body: "@bomclaw2 ai rảnh?",
	}); err != nil {
		t.Fatal(err)
	}
	NewMentionWatcher(deps).sweep(context.Background())
	if !strings.Contains(turn.prompts[0], "busy: dựng landing page") {
		t.Fatalf("the roster does not say bomclaw is busy:\n%s", turn.prompts[0])
	}
}
