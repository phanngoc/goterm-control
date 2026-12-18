package taskrunner

import (
	"context"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/session"
)

// Pausing the queue stops a run in flight within a poll and hands its task
// back to the queue with the attempt refunded; nothing more is claimed until
// the pause is lifted.
func TestPauseHandsTheRunInFlightBackToTheQueue(t *testing.T) {
	old := steerPoll
	steerPoll = 20 * time.Millisecond
	t.Cleanup(func() { steerPoll = old })

	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", AssignedTo: "a2", Title: "long job"})
	llm := &stubLLM{reply: "đang làm…", delay: 3 * time.Second}
	llm.hook = func(ctx context.Context, sess *session.Session, cb chat.StreamCallbacks) {
		go func() {
			time.Sleep(50 * time.Millisecond)
			_, _ = db.SetTasksPaused(true, "ngoc")
		}()
	}
	r := newRunner(db, llm)
	start := time.Now()
	if !r.claimAndRun(context.Background()) {
		t.Fatal("no work")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the pause did not stop the run")
	}
	task, _ := db.GetTask(created.ID)
	if task.State != coord.TaskSubmitted || task.Attempts != 0 {
		t.Fatalf("after pause: %s, attempts %d — want queued with the attempt back", task.State, task.Attempts)
	}
	if r.claimAndRun(context.Background()) {
		t.Fatal("claimed work while paused")
	}

	db.SetTasksPaused(false, "ngoc")
	llm.mu.Lock()
	llm.delay, llm.hook = 0, nil
	llm.mu.Unlock()
	if !r.claimAndRun(context.Background()) {
		t.Fatal("the queue did not carry on after unpause")
	}
}
