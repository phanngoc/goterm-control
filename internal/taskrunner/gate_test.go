package taskrunner

import (
	"context"
	"errors"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
)

type fullMachine struct{}

func (fullMachine) Acquire(ctx context.Context) (func(), error) { return nil, errors.New("full") }

// A task waits for a machine slot before it is claimed: with none to be
// had, it stays queued, unclaimed, for whichever agent gets one first.
func TestATaskIsNotClaimedWithoutAMachineSlot(t *testing.T) {
	db := testDB(t)
	created, err := db.CreateTask(coord.NewTask{CreatedBy: "a1", AssignedTo: "a2", Title: "work"})
	if err != nil {
		t.Fatal(err)
	}
	r := newRunner(db, &stubLLM{reply: "done"})
	r.cfg.Gate = fullMachine{}
	if r.claimAndStart(context.Background()) {
		t.Fatal("started a task with no machine slot")
	}
	got, err := db.GetTask(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != coord.TaskSubmitted {
		t.Fatalf("task state %q, want it still submitted", got.State)
	}
	if len(r.slots) != 0 {
		t.Fatal("the lane's own slot leaked")
	}
}
