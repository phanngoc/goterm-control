package gateway

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/execution"
	"github.com/ngocp/goterm-control/internal/session"
)

// quietTurn is a turn that says nothing until talk, then one line, then waits
// for done (or to be stopped). pid, when set, is handed to the session as the
// CLI process.
type quietTurn struct {
	started, talk, done chan struct{}
	pid                 int
	stopped             atomic.Bool
}

func newQuietTurn() *quietTurn {
	return &quietTurn{started: make(chan struct{}, 4), talk: make(chan struct{}), done: make(chan struct{})}
}

func (q *quietTurn) RunTurn(ctx context.Context, sess *session.Session, chatID int64,
	modelID, userText string, sink TurnSink) (*execution.RunResult, error) {
	if q.pid > 0 {
		sess.SetPID(q.pid)
		defer sess.SetPID(0)
	}
	q.started <- struct{}{}
	select {
	case <-q.talk:
		sink.Write("đang chạy test…")
	case <-ctx.Done():
		q.stopped.Store(true)
		return nil, ctx.Err()
	}
	select {
	case <-q.done:
	case <-ctx.Done():
		q.stopped.Store(true)
		return nil, ctx.Err()
	}
	sink.Write(" xong")
	return &execution.RunResult{SessionID: sess.ID, Status: execution.RunSuccess}, nil
}

// stallFast makes the stall watch look every few milliseconds and read CPU
// from cpu, until the test ends.
func stallFast(t *testing.T, cpu func(int) (time.Duration, error)) {
	t.Helper()
	every, read := stallCheckEvery, groupCPU
	stallCheckEvery = 10 * time.Millisecond
	if cpu != nil {
		groupCPU = cpu
	}
	t.Cleanup(func() { stallCheckEvery, groupCPU = every, read })
}

// card is the agent's progress line in thread root, "" when there is none.
func card(t *testing.T, cdb *coord.DB, root string) (coord.ChannelMessage, bool) {
	t.Helper()
	thread, err := cdb.ThreadMessages(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range thread {
		if m.AuthorID == "bomclaw2" && strings.HasPrefix(m.Body, coord.ProgressPrefix) {
			return m, true
		}
	}
	return coord.ChannelMessage{}, false
}

// eventually polls cond for a few seconds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("never: %s", what)
}

func stallCount(t *testing.T, cdb *coord.DB) int {
	t.Helper()
	s, err := cdb.TurnStalls()
	if err != nil {
		t.Fatal(err)
	}
	return len(s)
}

// A turn that streams nothing and uses no CPU is pointed out — on its card and
// to the alerts — and left running: only ■ Dừng ends a turn. The notice goes
// as soon as the turn shows progress again, and the alert row with the turn.
func TestAQuietTurnIsPointedOutNotKilled(t *testing.T) {
	stallFast(t, func(int) (time.Duration, error) { return time.Second, nil })
	turn := newQuietTurn()
	turn.pid = 4242
	deps, cdb := mentionTestDeps(t, &recordingTurn{})
	deps.Turn = turn
	deps.StallNotice = 80 * time.Millisecond
	w := NewMentionWatcher(deps)

	ask := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 chờ CI xanh rồi merge")
	w.dispatch(context.Background())
	<-turn.started

	eventually(t, "the card says the turn shows no progress", func() bool {
		c, ok := card(t, cdb, ask.ID)
		p, _ := coord.ParseProgress(c.Body)
		return ok && strings.Contains(p.Notice, "không có tiến độ") && !p.Stalled.IsZero()
	})
	if n := stallCount(t, cdb); n != 1 {
		t.Fatalf("%d stall row(s), want 1 for the alerts", n)
	}
	time.Sleep(50 * time.Millisecond)
	if turn.stopped.Load() {
		t.Fatal("a quiet turn was stopped; it should only be pointed out")
	}

	close(turn.talk) // it moves again
	eventually(t, "the notice goes once the turn streams again", func() bool {
		c, ok := card(t, cdb, ask.ID)
		p, _ := coord.ParseProgress(c.Body)
		return ok && p.Notice == "" && p.Stalled.IsZero() && stallCount(t, cdb) == 0
	})

	close(turn.done)
	w.turns.Wait()
	if n := stallCount(t, cdb); n != 0 {
		t.Fatalf("%d stall row(s) after the turn ended", n)
	}
}

// A turn that streams nothing but whose processes work — a build, a test run
// — is not quiet.
func TestATurnUsingCPUIsNotQuiet(t *testing.T) {
	var used atomic.Int64
	stallFast(t, func(int) (time.Duration, error) {
		return time.Duration(used.Add(int64(time.Second))), nil
	})
	turn := newQuietTurn()
	turn.pid = 4242
	deps, cdb := mentionTestDeps(t, &recordingTurn{})
	deps.Turn = turn
	deps.StallNotice = 80 * time.Millisecond
	w := NewMentionWatcher(deps)

	ask := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 build toàn bộ")
	w.dispatch(context.Background())
	<-turn.started
	time.Sleep(300 * time.Millisecond)
	c, _ := card(t, cdb, ask.ID)
	if p, _ := coord.ParseProgress(c.Body); p.Notice != "" || stallCount(t, cdb) != 0 {
		t.Fatalf("a turn busy on CPU was called quiet: %q", p.Notice)
	}
	close(turn.talk)
	close(turn.done)
	w.turns.Wait()
}

// A line past turns.room_parallel is not left looking ignored: its thread gets
// a card saying it waits for a slot — with no ■ Dừng, there is nothing to stop
// — and the card goes when its turn starts.
func TestALineWaitingForASlotSaysSo(t *testing.T) {
	turn := newHeldTurn()
	deps, cdb := heldDeps(t, turn)
	deps.RoomParallel = 1
	w := NewMentionWatcher(deps)

	first := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 việc dài")
	w.dispatch(context.Background())
	turn.waitStart(t, "ch_"+first.ID)
	second := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 câu hỏi khác")
	w.dispatch(context.Background())
	turn.noStart(t, 50*time.Millisecond)

	c, ok := card(t, cdb, second.ID)
	if !ok {
		t.Fatal("the waiting line's thread has no card")
	}
	p, _ := coord.ParseProgress(c.Body)
	if !p.Waiting || !strings.Contains(p.Notice, "chạy ngay khi có chỗ") {
		t.Fatalf("card = %+v, want a waiting card that says it runs when a slot frees", p)
	}
	w.dispatch(context.Background()) // looked at again: still one card
	if thread, _ := cdb.ThreadMessages(second.ID); len(thread) != 2 {
		t.Fatalf("thread has %d messages, want the line and one card", len(thread))
	}

	turn.release("ch_" + first.ID)
	pump(t, w)
	turn.waitStart(t, "ch_"+second.ID)
	if _, err := cdb.GetMessage(c.ID); err == nil {
		t.Fatal("the waiting card is still there after its turn started")
	}
	turn.release("ch_" + second.ID)
	waitRead(t, cdb, second.ID)
}
