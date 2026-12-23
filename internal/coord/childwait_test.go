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
// written, or no children, it is called back as before.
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

	// Only backlog: a person is asked (TestReplyOnlyWithTheBacklogAsks).
	db.CreateTask(NewTask{CreatedBy: "human", AssignedTo: "a4", Title: "parked", Acceptance: "1. x"})
	r, run3 := claimStart(t, db, "a4")
	db.CreateSubTask(r.ID, "a4", NewTask{Title: "later", Backlog: true, Level: "task", Body: brief})
	if got, err := db.FinishRun(run3.ID, RunOutcome{Liveness: RunAdvanced, ReplyOnly: true, Result: "x"}); err != nil || got.BlockedOn != BlockedOnHuman {
		t.Fatalf("reply-only advance with only backlog: %+v %v", got, err)
	}

	// No children at all: called back to type `task done`, as before.
	db.CreateTask(NewTask{CreatedBy: "human", AssignedTo: "a5", Title: "alone", Acceptance: "1. x"})
	_, run4 := claimStart(t, db, "a5")
	if got, err := db.FinishRun(run4.ID, RunOutcome{Liveness: RunAdvanced, ReplyOnly: true, Result: "x"}); err != nil || got.State != TaskSubmitted {
		t.Fatalf("reply-only advance alone: %+v %v", got, err)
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

// A child queued --after a ticket in the backlog does not move by itself
// either, and a parent whose children only wait on the backlog asks a person
// rather than wait silently (review of #394 round 2, m1).
func TestQueuedBehindTheBacklogIsParked(t *testing.T) {
	db := testDB(t)
	parent := mustTask(t, db, NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "P"})
	p := claimAs(t, db, "a1", parent.ID)
	b, _ := db.CreateSubTask(p.ID, "a1", NewTask{Title: "B", AssignedTo: "a2", Body: brief, Backlog: true})
	c, err := db.CreateSubTask(p.ID, "a1", NewTask{Title: "C", AssignedTo: "a2", Body: brief, After: []string{b.ID}})
	if err != nil {
		t.Fatal(err)
	}
	// And one --after C: the chain reaches the backlog too.
	d, _ := db.CreateSubTask(p.ID, "a1", NewTask{Title: "D", AssignedTo: "a2", Body: brief, After: []string{c.ID}})
	w, err := db.WaitOnChildren(p.ID)
	if err != nil || len(w.Moving) != 0 || len(w.Backlog) != 1 || len(w.Parked) != 2 || !w.Stuck() {
		t.Fatalf("wait: moving %d backlog %d parked %d, %v", len(w.Moving), len(w.Backlog), len(w.Parked), err)
	}
	err = db.FinishTask(p.ID, "a1", TaskCompleted, "x", p.Attempts)
	if err == nil || strings.Contains(err.Error(), "--on children") || !strings.Contains(err.Error(), "task start") {
		t.Fatalf("refusal: %v", err)
	}

	run, _ := db.StartRun(p.ID, "a1", p.Attempts, "")
	got, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunCompleted, Result: "my part is done"})
	if err != nil || got.State != TaskBlocked || got.BlockedOn != BlockedOnHuman {
		t.Fatalf("reply: %+v %v", got, err)
	}
	for _, id := range []string{b.ID, c.ID, d.ID} {
		if !strings.Contains(got.Question, id) {
			t.Errorf("question lacks %s: %q", id, got.Question)
		}
	}
	if !strings.HasPrefix(got.Question, BacklogQuestionPrefix) {
		t.Errorf("question: %q", got.Question)
	}
}

// One level down: a child story parked on its own backlog child moves no more
// than that child does.
func TestAStoryWaitingOnTheBacklogIsParked(t *testing.T) {
	db := testDB(t)
	parent := mustTask(t, db, NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "P"})
	p := claimAs(t, db, "a1", parent.ID)
	s, _ := db.CreateSubTask(p.ID, "a1", NewTask{Title: "S", Level: "story", AssignedTo: "a2", Body: brief, Acceptance: "1. x"})
	if _, err := db.CreateSubTask(s.ID, "a2", NewTask{Title: "T", AssignedTo: "a2", Body: brief, Backlog: true}); err != nil {
		t.Fatal(err)
	}
	if st, _ := db.GetTask(s.ID); st.State != TaskBlocked || st.BlockedOn != BlockedOnChildren {
		t.Fatalf("story: %s/%s", st.State, st.BlockedOn)
	}
	if w, _ := db.WaitOnChildren(p.ID); len(w.Parked) != 1 || !w.Stuck() {
		t.Fatalf("wait: %+v", w)
	}
	run, _ := db.StartRun(p.ID, "a1", p.Attempts, "")
	if got, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunCompleted, Result: "handed to the story"}); err != nil || got.BlockedOn != BlockedOnHuman {
		t.Fatalf("reply: %+v %v", got, err)
	}

	// With a child of the story that does move, the story moves.
	if _, err := db.CreateSubTask(s.ID, "a2", NewTask{Title: "U", AssignedTo: "a2", Body: brief}); err != nil {
		t.Fatal(err)
	}
	if w, _ := db.WaitOnChildren(p.ID); len(w.Moving) != 1 || w.Stuck() {
		t.Fatalf("wait with a moving grandchild: %+v", w)
	}
}

// A task with criteria that replies with only the backlog holding it is asked
// about it at once, as a plain reply is — not called back twenty times to be
// refused `task done` and failed (round 2, m2).
func TestReplyOnlyWithTheBacklogAsks(t *testing.T) {
	db := testDB(t)
	story := mustTask(t, db, NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "S", Level: "story", Acceptance: "1. x"})
	s := claimAs(t, db, "a1", story.ID)
	t1, _ := db.CreateSubTask(s.ID, "a1", NewTask{Title: "T1", AssignedTo: "a2", Body: brief, Backlog: true})
	run, _ := db.StartRun(s.ID, "a1", s.Attempts, "")
	got, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunAdvanced, ReplyOnly: true, Result: "planned; tickets in backlog"})
	if err != nil || got.State != TaskBlocked || got.BlockedOn != BlockedOnHuman || !strings.Contains(got.Question, t1.ID) {
		t.Fatalf("reply-only with only backlog: %+v %v", got, err)
	}
	if got.Continuations != 0 || got.Attempts != 0 {
		t.Errorf("asking spent a continuation or an attempt: %d %d", got.Continuations, got.Attempts)
	}
}

// Asked about its backlog, the person starts (or closes) the ticket on the
// board instead of answering: that is the answer. The parent goes back to
// waiting on its children, question gone, and is woken when they finish
// (round 2, m3).
func TestStartingTheBacklogAnswersTheQuestion(t *testing.T) {
	db := testDB(t)
	parent := mustTask(t, db, NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "P"})
	p := claimAs(t, db, "a1", parent.ID)
	b, _ := db.CreateSubTask(p.ID, "a1", NewTask{Title: "B", AssignedTo: "a2", Body: brief, Backlog: true})
	run, _ := db.StartRun(p.ID, "a1", p.Attempts, "")
	if got, _ := db.FinishRun(run.ID, RunOutcome{Liveness: RunCompleted, Result: "mine done"}); got.BlockedOn != BlockedOnHuman {
		t.Fatalf("not asked: %+v", got)
	}
	if _, err := db.StartTask(b.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetTask(p.ID)
	if got.State != TaskBlocked || got.BlockedOn != BlockedOnChildren || got.Question != "" {
		t.Fatalf("after the start: %s/%s q=%q", got.State, got.BlockedOn, got.Question)
	}
	if waiting, _ := db.WaitingOnPerson(10); len(waiting) != 0 {
		t.Errorf("still in the inbox: %+v", waiting)
	}
	bc := claimAs(t, db, "a2", b.ID)
	if err := db.FinishTask(bc.ID, "a2", TaskCompleted, "ok", bc.Attempts); err != nil {
		t.Fatal(err)
	}
	if woken, _, _ := db.WakeParents(time.Now()); len(woken) != 1 || woken[0].TaskID != p.ID {
		t.Fatalf("wake: %+v", woken)
	}

	// Closing it answers too — and two levels up, through a parked story.
	top := mustTask(t, db, NewTask{CreatedBy: "human", AssignedTo: "a3", Title: "Top"})
	tp := claimAs(t, db, "a3", top.ID)
	s, _ := db.CreateSubTask(tp.ID, "a3", NewTask{Title: "S", Level: "story", AssignedTo: "a4", Body: brief, Acceptance: "1. x"})
	x, _ := db.CreateSubTask(s.ID, "a4", NewTask{Title: "X", AssignedTo: "a4", Body: brief, Backlog: true})
	run2, _ := db.StartRun(tp.ID, "a3", tp.Attempts, "")
	if got, _ := db.FinishRun(run2.ID, RunOutcome{Liveness: RunCompleted, Result: "to the story"}); got.BlockedOn != BlockedOnHuman {
		t.Fatalf("top not asked: %+v", got)
	}
	if _, err := db.CloseTask(x.ID, "owner", "not needed"); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.GetTask(tp.ID); got.BlockedOn != BlockedOnChildren || got.Question != "" {
		t.Fatalf("top after the close: %s/%s q=%q", got.State, got.BlockedOn, got.Question)
	}

	// A question that is not about the backlog is left alone.
	other := mustTask(t, db, NewTask{CreatedBy: "human", AssignedTo: "a5", Title: "Other"})
	o := claimAs(t, db, "a5", other.ID)
	y, _ := db.CreateSubTask(o.ID, "a5", NewTask{Title: "Y", AssignedTo: "a5", Body: brief, Backlog: true})
	if err := db.BlockTaskAsking(o.ID, "a5", o.Attempts, BlockedOnHuman, "", "which colour?"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.StartTask(y.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.GetTask(o.ID); got.BlockedOn != BlockedOnHuman || got.Question != "which colour?" {
		t.Fatalf("an unrelated question was cleared: %s q=%q", got.BlockedOn, got.Question)
	}
}

// finishChildAs claims id for agent and completes it.
func finishChildAs(t *testing.T, db *DB, agent, id string) {
	t.Helper()
	c := claimAs(t, db, agent, id)
	if err := db.FinishTask(c.ID, agent, TaskCompleted, "ok", c.Attempts); err != nil {
		t.Fatal(err)
	}
}

// A parent that began waiting on a child that moved, beside one in the
// backlog, is left waiting on the backlog alone once the first finishes. The
// sweep asks a person then — once — instead of leaving it silent (review of
// #394 round 3, I1). The story path (reply-only, criteria) the same way.
func TestTheSweepAsksWhenOnlyTheBacklogIsLeft(t *testing.T) {
	for _, c := range []struct {
		name string
		task NewTask
		out  RunOutcome
	}{
		{"plain reply", NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "P"},
			RunOutcome{Liveness: RunCompleted, Result: "my part"}},
		{"story reply-only", NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "S", Level: "story", Acceptance: "1. x"},
			RunOutcome{Liveness: RunAdvanced, ReplyOnly: true, Result: "wave 1 split"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := testDB(t)
			parent := mustTask(t, db, c.task)
			p := claimAs(t, db, "a1", parent.ID)
			t1, _ := db.CreateSubTask(p.ID, "a1", NewTask{Title: "T1", AssignedTo: "a2", Body: brief})
			t2, _ := db.CreateSubTask(p.ID, "a1", NewTask{Title: "T2", AssignedTo: "a2", Body: brief, Backlog: true})
			run, _ := db.StartRun(p.ID, "a1", p.Attempts, "")
			if got, err := db.FinishRun(run.ID, c.out); err != nil || got.BlockedOn != BlockedOnChildren {
				t.Fatalf("after the reply: %+v %v", got, err)
			}
			// Nothing has finished yet: nobody is asked.
			if woken, stalled, _ := db.WakeParents(time.Now()); len(woken)+len(stalled) != 0 {
				t.Fatalf("asked before anything finished: %v %v", woken, stalled)
			}
			finishChildAs(t, db, "a2", t1.ID)
			woken, stalled, err := db.WakeParents(time.Now())
			if err != nil || len(woken) != 0 || len(stalled) != 1 || stalled[0].ID != p.ID {
				t.Fatalf("sweep: woken %v stalled %v, %v", woken, stalled, err)
			}
			if q := stalled[0].Question; !strings.HasPrefix(q, BacklogQuestionPrefix) || !strings.Contains(q, t2.ID) {
				t.Errorf("question: %q", q)
			}
			got, _ := db.GetTask(p.ID)
			if got.State != TaskBlocked || got.BlockedOn != BlockedOnHuman || got.Question != stalled[0].Question {
				t.Fatalf("row: %s/%s q=%q", got.State, got.BlockedOn, got.Question)
			}
			// Once.
			if _, stalled, _ := db.WakeParents(time.Now().Add(time.Hour)); len(stalled) != 0 {
				t.Fatalf("asked twice: %v", stalled)
			}
			// Starting T2 on the board answers it, and its finish wakes P.
			if _, err := db.StartTask(t2.ID, "owner"); err != nil {
				t.Fatal(err)
			}
			if got, _ := db.GetTask(p.ID); got.BlockedOn != BlockedOnChildren || got.Question != "" {
				t.Fatalf("after the start: %s q=%q", got.BlockedOn, got.Question)
			}
			finishChildAs(t, db, "a2", t2.ID)
			if woken, _, _ := db.WakeParents(time.Now()); len(woken) != 1 || woken[0].TaskID != p.ID {
				t.Fatalf("wake: %v", woken)
			}
		})
	}
}

// A story parked on the backlog it was just given is a tree being built: the
// sweep leaves it alone, however long it waits, until a child of it finishes.
func TestTheSweepLeavesAFreshlyParkedStoryAlone(t *testing.T) {
	db := testDB(t)
	story := mustTask(t, db, NewTask{CreatedBy: "bomclaw", Title: "S", Level: "story", Acceptance: "1. x"})
	if _, err := db.CreateSubTask(story.ID, "bomclaw", NewTask{Title: "T1", Body: brief, Backlog: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateSubTask(story.ID, "bomclaw", NewTask{Title: "T2", Body: brief, Backlog: true}); err != nil {
		t.Fatal(err)
	}
	if woken, stalled, _ := db.WakeParents(time.Now().Add(30 * 24 * time.Hour)); len(woken)+len(stalled) != 0 {
		t.Fatalf("a story being built was woken or asked: %v %v", woken, stalled)
	}
	if got, _ := db.GetTask(story.ID); got.BlockedOn != BlockedOnChildren || got.Question != "" {
		t.Fatalf("story: %s q=%q", got.BlockedOn, got.Question)
	}
}

// A parent waiting on a story that waits on the backlog is one question, not
// two: the story is the one asked (deepest first), and its parent then sees a
// child asked about the same ticket, not a stuck tree of its own. Built in the
// order task-flow builds it (review of #394 82477e3, M1).
func TestTheSweepAsksOnceAboutABacklogTicketDeepInTheTree(t *testing.T) {
	db := testDB(t)
	parent := mustTask(t, db, NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "P"})
	p := claimAs(t, db, "a1", parent.ID)
	x, _ := db.CreateSubTask(p.ID, "a1", NewTask{Title: "X", AssignedTo: "a2", Body: brief})
	s, _ := db.CreateSubTask(p.ID, "a1", NewTask{Title: "S", AssignedTo: "a3", Body: brief, Level: "story", Acceptance: "1. x"})
	run, _ := db.StartRun(p.ID, "a1", p.Attempts, "")
	if got, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunCompleted, Result: "my part"}); err != nil || got.BlockedOn != BlockedOnChildren {
		t.Fatalf("reply: %+v %v", got, err)
	}
	time.Sleep(2 * time.Millisecond)
	sc := claimAs(t, db, "a3", s.ID)
	t1, _ := db.CreateSubTask(sc.ID, "a3", NewTask{Title: "T1", AssignedTo: "a4", Body: brief})
	t2, _ := db.CreateSubTask(sc.ID, "a3", NewTask{Title: "T2", AssignedTo: "a4", Body: brief, Backlog: true})
	srun, _ := db.StartRun(sc.ID, "a3", sc.Attempts, "")
	if got, err := db.FinishRun(srun.ID, RunOutcome{Liveness: RunAdvanced, ReplyOnly: true, Result: "wave 1"}); err != nil || got.BlockedOn != BlockedOnChildren {
		t.Fatalf("story reply: %+v %v", got, err)
	}
	finishChildAs(t, db, "a2", x.ID)
	if _, stalled, err := db.WakeParents(time.Now()); err != nil || len(stalled) != 0 {
		t.Fatalf("after X: stalled %v, %v", stalled, err)
	}
	finishChildAs(t, db, "a4", t1.ID)
	_, stalled, err := db.WakeParents(time.Now())
	if err != nil || len(stalled) != 1 || stalled[0].ID != s.ID {
		t.Fatalf("after T1: want only the story asked, got %v, %v", stalled, err)
	}
	if !strings.Contains(stalled[0].Question, t2.ID) {
		t.Errorf("question: %q", stalled[0].Question)
	}
	if got, _ := db.GetTask(p.ID); got.BlockedOn != BlockedOnChildren || got.Question != "" {
		t.Fatalf("parent asked too: %s q=%q", got.BlockedOn, got.Question)
	}
	if _, stalled, _ := db.WakeParents(time.Now().Add(time.Hour)); len(stalled) != 0 {
		t.Fatalf("asked again: %v", stalled)
	}
}

// Closing a backlog ticket of a story being built is the builder tidying up,
// not a child that moved: nobody is asked (review of #394 82477e3, M2). And a
// child that finished before the parent began this wait does not count
// either (n1).
func TestTheSweepIgnoresWhatDidNotMoveDuringTheWait(t *testing.T) {
	t.Run("a backlog child closed", func(t *testing.T) {
		db := testDB(t)
		story := mustTask(t, db, NewTask{CreatedBy: "bomclaw", Title: "S", Level: "story", Acceptance: "1. x"})
		dup, _ := db.CreateSubTask(story.ID, "bomclaw", NewTask{Title: "T1 (dup)", Body: brief, Backlog: true})
		if _, err := db.CreateSubTask(story.ID, "bomclaw", NewTask{Title: "T2", Body: brief, Backlog: true}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
		if err := db.CancelTask(dup.ID, "bomclaw"); err != nil {
			t.Fatal(err)
		}
		if woken, stalled, _ := db.WakeParents(time.Now()); len(woken)+len(stalled) != 0 {
			t.Fatalf("asked while the tree is built: %v %v", woken, stalled)
		}
		if got, _ := db.GetTask(story.ID); got.BlockedOn != BlockedOnChildren || got.Question != "" {
			t.Fatalf("story: %s q=%q", got.BlockedOn, got.Question)
		}
	})
	t.Run("a child finished before this wait", func(t *testing.T) {
		db := testDB(t)
		parent := mustTask(t, db, NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "P"})
		p := claimAs(t, db, "a1", parent.ID)
		t0, _ := db.CreateSubTask(p.ID, "a1", NewTask{Title: "T0", AssignedTo: "a2", Body: brief})
		if err := db.BlockTask(p.ID, "a1", p.Attempts, BlockedOnChildren, "wave 1"); err != nil {
			t.Fatal(err)
		}
		finishChildAs(t, db, "a2", t0.ID)
		if woken, _, _ := db.WakeParents(time.Now()); len(woken) != 1 {
			t.Fatalf("wave 1 wake: %v", woken)
		}
		p = claimAs(t, db, "a1", parent.ID)
		if _, err := db.CreateSubTask(p.ID, "a1", NewTask{Title: "T2", AssignedTo: "a2", Body: brief, Backlog: true}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
		if err := db.BlockTask(p.ID, "a1", p.Attempts, BlockedOnChildren, "wave 2"); err != nil {
			t.Fatal(err)
		}
		if _, stalled, _ := db.WakeParents(time.Now()); len(stalled) != 0 {
			t.Fatalf("T0 finished in wave 1, yet wave 2 was asked: %v", stalled)
		}
	})
}
