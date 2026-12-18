package taskrunner

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

// A ticket made --after another is rung the moment that one completes here,
// not at its agent's next poll — even when it belongs to a different agent.
func TestCompletedTaskRingsTheTicketAfterIt(t *testing.T) {
	db := testDB(t)
	a, _ := db.CreateTask(coord.NewTask{CreatedBy: "human", Title: "A", AssignedTo: "a2"})
	b, err := db.CreateTask(coord.NewTask{CreatedBy: "human", Title: "B", AssignedTo: "a3", After: []string{a.ID}})
	if err != nil {
		t.Fatal(err)
	}
	// Unrelated: waits on something else and must not be rung.
	other, _ := db.CreateTask(coord.NewTask{CreatedBy: "human", Title: "other", AssignedTo: "nobody"})
	if _, err := db.CreateTask(coord.NewTask{CreatedBy: "human", Title: "C", AssignedTo: "a3", After: []string{other.ID}}); err != nil {
		t.Fatal(err)
	}

	var woke []coord.WokenParent
	var mu sync.Mutex
	r := newRunner(db, &stubLLM{reply: "A done."})
	r.SetWakeListener(func(w coord.WokenParent) { mu.Lock(); woke = append(woke, w); mu.Unlock() })

	if !r.claimAndRun(context.Background()) {
		t.Fatal("A not claimed")
	}
	if got, _ := db.GetTask(a.ID); got.State != coord.TaskCompleted {
		t.Fatalf("A: %s", got.State)
	}
	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(woke) == 1 && woke[0].TaskID == b.ID && woke[0].AssignedTo == "a3"
	}, func() string {
		mu.Lock()
		defer mu.Unlock()
		return fmt.Sprintf("wake listener: %+v", woke)
	})
	if c, err := db.ClaimTask("a3"); err != nil || c.ID != b.ID {
		t.Fatalf("a3 claim after A completed: %+v, %v", c, err)
	}
}
