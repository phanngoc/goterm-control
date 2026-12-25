package gateway

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/execution"
	"github.com/ngocp/goterm-control/internal/session"
)

// heldTurn is a turn engine whose turns run until the test lets them go, one
// gate per conversation, and which can be steered into like the real one.
type heldTurn struct {
	mu       sync.Mutex
	started  chan string              // session id, as each turn starts
	gates    map[string]chan struct{} // session id -> closed to end its turn
	live     map[string]int           // session id -> turns in flight on it
	maxLive  int                      // the most turns ever in flight at once
	prompts  map[string][]string      // session id -> what each turn was asked
	steered  map[string][]string      // session id -> what was steered in
	order    []string                 // session ids, in the order turns started
	resumed  map[string][]string      // session id -> the CLI session each turn resumed
	sessions map[string]int           // session id -> turns run
}

func newHeldTurn() *heldTurn {
	return &heldTurn{
		started: make(chan string, 64), gates: map[string]chan struct{}{}, live: map[string]int{},
		prompts: map[string][]string{}, steered: map[string][]string{}, resumed: map[string][]string{},
		sessions: map[string]int{},
	}
}

func (h *heldTurn) gate(sessID string) chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	g, ok := h.gates[sessID]
	if !ok {
		g = make(chan struct{})
		h.gates[sessID] = g
	}
	return g
}

// release ends the turn in flight on sessID (and lets later ones there run
// straight through).
func (h *heldTurn) release(sessID string) { close(h.gate(sessID)) }

func (h *heldTurn) RunTurn(ctx context.Context, sess *session.Session, chatID int64,
	modelID, userText string, sink TurnSink) (*execution.RunResult, error) {
	h.mu.Lock()
	h.live[sess.ID]++
	n := 0
	for _, c := range h.live {
		n += c
	}
	if n > h.maxLive {
		h.maxLive = n
	}
	h.prompts[sess.ID] = append(h.prompts[sess.ID], userText)
	h.resumed[sess.ID] = append(h.resumed[sess.ID], sess.GetSessionID())
	h.order = append(h.order, sess.ID)
	h.sessions[sess.ID]++
	turnNo := h.sessions[sess.ID]
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.live[sess.ID]--
		h.mu.Unlock()
	}()
	h.started <- sess.ID
	select {
	case <-h.gate(sess.ID):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	sess.SetSessionID("cli-" + sess.ID) // what the CLI hands back
	sink.Write("trả lời " + sess.ID + " lượt " + string(rune('0'+turnNo)))
	return &execution.RunResult{SessionID: sess.ID, Status: execution.RunSuccess}, nil
}

func (h *heldTurn) SteerTurn(sess *session.Session, text string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.live[sess.ID] == 0 {
		return false
	}
	h.steered[sess.ID] = append(h.steered[sess.ID], text)
	return true
}

func (h *heldTurn) waitStart(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-h.started:
		if want != "" && got != want {
			t.Fatalf("turn started on %s, want %s", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no turn started (want %s)", want)
	}
}

// next is the session the next turn starts on.
func (h *heldTurn) next(t *testing.T) string {
	t.Helper()
	select {
	case got := <-h.started:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("no turn started")
		return ""
	}
}

func (h *heldTurn) noStart(t *testing.T, within time.Duration) {
	t.Helper()
	select {
	case got := <-h.started:
		t.Fatalf("a turn started on %s, want none yet", got)
	case <-time.After(within):
	}
}

// pump does what Start does with the doorbell — a ring is a dispatch — until
// the test ends.
func pump(t *testing.T, w *MentionWatcher) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-w.poke:
				w.dispatch(context.Background())
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-done; w.turns.Wait() })
}

func heldDeps(t *testing.T, turn *heldTurn) (Deps, *coord.DB) {
	t.Helper()
	deps, cdb := mentionTestDeps(t, &recordingTurn{})
	deps.Turn = turn
	return deps, cdb
}

// waitRead blocks until the line is no longer an unread mention of bomclaw2.
func waitRead(t *testing.T, cdb *coord.DB, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		left, _ := cdb.UnreadMentions(coord.MemberAgent, "bomclaw2", 50)
		found := false
		for _, m := range left {
			if m.ID == id {
				found = true
			}
		}
		if !found {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s is still unread", id)
}

// The point of the whole change: an agent working a long job in one thread
// still answers a question in another thread straight away. Before, the
// watcher answered one mention at a time, so the second question waited for
// the whole of the first turn — which is why a turn had to be cut at eight
// minutes.
func TestAQuestionInAnotherThreadDoesNotWaitForALongTurn(t *testing.T) {
	turn := newHeldTurn()
	deps, cdb := heldDeps(t, turn)
	w := NewMentionWatcher(deps)
	ctx := context.Background()

	long := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 refactor cả module, chạy test, mở PR")
	w.dispatch(ctx)
	turn.waitStart(t, "ch_"+long.ID)

	// The long turn is still running. A question in another thread:
	quick := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 server đang chạy bản nào?")
	w.dispatch(ctx)
	turn.waitStart(t, "ch_"+quick.ID)
	turn.release("ch_" + quick.ID)
	waitRead(t, cdb, quick.ID)

	thread, _ := cdb.ThreadMessages(quick.ID)
	answered := false
	for _, m := range thread {
		if m.AuthorID == "bomclaw2" && strings.Contains(m.Body, "trả lời ch_"+quick.ID) {
			answered = true
		}
	}
	if !answered {
		t.Fatalf("the quick question was not answered while the long turn ran: %+v", thread)
	}
	if left, _ := cdb.UnreadMentions(coord.MemberAgent, "bomclaw2", 10); len(left) != 1 || left[0].ID != long.ID {
		t.Fatalf("unread = %+v, want only the long turn's line (it is still being answered)", left)
	}

	turn.release("ch_" + long.ID)
	w.turns.Wait()
	if left, _ := cdb.UnreadMentions(coord.MemberAgent, "bomclaw2", 10); len(left) != 0 {
		t.Fatalf("%d line(s) left unread after both turns ended", len(left))
	}
}

// One thread is still one conversation: a peer's line in a thread whose turn
// is running waits for that turn, then runs on the same session — it
// remembers what the turn before it did.
func TestALineInABusyThreadWaitsAndResumesTheSameSession(t *testing.T) {
	turn := newHeldTurn()
	deps, cdb := heldDeps(t, turn)
	w := NewMentionWatcher(deps)
	ctx := context.Background()

	ask := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 viết báo cáo")
	sess := "ch_" + ask.ID
	w.dispatch(ctx)
	turn.waitStart(t, sess)

	peer, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, ThreadRoot: ask.ID, AuthorKind: coord.MemberAgent, AuthorID: "bomclaw",
		Body: "@bomclaw2 nhớ thêm số liệu tháng 12",
	})
	if err != nil {
		t.Fatal(err)
	}
	w.dispatch(ctx)
	turn.noStart(t, 100*time.Millisecond) // same thread: it waits
	turn.mu.Lock()
	steered := len(turn.steered[sess])
	turn.mu.Unlock()
	if steered != 0 {
		t.Fatalf("a peer's line was steered into the turn; it should get a turn of its own")
	}

	// The first turn ends; the ring it gives starts the waiting line.
	turn.release(sess)
	pump(t, w)
	turn.waitStart(t, sess)
	waitRead(t, cdb, peer.ID)
	w.turns.Wait()

	turn.mu.Lock()
	defer turn.mu.Unlock()
	if n := turn.sessions[sess]; n != 2 {
		t.Fatalf("turns on the thread = %d, want 2", n)
	}
	if r := turn.resumed[sess]; r[1] != "cli-"+sess {
		t.Fatalf("the second turn resumed %q, want the session the first left (%q)", r[1], "cli-"+sess)
	}
	if !strings.Contains(turn.prompts[sess][1], "số liệu tháng 12") {
		t.Fatalf("the second turn was not about the peer's line:\n%s", turn.prompts[sess][1])
	}
}

// With two turns running, a person's line goes into the turn of its own
// thread — not into whichever turn happens to be running.
func TestAPersonsLineIsSteeredIntoItsOwnThreadsTurn(t *testing.T) {
	turn := newHeldTurn()
	deps, cdb := heldDeps(t, turn)
	w := NewMentionWatcher(deps)
	ctx := context.Background()

	a := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 việc A")
	b := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 việc B")
	w.dispatch(ctx)
	turn.waitStart(t, "")
	turn.waitStart(t, "")

	ownerSays(t, cdb, coord.GeneralChannelID, b.ID, "@bomclaw2 B: dùng Postgres chứ không phải SQLite")
	w.steerRunning() // the doorbell

	turn.mu.Lock()
	inA, inB := turn.steered["ch_"+a.ID], turn.steered["ch_"+b.ID]
	turn.mu.Unlock()
	if len(inA) != 0 {
		t.Fatalf("B's line went into A's turn: %q", inA)
	}
	if len(inB) != 1 || !strings.Contains(inB[0], "Postgres") {
		t.Fatalf("B's turn was handed %q, want the line", inB)
	}

	turn.release("ch_" + a.ID)
	turn.release("ch_" + b.ID)
	w.turns.Wait()
	if left, _ := cdb.UnreadMentions(coord.MemberAgent, "bomclaw2", 10); len(left) != 0 {
		t.Fatalf("%d line(s) left unread", len(left))
	}
}

// turns.room_parallel caps how many room threads an agent answers at once.
// A thread past the cap waits, unread, and starts the moment a slot frees.
// The owner's Direct room is not counted: the agent's work in rooms never
// keeps the owner waiting.
func TestRoomParallelCapsThreadsButNotTheDirectRoom(t *testing.T) {
	turn := newHeldTurn()
	deps, cdb := heldDeps(t, turn)
	deps.RoomParallel = 2
	deps.Sessions = session.NewManager(nil)
	w := NewMentionWatcher(deps)
	ctx := context.Background()

	var asks []*coord.ChannelMessage
	for _, body := range []string{"@bomclaw2 một", "@bomclaw2 hai", "@bomclaw2 ba"} {
		asks = append(asks, ownerSays(t, cdb, coord.GeneralChannelID, "", body))
	}
	w.dispatch(ctx)
	// The two oldest, in either order: they start side by side.
	first := map[string]bool{turn.next(t): true, turn.next(t): true}
	if !first["ch_"+asks[0].ID] || !first["ch_"+asks[1].ID] {
		t.Fatalf("started %v, want the two oldest threads", first)
	}
	turn.noStart(t, 100*time.Millisecond) // the third waits for a slot

	// The owner's Direct room still answers at once.
	dm, err := cdb.EnsureOwnerDM("bomclaw2")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: dm.ID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "đang làm gì đấy?", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	}); err != nil {
		t.Fatal(err)
	}
	w.dispatch(ctx)
	direct := deps.Sessions.Get(webConversation(deps)).ID
	turn.waitStart(t, direct)
	turn.release(direct)

	// A room slot frees: the third thread starts.
	turn.release("ch_" + asks[0].ID)
	pump(t, w)
	turn.waitStart(t, "ch_"+asks[2].ID)
	turn.release("ch_" + asks[1].ID)
	turn.release("ch_" + asks[2].ID)
	w.turns.Wait()

	turn.mu.Lock()
	maxLive := turn.maxLive
	turn.mu.Unlock()
	if maxLive > 3 {
		t.Fatalf("%d turns ran at once, want at most 2 room threads + the Direct room", maxLive)
	}
	if left, _ := cdb.UnreadMentions(coord.MemberAgent, "bomclaw2", 10); len(left) != 0 {
		t.Fatalf("%d line(s) left unread", len(left))
	}
}

// Two turns of one agent in one project share its folder. The second is told
// the first is there, so it does not switch the branch under it.
func TestATurnIsToldAnotherOfItsTurnsWorksInTheProject(t *testing.T) {
	turn := newHeldTurn()
	deps, cdb := heldDeps(t, turn)
	w := NewMentionWatcher(deps)
	ctx := context.Background()
	proj, err := cdb.CreateProject("Trading", "", "bomclaw", t.TempDir(), []coord.Member{
		{Kind: coord.MemberUser, ID: coord.OwnerUserID}, {Kind: coord.MemberAgent, ID: "bomclaw2"},
	})
	if err != nil {
		t.Fatal(err)
	}

	a := ownerSays(t, cdb, proj.ID, "", "@bomclaw2 sửa bug đăng nhập")
	w.dispatch(ctx)
	turn.waitStart(t, "ch_"+a.ID)
	b := ownerSays(t, cdb, proj.ID, "", "@bomclaw2 thêm trang báo cáo")
	w.dispatch(ctx)
	turn.waitStart(t, "ch_"+b.ID)

	turn.mu.Lock()
	first, second := turn.prompts["ch_"+a.ID][0], turn.prompts["ch_"+b.ID][0]
	turn.mu.Unlock()
	if strings.Contains(first, "Another turn of yours") {
		t.Errorf("the first turn was told of a turn that was not there:\n%s", first)
	}
	if !strings.Contains(second, "Another turn of yours") || !strings.Contains(second, a.ID) {
		t.Errorf("the second turn was not told the first works in the same project:\n%s", second)
	}
	turn.release("ch_" + a.ID)
	turn.release("ch_" + b.ID)
	w.turns.Wait()
}

// A line that cannot start — here, mail for a task this agent is running —
// must not hold a room slot, or a line behind it that could run waits for as
// long as that task runs.
func TestALineThatCannotStartDoesNotHoldASlot(t *testing.T) {
	turn := newHeldTurn()
	deps, cdb := heldDeps(t, turn)
	deps.RoomParallel = 2
	w := NewMentionWatcher(deps)
	ctx := context.Background()

	busy := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 việc dài")
	w.dispatch(ctx)
	turn.waitStart(t, "ch_"+busy.ID) // one slot taken, one left

	task, err := cdb.CreateTask(coord.NewTask{CreatedBy: "bomclaw", AssignedTo: "bomclaw2", Title: "client cho API"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cdb.ClaimTask("bomclaw2"); err != nil {
		t.Fatal(err)
	}
	if _, err := cdb.SendMessage("bomclaw", "bomclaw2", task.ID, "API đã chuyển sang /v2"); err != nil {
		t.Fatal(err) // older than the next line, and held for the run
	}
	next := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 câu hỏi nhanh")
	w.dispatch(ctx)
	turn.waitStart(t, "ch_"+next.ID)

	turn.release("ch_" + next.ID)
	turn.release("ch_" + busy.ID)
	w.turns.Wait()
	if left, _ := cdb.UnreadMentions(coord.MemberAgent, "bomclaw2", 10); len(left) != 1 {
		t.Fatalf("unread = %+v, want only the mail held for its run", left)
	}
}
