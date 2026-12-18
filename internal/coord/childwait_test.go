package coord

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// claimAs claims the next task for agent and checks it is want.
func claimAs(t *testing.T, db *DB, agent, want string) *Task {
	t.Helper()
	c, err := db.ClaimTask(agent)
	if err != nil || c.ID != want {
		t.Fatalf("claim for %s: got %+v, %v; want %s", agent, c, err, want)
	}
	return c
}

// wedgedStory is a story with three children — C completed, A failed, and B
// --after A, so B will never run — woken by the sweep and claimed again.
func wedgedStory(t *testing.T, db *DB, acceptance string) (story, b, claimed *Task) {
	t.Helper()
	story = mustTask(t, db, NewTask{CreatedBy: "bomclaw", AssignedTo: "a1", Title: "S", Level: "story", Acceptance: acceptance})
	c, _ := db.CreateSubTask(story.ID, "bomclaw", NewTask{Title: "C", AssignedTo: "a1", Body: brief})
	a, _ := db.CreateSubTask(story.ID, "bomclaw", NewTask{Title: "A", AssignedTo: "a1", Body: brief})
	b, err := db.CreateSubTask(story.ID, "bomclaw", NewTask{Title: "B", AssignedTo: "a1", Body: brief, After: []string{a.ID}})
	if err != nil {
		t.Fatal(err)
	}
	cc := claimAs(t, db, "a1", c.ID)
	if err := db.FinishTask(cc.ID, "a1", TaskCompleted, "ok", cc.Attempts); err != nil {
		t.Fatal(err)
	}
	ac := claimAs(t, db, "a1", a.ID)
	if err := db.FinishTask(ac.ID, "a1", TaskFailed, "broke", ac.Attempts); err != nil {
		t.Fatal(err)
	}
	if woken, _, err := db.WakeParents(time.Now()); err != nil || len(woken) != 1 || woken[0].TaskID != story.ID {
		t.Fatalf("wake with B wedged: %+v %v", woken, err)
	}
	return story, b, claimAs(t, db, "a1", story.ID)
}

// A child wedged behind a dependency that failed does not hold its parent.
// The sweep counts it as finished and wakes the parent; `task done` used to
// refuse it all the same, and the agent — told to wait on its children — was
// woken straight back, three runs, then failed as exhausted (review of #394,
// I1). Now done goes through, and the wedged child is closed with it rather
// than left queued for a result nobody reads.
func TestWedgedChildDoesNotHoldTheParent(t *testing.T) {
	db := testDB(t)
	story, b, s := wedgedStory(t, db, "1. x")
	if err := db.FinishTask(s.ID, "a1", TaskCompleted, "A broke, B not needed", s.Attempts); err != nil {
		t.Fatalf("done with only a wedged child open: %v", err)
	}
	if got, _ := db.GetTask(story.ID); got.State != TaskCompleted {
		t.Fatalf("story: %s", got.State)
	}
	got, _ := db.GetTask(b.ID)
	if got.State != TaskCanceled || !strings.Contains(got.Result, story.ID) {
		t.Fatalf("wedged child after its parent finished: %s %q", got.State, got.Result)
	}
	evs, _ := db.TaskEvents(b.ID)
	if last := evs[len(evs)-1]; last.ToState != TaskCanceled || last.AgentID != "a1" {
		t.Errorf("wedged child's event: %+v", last)
	}
	if reaped, _ := db.ReapExhausted(); len(reaped) != 0 {
		t.Errorf("reaped %v", reaped)
	}
}

// The same tree, ended on a reply: it completes instead of waiting on
// children no sweep will hold it for.
func TestReplyWithOnlyAWedgedChildCompletes(t *testing.T) {
	db := testDB(t)
	_, b, s := wedgedStory(t, db, "")
	run, err := db.StartRun(s.ID, "a1", s.Attempts, "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunCompleted, Result: "A broke; B not needed"})
	if err != nil || got.State != TaskCompleted {
		t.Fatalf("reply: %+v %v", got, err)
	}
	if bt, _ := db.GetTask(b.ID); bt.State != TaskCanceled {
		t.Fatalf("wedged child: %s", bt.State)
	}
}

// With a child that still moves beside a wedged one, the refusal names the
// one that holds it and not the wedged one, and waiting is the way out.
func TestRefusalNamesOnlyWhatHolds(t *testing.T) {
	db := testDB(t)
	parent := mustTask(t, db, NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "P"})
	p := claimAs(t, db, "a1", parent.ID)
	a, _ := db.CreateSubTask(p.ID, "a1", NewTask{Title: "A", AssignedTo: "a2", Body: brief})
	b, _ := db.CreateSubTask(p.ID, "a1", NewTask{Title: "B", AssignedTo: "a2", Body: brief, After: []string{a.ID}})
	moving, _ := db.CreateSubTask(p.ID, "a1", NewTask{Title: "M", AssignedTo: "a3", Body: brief})
	ac := claimAs(t, db, "a2", a.ID)
	if err := db.FinishTask(ac.ID, "a2", TaskFailed, "broke", ac.Attempts); err != nil {
		t.Fatal(err)
	}
	w, err := db.WaitOnChildren(p.ID)
	if err != nil || len(w.Moving) != 1 || len(w.Wedged) != 1 || len(w.Backlog) != 0 {
		t.Fatalf("wait: %+v %v", w, err)
	}
	err = db.FinishTask(p.ID, "a1", TaskCompleted, "x", p.Attempts)
	var open *OpenChildrenError
	if !errors.As(err, &open) || len(open.Open) != 1 || open.Open[0].ID != moving.ID {
		t.Fatalf("refusal: %v", err)
	}
	if strings.Contains(err.Error(), b.ID) || !strings.Contains(err.Error(), "--on children") || strings.Contains(err.Error(), "task start") {
		t.Errorf("refusal: %s", err)
	}
}

// A run that ends on a reply with only backlog children left used to wait on
// them — and nothing starts a backlog child, so it waited forever and told
// nobody (review of #394, I2). It asks a person instead.
func TestReplyWithOnlyBacklogChildrenAsksAPerson(t *testing.T) {
	db := testDB(t)
	db.CreateTask(NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "P"})
	p, run := claimStart(t, db, "a1")
	later, err := db.CreateSubTask(p.ID, "a1", NewTask{Title: "follow-up later", Backlog: true, Level: "task", Body: brief})
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunCompleted, Result: "done; follow-up filed"})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != TaskBlocked || got.BlockedOn != BlockedOnHuman || !strings.Contains(got.Question, later.ID) {
		t.Fatalf("after the reply: %s on %q, question %q", got.State, got.BlockedOn, got.Question)
	}
	if !strings.Contains(got.Checkpoint, "done; follow-up filed") {
		t.Errorf("the reply is lost: %q", got.Checkpoint)
	}
	row, _ := db.GetTask(p.ID)
	if row.Question != got.Question {
		t.Errorf("question not stored: %q", row.Question)
	}
	waiting, _ := db.WaitingOnPerson(10)
	if len(waiting) != 1 || waiting[0].Task.ID != p.ID || waiting[0].Question != got.Question {
		t.Fatalf("inbox: %+v", waiting)
	}
	if woken, stalled, _ := db.WakeParents(time.Now().Add(48 * time.Hour)); len(woken)+len(stalled) != 0 {
		t.Fatalf("the sweep touched it: %v %v", woken, stalled)
	}

	// The answer puts it back; closing the follow-up then lets it finish.
	if err := db.UnblockTask(p.ID, "human", "close it"); err != nil {
		t.Fatal(err)
	}
	again := claimAs(t, db, "a1", p.ID)
	if _, err := db.CloseTask(later.ID, "a1", "not needed"); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishTask(again.ID, "a1", TaskCompleted, "done", again.Attempts); err != nil {
		t.Fatal(err)
	}
}

// A task with criteria that only replied is called back to type `task done`
// — refused while its children run, up to twenty times (review of #394, M1).
// With children still moving it waits for them instead; with progress
// written, or only backlog left, it is called back as before.
func TestReplyOnlyAdvanceWaitsOnMovingChildren(t *testing.T) {
	db := testDB(t)
	db.CreateTask(NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "story", Level: "story", Acceptance: "1. x"})
	p, run := claimStart(t, db, "a1")
	if _, err := db.CreateSubTask(p.ID, "a1", NewTask{Title: "c", AssignedTo: "a2", Body: brief}); err != nil {
		t.Fatal(err)
	}
	got, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunAdvanced, ReplyOnly: true, Result: "split"})
	if err != nil || got.State != TaskBlocked || got.BlockedOn != BlockedOnChildren {
		t.Fatalf("reply-only advance with a child running: %+v %v", got, err)
	}
	if got.Continuations != 0 {
		t.Errorf("a wait spent a continuation: %d", got.Continuations)
	}

	// Progress written: the agent asked to be called back, and is.
	db.CreateTask(NewTask{CreatedBy: "human", AssignedTo: "a3", Title: "long", Acceptance: "1. x"})
	q, run2 := claimStart(t, db, "a3")
	db.CreateSubTask(q.ID, "a3", NewTask{Title: "c", AssignedTo: "a2", Body: brief})
	if got, err := db.FinishRun(run2.ID, RunOutcome{Liveness: RunAdvanced, Checkpoint: "half way"}); err != nil || got.State != TaskSubmitted {
		t.Fatalf("advance with progress: %+v %v", got, err)
	}

	// Only backlog: called back, to start or close it.
	db.CreateTask(NewTask{CreatedBy: "human", AssignedTo: "a4", Title: "parked", Acceptance: "1. x"})
	r, run3 := claimStart(t, db, "a4")
	db.CreateSubTask(r.ID, "a4", NewTask{Title: "later", Backlog: true, Level: "task", Body: brief})
	if got, err := db.FinishRun(run3.ID, RunOutcome{Liveness: RunAdvanced, ReplyOnly: true, Result: "x"}); err != nil || got.State != TaskSubmitted {
		t.Fatalf("reply-only advance with only backlog: %+v %v", got, err)
	}
}

// A review ends when the task does, by any path — not only `task done`
// (review of #394, M2). The PR stays.
func TestStageEndsWithAnyEnd(t *testing.T) {
	db := testDB(t)
	const pr = "https://github.com/o/n/pull/1"
	review := func(id string) {
		t.Helper()
		if _, err := db.SetTaskReview(id, "x", pr); err != nil {
			t.Fatal(err)
		}
	}
	check := func(id, state string) {
		t.Helper()
		got, _ := db.GetTask(id)
		if got.State != state || got.Stage != "" || got.PRURL != pr {
			t.Errorf("%s: %s stage %q pr %q; want %s, no stage, PR kept", id, got.State, got.Stage, got.PRURL, state)
		}
	}

	failed := mustTask(t, db, NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "fail"})
	f := claimAs(t, db, "a1", failed.ID)
	review(f.ID)
	if err := db.FinishTask(f.ID, "a1", TaskFailed, "x", f.Attempts); err != nil {
		t.Fatal(err)
	}
	check(f.ID, TaskFailed)

	closed := mustTask(t, db, NewTask{CreatedBy: "human", Title: "close"})
	review(closed.ID)
	if _, err := db.CloseTask(closed.ID, "x", "duplicate"); err != nil {
		t.Fatal(err)
	}
	check(closed.ID, TaskCanceled)

	parent := mustTask(t, db, NewTask{CreatedBy: "human", Title: "tree"})
	child, _ := db.CreateSubTask(parent.ID, "x", NewTask{Title: "c", Body: brief})
	review(child.ID)
	if err := db.CancelTask(parent.ID, "human"); err != nil {
		t.Fatal(err)
	}
	check(child.ID, TaskCanceled)

	// A run that fails on its last attempt.
	last := mustTask(t, db, NewTask{CreatedBy: "human", AssignedTo: "a2", Title: "last"})
	for i := 0; ; i++ {
		l, run := claimStart(t, db, "a2")
		if i == 0 {
			review(l.ID)
		}
		got, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunFailed, Note: "boom"})
		if err != nil {
			t.Fatal(err)
		}
		if got.State == TaskFailed {
			if got.Stage != "" {
				t.Errorf("returned task keeps stage %q", got.Stage)
			}
			break
		}
		if i > 5 {
			t.Fatal("never failed")
		}
	}
	check(last.ID, TaskFailed)
}

// A parent that waits by replying, wave after wave, keeps its attempts: the
// wait is a block, and a block gives its attempt back (as a typed one does).
// Without it the third wake found it unclaimable and the reaper failed it.
func TestWaitingByReplyKeepsItsAttempts(t *testing.T) {
	db := testDB(t)
	db.CreateTask(NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "goal"})
	for wave := 1; wave <= 4; wave++ {
		parent, run := claimStart(t, db, "a1")
		if _, err := db.CreateSubTask(parent.ID, "a1", NewTask{Title: "piece", AssignedTo: "a2", Body: brief}); err != nil {
			t.Fatal(err)
		}
		got, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunCompleted, Result: "split"})
		if err != nil || got.State != TaskBlocked || got.Attempts != 0 {
			t.Fatalf("wave %d: %+v %v", wave, got, err)
		}
		c, _ := db.ClaimTask("a2")
		if err := db.FinishTask(c.ID, "a2", TaskCompleted, "ok", c.Attempts); err != nil {
			t.Fatal(err)
		}
		if woken, _, err := db.WakeParents(time.Now()); err != nil || len(woken) != 1 {
			t.Fatalf("wave %d: wake %+v %v", wave, woken, err)
		}
		if reaped, _ := db.ReapExhausted(); len(reaped) != 0 {
			t.Fatalf("wave %d: the woken parent was reaped", wave)
		}
	}

	// The same through a person: asked about its backlog, it keeps it too.
	db.CreateTask(NewTask{CreatedBy: "human", AssignedTo: "a3", Title: "ask"})
	p, run := claimStart(t, db, "a3")
	db.CreateSubTask(p.ID, "a3", NewTask{Title: "later", Backlog: true, Level: "task", Body: brief})
	if got, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunCompleted, Result: "x"}); err != nil || got.BlockedOn != BlockedOnHuman || got.Attempts != 0 {
		t.Fatalf("asked: %+v %v", got, err)
	}
}
