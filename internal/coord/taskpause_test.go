package coord

import (
	"errors"
	"path/filepath"
	"testing"
)

// While the queue is paused nothing is claimed — not even work created after
// the pause — and unpausing lets the queue carry on where it stood.
func TestPausedQueueClaimsNothing(t *testing.T) {
	db := testDB(t)
	db.CreateTask(NewTask{CreatedBy: "human", Title: "before"})
	p, err := db.SetTasksPaused(true, "ngoc")
	if err != nil || !p.Paused || p.By != "ngoc" {
		t.Fatalf("pause = %+v, %v", p, err)
	}
	db.CreateTask(NewTask{CreatedBy: "human", Title: "after"})
	for _, claim := range []func(string) (*Task, error){db.ClaimTask, db.ClaimTaskOwn, db.ClaimTaskHosted} {
		if got, err := claim("a1"); !errors.Is(err, ErrNoTask) {
			t.Fatalf("claimed %v (%v) while paused", got, err)
		}
	}
	// A second pause keeps who paused first.
	if p, _ := db.SetTasksPaused(true, "other"); p.By != "ngoc" {
		t.Errorf("re-pause by = %q, want the first pauser", p.By)
	}
	if _, err := db.SetTasksPaused(false, "ngoc"); err != nil {
		t.Fatal(err)
	}
	if db.TasksPaused().Paused {
		t.Fatal("still paused after unpause")
	}
	if _, err := db.ClaimTask("a1"); err != nil {
		t.Fatalf("claim after unpause: %v", err)
	}
}

// The pause is a row in coord.db, so every gateway — and a restart — sees it.
func TestPauseSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "coord.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetTasksPaused(true, "ngoc")
	db.Close()
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if !db.TasksPaused().Paused {
		t.Fatal("pause lost on reopen")
	}
}

// A stopped run of a paused queue is refunded and queued, not cancelled: the
// pause loses no work.
func TestPausedRunGoesBackToTheQueue(t *testing.T) {
	db := testDB(t)
	db.CreateTask(NewTask{CreatedBy: "human", Title: "work"})
	task, run := claimStart(t, db, "a1")
	db.SetTasksPaused(true, "ngoc")
	if _, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunCanceled}); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetTask(task.ID)
	if got.State != TaskSubmitted || got.Attempts != 0 {
		t.Fatalf("after a paused run: %s attempts %d, want submitted with the attempt back", got.State, got.Attempts)
	}
	if _, err := db.ClaimTask("a1"); !errors.Is(err, ErrNoTask) {
		t.Fatal("re-claimed while paused")
	}
}

// A person's cancel is remembered on the task and on everything it took down;
// restarting the task brings that tree back and leaves alone a child someone
// cancelled on its own. The parent waits for its children again.
func TestRestartReopensWhatThePersonsCancelTookDown(t *testing.T) {
	db := testDB(t)
	db.CreateTask(NewTask{CreatedBy: "human", Title: "Report", AssignedTo: "a1"})
	parent, prun := claimStart(t, db, "a1")
	sub := func(title string) *Task {
		t.Helper()
		c, err := db.CreateSubTask(parent.ID, "a1", NewTask{Title: title, AssignedTo: "a2",
			Body: "Write the section " + title + " of the report: two paragraphs, cite the source, plain text."})
		if err != nil {
			t.Fatalf("sub %s: %v", title, err)
		}
		return c
	}
	c1, c2 := sub("Part 1"), sub("Part 2")
	db.BlockTask(parent.ID, "a1", parent.Attempts, BlockedOnChildren, "")
	db.FinishRun(prun.ID, RunOutcome{Liveness: RunBlocked, BlockedOn: BlockedOnChildren})

	// c1 is cancelled on its own first; then the parent, which takes c2.
	if _, err := db.CancelTaskByPerson(c1.ID, "ngoc"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CancelTaskByPerson(parent.ID, "ngoc"); err != nil {
		t.Fatal(err)
	}
	p, _ := db.GetTask(parent.ID)
	g2, _ := db.GetTask(c2.ID)
	if p.CanceledBy != "ngoc" || p.CanceledWith != "" || p.CanceledFrom != TaskBlocked {
		t.Fatalf("parent cancel record = %q/%q/%q", p.CanceledBy, p.CanceledWith, p.CanceledFrom)
	}
	if g2.CanceledBy != "ngoc" || g2.CanceledWith != parent.ID {
		t.Fatalf("child cancel record = %q/%q", g2.CanceledBy, g2.CanceledWith)
	}

	// A cascaded child is restarted through its root, not on its own.
	if _, err := db.RestartTask(c2.ID, "ngoc"); err == nil {
		t.Fatal("restarted a child that was cancelled with its parent")
	}

	ids, err := db.RestartTask(parent.ID, "ngoc")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0] != parent.ID || ids[1] != c2.ID {
		t.Fatalf("reopened %v, want parent then c2", ids)
	}
	p, _ = db.GetTask(parent.ID)
	g1, _ := db.GetTask(c1.ID)
	g2, _ = db.GetTask(c2.ID)
	if p.State != TaskBlocked || p.BlockedOn != BlockedOnChildren || p.CanceledBy != "" {
		t.Errorf("parent = %s/%s by %q, want blocked on children and the record cleared", p.State, p.BlockedOn, p.CanceledBy)
	}
	if g2.State != TaskSubmitted {
		t.Errorf("c2 = %s, want submitted", g2.State)
	}
	if g1.State != TaskCanceled || g1.CanceledBy != "ngoc" {
		t.Errorf("c1 = %s, want still cancelled — it was cancelled on its own", g1.State)
	}

	// A second click reopens nothing.
	if _, err := db.RestartTask(parent.ID, "ngoc"); err == nil {
		t.Fatal("restarted twice")
	}
	// c1 can still be restarted by itself.
	if ids, err := db.RestartTask(c1.ID, "ngoc"); err != nil || len(ids) != 1 {
		t.Fatalf("restart c1 = %v, %v", ids, err)
	}
}

// What an agent or the system cancelled is not a person's cancel and is not
// offered for restart; a backlog ticket goes back to the backlog.
func TestRestartOnlyTakesAPersonsCancel(t *testing.T) {
	db := testDB(t)
	a, _ := db.CreateTask(NewTask{CreatedBy: "human", Title: "agent-cancelled"})
	if _, err := db.CancelTaskTree(a.ID, "a1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RestartTask(a.ID, "ngoc"); err == nil {
		t.Fatal("restarted a task no person cancelled")
	}

	b, err := db.CreateTask(NewTask{CreatedBy: "human", Title: "later", Backlog: true})
	if err != nil {
		t.Fatal(err)
	}
	db.CancelTaskByPerson(b.ID, "ngoc")
	if _, err := db.RestartTask(b.ID, "ngoc"); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.GetTask(b.ID); got.State != TaskBacklog {
		t.Fatalf("backlog ticket restarted to %s, want backlog", got.State)
	}
}

// A task that had spent its attempts gets some back, or it would reopen
// unclaimable.
func TestRestartGivesSpentTaskAttempts(t *testing.T) {
	db := testDB(t)
	task, _ := db.CreateTask(NewTask{CreatedBy: "human", Title: "work"})
	claimStart(t, db, "a1")
	db.conn.Exec(`UPDATE tasks SET attempts = max_attempts WHERE id = ?`, task.ID)
	db.CancelTaskByPerson(task.ID, "ngoc")
	if _, err := db.RestartTask(task.ID, "ngoc"); err != nil {
		t.Fatal(err)
	}
	if got, err := db.ClaimTask("a1"); err != nil || got.ID != task.ID {
		t.Fatalf("restarted task not claimable: %v", err)
	}
}

// Cancels from before v43 are read out of task_events: a bare "canceled" is
// a person's and comes back with its tree; a task closed with a reason, or
// one an agent finished as cancelled, is not offered.
func TestBackfillReadsOldCancelsFromTheEvents(t *testing.T) {
	db := testDB(t)
	db.CreateTask(NewTask{CreatedBy: "human", Title: "Report", AssignedTo: "a1"})
	parent, _ := claimStart(t, db, "a1")
	child, err := db.CreateSubTask(parent.ID, "a1", NewTask{Title: "Part 1", AssignedTo: "a2",
		Body: "Write the section Part 1 of the report: two paragraphs, cite the source, plain text."})
	if err != nil {
		t.Fatal(err)
	}
	db.CancelTaskTree(parent.ID, "bomclaw")
	closed, _ := db.CreateTask(NewTask{CreatedBy: "human", Title: "done anyway"})
	if _, err := db.CloseTask(closed.ID, "a2", "done: posted on the PR"); err != nil {
		t.Fatal(err)
	}
	// As a v42 database would hold them.
	db.conn.Exec(`UPDATE tasks SET canceled_by = '', canceled_with = ''`)
	db.conn.Exec(`DELETE FROM meta WHERE key = 'canceled_by_backfilled'`)

	if err := db.backfillCanceledBy(); err != nil {
		t.Fatal(err)
	}
	p, _ := db.GetTask(parent.ID)
	c, _ := db.GetTask(child.ID)
	k, _ := db.GetTask(closed.ID)
	if p.CanceledBy != canceledBefore43 || p.CanceledWith != "" {
		t.Errorf("parent = %q/%q", p.CanceledBy, p.CanceledWith)
	}
	if c.CanceledBy != canceledBefore43 || c.CanceledWith != parent.ID {
		t.Errorf("child = %q/%q", c.CanceledBy, c.CanceledWith)
	}
	if k.CanceledBy != "" {
		t.Errorf("closed task offered for restart: %q", k.CanceledBy)
	}
	if ids, err := db.RestartTask(parent.ID, "ngoc"); err != nil || len(ids) != 2 {
		t.Fatalf("restart backfilled = %v, %v", ids, err)
	}
	// Once per database: a later agent cancel is not read as a person's.
	other, _ := db.CreateTask(NewTask{CreatedBy: "human", Title: "agent cancels"})
	db.CancelTaskTree(other.ID, "a1")
	db.backfillCanceledBy()
	if o, _ := db.GetTask(other.ID); o.CanceledBy != "" {
		t.Errorf("backfill ran twice: %q", o.CanceledBy)
	}
}
