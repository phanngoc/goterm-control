package gateway

import (
	"context"
	"log"
	"os"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/session"
)

// HostedRunner carries the workspaces' own agents (coord/hostedagents.go).
//
// A hosted agent is a row, not a process: some gateway has to answer its
// mentions and run its tasks. Every gateway that can (it has a turn engine and
// runs Claude Code) runs a HostedRunner, and the one holding the coord lease
// carries every hosted agent of every workspace — one mention watcher and one
// task lane per agent, all through this gateway's turn engine, each turn
// speaking as its agent (session.Persona). When the holder goes away its lease
// lapses and another takes over; one holder at a time is what keeps two
// gateways from answering the same mention.
type HostedRunner struct {
	deps Deps
	self string
	// newTasks makes an agent's task lane; nil = mentions only.
	newTasks func(p session.Persona, model string) TaskLane

	poke chan struct{}

	mu      sync.Mutex
	held    bool
	carried map[string]*hostedSlot
}

// TaskLane is a hosted agent's task runner (taskrunner.Runner).
type TaskLane interface {
	Start(ctx context.Context)
	Poke()
	SetPersona(p session.Persona, model string)
}

type hostedSlot struct {
	agent   coord.HostedAgent
	mention *MentionWatcher
	tasks   TaskLane
	cancel  context.CancelFunc
}

// hostedLease is how long a lease lasts without renewal; hostedTick how often
// its holder renews it and looks at what changed.
const (
	hostedLease = 90 * time.Second
	hostedTick  = 20 * time.Second
)

// NewHostedRunner returns nil when this gateway cannot carry hosted agents.
func NewHostedRunner(deps Deps, newTasks func(p session.Persona, model string) TaskLane) *HostedRunner {
	if deps.Coord == nil || deps.Turn == nil || deps.AgentID == "" {
		return nil
	}
	return &HostedRunner{deps: deps, self: deps.AgentID, newTasks: newTasks,
		poke: make(chan struct{}, 1), carried: map[string]*hostedSlot{}}
}

// Start runs the lease loop until ctx ends, then gives the lease up.
func (h *HostedRunner) Start(ctx context.Context) {
	if h == nil {
		return
	}
	go func() {
		t := time.NewTicker(hostedTick)
		defer t.Stop()
		for {
			h.pass(ctx)
			select {
			case <-ctx.Done():
				h.stopAll()
				if err := h.deps.Coord.ReleaseHostedRunner(h.self); err != nil {
					log.Printf("hosted: release lease: %v", err)
				}
				return
			case <-t.C:
			case <-h.poke:
			}
		}
	}()
}

// Poke looks again now (an agent was added, changed or removed), and rings
// every agent it carries: one of them may have just been named in a room.
func (h *HostedRunner) Poke() {
	if h == nil {
		return
	}
	select {
	case h.poke <- struct{}{}:
	default:
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.carried {
		s.mention.Poke()
		if s.tasks != nil {
			s.tasks.Poke()
		}
	}
}

// Carried lists the ids it runs right now.
func (h *HostedRunner) Carried() []string {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.carried))
	for id := range h.carried {
		out = append(out, id)
	}
	return out
}

func (h *HostedRunner) pass(ctx context.Context) {
	held, err := h.deps.Coord.ClaimHostedRunner(h.self, hostedLease)
	if err != nil {
		log.Printf("hosted: lease: %v", err)
		return
	}
	h.mu.Lock()
	was := h.held
	h.held = held
	h.mu.Unlock()
	if !held {
		if was {
			log.Printf("hosted: lease went to %s — stopping the agents carried here", h.deps.Coord.HostedRunner())
			h.stopAll()
		}
		return
	}
	if !was {
		log.Printf("hosted: %s now carries the workspaces' agents", h.self)
	}
	h.purge()
	h.reconcile(ctx)
}

// reconcile starts what should run, updates what changed and stops what went.
func (h *HostedRunner) reconcile(ctx context.Context) {
	agents, err := h.deps.Coord.ActiveHostedAgents()
	if err != nil {
		log.Printf("hosted: list agents: %v", err)
		return
	}
	want := map[string]*coord.HostedAgent{}
	for _, a := range agents {
		if core, ok := coord.CoreByID(a.Core); !ok || !core.Ready {
			continue // listed for its admins as "core not ready"; never run
		}
		want[a.ID] = a
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, s := range h.carried {
		if _, ok := want[id]; !ok {
			s.cancel()
			delete(h.carried, id)
			log.Printf("hosted: stopped %s", id)
		}
	}
	var ids []string
	for id, a := range want {
		ids = append(ids, id)
		p, err := h.persona(a)
		if err != nil {
			log.Printf("hosted: %s: %v — not carried", id, err)
			continue
		}
		if s, ok := h.carried[id]; ok {
			if s.agent.Name != a.Name || s.agent.Model != a.Model || s.agent.SystemPrompt != a.SystemPrompt {
				s.mention.SetPersona(p, a.Model)
				if s.tasks != nil {
					s.tasks.SetPersona(p, a.Model)
				}
				s.agent = *a
			}
			continue
		}
		w := NewHostedMentionWatcher(h.deps, p, a.Model)
		if w == nil {
			continue
		}
		sctx, cancel := context.WithCancel(ctx)
		s := &hostedSlot{agent: *a, mention: w, cancel: cancel}
		w.Start(sctx)
		if h.newTasks != nil {
			if lane := h.newTasks(p, a.Model); lane != nil {
				s.tasks = lane
				lane.Start(sctx)
			}
		}
		h.carried[id] = s
		log.Printf("hosted: carrying %s (%s, workspace %s)", id, a.Core, a.WorkspaceID)
	}
	if err := h.deps.Coord.TouchHostedAgents(ids); err != nil {
		log.Printf("hosted: touch: %v", err)
	}
}

// persona is who a's turns speak as, with its folders made.
func (h *HostedRunner) persona(a *coord.HostedAgent) (session.Persona, error) {
	l, err := h.deps.Coord.WorkspaceLayout(a.WorkspaceID)
	if err != nil {
		return session.Persona{}, err
	}
	p := session.Persona{AgentID: a.ID, Handle: a.Handle, Name: a.Name, Prompt: a.SystemPrompt}
	if dirs, err := l.AgentDirs(a.ID); err == nil {
		if err := dirs.Ensure(); err != nil {
			return session.Persona{}, err
		}
		p.Transcripts = dirs.Transcripts
	}
	return p, nil
}

// purge erases the agents whose time in the bin is over: their folder, then
// what the database holds of them.
func (h *HostedRunner) purge() {
	due, err := h.deps.Coord.HostedAgentsDue(time.Now())
	if err != nil {
		log.Printf("hosted: purge: %v", err)
		return
	}
	for _, a := range due {
		if err := PurgeHostedAgent(h.deps.Coord, a); err != nil {
			log.Printf("hosted: purge %s: %v", a.ID, err)
			continue
		}
		log.Printf("hosted: purged %s of workspace %s", a.ID, a.WorkspaceID)
	}
}

// PurgeHostedAgent removes a deleted agent's folder and its private rows.
func PurgeHostedAgent(cdb *coord.DB, a *coord.HostedAgent) error {
	if l, err := cdb.WorkspaceLayout(a.WorkspaceID); err == nil {
		if dirs, err := l.AgentDirs(a.ID); err == nil {
			if err := os.RemoveAll(dirs.Root); err != nil {
				return err
			}
		}
	}
	return cdb.MarkHostedPurged(a.ID)
}

func (h *HostedRunner) stopAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, s := range h.carried {
		s.cancel()
		delete(h.carried, id)
	}
}
