package coord

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const brief = "Enough of a brief for whoever claims this piece to do it without asking anything."

// An epic or story waits on its children from the moment it has one: nobody
// claims it just to type `task block --on children`, and the last child to
// finish wakes it exactly as before.
func TestSplitStoryWaitsOnItsChildren(t *testing.T) {
	db := testDB(t)
	story, err := db.CreateTask(NewTask{CreatedBy: "bomclaw", AssignedTo: "a1", Title: "board", Level: "story",
		Acceptance: "1. both pieces done"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := db.CreateSubTask(story.ID, "bomclaw", NewTask{Title: "one", Level: "task", AssignedTo: "a1",
		Body: brief, Acceptance: "1. done"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetTask(story.ID)
	if got.State != TaskBlocked || got.BlockedOn != BlockedOnChildren {
		t.Fatalf("story after its first child: %s on %q, want blocked on children", got.State, got.BlockedOn)
	}
	if got.ClaimedBy != "" || got.Attempts != 0 {
		t.Fatalf("story was claimed: by %q, %d attempts", got.ClaimedBy, got.Attempts)
	}
	evs, _ := db.TaskEvents(story.ID)
	last := evs[len(evs)-1]
	if last.FromState != TaskSubmitted || last.ToState != TaskBlocked || !strings.Contains(last.Note, first.ID) {
		t.Fatalf("event: %+v", last)
	}

	// A second child leaves it where it is, with no second "blocked" event.
	second, err := db.CreateSubTask(story.ID, "bomclaw", NewTask{Title: "two", Level: "task", AssignedTo: "a1",
		Body: brief, Acceptance: "1. done"})
	if err != nil {
		t.Fatal(err)
	}
	blocked := 0
	evs, _ = db.TaskEvents(story.ID)
	for _, e := range evs {
		if e.ToState == TaskBlocked && e.FromState != TaskBlocked {
			blocked++
		}
	}
	if blocked != 1 {
		t.Fatalf("%d blocked events, want 1: %+v", blocked, evs)
	}

	// Only the children are claimable; the story never is.
	for range 2 {
		c, err := db.ClaimTask("a1")
		if err != nil {
			t.Fatal(err)
		}
		if c.ID == story.ID {
			t.Fatal("the story was claimed while it waits on its children")
		}
		if woken, _, _ := db.WakeParents(time.Now()); len(woken) != 0 {
			t.Fatalf("woken with children open: %+v", woken)
		}
		if err := db.FinishTask(c.ID, "a1", TaskCompleted, "ok", c.Attempts); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ClaimTask("a1"); !errors.Is(err, ErrNoTask) {
		t.Fatalf("claim with only the story left: %v", err)
	}

	// The last child woke it, pinned to whom it was given.
	woken, _, err := db.WakeParents(time.Now())
	if err != nil || len(woken) != 1 || woken[0].TaskID != story.ID || woken[0].AssignedTo != "a1" {
		t.Fatalf("wake: %+v %v", woken, err)
	}
	got, _ = db.GetTask(story.ID)
	if got.State != TaskSubmitted || !strings.Contains(got.Checkpoint, second.ID) {
		t.Fatalf("woken story: %s, checkpoint %q", got.State, got.Checkpoint)
	}
	s, err := db.ClaimTask("a1")
	if err != nil || s.ID != story.ID {
		t.Fatalf("claim after the wake: %+v %v", s, err)
	}
	if err := db.FinishTask(s.ID, "a1", TaskCompleted, "gathered", s.Attempts); err != nil {
		t.Fatalf("done once the children are: %v", err)
	}
}

// A backlog epic split into backlog children is waiting on them, not in the
// backlog: `task start` on it is a no-op, and its children are what is started.
func TestSplitBacklogEpicWaitsOnItsChildren(t *testing.T) {
	db := testDB(t)
	epic, _ := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "workflow", Level: "epic", Backlog: true})
	story, err := db.CreateSubTask(epic.ID, "bomclaw", NewTask{Title: "tickets", Level: "story", Backlog: true,
		Body: brief, Acceptance: "1. done"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetTask(epic.ID)
	if got.State != TaskBlocked || got.BlockedOn != BlockedOnChildren {
		t.Fatalf("epic: %s on %q", got.State, got.BlockedOn)
	}
	evs, _ := db.TaskEvents(epic.ID)
	if last := evs[len(evs)-1]; last.FromState != TaskBacklog || last.ToState != TaskBlocked {
		t.Fatalf("event: %+v", last)
	}
	if again, err := db.StartTask(epic.ID, "bomclaw"); err != nil || again.State != TaskBlocked {
		t.Fatalf("start of a split epic: %+v %v", again, err)
	}
	// The story stays in the backlog until it is split itself.
	if s, _ := db.GetTask(story.ID); s.State != TaskBacklog {
		t.Fatalf("story: %s", s.State)
	}
	if _, err := db.CreateSubTask(story.ID, "bomclaw", NewTask{Title: "piece", Level: "task", Backlog: true,
		Body: brief, Acceptance: "1. done"}); err != nil {
		t.Fatal(err)
	}
	if s, _ := db.GetTask(story.ID); s.State != TaskBlocked || s.BlockedOn != BlockedOnChildren {
		t.Fatalf("story after its split: %s on %q", s.State, s.BlockedOn)
	}
}

// Only an epic or a story that nobody holds is parked. A task, work with no
// level (everything made before levels), and a story somebody is running are
// left exactly as they were.
func TestSplitLeavesOtherParentsAlone(t *testing.T) {
	db := testDB(t)
	for _, level := range []string{"", "task"} {
		p, _ := db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "parent " + level, Level: level})
		if _, err := db.CreateSubTask(p.ID, "bomclaw", NewTask{Title: "child", Body: brief, Acceptance: "1. done"}); err != nil {
			t.Fatal(err)
		}
		if got, _ := db.GetTask(p.ID); got.State != TaskSubmitted {
			t.Errorf("level %q parent: %s, want submitted as before", level, got.State)
		}
	}

	db2 := testDB(t)
	story, _ := db2.CreateTask(NewTask{CreatedBy: "bomclaw", AssignedTo: "a1", Title: "s", Level: "story"})
	held, err := db2.ClaimTask("a1")
	if err != nil || held.ID != story.ID {
		t.Fatalf("claim: %+v %v", held, err)
	}
	if _, err := db2.CreateSubTask(story.ID, "a1", NewTask{Title: "c", Body: brief, Acceptance: "1. done"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := db2.GetTask(story.ID); got.State != TaskWorking {
		t.Fatalf("held story: %s, want working — its holder blocks it", got.State)
	}
	// …and the holder's own fenced block still lands.
	if err := db2.BlockTask(story.ID, "a1", held.Attempts, BlockedOnChildren, "waiting"); err != nil {
		t.Fatalf("holder's block: %v", err)
	}
}

// `task done` on a task whose children are still open is refused, whatever
// its level, with what is open and the ways out.
func TestDoneRefusedWhileChildrenAreOpen(t *testing.T) {
	db := testDB(t)
	db.CreateTask(NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "plain parent"})
	parent, err := db.ClaimTask("a1")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := db.CreateSubTask(parent.ID, "a1", NewTask{Title: "piece a", AssignedTo: "a2", Body: brief, Acceptance: "1. ok"})
	b, _ := db.CreateSubTask(parent.ID, "a1", NewTask{Title: "piece b", AssignedTo: "a2", Backlog: true, Body: brief, Acceptance: "1. ok"})

	err = db.FinishTask(parent.ID, "a1", TaskCompleted, "all done", parent.Attempts)
	var open *OpenChildrenError
	if !errors.As(err, &open) || len(open.Open) != 2 {
		t.Fatalf("done with two open children: %v", err)
	}
	for _, want := range []string{"còn 2 con chưa xong", a.ID, b.ID, "[backlog]", "--on children", "task start", "task close"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal lacks %q: %s", want, err)
		}
	}
	if got, _ := db.GetTask(parent.ID); got.State != TaskWorking || got.Result != "" {
		t.Fatalf("refused done changed the task: %s %q", got.State, got.Result)
	}

	// Finished children — completed, closed — do not hold it.
	ca, _ := db.ClaimTask("a2")
	if err := db.FinishTask(ca.ID, "a2", TaskCompleted, "a ok", ca.Attempts); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishTask(parent.ID, "a1", TaskCompleted, "x", parent.Attempts); !errors.As(err, &open) || len(open.Open) != 1 {
		t.Fatalf("one child left: %v", err)
	}
	if _, err := db.CloseTask(b.ID, "a1", "not needed"); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishTask(parent.ID, "a1", TaskCompleted, "all done", parent.Attempts); err != nil {
		t.Fatalf("done with every child finished: %v", err)
	}
}

// Giving up is not a claim the work is finished: fail and reject still go
// through with children open.
func TestFailIsNotHeldByOpenChildren(t *testing.T) {
	db := testDB(t)
	db.CreateTask(NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "parent"})
	parent, _ := db.ClaimTask("a1")
	if _, err := db.CreateSubTask(parent.ID, "a1", NewTask{Title: "c", Body: brief, Acceptance: "1. ok"}); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishTask(parent.ID, "a1", TaskFailed, "broke", parent.Attempts); err != nil {
		t.Fatalf("fail with a child open: %v", err)
	}
}

// A run that ends on a reply, without `task done`, does not finish a task
// whose children are open either: it waits for them, the reply kept for the
// run that gathers them.
func TestReplyDoesNotFinishAParentWithOpenChildren(t *testing.T) {
	db := testDB(t)
	db.CreateTask(NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "parent"})
	parent, run := claimStart(t, db, "a1")
	child, _ := db.CreateSubTask(parent.ID, "a1", NewTask{Title: "c", AssignedTo: "a2", Body: brief, Acceptance: "1. ok"})

	got, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunCompleted, Result: "split it in one"})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != TaskBlocked || got.BlockedOn != BlockedOnChildren || got.Result != "" {
		t.Fatalf("parent after a reply: %s on %q result %q", got.State, got.BlockedOn, got.Result)
	}
	if !strings.Contains(got.Checkpoint, "split it in one") {
		t.Errorf("the reply is lost: %q", got.Checkpoint)
	}
	runs, _ := db.TaskRuns(parent.ID)
	if runs[len(runs)-1].Liveness != RunBlocked {
		t.Errorf("run recorded as %s, want blocked", runs[len(runs)-1].Liveness)
	}

	c, _ := db.ClaimTask("a2")
	if c.ID != child.ID {
		t.Fatalf("claimed %s", c.ID)
	}
	if err := db.FinishTask(c.ID, "a2", TaskCompleted, "ok", c.Attempts); err != nil {
		t.Fatal(err)
	}
	if woken, _, _ := db.WakeParents(time.Now()); len(woken) != 1 || woken[0].TaskID != parent.ID {
		t.Fatalf("wake: %+v", woken)
	}

	// Without children, a reply still finishes it as before.
	db.CreateTask(NewTask{CreatedBy: "human", AssignedTo: "a3", Title: "alone"})
	alone, run2 := claimStart(t, db, "a3")
	if got, err := db.FinishRun(run2.ID, RunOutcome{Liveness: RunCompleted, Result: "done"}); err != nil || got.State != TaskCompleted {
		t.Fatalf("reply without children: %+v %v (task %s)", got, err, alone.ID)
	}
}

// `task review --pr` records the stage and the PR; finishing the task clears
// the stage and keeps the PR.
func TestReviewStage(t *testing.T) {
	db := testDB(t)
	ch, err := db.CreateProject("dash", "board", "bomclaw", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddRepo(ch.ID, "phanngoc/goterm-control", "", "main", "", "bomclaw", true); err != nil {
		t.Fatal(err)
	}
	db.CreateTask(NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "fix", Level: "task", ChannelID: ch.ID})
	task, run := claimStart(t, db, "a1")

	// A bare number is the CLI's: it resolves it first (here against the
	// project's primary repo, the folder having no git origin).
	if _, err := db.SetTaskReview(task.ID, "a1", "123"); err == nil {
		t.Fatal("a bare number reached the task")
	}
	link, err := db.ResolvePR(ch.ID, "", "123")
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.SetTaskReview(task.ID, "a1", link)
	if err != nil {
		t.Fatal(err)
	}
	if got.Stage != StageReview || got.PRURL != "https://github.com/phanngoc/goterm-control/pull/123" || got.State != TaskWorking {
		t.Fatalf("review: stage %q pr %q state %s", got.Stage, got.PRURL, got.State)
	}
	evs, _ := db.TaskEvents(task.ID)
	if last := evs[len(evs)-1]; last.AgentID != "a1" || !strings.Contains(last.Note, "review: https://github.com/phanngoc/goterm-control/pull/123") {
		t.Errorf("event: %+v", last)
	}

	// Ending a run while in review keeps the stage: the review is still on.
	got, err = db.FinishRun(run.ID, RunOutcome{Liveness: RunAdvanced, Checkpoint: "waiting on review"})
	if err != nil || got.Stage != StageReview {
		t.Fatalf("after an advanced run: %+v %v", got, err)
	}
	held, err := db.ClaimTask("a1")
	if err != nil || held.ID != task.ID || held.Stage != StageReview {
		t.Fatalf("claim in review: %+v %v", held, err)
	}
	if err := db.FinishTask(held.ID, "a1", TaskCompleted, "merged", held.Attempts); err != nil {
		t.Fatal(err)
	}
	got, _ = db.GetTask(task.ID)
	if got.Stage != "" || got.PRURL != "https://github.com/phanngoc/goterm-control/pull/123" {
		t.Fatalf("done: stage %q pr %q — stage cleared, PR kept", got.Stage, got.PRURL)
	}
	if _, err := db.SetTaskReview(task.ID, "a1", "https://github.com/phanngoc/goterm-control/pull/124"); err == nil {
		t.Fatal("review of a finished task was accepted")
	}
}

// A run that completes on a reply clears the stage too.
func TestReplyCompletionClearsReview(t *testing.T) {
	db := testDB(t)
	db.CreateTask(NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "fix"})
	task, run := claimStart(t, db, "a1")
	if _, err := db.SetTaskReview(task.ID, "a1", "https://github.com/o/n/pull/9"); err != nil {
		t.Fatal(err)
	}
	got, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunCompleted, Result: "done"})
	if err != nil || got.State != TaskCompleted || got.Stage != "" {
		t.Fatalf("reply completion: %+v %v", got, err)
	}
	if row, _ := db.GetTask(task.ID); row.Stage != "" || row.PRURL != "https://github.com/o/n/pull/9" {
		t.Fatalf("row: stage %q pr %q", row.Stage, row.PRURL)
	}
}

// A PR is kept as one link, whatever it was given as: a number takes its
// repo from the folder's git origin, else the project's primary repo, else it
// is refused — never stored as "#N".
func TestResolvePR(t *testing.T) {
	db := testDB(t)
	ch, _ := db.CreateProject("dash", "board", "bomclaw", t.TempDir(), nil)
	if _, err := db.AddRepo(ch.ID, "phanngoc/goterm-control", "", "", "", "bomclaw", true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddRepo(ch.ID, "phanngoc/goterm-docs", "", "", "", "bomclaw", false); err != nil {
		t.Fatal(err)
	}
	bare, _ := db.CreateProject("bare", "no repo", "bomclaw", t.TempDir(), nil)
	for _, c := range []struct{ ch, origin, in, want string }{
		{ch.ID, "phanngoc/goterm-docs", "5", "https://github.com/phanngoc/goterm-docs/pull/5"}, // a project repo: it
		{ch.ID, "", "123", "https://github.com/phanngoc/goterm-control/pull/123"},
		{ch.ID, "", " #7 ", "https://github.com/phanngoc/goterm-control/pull/7"},
		// The folder's origin picks among the project's repos, and only
		// decides alone for a task with none: a run's folder sits in
		// goterm-shared, which is nobody's PR repo.
		{ch.ID, "me/fork", "7", "https://github.com/phanngoc/goterm-control/pull/7"},
		{ch.ID, "PhanNgoc/goterm-control", "6", "https://github.com/phanngoc/goterm-control/pull/6"},
		{bare.ID, "me/fork", "8", "https://github.com/me/fork/pull/8"},
		{"", "me/fork", "#9", "https://github.com/me/fork/pull/9"},
		{ch.ID, "", "other/repo#5", "https://github.com/other/repo/pull/5"},
		{ch.ID, "", "https://github.com/x/y/pull/1", "https://github.com/x/y/pull/1"},
		{ch.ID, "", "https://www.github.com/x/y/pull/1/files?w=1#r2", "https://github.com/x/y/pull/1"},
	} {
		if got, err := db.ResolvePR(c.ch, c.origin, c.in); err != nil || got != c.want {
			t.Errorf("ResolvePR(%q, origin %q) = %q, %v; want %q", c.in, c.origin, got, err, c.want)
		}
	}
	for _, c := range []struct{ ch, in string }{
		{bare.ID, "123"}, {"", "42"}, // no repo to say which
		{ch.ID, ""}, {ch.ID, "abc"}, {ch.ID, "0"}, {ch.ID, "-3"}, {ch.ID, "+12"}, {ch.ID, "0012"},
		{ch.ID, "o/n/x#4"}, {ch.ID, "o/n#"}, {ch.ID, "##12"}, {ch.ID, "not a repo#3"},
		{ch.ID, "ftp://x/y"}, {ch.ID, "javascript://x"}, {ch.ID, "https://evil.example/phish"},
		{ch.ID, "http://github.com/o/n/pull/1"}, {ch.ID, "https://github.com/o/n/pull/1 x"},
		{ch.ID, "https://github.com/o/n/pull/1\nX"}, {ch.ID, "https://u:p@github.com/o/n/pull/1"},
		{ch.ID, "https://github.com:8443/o/n/pull/1"}, {ch.ID, "https://github.com/o/n/issues/1"},
		{ch.ID, "https://github.com.evil.example/o/n/pull/1"}, {ch.ID, strings.Repeat("9", 600)},
		{ch.ID, "https://github.com/../x/pull/1"}, {ch.ID, "https://github.com/o/./pull/1"}, {ch.ID, "../x#1"},
	} {
		if got, err := db.ResolvePR(c.ch, "", c.in); err == nil {
			t.Errorf("ResolvePR(%q) = %q, want refused", c.in, got)
		}
	}
}

// Taking a task out of review keeps the PR and the task where it was.
func TestClearReview(t *testing.T) {
	db := testDB(t)
	task, _ := db.CreateTask(NewTask{CreatedBy: "human", Title: "fix"})
	if _, err := db.SetTaskReview(task.ID, "human", "https://github.com/o/n/pull/3"); err != nil {
		t.Fatal(err)
	}
	got, err := db.ClearTaskReview(task.ID, "human")
	if err != nil || got.Stage != "" || got.PRURL != "https://github.com/o/n/pull/3" || got.State != TaskSubmitted {
		t.Fatalf("clear: %+v %v", got, err)
	}
	if _, err := db.ClearTaskReview(task.ID, "human"); err != nil {
		t.Fatalf("clearing twice: %v", err)
	}
}

// A room turn's record ends with its turn, as before, even if the turn split
// work off it: refusing it would leave it "working" under a day-long lease.
func TestATurnRecordClosesWithItsTurn(t *testing.T) {
	db := testDB(t)
	turn := openTurn(t, db, "bomclaw")
	if _, err := db.CreateSubTask(turn.ID, "bomclaw", NewTask{Title: "c", Body: brief, Acceptance: "1. ok"}); err != nil {
		t.Fatal(err)
	}
	if err := db.CloseMentionTask(turn.ID, "bomclaw", true, "answered"); err != nil {
		t.Fatalf("closing a turn with a child open: %v", err)
	}
	if got, _ := db.GetTask(turn.ID); got.State != TaskCompleted {
		t.Fatalf("turn record: %s", got.State)
	}
}

// A parent gathers as many waves as it needs. Blocking is not a failed
// attempt: before, each wave spent one of three, and the third wake found a
// task nothing could claim — ReapExhausted failed it as stranded the moment
// its children were done (t_78004e4d, 2026-09-26). The same for a task that
// asks a person on its last attempt.
func TestBlockingDoesNotSpendAnAttempt(t *testing.T) {
	db := testDB(t)
	db.CreateTask(NewTask{CreatedBy: "human", AssignedTo: "a1", Title: "goal"})
	for wave := 1; wave <= 4; wave++ {
		parent, run := claimStart(t, db, "a1")
		if _, err := db.CreateSubTask(parent.ID, "a1", NewTask{Title: "piece", AssignedTo: "a2", Body: brief, Acceptance: "1. ok"}); err != nil {
			t.Fatal(err)
		}
		if err := db.BlockTask(parent.ID, "a1", parent.Attempts, BlockedOnChildren, "wave"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunBlocked, BlockedOn: BlockedOnChildren}); err != nil {
			t.Fatal(err)
		}
		c, _ := db.ClaimTask("a2")
		if err := db.FinishTask(c.ID, "a2", TaskCompleted, "ok", c.Attempts); err != nil {
			t.Fatal(err)
		}
		if woken, _, err := db.WakeParents(time.Now()); err != nil || len(woken) != 1 {
			t.Fatalf("wave %d: wake %+v %v", wave, woken, err)
		}
		if reaped, _ := db.ReapExhausted(); len(reaped) != 0 {
			t.Fatalf("wave %d: the woken parent was reaped as stranded", wave)
		}
	}

	// Asking a person on the last attempt: the answer finds it claimable.
	db.CreateTask(NewTask{CreatedBy: "human", AssignedTo: "a3", Title: "ask"})
	var task *Task
	for i := 0; i < 3; i++ {
		var run *TaskRun
		task, run = claimStart(t, db, "a3")
		if i < 2 { // two failed runs first
			if _, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunFailed, Note: "boom"}); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := db.BlockTaskAsking(task.ID, "a3", task.Attempts, BlockedOnHuman, "", "which one?"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunBlocked, BlockedOn: BlockedOnHuman}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.UnblockTask(task.ID, "human", "the first"); err != nil {
		t.Fatal(err)
	}
	if reaped, _ := db.ReapExhausted(); len(reaped) != 0 {
		t.Fatal("the answered task was reaped as stranded")
	}
	if c, err := db.ClaimTask("a3"); err != nil || c.ID != task.ID {
		t.Fatalf("claim after the answer: %+v %v", c, err)
	}
}
