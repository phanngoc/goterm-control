package coord

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func mustTask(t *testing.T, db *DB, n NewTask) *Task {
	t.Helper()
	if n.CreatedBy == "" {
		n.CreatedBy = "bomclaw"
	}
	task, err := db.CreateTask(n)
	if err != nil {
		t.Fatalf("create %q: %v", n.Title, err)
	}
	return task
}

// finish takes a task through claim → done (or fail) the way an agent does.
func finishAs(t *testing.T, db *DB, id, agent, state string) {
	t.Helper()
	c, err := db.ClaimTask(agent)
	if err != nil {
		t.Fatalf("claim for %s: %v", id, err)
	}
	if c.ID != id {
		t.Fatalf("claimed %s, want %s", c.ID, id)
	}
	if err := db.FinishTask(id, agent, state, "ok", c.Attempts); err != nil {
		t.Fatal(err)
	}
}

// B made with --after A waits: no agent claims it while A is open or failed,
// and it is the next claim the moment A completes.
func TestAfterWaitsForDependency(t *testing.T) {
	db := testDB(t)
	a := mustTask(t, db, NewTask{Title: "A", AssignedTo: "bomclaw"})
	// B is assigned to a different agent and outranks A, so nothing but the
	// dependency could hold it back.
	b := mustTask(t, db, NewTask{Title: "B", AssignedTo: "bomclaw2", Priority: 5, After: []string{a.ID}})

	deps, err := db.TaskDeps(b.ID)
	if err != nil || len(deps) != 1 || deps[0].NeedsID != a.ID || deps[0].State != TaskSubmitted {
		t.Fatalf("deps of B: %+v, %v", deps, err)
	}
	if c, err := db.ClaimTask("bomclaw2"); !errors.Is(err, ErrNoTask) {
		t.Fatalf("B claimed while A is submitted: %+v, %v", c, err)
	}

	// A running is not A done.
	ca, err := db.ClaimTask("bomclaw")
	if err != nil || ca.ID != a.ID {
		t.Fatalf("claim A: %+v, %v", ca, err)
	}
	if c, err := db.ClaimTask("bomclaw2"); !errors.Is(err, ErrNoTask) {
		t.Fatalf("B claimed while A is working: %+v, %v", c, err)
	}
	if ready, _ := db.ReadyDependents(a.ID); len(ready) != 0 {
		t.Fatalf("ready before A completed: %+v", ready)
	}

	if err := db.FinishTask(a.ID, "bomclaw", TaskCompleted, "done", ca.Attempts); err != nil {
		t.Fatal(err)
	}
	ready, err := db.ReadyDependents(a.ID)
	if err != nil || len(ready) != 1 || ready[0].TaskID != b.ID || ready[0].AssignedTo != "bomclaw2" {
		t.Fatalf("ready after A completed: %+v, %v", ready, err)
	}
	cb, err := db.ClaimTask("bomclaw2")
	if err != nil || cb.ID != b.ID {
		t.Fatalf("B not claimable once A completed: %+v, %v", cb, err)
	}
}

// A failed or closed dependency does not release the ticket after it: it
// stays put, and StuckDeps names the reason so show/tree can warn.
func TestAfterHoldsOnFailedDependency(t *testing.T) {
	db := testDB(t)
	a := mustTask(t, db, NewTask{Title: "A"})
	b := mustTask(t, db, NewTask{Title: "B", After: []string{a.ID}})
	finishAs(t, db, a.ID, "bomclaw", TaskFailed)

	if c, err := db.ClaimTask("bomclaw"); !errors.Is(err, ErrNoTask) {
		t.Fatalf("B ran after A failed: %+v, %v", c, err)
	}
	deps, _ := db.TaskDeps(b.ID)
	stuck := StuckDeps(deps)
	if len(stuck) != 1 || stuck[0].NeedsID != a.ID || stuck[0].State != TaskFailed {
		t.Fatalf("stuck: %+v", stuck)
	}
	// Dropping the dependency is the way out that does not need A.
	if err := db.DropTaskDeps(b.ID, "bomclaw", []string{a.ID}); err != nil {
		t.Fatal(err)
	}
	if c, err := db.ClaimTask("bomclaw"); err != nil || c.ID != b.ID {
		t.Fatalf("B after its dependency was dropped: %+v, %v", c, err)
	}
}

// Every dependency has to be completed, not just one.
func TestAfterNeedsEveryDependency(t *testing.T) {
	db := testDB(t)
	a := mustTask(t, db, NewTask{Title: "A"})
	b := mustTask(t, db, NewTask{Title: "B", Priority: -1})
	c := mustTask(t, db, NewTask{Title: "C", Priority: 9, After: []string{a.ID, b.ID}})

	finishAs(t, db, a.ID, "bomclaw", TaskCompleted)
	if ready, _ := db.ReadyDependents(a.ID); len(ready) != 0 {
		t.Fatalf("C ready with B open: %+v", ready)
	}
	finishAs(t, db, b.ID, "bomclaw", TaskCompleted) // C outranks B: claiming B proves C was skipped
	if ready, _ := db.ReadyDependents(b.ID); len(ready) != 1 || ready[0].TaskID != c.ID {
		t.Fatalf("C not ready with A and B done: %+v", ready)
	}
	finishAs(t, db, c.ID, "bomclaw", TaskCompleted)
}

// A ticket cannot end up waiting on itself, however long the way round.
func TestAfterRefusesCycle(t *testing.T) {
	db := testDB(t)
	a := mustTask(t, db, NewTask{Title: "A"})
	b := mustTask(t, db, NewTask{Title: "B", After: []string{a.ID}})
	c := mustTask(t, db, NewTask{Title: "C", After: []string{b.ID}})

	// A after B, B after A.
	err := db.AddTaskDeps(a.ID, "bomclaw", []string{b.ID})
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("A after B (B is after A): %v, want a cycle refusal", err)
	}
	// The long way round: A after C, C after B, B after A.
	err = db.AddTaskDeps(a.ID, "bomclaw", []string{c.ID})
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("A after C: %v, want a cycle refusal", err)
	}
	if !strings.Contains(err.Error(), b.ID) {
		t.Fatalf("the refusal should name the way round: %v", err)
	}
	// Itself.
	if err := db.AddTaskDeps(a.ID, "bomclaw", []string{a.ID}); err == nil {
		t.Fatal("A after A was accepted")
	}
	// Nothing was written by any of the refusals.
	if deps, _ := db.TaskDeps(a.ID); len(deps) != 0 {
		t.Fatalf("A has deps after refusals: %+v", deps)
	}
	// A batch with one bad id writes none of it.
	d := mustTask(t, db, NewTask{Title: "D"})
	if err := db.AddTaskDeps(a.ID, "bomclaw", []string{d.ID, c.ID}); err == nil {
		t.Fatal("batch with a cycle accepted")
	}
	if deps, _ := db.TaskDeps(a.ID); len(deps) != 0 {
		t.Fatalf("half a batch was written: %+v", deps)
	}
	// A diamond is not a cycle: E after B and C, both after A.
	if _, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "E", After: []string{b.ID, c.ID}}); err != nil {
		t.Fatalf("diamond refused: %v", err)
	}
}

// An id that does not exist, or a ticket that was closed and will never
// complete, is refused — and no task is created around the refusal.
func TestAfterRefusesUnknownAndClosed(t *testing.T) {
	db := testDB(t)
	before, _ := db.ListTasks(TaskFilter{})

	if _, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "B", After: []string{"t_nope"}}); err == nil ||
		!strings.Contains(err.Error(), "t_nope") {
		t.Fatalf("unknown dep: %v", err)
	}
	a := mustTask(t, db, NewTask{Title: "A"})
	if _, err := db.CloseTask(a.ID, "bomclaw", "duplicate"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "B", After: []string{a.ID}}); err == nil ||
		!strings.Contains(err.Error(), "canceled") {
		t.Fatalf("closed dep: %v", err)
	}
	after, _ := db.ListTasks(TaskFilter{})
	if len(after) != len(before)+1 { // just A
		t.Fatalf("a refused create left a task behind: %d → %d", len(before), len(after))
	}
	// Duplicates and blanks in the list are tidied, not errors.
	x := mustTask(t, db, NewTask{Title: "X"})
	y := mustTask(t, db, NewTask{Title: "Y", After: []string{x.ID, " ", x.ID}})
	if deps, _ := db.TaskDeps(y.ID); len(deps) != 1 {
		t.Fatalf("deps of Y: %+v", deps)
	}
}

// A dependency can be added to a ticket that has not started, not under a
// run in flight and not to one that is over.
func TestAddDepsOnlyBeforeTheRun(t *testing.T) {
	db := testDB(t)
	a := mustTask(t, db, NewTask{Title: "A"})
	b := mustTask(t, db, NewTask{Title: "B", Level: "task", Backlog: true})
	if err := db.AddTaskDeps(b.ID, "bomclaw", []string{a.ID}); err != nil {
		t.Fatalf("backlog ticket: %v", err)
	}
	// Adding the same dependency again changes nothing.
	if err := db.AddTaskDeps(b.ID, "bomclaw", []string{a.ID}); err != nil {
		t.Fatalf("repeat: %v", err)
	}
	if deps, _ := db.TaskDeps(b.ID); len(deps) != 1 {
		t.Fatalf("deps: %+v", deps)
	}
	ca, _ := db.ClaimTask("bomclaw") // A is working now
	if err := db.AddTaskDeps(a.ID, "bomclaw", []string{mustTask(t, db, NewTask{Title: "Z"}).ID}); err == nil ||
		!strings.Contains(err.Error(), "working") {
		t.Fatalf("dep added under a running task: %v", err)
	}
	_ = db.FinishTask(a.ID, "bomclaw", TaskCompleted, "", ca.Attempts)
	if err := db.AddTaskDeps(a.ID, "bomclaw", []string{b.ID}); err == nil {
		t.Fatal("dep added to a finished task")
	}
}

// The claim runs on every poll of every agent. The dependency check must be
// an index probe per candidate, never a scan of task_deps.
func TestClaimPlanUsesDepsIndex(t *testing.T) {
	db := testDB(t)
	q, args := claimSQL("bomclaw", nil, "")
	rows, err := db.conn.Query("EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	joined := strings.Join(plan, "\n")
	t.Logf("claim plan:\n%s", joined)
	if !strings.Contains(joined, "SEARCH d USING PRIMARY KEY (task_id=?)") {
		t.Fatalf("task_deps is not searched by its key:\n%s", joined)
	}
	if !strings.Contains(joined, "SEARCH n USING INDEX sqlite_autoindex_tasks_1 (id=?)") {
		t.Fatalf("the dependency's row is not found by id:\n%s", joined)
	}
	for _, l := range plan {
		if strings.HasPrefix(strings.TrimSpace(l), "SCAN d") || strings.HasPrefix(strings.TrimSpace(l), "SCAN n") {
			t.Fatalf("claim scans a table for dependencies: %q\n%s", l, joined)
		}
	}
	// And the other direction (who waits on A) has an index too.
	var id, parent, notused int
	var detail string
	if err := db.conn.QueryRow(`EXPLAIN QUERY PLAN SELECT task_id FROM task_deps WHERE needs_id = ?`, "x").
		Scan(&id, &parent, &notused, &detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "idx_task_deps_needs") {
		t.Fatalf("reverse lookup plan: %s", detail)
	}
}

// BenchmarkClaimNoDeps measures the claim on a queue of tasks with no
// dependencies — the common case the new condition must not slow down — next
// to one where half the queue waits on an open task.
func BenchmarkClaimNoDeps(b *testing.B) { benchClaim(b, false) }

func BenchmarkClaimHalfWaiting(b *testing.B) { benchClaim(b, true) }

func benchClaim(b *testing.B, waiting bool) {
	db, err := Open(b.TempDir() + "/coord.db")
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	gate, _ := db.CreateTask(NewTask{CreatedBy: "x", Title: "gate", AssignedTo: "nobody"})
	for i := 0; i < 2000; i++ {
		n := NewTask{CreatedBy: "x", Title: fmt.Sprint("t", i), AssignedTo: "other"}
		if waiting && i%2 == 0 {
			n.After = []string{gate.ID}
		}
		if _, err := db.CreateTask(n); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// "bomclaw" is named on nothing, and everything is named for someone,
		// so each claim walks the whole queue and finds nothing — the poll
		// every idle agent runs once a minute.
		if _, err := db.ClaimTask("bomclaw"); !errors.Is(err, ErrNoTask) {
			b.Fatal(err)
		}
	}
}

// A child queued behind a sibling that failed is done for this wave: the
// parent wakes, and its summary says what the child waits for. Before, the
// parent stayed blocked on children forever and nobody was told.
func TestWakeParentsPastAWedgedChild(t *testing.T) {
	db := testDB(t)
	mustTask(t, db, NewTask{Title: "Goal", AssignedTo: "a1"})
	parent, prun := claimStart(t, db, "a1")
	sub := func(title string, after ...string) *Task {
		t.Helper()
		c, err := db.CreateSubTask(parent.ID, "a1", NewTask{Title: title, After: after,
			Body: "A child of the goal, long enough to stand on its own for whoever claims it."})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	a := sub("A")
	b := sub("B", a.ID)
	c := sub("C", b.ID) // waits on A only through B
	if err := db.BlockTask(parent.ID, "a1", parent.Attempts, BlockedOnChildren, "A, then B, then C"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.FinishRun(prun.ID, RunOutcome{Liveness: RunBlocked, BlockedOn: BlockedOnChildren}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	// A running: B and C wait for it as they should, and so does the parent.
	at, arun := claimStart(t, db, "a2")
	if at.ID != a.ID {
		t.Fatalf("claimed %s, want A", at.Title)
	}
	if woken, _, err := db.WakeParents(now); err != nil || len(woken) != 0 {
		t.Fatalf("parent woke while A runs: %v %v", woken, err)
	}

	_ = arun
	// The agent gives up on A (`task fail`): A is failed for good.
	if err := db.FinishTask(a.ID, "a2", TaskFailed, "A broke", at.Attempts); err != nil {
		t.Fatal(err)
	}
	woken, _, err := db.WakeParents(now)
	if err != nil || len(woken) != 1 || woken[0].TaskID != parent.ID {
		t.Fatalf("parent not woken past B and C: %+v %v", woken, err)
	}
	p, _ := db.GetTask(parent.ID)
	for _, want := range []string{
		"[failed] A",
		"[submitted] B", "waits for " + a.ID + " (failed)",
		"[submitted] C", "waits for " + b.ID + " (submitted)",
		"--drop",
	} {
		if !strings.Contains(p.Checkpoint, want) {
			t.Errorf("checkpoint missing %q:\n%s", want, p.Checkpoint)
		}
	}
	events, _ := db.TaskEvents(parent.ID)
	if last := events[len(events)-1].Note; !strings.Contains(last, "2 waiting on one that will not complete") {
		t.Errorf("wake event: %q", last)
	}
	// Nothing ran that should not have.
	for _, id := range []string{b.ID, c.ID} {
		if x, _ := db.GetTask(id); x.State != TaskSubmitted {
			t.Errorf("%s is %s", x.Title, x.State)
		}
	}
}

// A child waiting on something that can still complete — here a ticket
// outside the tree, still queued — is open work: the parent keeps waiting.
func TestWakeParentsWaitsForALiveDependency(t *testing.T) {
	db := testDB(t)
	mustTask(t, db, NewTask{Title: "Goal", AssignedTo: "a1"})
	parent, prun := claimStart(t, db, "a1")
	x := mustTask(t, db, NewTask{Title: "X elsewhere", AssignedTo: "nobody"})
	if _, err := db.CreateSubTask(parent.ID, "a1", NewTask{Title: "B", After: []string{x.ID},
		Body: "A child of the goal, long enough to stand on its own for whoever claims it."}); err != nil {
		t.Fatal(err)
	}
	db.BlockTask(parent.ID, "a1", parent.Attempts, BlockedOnChildren, "")
	db.FinishRun(prun.ID, RunOutcome{Liveness: RunBlocked, BlockedOn: BlockedOnChildren})
	if woken, _, err := db.WakeParents(time.Now()); err != nil || len(woken) != 0 {
		t.Fatalf("parent woke with B still able to run: %v %v", woken, err)
	}
}

// A dependency whose row is gone holds the ticket, as show says it does.
func TestAfterMissingDependencyHolds(t *testing.T) {
	db := testDB(t)
	a := mustTask(t, db, NewTask{Title: "A", AssignedTo: "nobody"})
	b := mustTask(t, db, NewTask{Title: "B", After: []string{a.ID}})
	if _, err := db.conn.Exec(`DELETE FROM tasks WHERE id = ?`, a.ID); err != nil {
		t.Fatal(err)
	}
	if c, err := db.ClaimTask("bomclaw"); !errors.Is(err, ErrNoTask) {
		t.Fatalf("B claimed with its dependency gone: %+v, %v", c, err)
	}
	deps, _ := db.TaskDeps(b.ID)
	if stuck := StuckDeps(deps); len(stuck) != 1 || stuck[0].State != "" {
		t.Fatalf("stuck: %+v", stuck)
	}
	if err := db.DropTaskDeps(b.ID, "bomclaw", []string{a.ID}); err != nil {
		t.Fatal(err)
	}
	if c, err := db.ClaimTask("bomclaw"); err != nil || c.ID != b.ID {
		t.Fatalf("B after dropping the missing dependency: %+v, %v", c, err)
	}
}

// The cycle check visits each ticket once. A ladder of diamonds — every
// rung after both tickets of the rung below — has 2^depth paths; walking
// paths took 15 s for 18 rungs while holding the write lock (review of
// #387). Walking tickets, 30 rungs take milliseconds.
func TestCycleCheckIsLinearOnDiamonds(t *testing.T) {
	db := testDB(t)
	start := time.Now()
	below := []string{
		mustTask(t, db, NewTask{Title: "L0a", AssignedTo: "nobody"}).ID,
		mustTask(t, db, NewTask{Title: "L0b", AssignedTo: "nobody"}).ID,
	}
	for i := 1; i <= 30; i++ {
		below = []string{
			mustTask(t, db, NewTask{Title: fmt.Sprintf("L%da", i), AssignedTo: "nobody", After: below}).ID,
			mustTask(t, db, NewTask{Title: fmt.Sprintf("L%db", i), AssignedTo: "nobody", After: below}).ID,
		}
	}
	top := below[0]
	var bottom string
	if err := db.conn.QueryRow(`SELECT id FROM tasks WHERE title = 'L0a'`).Scan(&bottom); err != nil {
		t.Fatal(err)
	}
	err := db.AddTaskDeps(bottom, "bomclaw", []string{top})
	if err == nil || !strings.Contains(err.Error(), "cycle") || !strings.Contains(err.Error(), top+" → ") {
		t.Fatalf("bottom after top: %v, want a cycle refusal naming the way round", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("62 tickets on a diamond ladder took %s", d)
	}
}
