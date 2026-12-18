package taskrunner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/session"
)

// stubLLM records what it was asked and replies with a canned answer.
type stubLLM struct {
	mu       sync.Mutex
	prompts  []string
	memories []string // the memory block each call was given
	sessions []string // sess.GetSessionID() at call time — "" means a fresh session
	reply    string
	err      error
	delay    time.Duration
	// hook runs mid-call, standing in for the agent typing `bomclaw task …`
	// or the CLI calling tools.
	hook func(ctx context.Context, sess *session.Session, cb chat.StreamCallbacks)
}

func (s *stubLLM) Name() string { return "stub" }

func (s *stubLLM) SendMessage(ctx context.Context, sess *session.Session, model,
	userText, memory string, cb chat.StreamCallbacks) error {
	s.mu.Lock()
	s.prompts = append(s.prompts, userText)
	s.memories = append(s.memories, memory)
	s.sessions = append(s.sessions, sess.GetSessionID())
	reply, err, delay, hook := s.reply, s.err, s.delay, s.hook
	s.mu.Unlock()

	// The real CLIs announce the session id in their first stream event, so
	// even a run that later times out knows which session it was in.
	if sess.GetSessionID() == "" {
		sess.SetSessionID("stub-session")
	}
	if hook != nil {
		hook(ctx, sess, cb)
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if cb.OnText != nil && reply != "" {
		cb.OnText(reply)
	}
	sess.AddTokens(50, 7)
	return err
}

func (s *stubLLM) seenSessions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sessions...)
}

func (s *stubLLM) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.prompts...)
}

func testDB(t *testing.T) *coord.DB {
	t.Helper()
	db, err := coord.Open(filepath.Join(t.TempDir(), "coord.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func newRunner(db *coord.DB, llm chat.Client) *Runner {
	return New(db, llm, nil, Config{
		AgentID:  "a2",
		Model:    "m",
		Interval: 10 * time.Millisecond,
		Timeout:  5 * time.Second,
	})
}

func TestRunnerClaimsAndCompletes(t *testing.T) {
	db := testDB(t)
	created, err := db.CreateTask(coord.NewTask{
		CreatedBy: "a1", AssignedTo: "a2",
		Title: "Check the log", Body: "Look for auth errors",
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	llm := &stubLLM{reply: "No auth errors in the last hour."}
	r := newRunner(db, llm)
	if !r.claimAndRun(context.Background()) {
		t.Fatal("runner found no work for a task addressed to it")
	}

	task, err := db.GetTask(created.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if task.State != coord.TaskCompleted {
		t.Errorf("state = %q, want completed", task.State)
	}
	if task.Result != "No auth errors in the last hour." {
		t.Errorf("result = %q — the model's reply is the deliverable", task.Result)
	}
	if task.ClaimedBy != "a2" {
		t.Errorf("claimed_by = %q", task.ClaimedBy)
	}

	prompts := llm.seen()
	if len(prompts) != 1 {
		t.Fatalf("model called %d times, want 1", len(prompts))
	}
	for _, want := range []string{"Check the log", "Look for auth errors", created.ID, "a1"} {
		if !strings.Contains(prompts[0], want) {
			t.Errorf("prompt is missing %q:\n%s", want, prompts[0])
		}
	}
	// The agent must know nobody is waiting to answer questions.
	if !strings.Contains(prompts[0], "do not ask follow-up questions") {
		t.Error("prompt does not tell the agent there is nobody to answer questions")
	}
}

// A run that breaks is retried; only when every attempt has broken does the
// task fail — and then with the reason, not stuck in `working`.
func TestRunnerRetriesFailuresThenExhausts(t *testing.T) {
	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "Break"})

	llm := &stubLLM{reply: "partial work", err: errors.New("codex error: 400")}
	r := newRunner(db, llm)

	r.claimAndRun(context.Background())
	task, _ := db.GetTask(created.ID)
	if task.State != coord.TaskSubmitted || task.Attempts != 1 {
		t.Fatalf("after one broken run: state=%s attempts=%d, want submitted/1 (retry)", task.State, task.Attempts)
	}

	r.claimAndRun(context.Background())
	r.claimAndRun(context.Background())
	task, _ = db.GetTask(created.ID)
	if task.State != coord.TaskFailed || task.FailReason != coord.FailExhausted {
		t.Errorf("after three: state=%s reason=%q, want failed/exhausted", task.State, task.FailReason)
	}
	if !strings.Contains(task.Result, "codex error: 400") {
		t.Errorf("result must carry the error, got %q", task.Result)
	}
	if !strings.Contains(task.Result, "partial work") {
		t.Errorf("partial output must be kept, got %q", task.Result)
	}
	runs, _ := db.TaskRuns(created.ID)
	if len(runs) != 3 || runs[0].Liveness != coord.RunFailed {
		t.Errorf("ledger should show 3 failed runs, got %+v", runs)
	}
	// Nothing left to claim: no more `working` limbo.
	if r.claimAndRun(context.Background()) {
		t.Error("an exhausted task was claimed again")
	}
}

func TestRunnerIgnoresTasksForOtherAgents(t *testing.T) {
	db := testDB(t)
	db.CreateTask(coord.NewTask{CreatedBy: "a1", AssignedTo: "a3", Title: "not yours"})

	llm := &stubLLM{reply: "hi"}
	if newRunner(db, llm).claimAndRun(context.Background()) {
		t.Error("runner claimed a task addressed to another agent")
	}
	if len(llm.seen()) != 0 {
		t.Error("model was called for someone else's task")
	}
}

func TestRunnerDrainsTheQueue(t *testing.T) {
	db := testDB(t)
	for i := 0; i < 3; i++ {
		db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "job"})
	}

	llm := &stubLLM{reply: "done"}
	r := newRunner(db, llm)
	ctx, cancel := context.WithCancel(context.Background())
	r.Start(ctx)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		done, _ := db.ListTasks(coord.TaskFilter{State: coord.TaskCompleted})
		if len(done) == 3 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	r.Wait()

	done, _ := db.ListTasks(coord.TaskFilter{State: coord.TaskCompleted})
	if len(done) != 3 {
		t.Errorf("completed %d of 3 queued tasks", len(done))
	}
}

func TestStaleRunnerDoesNotOverwriteTheNewOwner(t *testing.T) {
	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "slow job"})

	// a2 claims and starts working.
	slow := &stubLLM{reply: "a2 answer", delay: 300 * time.Millisecond}
	r := newRunner(db, slow)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		r.claimAndRun(context.Background())
	}()

	// Meanwhile the lease lapses and a3 takes the work and finishes first.
	time.Sleep(50 * time.Millisecond)
	db.Conn().Exec(`UPDATE tasks SET lease_until = ? WHERE id = ?`,
		time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano), created.ID)
	fresh, err := db.ClaimTask("a3")
	if err != nil {
		t.Fatalf("a3 could not reclaim: %v", err)
	}
	if err := db.FinishTask(fresh.ID, "a3", coord.TaskCompleted, "a3 answer", fresh.Attempts); err != nil {
		t.Fatalf("a3 could not finish: %v", err)
	}

	wg.Wait()

	task, _ := db.GetTask(created.ID)
	if task.Result != "a3 answer" {
		t.Errorf("result = %q — the stale runner overwrote the new owner's work", task.Result)
	}
	if task.ClaimedBy != "a3" {
		t.Errorf("claimed_by = %q, want a3", task.ClaimedBy)
	}
}

func TestNilRunnerIsSafe(t *testing.T) {
	// A disabled runner is expressed as nil; every entry point must tolerate it
	// so callers do not have to branch.
	var r *Runner
	r.Poke()
	r.Start(context.Background())
	r.Wait()

	if New(nil, &stubLLM{}, nil, Config{Interval: time.Second}) != nil {
		t.Error("New must return nil without a database")
	}
	if New(testDB(t), &stubLLM{}, nil, Config{Interval: 0}) != nil {
		t.Error("New must return nil when polling is disabled")
	}
}

// The whole point of P0: a run that hits its cap having written progress is a
// continuation. The task returns to the queue pinned to this agent, carrying
// the checkpoint and the CLI session, and the next run resumes that session.
func TestRunThatTimesOutWithProgressContinuesAndResumes(t *testing.T) {
	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "Summarise five sources"})

	llm := &stubLLM{
		reply: "working through source 3…",
		delay: 2 * time.Second, // longer than the run cap below
		hook: func(_ context.Context, _ *session.Session, _ chat.StreamCallbacks) {
			// The agent writes progress before time runs out.
			tk, _ := db.GetTask(created.ID)
			_ = db.SetCheckpoint(created.ID, "a2", tk.Attempts, "sources 1-2 done, on 3")
		},
	}
	r := New(db, llm, nil, Config{AgentID: "a2", Model: "m", Interval: 10 * time.Millisecond, Timeout: 150 * time.Millisecond})

	r.claimAndRun(context.Background())

	task, _ := db.GetTask(created.ID)
	if task.State != coord.TaskSubmitted {
		t.Fatalf("state = %s, want submitted (call me back)", task.State)
	}
	// 0, not 1 — which is what the message here always claimed. A timed-out run
	// that recorded a checkpoint is progress, so FinishRun refunds the attempt
	// ClaimTask charged.
	if task.Continuations != 1 || task.Attempts != 0 {
		t.Errorf("continuations=%d attempts=%d — progress must not spend an attempt", task.Continuations, task.Attempts)
	}
	if task.AssignedTo != "a2" {
		t.Errorf("assigned_to = %q, want a2 (the session lives in a2's config dir)", task.AssignedTo)
	}
	ref := coord.ParseSessionRef(task.SessionRef)
	if ref.Provider != "stub" || ref.SessionID != "stub-session" {
		t.Errorf("session ref = %+v, want stub/stub-session", ref)
	}
	runs, _ := db.TaskRuns(created.ID)
	if len(runs) != 1 || runs[0].Liveness != coord.RunTimedOut {
		t.Fatalf("ledger = %+v, want one timed_out run", runs)
	}

	// Run 2: quick, done. It must be handed the SAME session and told where run 1 stopped.
	llm.mu.Lock()
	llm.delay, llm.hook, llm.reply = 0, nil, "all five summarised"
	llm.mu.Unlock()
	r.claimAndRun(context.Background())

	task, _ = db.GetTask(created.ID)
	if task.State != coord.TaskCompleted || task.Result != "all five summarised" {
		t.Fatalf("run 2: state=%s result=%q", task.State, task.Result)
	}
	sessions := llm.seenSessions()
	if len(sessions) != 2 || sessions[0] != "" || sessions[1] != "stub-session" {
		t.Errorf("sessions handed to the CLI = %v; run 2 must resume run 1's session", sessions)
	}
	p := llm.seen()[1]
	for _, want := range []string{"continuing a task", "run 2", "sources 1-2 done, on 3", "has been resumed"} {
		if !strings.Contains(p, want) {
			t.Errorf("run 2 prompt missing %q:\n%s", want, p)
		}
	}
}

// Without progress, a timeout is just a spent attempt — but the session is
// still recorded, so the retry can resume it.
func TestRunThatTimesOutSilentlySpendsAnAttempt(t *testing.T) {
	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "hang"})
	llm := &stubLLM{delay: time.Second}
	r := New(db, llm, nil, Config{AgentID: "a2", Model: "m", Interval: 10 * time.Millisecond, Timeout: 100 * time.Millisecond})

	r.claimAndRun(context.Background())
	task, _ := db.GetTask(created.ID)
	if task.State != coord.TaskSubmitted || task.Attempts != 1 || task.Continuations != 0 {
		t.Errorf("state=%s attempts=%d continuations=%d, want submitted/1/0", task.State, task.Attempts, task.Continuations)
	}
}

// The agent's own `bomclaw task done` inside the run is the authoritative
// completion, whatever the reply text looks like.
func TestAgentMarkingDoneInsideTheRunCompletesIt(t *testing.T) {
	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "quick"})
	llm := &stubLLM{
		reply: "I'll get to that next.", // would otherwise read as plan-ish
		hook: func(_ context.Context, _ *session.Session, _ chat.StreamCallbacks) {
			tk, _ := db.GetTask(created.ID)
			_ = db.FinishTask(created.ID, "a2", coord.TaskCompleted, "deliverable via task done", tk.Attempts)
		},
	}
	newRunner(db, llm).claimAndRun(context.Background())

	task, _ := db.GetTask(created.ID)
	if task.State != coord.TaskCompleted || task.Result != "deliverable via task done" {
		t.Fatalf("state=%s result=%q", task.State, task.Result)
	}
	runs, _ := db.TaskRuns(created.ID)
	if len(runs) != 1 || runs[0].Liveness != coord.RunCompleted {
		t.Errorf("ledger = %+v, want one completed run", runs)
	}
}

// `bomclaw task block` inside the run parks the task; the run closes as blocked.
func TestAgentBlockingInsideTheRun(t *testing.T) {
	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "needs a number"})
	llm := &stubLLM{
		reply: "I need the budget figure.",
		hook: func(_ context.Context, _ *session.Session, _ chat.StreamCallbacks) {
			tk, _ := db.GetTask(created.ID)
			_ = db.BlockTask(created.ID, "a2", tk.Attempts, coord.BlockedOnHuman, "budget figure?")
		},
	}
	newRunner(db, llm).claimAndRun(context.Background())

	task, _ := db.GetTask(created.ID)
	if task.State != coord.TaskBlocked || task.BlockedOn != coord.BlockedOnHuman {
		t.Fatalf("state=%s blocked_on=%q", task.State, task.BlockedOn)
	}
	runs, _ := db.TaskRuns(created.ID)
	if len(runs) != 1 || runs[0].Liveness != coord.RunBlocked {
		t.Errorf("ledger = %+v, want one blocked run", runs)
	}
	// A person answers; the task is claimable again.
	if err := db.UnblockTask(created.ID, "human", "it is 500"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimTask("a2"); err != nil {
		t.Errorf("unblocked task not claimable: %v", err)
	}
}

// A reply that is a plan with unfinished TodoWrite items and no progress note
// is not a deliverable; call the agent back.
func TestPlanOnlyReplyIsContinuedNotAccepted(t *testing.T) {
	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "do the thing"})
	llm := &stubLLM{
		reply: "Here is my plan: 1) … 2) …",
		hook: func(_ context.Context, _ *session.Session, cb chat.StreamCallbacks) {
			cb.OnToolCall("TodoWrite", `{"todos":[{"content":"a","status":"completed"},{"content":"b","status":"pending"}]}`)
		},
	}
	newRunner(db, llm).claimAndRun(context.Background())

	task, _ := db.GetTask(created.ID)
	if task.State != coord.TaskSubmitted || task.Continuations != 1 {
		t.Fatalf("state=%s continuations=%d, want submitted/1", task.State, task.Continuations)
	}
	runs, _ := db.TaskRuns(created.ID)
	if runs[0].Liveness != coord.RunPlanOnly {
		t.Errorf("liveness = %s, want plan_only", runs[0].Liveness)
	}
}

func TestEmptyReplyIsRecordedAsEmpty(t *testing.T) {
	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "say something"})
	newRunner(db, &stubLLM{reply: ""}).claimAndRun(context.Background())
	runs, _ := db.TaskRuns(created.ID)
	if len(runs) != 1 || runs[0].Liveness != coord.RunEmpty {
		t.Errorf("ledger = %+v, want one empty run", runs)
	}
}

// While a run is in flight it is visible — this is what lets the tray hold the
// Mac awake and the dashboard show it. Afterwards it is gone.
func TestLiveRunsAreVisibleWhileRunning(t *testing.T) {
	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "visible work"})
	release := make(chan struct{})
	llm := &stubLLM{reply: "ok", hook: func(ctx context.Context, sess *session.Session, cb chat.StreamCallbacks) {
		cb.OnToolCall("Bash", `{"command":"ls"}`)
		<-release
	}}
	r := newRunner(db, llm)

	var events []Event
	var evMu sync.Mutex
	r.SetEventListener(func(e Event) { evMu.Lock(); events = append(events, e); evMu.Unlock() })

	done := make(chan struct{})
	go func() { r.claimAndRun(context.Background()); close(done) }()

	deadline := time.Now().Add(2 * time.Second)
	for len(r.Live()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	live := r.Live()
	if len(live) != 1 {
		t.Fatalf("live runs = %d, want 1", len(live))
	}
	info := live[0].RunInfo()
	if !info.Running || info.CurrentTask != "visible work" || live[0].ID != "task_"+created.ID {
		t.Errorf("live run info = %+v id=%s", info, live[0].ID)
	}
	// The label, not the bare name. "Bash" tells a watcher which tool; the
	// command tells them what the agent is doing, which is the question the
	// board is there to answer.
	if info.LastTool != "Bash(ls)" || info.ToolCount != 1 {
		t.Errorf("tool activity not reflected: %+v", info)
	}

	close(release)
	<-done
	if len(r.Live()) != 0 {
		t.Error("run still listed as live after it finished")
	}
	deadline = time.Now().Add(time.Second)
	for {
		evMu.Lock()
		n := len(events)
		evMu.Unlock()
		if n == 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	evMu.Lock()
	defer evMu.Unlock()
	if len(events) != 2 || events[0].Phase != "started" || events[1].Phase != "finished" || events[0].TaskID != created.ID {
		t.Errorf("events = %+v, want started then finished for %s", events, created.ID)
	}
}

// The sweep is what turns "stuck in working forever" into a visible failure,
// and frees tasks addressed to an agent that is gone.
func TestSweepReapsAndRelaxes(t *testing.T) {
	db := testDB(t)
	// Exhausted: three claims that never reported back.
	stuck, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "stuck"})
	for i := 0; i < 3; i++ {
		db.ClaimTask("a9")
		db.Conn().Exec(`UPDATE tasks SET lease_until = ? WHERE id = ?`,
			time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano), stuck.ID)
	}
	// Addressed to a dead agent.
	db.RegisterAgent(coord.Agent{ID: "dead"})
	db.Conn().Exec(`UPDATE agents SET last_seen_at = ? WHERE id = 'dead'`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano))
	orphan, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", AssignedTo: "dead", Title: "orphan"})

	newRunner(db, &stubLLM{}).sweep()

	s1, _ := db.GetTask(stuck.ID)
	if s1.State != coord.TaskFailed || s1.FailReason != coord.FailExhausted {
		t.Errorf("stuck task: state=%s reason=%q", s1.State, s1.FailReason)
	}
	s2, _ := db.GetTask(orphan.ID)
	if s2.AssignedTo != "" {
		t.Errorf("orphan still assigned to %q", s2.AssignedTo)
	}
}

func TestHasPendingTodos(t *testing.T) {
	if !hasPendingTodos(`{"todos":[{"status":"completed"},{"status":"in_progress"}]}`) {
		t.Error("in_progress is pending")
	}
	if hasPendingTodos(`{"todos":[{"status":"completed"}]}`) {
		t.Error("all completed is not pending")
	}
	if hasPendingTodos(`not json`) || hasPendingTodos(`{}`) {
		t.Error("garbage must not read as pending")
	}
}

func TestMissingSessionRetriesFreshWithCheckpointAndAccount(t *testing.T) {
	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "Audit games", Body: "Inspect all ten repositories"})
	llm := &stubLLM{err: errors.New("temporary API failure")}
	llm.hook = func(_ context.Context, s *session.Session, _ chat.StreamCallbacks) {
		s.SetAccount("account-one")
		tk, _ := db.GetTask(created.ID)
		if err := db.SetCheckpoint(created.ID, "a2", tk.Attempts, "games 1-3 inspected"); err != nil {
			t.Fatal(err)
		}
	}
	r := newRunner(db, llm)
	r.claimAndRun(context.Background())
	task, _ := db.GetTask(created.ID)
	if coord.ParseSessionRef(task.SessionRef).SessionID != "stub-session" {
		t.Fatal("generic error discarded session")
	}
	llm.hook = nil
	llm.err = chat.ErrSessionNotFound
	r.claimAndRun(context.Background())
	task, _ = db.GetTask(created.ID)
	ref := coord.ParseSessionRef(task.SessionRef)
	if ref.SessionID != "" || ref.Account != "account-one" {
		t.Fatalf("bad recovery ref: %+v", ref)
	}
	if task.Checkpoint != "games 1-3 inspected" {
		t.Fatalf("lost checkpoint: %q", task.Checkpoint)
	}
	llm.err = nil
	llm.reply = "Completed audit."
	llm.hook = func(_ context.Context, s *session.Session, _ chat.StreamCallbacks) {
		if s.GetAccount() != "account-one" {
			t.Fatalf("lost account pin: %s", s.GetAccount())
		}
	}
	r.claimAndRun(context.Background())
	ids := llm.seenSessions()
	if len(ids) != 3 || ids[1] != "stub-session" || ids[2] != "" {
		t.Fatalf("sessions: %v", ids)
	}
	prompts := llm.seen()
	if !strings.Contains(prompts[2], "games 1-3 inspected") || !strings.Contains(prompts[2], "Inspect all ten repositories") || strings.Contains(prompts[2], "has been resumed") {
		t.Fatalf("bad recovery prompt: %s", prompts[2])
	}
}

// A piece handed to a peer stays in the project the work already belongs to.
//
// `bomclaw task sub` inherits the project from the parent row, but
// `bomclaw task new --to <peer>` opens a ROOT task with nothing to inherit
// from — so the CLI has to be told, and the only honest place to tell it is the
// run it is spawned inside. Five real pieces of work left a project this way
// before anybody noticed.
func TestARunTellsItsCLIWhichProjectTheWorkIsIn(t *testing.T) {
	db := testDB(t)
	p, err := db.CreateProject("bất động sản", "", "owner", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateTask(coord.NewTask{
		CreatedBy: "a1", Title: "viewer 3D", ChannelID: p.ID,
	}); err != nil {
		t.Fatal(err)
	}

	var env []string
	llm := &stubLLM{reply: "ok", hook: func(ctx context.Context, sess *session.Session, cb chat.StreamCallbacks) {
		env = sess.GetEnv()
	}}
	newRunner(db, llm).claimAndRun(context.Background())

	var channel string
	for _, kv := range env {
		if strings.HasPrefix(kv, "BOMCLAW_TASK_CHANNEL=") {
			channel = strings.TrimPrefix(kv, "BOMCLAW_TASK_CHANNEL=")
		}
	}
	if channel != p.ID {
		t.Fatalf("the CLI was spawned with BOMCLAW_TASK_CHANNEL=%q, want %q.\n"+
			"Work this agent hands to a peer will silently leave the project.", channel, p.ID)
	}
}

// And a task belonging to no project says nothing, rather than naming one.
func TestARunWithNoProjectNamesNone(t *testing.T) {
	db := testDB(t)
	if _, err := db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "việc lẻ"}); err != nil {
		t.Fatal(err)
	}
	var env []string
	llm := &stubLLM{reply: "ok", hook: func(ctx context.Context, sess *session.Session, cb chat.StreamCallbacks) {
		env = sess.GetEnv()
	}}
	newRunner(db, llm).claimAndRun(context.Background())

	for _, kv := range env {
		if strings.HasPrefix(kv, "BOMCLAW_TASK_CHANNEL=") {
			t.Fatalf("a task in no project handed its CLI %q", kv)
		}
	}
	// The task id is always there: it is what `bomclaw artifact put` and
	// `task progress` need, and it does not depend on a project.
	found := false
	for _, kv := range env {
		if strings.HasPrefix(kv, "BOMCLAW_TASK_ID=") {
			found = true
		}
	}
	if !found {
		t.Errorf("the run did not tell its CLI which task it is: %v", env)
	}
}

// Losing the lease has to stop the work, not just stop renewing it.
//
// Until this, the renewal goroutine logged and returned while the run carried
// on: a peer claimed the task and started running it, and the first agent kept
// calling tools against the same files. The database rejected the loser's
// RESULT — FinishRun is fenced on claimed_by and attempts — but nothing
// rejected its WRITES, and since the shared run folder shipped, both agents
// stand in the same directory. It had happened 8 times in 170 real runs.
func TestLosingTheLeaseStopsTheRun(t *testing.T) {
	db := testDB(t)
	if _, err := db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "long job"}); err != nil {
		t.Fatal(err)
	}

	stopped := make(chan error, 1)
	llm := &stubLLM{reply: "ok", hook: func(ctx context.Context, sess *session.Session, cb chat.StreamCallbacks) {
		// Stand in for a peer taking the task over: the lease no longer
		// belongs to this agent, so the next renewal fails.
		if _, err := db.Conn().Exec(`UPDATE tasks SET claimed_by = 'a9'`); err != nil {
			t.Error(err)
		}
		select {
		case <-ctx.Done():
			stopped <- context.Cause(ctx)
		case <-time.After(3 * time.Second):
			stopped <- nil // never cancelled
		}
	}}

	r := newRunner(db, llm)
	r.renewEvery = 5 * time.Millisecond
	r.claimAndRun(context.Background())

	select {
	case cause := <-stopped:
		if cause == nil {
			t.Fatal("the run kept going after the lease was lost — it is writing into the same\n" +
				"folder as the agent that now owns the task")
		}
		if !errors.Is(cause, ErrLeaseLost) {
			t.Fatalf("run stopped for the wrong reason: %v", cause)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the run never returned")
	}
}

// Everywhere else this system refuses to read completion out of prose:
// classify believes what the agent TYPED. The default branch was the one hole
// left — any non-empty reply became `completed`. For a short task that is
// convenient; for a goal with criteria it means "done because it said
// something".
func TestATaskWithAcceptanceDoesNotFinishOnProseAlone(t *testing.T) {
	withBar := &coord.Task{ID: "t_1", Acceptance: "phải có test"}
	got := classify(withBar, withBar, nil, nil, "tôi nghĩ là xong rồi", false, false)
	if got.Liveness == coord.RunCompleted {
		t.Fatal("a goal with criteria completed itself by talking — nobody checked anything")
	}
	if got.Liveness != coord.RunAdvanced {
		t.Fatalf("liveness = %q, want advanced (call it back with the criteria in front of it)", got.Liveness)
	}
	// Marked as a reply alone, so a parent with children out waits for them
	// rather than being called back to be refused `task done` (FinishRun).
	if !got.ReplyOnly {
		t.Error("a reply-only advance is not marked ReplyOnly")
	}
	if got := classify(withBar, &coord.Task{ID: "t_1", Acceptance: "phải có test", Checkpoint: "half"}, nil, nil, "x", false, false); got.ReplyOnly {
		t.Error("an advance with progress written is marked ReplyOnly")
	}

	// Typing the command still finishes it, as it always did.
	done := &coord.Task{ID: "t_1", Acceptance: "phải có test", State: coord.TaskCompleted, Result: "xong"}
	if got := classify(withBar, done, nil, nil, "", false, false); got.Liveness != coord.RunCompleted {
		t.Fatalf("`task done` no longer finishes a task with criteria: %q", got.Liveness)
	}

	// And a task with no criteria keeps the old, convenient behaviour.
	plain := &coord.Task{ID: "t_2"}
	if got := classify(plain, plain, nil, nil, "đây là câu trả lời", false, false); got.Liveness != coord.RunCompleted {
		t.Fatalf("a short task without criteria stopped completing on its reply: %q", got.Liveness)
	}
}

// A goal that stops for a person has to say so. Nothing did: the reporter only
// delivers terminal states and `blocked` is not one, so work that stopped at
// two in the morning waited until somebody opened a board. That is the
// difference between running overnight and stopping silently overnight.
func TestAGoalThatStopsForAPersonSaysSo(t *testing.T) {
	db := testDB(t)
	if _, err := db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "việc lớn"}); err != nil {
		t.Fatal(err)
	}

	stuck := make(chan coord.Task, 4)
	llm := &stubLLM{reply: "", hook: func(ctx context.Context, sess *session.Session, cb chat.StreamCallbacks) {
		// The agent asks for a decision it cannot make, the way the prompt
		// tells it to.
		cur, err := db.GetTask(taskIDOf(t, db))
		if err != nil {
			t.Error(err)
			return
		}
		if err := db.BlockTask(cur.ID, "a2", cur.Attempts, coord.BlockedOnHuman,
			"cần biết dùng domain nào"); err != nil {
			t.Error(err)
		}
	}}
	r := newRunner(db, llm)
	r.SetStuckListener(func(task coord.Task) { stuck <- task })
	r.claimAndRun(context.Background())

	select {
	case got := <-stuck:
		if got.BlockedOn != coord.BlockedOnHuman {
			t.Fatalf("told about a task blocked on %q", got.BlockedOn)
		}
		if !strings.Contains(got.Checkpoint, "domain nào") {
			t.Errorf("the message does not carry what it needs to know: %q", got.Checkpoint)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a goal stopped and waiting on a person told nobody — it waits until somebody\n" +
			"happens to open a board, which overnight means until morning")
	}
}

// taskIDOf returns the id of the only task in the database.
func taskIDOf(t *testing.T, db *coord.DB) string {
	t.Helper()
	list, err := db.ListTasks(coord.TaskFilter{Limit: 2})
	if err != nil || len(list) == 0 {
		t.Fatalf("tasks: %+v %v", list, err)
	}
	return list[0].ID
}

// The first time this ran on real work, an agent answered a goal with
// "Bắt đầu nhận diện scope và chia việc" — one sentence announcing it was
// about to start — and the default branch marked the goal completed. It had
// even fetched real market data two commands earlier; it was cut off by being
// declared finished.
//
// A goal asked for criteria and given neither those nor a finishing command
// has not finished.
func TestAGoalDoesNotFinishByAnnouncingItHasStarted(t *testing.T) {
	goal := &coord.Task{ID: "t_goal", Title: "radar chứng khoán"}

	got := classify(goal, goal, nil, nil, "Bắt đầu nhận diện scope và chia việc.", false, true)
	if got.Liveness == coord.RunCompleted {
		t.Fatal("a goal completed itself by saying it was about to start")
	}
	if got.Liveness != coord.RunPlanOnly {
		t.Fatalf("liveness = %q, want plan_only so it is called back with the ask repeated", got.Liveness)
	}

	// Writing the criteria is what changes the answer: the rule is about the
	// ask being ignored, not about the wording of the reply.
	withBar := &coord.Task{ID: "t_goal", Acceptance: "1) có board; 2) dữ liệu thật"}
	if got := classify(withBar, withBar, nil, nil, "vẫn đang làm", false, true); got.Liveness != coord.RunAdvanced {
		t.Errorf("a goal with criteria took the wrong path: %q", got.Liveness)
	}

	// And a task that is not a goal keeps answering in a sentence, which is
	// most of what this system does.
	plain := &coord.Task{ID: "t_small", Title: "tóm tắt log"}
	if got := classify(plain, plain, nil, nil, "log sạch, không có lỗi nào.", false, false); got.Liveness != coord.RunCompleted {
		t.Fatalf("a small task stopped completing on its answer: %q", got.Liveness)
	}
}

// isGoal must agree with the workspace decision rather than re-deriving one,
// or the two drift into disagreeing about what a goal is.
func TestOnlyARootTaskInAProjectIsAGoal(t *testing.T) {
	root := &coord.Task{ID: "t_1"}
	child := &coord.Task{ID: "t_2", ParentID: "t_1"}
	verify := &coord.Task{ID: "t_3", Kind: coord.KindVerify}

	if !isGoal(root, "/projects/p", false) {
		t.Error("a root task standing in a project folder is not treated as a goal")
	}
	if isGoal(root, "/scratch/ctx_1", true) {
		t.Error("a root task with no project was asked for criteria it does not need")
	}
	if isGoal(child, "/scratch/ctx_1", true) || isGoal(verify, "/projects/p", false) {
		t.Error("a child or a verification was treated as a goal")
	}
}

// Every callback is a model turn. An agent that will not write a definition of
// done after two is not going to, and the continuation ceiling would spend
// twenty more finding that out — the free model in the first live run ignored
// the ask three times running.
func TestAGoalStopsAskingForCriteriaAndStopsForAPerson(t *testing.T) {
	first := &coord.Task{ID: "t_goal", Title: "radar"}
	if got := classify(first, first, nil, nil, "bắt đầu đây", false, true); got.Liveness != coord.RunPlanOnly {
		t.Fatalf("the first miss should be a second chance, got %q", got.Liveness)
	}

	asked := &coord.Task{ID: "t_goal", Title: "radar", Continuations: maxCriteriaAsks}
	got := classify(asked, asked, nil, nil, "vẫn bắt đầu đây", false, true)
	if got.Liveness != coord.RunBlocked {
		t.Fatalf("after %d asks the goal is %q — it will burn the whole continuation ceiling\n"+
			"learning what the second ask already showed", maxCriteriaAsks, got.Liveness)
	}
	if got.BlockedOn != coord.BlockedOnHuman {
		t.Errorf("blocked on %q, want a person — only they can write the bar now", got.BlockedOn)
	}
	if !strings.Contains(got.Note, "unblock with the criteria") {
		t.Errorf("the note does not say how to fix it: %q", got.Note)
	}
}

// A sub-task works in its tree's scratch folder, not in the project — so the
// project's AGENTS.md, which its CLI would have found by standing there, has
// to be handed to it. The root does stand there and is not told twice.
func TestASubTaskIsHandedItsProjectsBrief(t *testing.T) {
	db := testDB(t)
	p, err := db.CreateProject("arcade", "", "owner", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// The project's own folder, which CreateProject laid out under the root.
	if err := os.WriteFile(filepath.Join(p.Workspace, coord.AgentsFile), []byte("Deploy bằng `make ship`. Test nằm ở e2e/."), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := projectBrief(db, p.ID, false, true); !strings.Contains(got, "make ship") {
		t.Fatalf("a sub-task's opening prompt has no project brief: %q", got)
	}
	if got := projectBrief(db, p.ID, true, true); got != "" {
		t.Errorf("a resumed run was handed the brief again: %q", got)
	}
	if got := projectBrief(db, p.ID, false, false); got != "" {
		t.Errorf("a run standing in the project folder was handed the file it can read there: %q", got)
	}

	// End to end: the child of a project goal sees it in its prompt.
	root, err := db.CreateTask(coord.NewTask{CreatedBy: "owner", Title: "ship v2", ChannelID: p.ID, AssignedTo: "a1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateTask(coord.NewTask{
		CreatedBy: "a1", AssignedTo: "a2", Title: "viết e2e cho màn chọn level", Kind: coord.KindSub,
		ParentID: root.ID, ContextID: root.ContextID, ChannelID: p.ID, Depth: 1,
	}); err != nil {
		t.Fatal(err)
	}
	llm := &stubLLM{reply: "ok"}
	newRunner(db, llm).claimAndRun(context.Background())
	if prompts := llm.seen(); len(prompts) != 1 || !strings.Contains(prompts[0], "make ship") {
		t.Fatalf("the sub-task ran without the project's brief:\n%v", prompts)
	}
}

// A question nobody answered is asked once more — once, and only by the agent
// whose task it is.
func TestAWaitingTaskIsAskedAboutOnceMore(t *testing.T) {
	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "owner", AssignedTo: "a2", Title: "deploy"})
	c, err := db.ClaimTask("a2")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.BlockTaskAsking(c.ID, "a2", c.Attempts, coord.BlockedOnHuman, "", "production hay staging?"); err != nil {
		t.Fatal(err)
	}

	asked := make(chan coord.Task, 4)
	r := New(db, &stubLLM{}, nil, Config{AgentID: "a2", Model: "m", Interval: time.Hour, RemindAfter: time.Nanosecond})
	r.SetReminderListener(func(t coord.Task) { asked <- t })
	time.Sleep(5 * time.Millisecond) // past RemindAfter

	r.sweepReminders()
	r.sweepReminders()
	select {
	case got := <-asked:
		if got.ID != created.ID {
			t.Fatalf("reminded about %s", got.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a task waiting on a person was never asked about again")
	}
	select {
	case <-asked:
		t.Fatal("asked a third time: one reminder per wait")
	case <-time.After(100 * time.Millisecond):
	}

	// Another agent's sweep leaves it alone, and so does a runner with
	// reminders turned off.
	peer := New(db, &stubLLM{}, nil, Config{AgentID: "a3", Model: "m", Interval: time.Hour, RemindAfter: time.Nanosecond})
	peer.SetReminderListener(func(coord.Task) { t.Error("a peer sent the reminder") })
	peer.sweepReminders()
	off := New(db, &stubLLM{}, nil, Config{AgentID: "a2", Model: "m", Interval: time.Hour})
	off.SetReminderListener(func(coord.Task) { t.Error("reminders are off") })
	off.sweepReminders()
	time.Sleep(50 * time.Millisecond)
}
