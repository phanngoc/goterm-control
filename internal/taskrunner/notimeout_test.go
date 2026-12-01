package taskrunner

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

// With no run cap (the default since 2026-12-01) a run that takes longer than
// the old 15-minute cap would have is NOT cut off: it finishes its work.
func TestRunWithoutCapIsNotCutOff(t *testing.T) {
	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", Title: "Render a long film"})

	llm := &stubLLM{reply: "film rendered", delay: 400 * time.Millisecond}
	r := New(db, llm, nil, Config{AgentID: "a2", Model: "m", Interval: 10 * time.Millisecond})
	if r.cfg.Timeout != 0 {
		t.Fatalf("default run cap = %s, want none", r.cfg.Timeout)
	}

	r.claimAndRun(context.Background())

	runs, _ := db.TaskRuns(created.ID)
	if len(runs) != 1 || runs[0].Liveness == coord.RunTimedOut {
		t.Fatalf("ledger = %+v, want one run that did not time out", runs)
	}
	task, _ := db.GetTask(created.ID)
	if task.State != coord.TaskCompleted {
		t.Fatalf("state = %s, want completed", task.State)
	}
}

func TestPromptWithoutCapPromisesNoDeadline(t *testing.T) {
	p := taskPrompt(&coord.Task{ID: "t_real", Title: "x"}, 0, false, nil, nil, nil, "", "", false)
	if strings.Contains(p, "minutes for this run") {
		t.Fatalf("prompt still announces a time budget:\n%s", p)
	}
	if !strings.Contains(p, "no time limit") || strings.Contains(p, "%!") {
		t.Fatalf("prompt does not say the run is unlimited (or is malformed):\n%s", p)
	}
}
