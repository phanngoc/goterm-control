package taskrunner

import (
	"context"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/session"
)

// A run that leaves a CI wait behind is parked, not done: it neither reports
// "waiting for CI" as its result nor is called back at once. The outcome puts
// it back on the same CLI session.
func TestARunThatWaitsForCIIsParkedAndResumed(t *testing.T) {
	db := testDB(t)
	task, err := db.CreateTask(coord.NewTask{CreatedBy: "a1", AssignedTo: "a2", Title: "ship it"})
	if err != nil {
		t.Fatal(err)
	}
	llm := &stubLLM{reply: "PR o/r#7 mở, chờ CI"}
	llm.hook = func(context.Context, *session.Session, chat.StreamCallbacks) {
		if _, err := db.AddCIWait(coord.CIWait{AgentID: "a2", Repo: "o/r", PR: 7, SHA: "abc", TaskID: task.ID}); err != nil {
			t.Error(err)
		}
	}
	r := newRunner(db, llm)
	if !r.claimAndRun(context.Background()) {
		t.Fatal("nothing ran")
	}
	if !strings.Contains(llm.seen()[0], coord.CIWaitRule) {
		t.Error("the run was not told to leave CI to the watcher")
	}
	got, _ := db.GetTask(task.ID)
	if got.State != coord.TaskBlocked || got.BlockedOn != coord.BlockedOnCI || got.Checkpoint != "PR o/r#7 mở, chờ CI" {
		t.Fatalf("task = %s on %q, checkpoint %q", got.State, got.BlockedOn, got.Checkpoint)
	}
	if r.claimAndRun(context.Background()) {
		t.Fatal("it ran again while CI was going")
	}

	if ok, err := db.WakeTaskOnCI(task.ID, "[ci] CI đỏ: TestX"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	waits, _ := db.TaskCIWaits(task.ID)
	_, _ = db.MoveCIWait(waits[0].ID, coord.CIWaiting, coord.CIDone, "")
	llm.hook, llm.reply = nil, "đã sửa TestX"
	if !r.claimAndRun(context.Background()) {
		t.Fatal("the outcome did not bring it back")
	}
	if s := llm.seenSessions(); s[1] != "stub-session" {
		t.Errorf("resumed %q, want the session that waited", s[1])
	}
	if !strings.Contains(llm.seen()[1], "CI đỏ: TestX") {
		t.Error("the run was not told what came of it")
	}
	if got, _ = db.GetTask(task.ID); got.State != coord.TaskCompleted {
		t.Errorf("task = %s", got.State)
	}
}

// `task done` with a wait still open is the agent's word: the task is done,
// and the outcome comes as a follow-up.
func TestARunThatFinishedItsTaskIsNotParked(t *testing.T) {
	db := testDB(t)
	task, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", AssignedTo: "a2", Title: "ship it"})
	r := newRunner(db, &stubLLM{})
	if _, err := db.AddCIWait(coord.CIWait{AgentID: "a2", Repo: "o/r", PR: 7, SHA: "abc", TaskID: task.ID}); err != nil {
		t.Fatal(err)
	}
	done := coord.RunOutcome{Liveness: coord.RunCompleted, Result: "xong"}
	task.State = coord.TaskCompleted
	if got := r.parkOnCI(task, done, "xong"); got.Liveness != coord.RunCompleted {
		t.Errorf("parked a finished task: %+v", got)
	}
}
