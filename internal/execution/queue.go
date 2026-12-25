package execution

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"
)

// Engine manages per-conversation FIFO execution queues.
//
// A lane is one conversation: a Telegram chat, the owner's Direct room (the
// same conversation as their Telegram chat), one thread of a room. Only one
// RunFunc executes at a time per lane, which keeps two turns from writing into
// the same CLI session at once; lanes run side by side, so a long turn in one
// thread does not hold up a question in another. How many run at once is the
// slots' business (sem, gate), not the lanes'.
//
// Until 2026-12-25 the lane was keyed by chat id, and every room thread of
// every room shared chat -2: one lane, so the watcher could only ever answer
// one thread at a time, and a long turn held up every other conversation the
// agent had (wiki plans/luot-tra-loi-khong-gioi-han.md).
type Engine struct {
	mu    sync.Mutex
	lanes map[string]*lane
	hooks Hooks
	sem   chan struct{} // global concurrency limiter; nil = unlimited
	gate  Gate          // machine-wide limiter across processes; nil = none
	idle  time.Duration // a lane with nothing to do for this long is retired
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

// LaneIdle is how long a lane with nothing queued and nothing running is
// kept before its goroutine exits. A thread per lane means lanes come and go
// all day; kept forever, every thread anyone ever opened would leave a
// goroutine behind.
const LaneIdle = 10 * time.Minute

type lane struct {
	key  string
	ch   chan request
	sem  chan struct{} // shared reference to Engine.sem
	gate Gate
	// refs counts the Enqueue calls holding this lane, the one executing
	// included. Guarded by Engine.mu. A lane is only retired at zero, so a
	// request is never handed to a lane whose goroutine has gone.
	refs int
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
		lanes: make(map[string]*lane),
		hooks: hooks,
		sem:   sem,
		idle:  LaneIdle,
	}
}

// Enqueue submits work to the lane's queue and blocks until completion.
// Returns the RunResult or an error if ctx is canceled before execution.
func (e *Engine) Enqueue(ctx context.Context, laneKey string, fn RunFunc) (*RunResult, error) {
	l := e.acquireLane(laneKey)
	defer e.releaseLane(l)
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

// QueueDepth returns the number of pending requests on a lane.
func (e *Engine) QueueDepth(laneKey string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	l, ok := e.lanes[laneKey]
	if !ok {
		return 0
	}
	return len(l.ch)
}

// Lanes is how many lanes exist right now, for tests and diagnostics.
func (e *Engine) Lanes() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.lanes)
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

func (e *Engine) acquireLane(key string) *lane {
	e.mu.Lock()
	defer e.mu.Unlock()

	l, ok := e.lanes[key]
	if !ok {
		l = &lane{
			key:  key,
			ch:   make(chan request, 32),
			sem:  e.sem,
			gate: e.gate,
		}
		e.lanes[key] = l
		go e.runLane(l)
	}
	l.refs++
	return l
}

func (e *Engine) releaseLane(l *lane) {
	e.mu.Lock()
	l.refs--
	e.mu.Unlock()
}

// runLane executes the lane's requests one at a time, and retires the lane
// once it has been idle for e.idle with nobody holding it.
func (e *Engine) runLane(l *lane) {
	idle := time.NewTimer(e.idle)
	defer idle.Stop()
	for {
		select {
		case req, ok := <-l.ch:
			if !ok {
				return // Close
			}
			req.result <- l.executeOne(req, e.hooks)
			idle.Reset(e.idle)
		case <-idle.C:
			e.mu.Lock()
			if l.refs == 0 && len(l.ch) == 0 && e.lanes[l.key] == l {
				delete(e.lanes, l.key)
				e.mu.Unlock()
				return
			}
			e.mu.Unlock()
			idle.Reset(e.idle)
		}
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
