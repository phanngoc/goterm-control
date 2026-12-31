package gateway

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/session"
)

// Compacting long conversations that have gone quiet.
//
// The provider keeps a conversation's cache for an hour after its last use.
// Answered within it, a 250k-token thread is read for $0.05; answered an hour
// later it is written again for $2. Claude Code compacts such a conversation
// by itself shortly before the hour is up, but only in its interactive form;
// a gateway's turns run it with -p, which does not. So the gateway asks:
// the summary is made from the warm cache, and the next question, whenever it
// comes, starts from a few thousand tokens.
//
// What earlier turns said is then only what the summary kept. The owner agreed
// to that trade for conversations over 200k tokens idle about 50 minutes
// (2026-12-31); smaller ones, and conversations in use, are left alone.
//
// Only the operator's own workspace: a customer's conversation is theirs, and
// so is what working on it costs.

const (
	idleCompactEvery = time.Minute
	// idleCompactMargin is how long before the cache expires a compaction may
	// still start: it has to read the conversation while it is there.
	idleCompactMargin = 3 * time.Minute
	idleCompactLimit  = 5 * time.Minute
	// idleCompactLookBack covers a turn that ran for hours before it ended.
	idleCompactLookBack = 24 * time.Hour
)

// SessionCompacter is the turn engine's half: *bot.Handler.
type SessionCompacter interface {
	// CompactSession compacts the CLI conversation sess points at. sess is
	// only read; it need not be the live one.
	CompactSession(ctx context.Context, sess *session.Session, modelID, channelID string) (chat.Compaction, error)
}

// IdleCompactor compacts one agent's idle conversations.
type IdleCompactor struct {
	deps      Deps
	engine    SessionCompacter
	after     time.Duration
	minTokens int
	tried     map[string]time.Time // session → the last call it was tried after
}

// NewIdleCompactor returns nil when there is nothing to run: no database, no
// engine that can compact, or a threshold switched off.
func NewIdleCompactor(deps Deps, after time.Duration, minTokens int) *IdleCompactor {
	engine, ok := deps.Turn.(SessionCompacter)
	if deps.Coord == nil || !ok || after <= 0 || minTokens <= 0 || after >= coord.PromptCacheTTL-idleCompactMargin {
		return nil
	}
	return &IdleCompactor{deps: deps, engine: engine, after: after, minTokens: minTokens, tried: map[string]time.Time{}}
}

// Start sweeps until ctx is done.
func (c *IdleCompactor) Start(ctx context.Context) {
	if c == nil {
		return
	}
	log.Printf("idle compact: conversations over %d tokens, idle %s", c.minTokens, c.after)
	go func() {
		tick := time.NewTicker(idleCompactEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				c.Sweep(ctx)
			}
		}
	}()
}

// Sweep compacts what is due, one conversation after another.
func (c *IdleCompactor) Sweep(ctx context.Context) {
	calls, err := c.deps.Coord.LastCalls(c.deps.AgentID, time.Now().Add(-idleCompactLookBack))
	if err != nil {
		log.Printf("idle compact: %v", err)
		return
	}
	for id, at := range c.tried {
		if time.Since(at) > idleCompactLookBack {
			delete(c.tried, id)
		}
	}
	for _, call := range calls {
		if ctx.Err() != nil {
			return
		}
		if !c.due(call, time.Now()) {
			continue
		}
		c.tried[call.SessionID] = call.EndedAt
		t, why := c.target(call)
		if t == nil {
			log.Printf("idle compact: %s left alone: %s", call.SessionID, why)
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, idleCompactLimit)
		got, err := c.engine.CompactSession(cctx, t.sess, call.Model, t.channelID)
		cancel()
		if err != nil {
			if errors.Is(err, chat.ErrSessionBusy) {
				log.Printf("idle compact: %s is in use again", call.SessionID)
			} else {
				log.Printf("idle compact: %s: %v", call.SessionID, err)
			}
			continue
		}
		if t.thread != "" {
			// The summary does not keep the room prompt's standing sections.
			if err := c.deps.Coord.SaveThreadBrief(t.thread, c.deps.AgentID, ""); err != nil {
				log.Printf("idle compact: %v", err)
			}
		}
		log.Printf("idle compact: %s: %d → %d tokens", call.SessionID, got.Before, got.After)
	}
}

// due: idle long enough, its cache still there, big enough, not tried yet.
func (c *IdleCompactor) due(call coord.LastCall, now time.Time) bool {
	if call.EndedAt.IsZero() || call.Provider != c.deps.ProviderName || call.Name == coord.CompactRun ||
		call.ContextTokens < c.minTokens || c.tried[call.SessionID].Equal(call.EndedAt) {
		return false
	}
	idle := now.Sub(call.EndedAt)
	return idle >= c.after && idle < coord.PromptCacheTTL-idleCompactMargin
}

type compactTarget struct {
	sess      *session.Session
	channelID string
	thread    string // the room thread's key, when it is one
}

// target is the conversation behind a session id, as its next turn would open
// it. nil, with the reason, for one that will have no next turn or is not the
// operator's.
func (c *IdleCompactor) target(call coord.LastCall) (*compactTarget, string) {
	if thread, ok := strings.CutPrefix(call.SessionID, "ch_"); ok {
		return c.threadTarget(call.SessionID, thread)
	}
	if task, ok := strings.CutPrefix(call.SessionID, coord.TaskSessionID("")); ok {
		return c.taskTarget(call.SessionID, task)
	}
	if c.deps.Sessions == nil {
		return nil, "no session manager"
	}
	live := c.deps.Sessions.GetByID(call.SessionID)
	switch {
	case live == nil:
		return nil, "unknown session"
	case live.SandboxWorkspace() != "":
		return nil, "a customer's"
	case live.IsRunning():
		return nil, "in use"
	case live.GetProvider() != c.deps.ProviderName || live.GetSessionID() == "":
		return nil, "no conversation of this provider"
	case c.deps.Sessions.ActiveSessionID(live.ChatID) != live.ID:
		return nil, "its chat has moved to another session"
	}
	return &compactTarget{sess: c.copyOf(live.ID, live.ChatID, live.GetSessionID(), live.GetAccount(), live.GetWorkspace())}, ""
}

func (c *IdleCompactor) threadTarget(id, thread string) (*compactTarget, string) {
	mem, err := c.deps.Coord.GetThreadSession(thread, c.deps.AgentID)
	if err != nil {
		return nil, err.Error()
	}
	if mem.SessionID == "" || mem.Provider != c.deps.ProviderName {
		return nil, "no conversation of this provider"
	}
	if mem.Turns >= MaxThreadTurns {
		return nil, "the thread is at its turn cap"
	}
	root, err := c.deps.Coord.GetMessage(thread)
	if err != nil {
		return nil, err.Error()
	}
	room, err := c.deps.Coord.GetChannel(root.ChannelID)
	if err != nil {
		return nil, err.Error()
	}
	if !room.ArchivedAt.IsZero() {
		return nil, "the room is archived"
	}
	if ws, err := c.deps.Coord.ChannelWorkspace(room.ID); err != nil || !coord.Trusted(ws) {
		return nil, "not the operator's room"
	}
	dir, err := c.deps.Coord.EnsureRoomDir(room)
	if err != nil {
		return nil, err.Error()
	}
	account := ""
	if c.deps.Sessions != nil {
		if live := c.deps.Sessions.GetByID(id); live != nil {
			if live.IsRunning() {
				return nil, "in use"
			}
			account = live.GetAccount()
		}
	}
	return &compactTarget{sess: c.copyOf(id, channelChatID, mem.SessionID, account, dir), channelID: room.ID, thread: thread}, ""
}

func (c *IdleCompactor) taskTarget(id, taskID string) (*compactTarget, string) {
	task, err := c.deps.Coord.GetTask(taskID)
	if err != nil {
		return nil, err.Error()
	}
	switch task.State {
	case coord.TaskSubmitted, coord.TaskWorking, coord.TaskBlocked:
	default:
		return nil, "the task is " + task.State
	}
	if ws, err := c.deps.Coord.TaskWorkspaceID(task); err != nil || !coord.Trusted(ws) {
		return nil, "not the operator's task"
	}
	ref := coord.ParseSessionRef(task.SessionRef)
	if ref.SessionID == "" || ref.Provider != c.deps.ProviderName {
		return nil, "no conversation of this provider"
	}
	dir, _, err := c.deps.Coord.EnsureTaskWorkspace(task)
	if err != nil {
		return nil, err.Error()
	}
	return &compactTarget{sess: c.copyOf(id, session.TaskChatID, ref.SessionID, ref.Account, dir), channelID: task.ChannelID}, ""
}

// copyOf describes a conversation without being its live session: a turn that
// begins meanwhile must not see the compaction's process as its own.
func (c *IdleCompactor) copyOf(id string, chatID int64, cliSession, account, dir string) *session.Session {
	s := session.New(chatID)
	s.ID = id
	s.SetSessionID(cliSession)
	s.SetProvider(c.deps.ProviderName)
	s.SetAccount(account)
	s.SetWorkspace(dir)
	return s
}
