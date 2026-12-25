package execution

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
)

type countGate struct{ acquired, released int32 }

func (g *countGate) Acquire(ctx context.Context) (func(), error) {
	atomic.AddInt32(&g.acquired, 1)
	return func() { atomic.AddInt32(&g.released, 1) }, nil
}

type closedGate struct{}

func (closedGate) Acquire(ctx context.Context) (func(), error) {
	return nil, errors.New("machine full")
}

// Every turn passes the machine's gate and gives its slot back.
func TestEveryTurnPassesTheMachineGate(t *testing.T) {
	e := NewEngine(Hooks{}, 3)
	g := &countGate{}
	e.SetGate(g)
	for i := 0; i < 4; i++ {
		if _, err := e.Enqueue(context.Background(), []string{"a", "b"}[i%2], func(ctx context.Context) (*RunResult, error) {
			return &RunResult{Status: RunSuccess}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if g.acquired != 4 || g.released != 4 {
		t.Fatalf("acquired %d released %d, want 4/4", g.acquired, g.released)
	}
}

func TestATurnTheGateRefusesDoesNotRun(t *testing.T) {
	e := NewEngine(Hooks{}, 3)
	e.SetGate(closedGate{})
	ran := false
	r, _ := e.Enqueue(context.Background(), "1", func(ctx context.Context) (*RunResult, error) {
		ran = true
		return &RunResult{Status: RunSuccess}, nil
	})
	if ran || r == nil || r.Status != RunCanceled {
		t.Fatalf("ran=%v result=%+v", ran, r)
	}
}
