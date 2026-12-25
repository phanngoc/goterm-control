package gateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/execution"
	"github.com/ngocp/goterm-control/internal/session"
)

// cutOffTurn is a turn the gateway's shutdown kills mid-work: the CLI names
// its session, the turn reaches for a tool, and then it runs until ctx ends.
type cutOffTurn struct {
	started chan struct{}
}

func (c *cutOffTurn) RunTurn(ctx context.Context, sess *session.Session, chatID int64,
	modelID, userText string, sink TurnSink) (*execution.RunResult, error) {
	sess.SetSessionID("cli-A") // what the CLI's first event says
	sink.NoteTool("Bash(go test ./...)")
	close(c.started)
	<-ctx.Done()
	return nil, ctx.Err()
}

// A deploy restarts the gateway in the middle of a long turn. The turn goes
// on in the same thread, on the same CLI session, under the same record — at
// once when the new gateway starts, not after hours in the task queue.
func TestATurnARestartCutOffResumesInItsThread(t *testing.T) {
	cut := &cutOffTurn{started: make(chan struct{})}
	deps, cdb := mentionTestDeps(t, &recordingTurn{})
	deps.Turn = cut
	deps.Sessions = session.NewManager(nil)

	ask := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 refactor module thanh toán, chạy test, mở PR")
	gw, shutdown := context.WithCancel(context.Background())
	old := NewMentionWatcher(deps)
	old.dispatch(gw)
	<-cut.started

	// Written down while the turn runs, not when it ends.
	mem, _ := cdb.GetThreadSession(ask.ID, "bomclaw2")
	if mem.SessionID != "cli-A" || mem.Turns != 0 {
		t.Fatalf("thread memory mid-turn = %+v, want cli-A with no turn counted yet", mem)
	}
	record := cdb.OpenMentionRecord(ask.ID, "bomclaw2")
	if record == nil {
		t.Fatal("the turn opened no record")
	}
	if ref := coord.ParseSessionRef(record.SessionRef); ref.SessionID != "cli-A" {
		t.Errorf("the record does not name the session: %+v", ref)
	}

	shutdown() // the deploy
	old.turns.Wait()
	if left, _ := cdb.UnreadMentions(coord.MemberAgent, "bomclaw2", 10); len(left) != 1 {
		t.Fatalf("%d unread after shutdown, want the line left for the next gateway", len(left))
	}

	// The new gateway.
	if _, err := cdb.ReleaseInterruptedRuns("bomclaw2"); err != nil {
		t.Fatal(err)
	}
	next := &recordingTurn{reply: "đã xong: PR #1 merge, test xanh"}
	deps2 := deps
	deps2.Turn = next
	deps2.Sessions = session.NewManager(nil) // a new process remembers nothing in memory
	w := NewMentionWatcher(deps2)
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(func() { stop(); w.turns.Wait() })
	w.Start(ctx)

	deadline := time.Now().Add(5 * time.Second) // the poll is 30s: this is the start's own look
	for next.count() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the cut-off turn was not resumed when the gateway started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitRead(t, cdb, ask.ID)
	stop()
	w.turns.Wait()

	next.mu.Lock()
	resumed, prompt := next.resumed[0], next.prompts[0]
	next.mu.Unlock()
	if resumed != "cli-A" {
		t.Errorf("resumed session %q, want the one the cut-off turn ran in", resumed)
	}
	if !strings.Contains(prompt, "gateway restarted") || !strings.Contains(prompt, "thanh toán") {
		t.Errorf("the resumed turn was not told it is a resumption of the ask:\n%s", prompt)
	}
	thread, _ := cdb.ThreadMessages(ask.ID)
	answered := false
	for _, m := range thread {
		if m.AuthorID == "bomclaw2" && strings.Contains(m.Body, "PR #1 merge") {
			answered = true
		}
	}
	if !answered {
		t.Fatalf("no answer in the thread it was asked in: %+v", thread)
	}
	got, _ := cdb.GetTask(record.ID)
	if got.State != coord.TaskCompleted {
		t.Errorf("the record is %s, want completed by the resumed turn", got.State)
	}
	if ids, _ := cdb.ThreadTaskIDs(ask.ID); len(ids) != 1 {
		t.Errorf("tasks for the thread = %v, want the one record, resumed", ids)
	}
	if c, err := cdb.ClaimTask("bomclaw2"); err == nil {
		t.Errorf("the task queue could claim %s: the turn would run twice", c.ID)
	}
}

// leaseTurn opens its record and then runs for a while.
type leaseTurn struct{ hold time.Duration }

func (l *leaseTurn) RunTurn(ctx context.Context, sess *session.Session, chatID int64,
	modelID, userText string, sink TurnSink) (*execution.RunResult, error) {
	sink.NoteTool("Bash(sleep)")
	time.Sleep(l.hold)
	sink.Write("ok")
	return &execution.RunResult{SessionID: sess.ID, Status: execution.RunSuccess}, nil
}

// The record's lease is renewed while its turn runs: a fixed lease is a turn
// length limit in disguise, and the reaper would close a long turn's record
// as dead while it worked.
func TestTheRecordsLeaseIsRenewedWhileItsTurnRuns(t *testing.T) {
	old := mentionLeaseEvery
	mentionLeaseEvery = 20 * time.Millisecond
	t.Cleanup(func() { mentionLeaseEvery = old })

	deps, cdb := mentionTestDeps(t, &recordingTurn{})
	deps.Turn = &leaseTurn{hold: 300 * time.Millisecond}
	ask := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 việc dài")
	w := NewMentionWatcher(deps)
	w.dispatch(context.Background())

	var first time.Time
	deadline := time.Now().Add(2 * time.Second)
	for {
		if r := cdb.OpenMentionRecord(ask.ID, "bomclaw2"); r != nil {
			if first.IsZero() {
				first = r.LeaseUntil
			} else if r.LeaseUntil.After(first) {
				break // renewed
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the record's lease was never renewed while the turn ran")
		}
		time.Sleep(5 * time.Millisecond)
	}
	w.turns.Wait()
}
