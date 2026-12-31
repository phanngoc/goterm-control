package claude

import (
	"context"
	"sync"
)

// One process at a time per CLI conversation, where compaction is concerned.
//
// Idle compaction resumes a conversation nobody is using, from a sweep that
// knows nothing of the turn a person may start the next second. Two processes
// on one conversation write two histories into one file. So a turn waits for a
// compaction of its conversation to end, and a compaction does not begin on
// one that has a turn. Turns do not wait for each other here: the lanes above
// see to that.
//
// Package-wide rather than per Client: the chat engine and the task runner
// each hold a Client of their own.
type sessionGate struct {
	mu         sync.Mutex
	turns      map[string]int
	compacting map[string]chan struct{}
}

var gate = &sessionGate{turns: map[string]int{}, compacting: map[string]chan struct{}{}}

// enter begins a turn on id, after any compaction of it. waited says there was
// one.
func (g *sessionGate) enter(ctx context.Context, id string) (leave func(), waited bool, err error) {
	if id == "" {
		return func() {}, false, nil // a new conversation: nothing to compact yet
	}
	for {
		g.mu.Lock()
		busy := g.compacting[id]
		if busy == nil {
			g.turns[id]++
			g.mu.Unlock()
			return func() {
				g.mu.Lock()
				defer g.mu.Unlock()
				if g.turns[id]--; g.turns[id] <= 0 {
					delete(g.turns, id)
				}
			}, waited, nil
		}
		g.mu.Unlock()
		waited = true
		select {
		case <-busy:
		case <-ctx.Done():
			return nil, waited, ctx.Err()
		}
	}
}

// tryCompact claims id for a compaction, unless it is in use.
func (g *sessionGate) tryCompact(id string) (done func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if id == "" || g.turns[id] > 0 || g.compacting[id] != nil {
		return nil, false
	}
	ch := make(chan struct{})
	g.compacting[id] = ch
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		delete(g.compacting, id)
		close(ch)
	}, true
}
