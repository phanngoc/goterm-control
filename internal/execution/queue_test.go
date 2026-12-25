package execution

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestQueueSequentialExecution(t *testing.T) {
	engine := NewEngine(Hooks{}, 0)
	defer engine.Close()

	var order []int
	var mu sync.Mutex
	var running int32

	var wg sync.WaitGroup
	for i := range 3 {
		wg.Add(1)
		i := i
		go func() {
			defer wg.Done()
			_, err := engine.Enqueue(context.Background(), "1", func(ctx context.Context) (*RunResult, error) {
				// Check no concurrent execution
				if n := atomic.AddInt32(&running, 1); n > 1 {
					t.Errorf("concurrent execution detected: %d running", n)
				}
				time.Sleep(10 * time.Millisecond)
				mu.Lock()
				order = append(order, i)
				mu.Unlock()
				atomic.AddInt32(&running, -1)
				return &RunResult{Status: RunSuccess}, nil
			})
			if err != nil {
				t.Errorf("enqueue %d: %v", i, err)
			}
		}()
	}
	wg.Wait()

	if len(order) != 3 {
		t.Fatalf("expected 3 executions, got %d", len(order))
	}
}

func TestQueueCancelation(t *testing.T) {
	engine := NewEngine(Hooks{}, 0)
	defer engine.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	_, err := engine.Enqueue(ctx, "1", func(ctx context.Context) (*RunResult, error) {
		t.Fatal("should not execute")
		return nil, nil
	})

	if err == nil {
		t.Fatal("expected error from canceled context")
	}
}

func TestQueuePanicRecovery(t *testing.T) {
	engine := NewEngine(Hooks{}, 0)
	defer engine.Close()

	// First request panics — Enqueue returns the error but the lane survives
	r1, err := engine.Enqueue(context.Background(), "1", func(ctx context.Context) (*RunResult, error) {
		panic("test panic")
	})
	if r1 == nil || r1.Status != RunFailed {
		t.Errorf("expected RunFailed after panic, got r1=%v err=%v", r1, err)
	}

	// Second request on same lane should still work (lane not dead)
	r2, err := engine.Enqueue(context.Background(), "1", func(ctx context.Context) (*RunResult, error) {
		return &RunResult{Status: RunSuccess}, nil
	})
	if err != nil {
		t.Fatalf("second enqueue failed: %v", err)
	}
	if r2.Status != RunSuccess {
		t.Errorf("expected RunSuccess after recovery, got %s", r2.Status)
	}
}

func TestQueueHooks(t *testing.T) {
	var beforeCalled, afterCalled bool

	engine := NewEngine(Hooks{
		BeforeRun: []Hook{func(ctx context.Context, r *RunResult) { beforeCalled = true }},
		AfterRun:  []Hook{func(ctx context.Context, r *RunResult) { afterCalled = true }},
	}, 0)
	defer engine.Close()

	_, err := engine.Enqueue(context.Background(), "1", func(ctx context.Context) (*RunResult, error) {
		return &RunResult{Status: RunSuccess}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Small delay for hook execution
	time.Sleep(50 * time.Millisecond)

	if !beforeCalled {
		t.Error("BeforeRun hook not called")
	}
	if !afterCalled {
		t.Error("AfterRun hook not called")
	}
}

// Two conversations run side by side: a long turn in one thread must not hold
// up a question in another. Before lanes were per conversation every room
// thread shared one lane, and that is exactly what happened.
func TestLanesRunSideBySide(t *testing.T) {
	engine := NewEngine(Hooks{}, 0)
	defer engine.Close()

	release := make(chan struct{})
	started := make(chan struct{})
	go func() {
		_, _ = engine.Enqueue(context.Background(), "th:a", func(ctx context.Context) (*RunResult, error) {
			close(started)
			<-release // a long turn
			return &RunResult{Status: RunSuccess}, nil
		})
	}()
	<-started

	done := make(chan struct{})
	go func() {
		_, _ = engine.Enqueue(context.Background(), "th:b", func(ctx context.Context) (*RunResult, error) {
			return &RunResult{Status: RunSuccess}, nil
		})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a turn in another lane waited for the long one")
	}
	close(release)
}

// The same conversation is still one at a time, in order.
func TestOneLaneKeepsItsOrder(t *testing.T) {
	engine := NewEngine(Hooks{}, 0)
	defer engine.Close()

	release := make(chan struct{})
	started := make(chan struct{})
	var order []int
	var mu sync.Mutex
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = engine.Enqueue(context.Background(), "th:a", func(ctx context.Context) (*RunResult, error) {
			close(started)
			<-release
			mu.Lock()
			order = append(order, 1)
			mu.Unlock()
			return &RunResult{Status: RunSuccess}, nil
		})
	}()
	<-started
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = engine.Enqueue(context.Background(), "th:a", func(ctx context.Context) (*RunResult, error) {
			mu.Lock()
			order = append(order, 2)
			mu.Unlock()
			return &RunResult{Status: RunSuccess}, nil
		})
	}()
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	early := len(order)
	mu.Unlock()
	if early != 0 {
		t.Fatalf("the second turn of a lane ran while the first was still going")
	}
	close(release)
	wg.Wait()
	if len(order) != 2 || order[0] != 1 || order[1] != 2 {
		t.Fatalf("order = %v, want [1 2]", order)
	}
}

// A lane with nothing to do goes away, and the next turn in that conversation
// gets a fresh one: one goroutine per thread ever opened would never stop
// growing.
func TestAnIdleLaneIsRetired(t *testing.T) {
	engine := NewEngine(Hooks{}, 0)
	engine.idle = 20 * time.Millisecond
	defer engine.Close()

	ok := func(ctx context.Context) (*RunResult, error) { return &RunResult{Status: RunSuccess}, nil }
	for _, k := range []string{"th:a", "th:b", "tg:1"} {
		if _, err := engine.Enqueue(context.Background(), k, ok); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for engine.Lanes() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%d lane(s) still alive after going idle", engine.Lanes())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := engine.Enqueue(context.Background(), "th:a", ok); err != nil {
		t.Fatalf("a retired lane's conversation could not run again: %v", err)
	}
}

// A lane is never retired under a turn that is still running, however long
// it runs.
func TestABusyLaneIsNotRetired(t *testing.T) {
	engine := NewEngine(Hooks{}, 0)
	engine.idle = 10 * time.Millisecond
	defer engine.Close()

	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		_, _ = engine.Enqueue(context.Background(), "th:a", func(ctx context.Context) (*RunResult, error) {
			<-release
			return &RunResult{Status: RunSuccess}, nil
		})
		close(done)
	}()
	// A second turn queues behind it across several idle periods.
	second := make(chan error, 1)
	time.Sleep(15 * time.Millisecond)
	go func() {
		_, err := engine.Enqueue(context.Background(), "th:a", func(ctx context.Context) (*RunResult, error) {
			return &RunResult{Status: RunSuccess}, nil
		})
		second <- err
	}()
	time.Sleep(60 * time.Millisecond)
	if engine.Lanes() != 1 {
		t.Fatalf("lanes = %d while a turn runs, want 1", engine.Lanes())
	}
	close(release)
	<-done
	select {
	case err := <-second:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the queued turn was lost when the lane went idle")
	}
}
