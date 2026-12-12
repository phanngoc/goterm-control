// Package billing is one agent turn's routing and credit, end to end: which
// model the router picked, whether the workspace can pay for the turn, the
// meter that stops it at its cap, and what it spent afterwards.
//
// Every place that starts a turn — a room mention, the owner's Direct room,
// the dashboard chat, a task run — goes through Plan → Apply → Arm → Done, so
// the rules are the same everywhere.
package billing

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/models"
	"github.com/ngocp/goterm-control/internal/router"
	"github.com/ngocp/goterm-control/internal/session"
)

// ErrCreditCap is the cause a turn is cancelled with when it reached the
// most one turn may spend. The conversation is kept: "tiếp" goes on.
var ErrCreditCap = errors.New("billing: the turn reached its credit cap")

// Planner is the routing and credit for one gateway. A nil Planner plans
// nothing: every turn runs on the default model and is never refused.
type Planner struct {
	DB     *coord.DB
	Router *router.Router

	mu      sync.Mutex
	running map[string]int // workspace → turns running on this gateway
}

// Slot takes one of the workspace's concurrent-turn slots on this gateway
// (Plan.Concurrency). ok false: the workspace is at its limit and the turn
// should wait. release must be called when the turn ends.
func (p *Planner) Slot(t *Turn) (release func(), ok bool) {
	if p == nil || t == nil || t.Plan.Concurrency <= 0 {
		return func() {}, true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.running == nil {
		p.running = map[string]int{}
	}
	if p.running[t.Workspace] >= t.Plan.Concurrency {
		return nil, false
	}
	p.running[t.Workspace]++
	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			p.running[t.Workspace]--
			p.mu.Unlock()
		})
	}, true
}

// Input is what a caller knows about a turn before it starts.
type Input struct {
	Kind      router.Kind
	ChannelID string // the room; "" for the operator's own chat
	Workspace string // overrides the room's; "" = the room's, or the default
	Session   string // conversation key for stickiness
	Text      string
	HasFiles  bool
	Goal      bool
	Attempt   int
	Model     string // the agent's default model, used when the router does not apply
	Requester string // the account that asked (a message's author, a task's creator)
	TaskID    string
}

// Turn is one planned turn.
type Turn struct {
	Decision  router.Decision
	Workspace string
	Plan      coord.Plan
	Model     string // the model to run
	Text      string // the message without its keyword

	db      *coord.DB
	in      Input
	started time.Time
	mu      sync.Mutex
	usd     float64
	capped  bool
	cancel  context.CancelCauseFunc
}

// Plan routes a turn and checks the workspace can pay for it. A refusal is a
// *coord.CreditError; the Turn is still returned so the caller can say what
// mode it would have run in.
func (p *Planner) Plan(ctx context.Context, in Input) (*Turn, error) {
	kw, text := router.ParseKeyword(in.Text)
	t := &Turn{Model: in.Model, Text: text, started: time.Now(), in: in}
	if p == nil || p.DB == nil {
		t.Text = in.Text
		return t, nil
	}
	t.db = p.DB
	ws := in.Workspace
	if ws == "" && in.ChannelID != "" {
		w, err := p.DB.ChannelWorkspace(in.ChannelID)
		if err != nil {
			// Not "the operator's, then": that would run a customer's room
			// outside its sandbox the moment its row could not be read.
			return t, fmt.Errorf("workspace of room %s: %w", in.ChannelID, err)
		}
		ws = w
	}
	if ws == "" {
		ws = coord.DefaultWorkspaceID
	}
	t.Workspace = ws
	plan, err := p.DB.WorkspacePlan(ws)
	if err != nil {
		return t, err
	}
	t.Plan = plan
	s := router.Signals{
		Kind: in.Kind, Session: in.Session, Text: text, Keyword: kw,
		HasFiles: in.HasFiles, Goal: in.Goal, Attempt: in.Attempt,
		Internal: plan.ID == coord.PlanInternal,
		MaxTier:  router.Tier(plan.MaxTier),
	}
	if plan.TurnCap > 0 {
		s.TurnCap = plan.TurnCap
	}
	if plan.MaxTurnCap > 0 {
		s.MaxTurnCap = plan.MaxTurnCap
	}
	if in.ChannelID != "" {
		s.RoomMode = p.DB.ChannelAIMode(in.ChannelID)
		s.RepoAttached = p.DB.RepoBrief(in.ChannelID) != ""
	}
	d := p.Router.Route(ctx, s)
	t.Decision = d
	if d.Applied && d.Model != "" {
		t.Model = d.Model
	}
	tier := d.Tier
	if tier == "" {
		tier = router.T1
	}
	need := p.DB.TierEstimate(string(tier), router.Estimate(tier))
	if d.Cap > 0 {
		need = math.Min(need, d.Cap)
	}
	if err := p.DB.CheckCredits(ws, need); err != nil {
		return t, err
	}
	return t, nil
}

// Apply puts the decision on the session: the effort for the CLI and the
// tags its trace is recorded with (coord charges by "tier:").
func (t *Turn) Apply(sess *session.Session) {
	if t == nil || sess == nil {
		return
	}
	effort := ""
	if t.Decision.Applied {
		effort = t.Decision.Effort
	}
	sess.SetEffort(effort)
	// A customer workspace's turn runs in its sandbox (claude.UseSandbox),
	// and the gateway scopes its tools and connectors by who it is.
	if t.db != nil && !coord.Trusted(t.Workspace) {
		sess.SetSandboxScope(session.SandboxScope{Workspace: t.Workspace, Channel: t.in.ChannelID,
			Requester: t.in.Requester, Task: t.in.TaskID})
		sess.SetHostScope(session.SandboxScope{})
	} else {
		sess.SetSandboxScope(session.SandboxScope{})
		// The operator's turn runs on the host; its connector calls still
		// go through the gateway, as this room's (docs/connections.md).
		ws := t.Workspace
		if ws == "" {
			ws = coord.DefaultWorkspaceID
		}
		sess.SetHostScope(session.SandboxScope{Workspace: ws, Channel: t.in.ChannelID, Requester: t.in.Requester, Task: t.in.TaskID})
	}
	if t.Decision.Tier != "" {
		sess.AddTraceTags(t.Decision.Tags()...)
	}
}

// Arm starts the meter: the turn is cancelled with ErrCreditCap once its
// tokens and minutes reach the cap. Nothing happens for a turn with no cap.
func (t *Turn) Arm(sess *session.Session, cancel context.CancelCauseFunc) {
	if t == nil || sess == nil || cancel == nil || t.db == nil || t.Decision.Cap <= 0 || t.Plan.TurnCap == coord.Unlimited {
		return
	}
	t.cancel = cancel
	sess.SetMeter(func(model string, in, out, cr, cw, ctx int) {
		usd, ok := models.CostUSD(model, in, out, cr, cw, ctx)
		if !ok {
			return
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		t.usd += usd
		if t.capped {
			return
		}
		if t.spentLocked() >= t.Decision.Cap {
			t.capped = true
			log.Printf("billing: turn in %s reached its %.0f-credit cap", t.Workspace, t.Decision.Cap)
			t.cancel(ErrCreditCap)
		}
	})
}

func (t *Turn) spentLocked() float64 {
	return t.usd*coord.CreditsPerUSD + time.Since(t.started).Minutes()*coord.SandboxCreditsPerMinute
}

// Capped reports whether the meter stopped the turn.
func (t *Turn) Capped() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.capped
}

// Done stops the meter, charges what the turn's runs recorded and returns
// what this trace spent. traceID may be "" (then the meter's own figure).
func (t *Turn) Done(sess *session.Session, traceID string) float64 {
	if t == nil {
		return 0
	}
	if sess != nil {
		sess.SetMeter(nil)
		sess.SetEffort("")
	}
	if t.db == nil {
		return 0
	}
	if _, err := t.db.SettleCredits(models.CostUSD); err != nil {
		log.Printf("billing: settle: %v", err)
	}
	if traceID != "" {
		if c, err := t.db.TraceCredits(traceID); err == nil && c > 0 {
			return c
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return math.Round(t.spentLocked()*100) / 100
}

// Footer is the line under an answer: the mode and what it cost, never a
// model name. Empty when the router is off and the turn was not charged.
func (t *Turn) Footer(credits float64) string {
	if t == nil || t.db == nil {
		return ""
	}
	label := t.Decision.Label
	if label == "" {
		label = "Tự động"
	}
	if !t.Decision.Applied && t.Decision.Keyword == router.KeyNone {
		// Shadow: the default model ran; say only what it cost.
		label = ""
	}
	parts := []string{}
	if label != "" {
		parts = append(parts, label)
	}
	parts = append(parts, fmt.Sprintf("−%s credit", trim(credits)))
	return "_" + strings.Join(parts, " · ") + "_"
}

// CapNote is what a turn stopped at its cap says.
func (t *Turn) CapNote() string {
	return fmt.Sprintf("⏸ _lượt này đã dùng hết trần %s credit — trả lời “tiếp” để agent làm tiếp từ chỗ dừng_", trim(t.Decision.Cap))
}

func trim(f float64) string {
	if f >= 10 || f == math.Trunc(f) {
		return fmt.Sprintf("%.0f", math.Round(f))
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.1f", f), "0"), ".")
}

// SettleLoop charges finished runs every interval until ctx ends — turns
// whose minutes landed after their own Done, tasks, schedules, flushes.
func SettleLoop(ctx context.Context, db *coord.DB, every time.Duration) {
	if db == nil {
		return
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if _, err := db.SettleCredits(models.CostUSD); err != nil {
			log.Printf("billing: settle: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
