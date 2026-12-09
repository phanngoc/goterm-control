package execution

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"
)

// Engine manages per-session FIFO execution queues.
// Only one RunFunc executes at a time per chatID, preventing concurrent
// Claude CLI calls that would corrupt conversation state.
type Engine struct {
	mu    sync.Mutex
	lanes map[int64]*lane
	hooks Hooks
	sem   chan struct{} // global concurrency limiter; nil = unlimited
	gate  Gate          // machine-wide limiter across processes; nil = none
}

// Gate limits turns across every process on the machine (coord.TurnGate).
// Acquire blocks until the turn may run; the func it returns gives the slot
// back.
type Gate interface {
	Acquire(ctx context.Context) (func(), error)
}

// SetGate adds a machine-wide limit on top of this engine's own. Set it
// before the first Enqueue.
func (e *Engine) SetGate(g Gate) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.gate = g
	for _, l := range e.lanes {
		l.gate = g
	}
}

type lane struct {
	ch   chan request
	sem  chan struct{} // shared reference to Engine.sem
	gate Gate
}

type request struct {
	fn     RunFunc
	ctx    context.Context
	result chan *RunResult
}

// NewEngine creates a new execution engine with the given hooks.
// maxConcurrent caps parallel executions across all lanes (0 = unlimited).
func NewEngine(hooks Hooks, maxConcurrent int) *Engine {
	var sem chan struct{}
	if maxConcurrent > 0 {
		sem = make(chan struct{}, maxConcurrent)
	}
	return &Engine{
		lanes: make(map[int64]*lane),
		hooks: hooks,
		sem:   sem,
	}
}

// Enqueue submits work to the per-chatID queue and blocks until completion.
// Returns the RunResult or an error if ctx is canceled before execution.
func (e *Engine) Enqueue(ctx context.Context, chatID int64, fn RunFunc) (*RunResult, error) {
	l := e.getOrCreateLane(chatID)
	resCh := make(chan *RunResult, 1)

	req := request{fn: fn, ctx: ctx, result: resCh}

	select {
	case l.ch <- req:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	select {
	case r := <-resCh:
		if r.Error != nil && r.Status == RunFailed {
			return r, r.Error
		}
		return r, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// QueueDepth returns the number of pending requests for a chatID.
func (e *Engine) QueueDepth(chatID int64) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	l, ok := e.lanes[chatID]
	if !ok {
		return 0
	}
	return len(l.ch)
}

// Close shuts down all lanes gracefully.
func (e *Engine) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for id, l := range e.lanes {
		close(l.ch)
		delete(e.lanes, id)
	}
}

func (e *Engine) getOrCreateLane(chatID int64) *lane {
	e.mu.Lock()
	defer e.mu.Unlock()

	if l, ok := e.lanes[chatID]; ok {
		return l
	}

	l := &lane{
		ch:   make(chan request, 32),
		sem:  e.sem,
		gate: e.gate,
	}
	e.lanes[chatID] = l

	go l.run(e.hooks)
	return l
}

func (l *lane) run(hooks Hooks) {
	for req := range l.ch {
		result := l.executeOne(req, hooks)
		req.result <- result
	}
}

func (l *lane) executeOne(req request, hooks Hooks) (result *RunResult) {
	result = &RunResult{
		ID:        fmt.Sprintf("run_%d", time.Now().UnixNano()),
		StartedAt: time.Now(),
		Status:    RunSuccess,
	}

	// Acquire global concurrency slot (if configured).
	if l.sem != nil {
		select {
		case l.sem <- struct{}{}:
			defer func() { <-l.sem }()
		case <-req.ctx.Done():
			result.Status = RunCanceled
			result.Error = req.ctx.Err()
			result.EndedAt = time.Now()
			return result
		}
	}

	// Then the machine's: this process's own slot is held meanwhile, so a
	// full machine queues turns here, in order, rather than in the OS.
	if l.gate != nil {
		release, err := l.gate.Acquire(req.ctx)
		if err != nil {
			result.Status = RunCanceled
			result.Error = err
			result.EndedAt = time.Now()
			return result
		}
		defer release()
	}

	// Recover from panics so a single bad request doesn't kill the lane.
	defer func() {
		if r := recover(); r != nil {
			log.Printf("execution: panic in lane: %v", r)
			result.Status = RunFailed
			result.Error = fmt.Errorf("panic: %v", r)
			result.EndedAt = time.Now()
			hooks.fireAfterRun(req.ctx, result)
		}
	}()

	hooks.fireBeforeRun(req.ctx, result)

	if req.ctx.Err() != nil {
		result.Status = RunCanceled
		result.Error = req.ctx.Err()
		result.EndedAt = time.Now()
		hooks.fireAfterRun(req.ctx, result)
		return result
	}

	r, err := req.fn(req.ctx)
	if r != nil {
		result = r
	}
	if err != nil {
		result.Status = RunFailed
		result.Error = err
	}
	if result.EndedAt.IsZero() {
		result.EndedAt = time.Now()
	}

	hooks.fireAfterRun(req.ctx, result)
	return result
}
