package coord

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Subscription plans, and what a workspace may do on each.
//
// A plan is a set of limits. A workspace has a row in workspace_subscriptions
// once someone set its plan; a workspace without one is on Free, except the
// machine's own default workspace, which is Internal and has no limits. The
// numbers below are placeholders the owner sets prices and limits for: they
// live in code so changing them is a deploy, not a migration.
//
// Limits are checked where the thing is created — a member added, a room
// made, a bot put in, a workspace started, a bot turn begun — and a refusal
// is an *PlanLimitError the dashboard can show with an upgrade button. A
// downgrade never deletes or locks anything: it only stops more from being
// added.
//
// v26; credits replaced the monthly USD budget in v27 (credits.go).

// Unlimited marks a limit that does not apply.
const Unlimited = -1

// Plan is one subscription tier.
type Plan struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	PriceVND int      `json:"price_vnd"` // per month; 0 = free
	Blurb    string   `json:"blurb"`
	Features []string `json:"features"`
	// Public plans are on the pricing page and can be picked; Internal is not.
	Public bool `json:"public"`
	// Workspaces an account may own while on its best plan.
	Workspaces int `json:"workspaces"`
	Members    int `json:"members"`
	Rooms      int `json:"rooms"`
	Bots       int `json:"bots"`
	// IncludedCredits is the AI credit that comes with the plan each calendar
	// month (credits.go); unused credit does not carry over. Unlimited on
	// Internal.
	IncludedCredits float64 `json:"included_credits"`
	// TrialCredits is given once, the first time a workspace on this plan
	// asks for a turn; it never expires.
	TrialCredits float64 `json:"trial_credits"`
	// TurnCap is the most one turn may spend before it is stopped and asks
	// to go on; MaxTurnCap is the cap a "#max" turn gets. 0 = no "#max".
	TurnCap    float64 `json:"turn_cap"`
	MaxTurnCap float64 `json:"max_turn_cap"`
	// Concurrency is how many of the workspace's turns run at once on one
	// agent; more wait their turn.
	Concurrency int `json:"concurrency"`
	// MaxTier is the strongest router tier the plan reaches (router.T0..T2).
	MaxTier string `json:"max_tier"`
	// EmailPerDay caps the managed email connector; StorageGB the managed
	// file storage (connectgw).
	EmailPerDay int `json:"email_per_day"`
	StorageGB   int `json:"storage_gb"`
}

// Plan ids.
const (
	PlanFree     = "free"
	PlanPro      = "pro"
	PlanTeam     = "team"
	PlanBusiness = "business"
	PlanInternal = "internal"
)

// Plans is every plan, cheapest first. Placeholder figures — see the package
// comment.
var Plans = []Plan{
	{ID: PlanFree, Name: "Free", Public: true, Blurb: "Cho một nhóm nhỏ thử cách làm việc theo phòng.",
		Features:   []string{"1 workspace", "5 thành viên", "3 phòng dự án", "Wiki, thread, task giao cho người", "30 credit AI dùng thử (một lần)"},
		Workspaces: 1, Members: 5, Rooms: 3, Bots: 0,
		TrialCredits: 30, TurnCap: 20, Concurrency: 1, MaxTier: "T0", EmailPerDay: 20, StorageGB: 1},
	{ID: PlanPro, Name: "Pro", Public: true, PriceVND: 490000, Blurb: "Cho một đội đang chạy dự án thật.",
		Features:   []string{"3 workspace", "25 thành viên", "20 phòng dự án", "1 AI agent riêng (khi mở)", "200 credit AI mỗi tháng", "Email 300/ngày, lưu trữ 5GB", "Mua thêm credit khi cần"},
		Workspaces: 3, Members: 25, Rooms: 20, Bots: 1,
		IncludedCredits: 200, TurnCap: 100, MaxTurnCap: 300, Concurrency: 2, MaxTier: "T2", EmailPerDay: 300, StorageGB: 5},
	{ID: PlanTeam, Name: "Team", Public: true, PriceVND: 1990000, Blurb: "Cho công ty nhiều dự án song song.",
		Features:   []string{"10 workspace", "100 thành viên", "Phòng không giới hạn", "3 AI agent riêng (khi mở)", "1.000 credit AI mỗi tháng", "Email 2.000/ngày, lưu trữ 20GB", "Mua thêm credit khi cần"},
		Workspaces: 10, Members: 100, Rooms: Unlimited, Bots: 3,
		IncludedCredits: 1000, TurnCap: 100, MaxTurnCap: 300, Concurrency: 4, MaxTier: "T2", EmailPerDay: 2000, StorageGB: 20},
	{ID: PlanBusiness, Name: "Business", Public: true, PriceVND: 4990000, Blurb: "Cho doanh nghiệp cần máy riêng và hỗ trợ ưu tiên.",
		Features:   []string{"Workspace không giới hạn", "Thành viên không giới hạn", "Phòng không giới hạn", "10 AI agent", "3.000 credit AI mỗi tháng", "Sandbox/VPS riêng tại Việt Nam"},
		Workspaces: Unlimited, Members: Unlimited, Rooms: Unlimited, Bots: 10,
		IncludedCredits: 3000, TurnCap: 100, MaxTurnCap: 500, Concurrency: 8, MaxTier: "T2", EmailPerDay: 10000, StorageGB: 100},
	{ID: PlanInternal, Name: "Internal", Blurb: "Workspace của người vận hành máy.",
		Workspaces: Unlimited, Members: Unlimited, Rooms: Unlimited, Bots: Unlimited,
		IncludedCredits: Unlimited, TurnCap: Unlimited, MaxTurnCap: Unlimited, Concurrency: Unlimited, MaxTier: "T2", EmailPerDay: Unlimited, StorageGB: Unlimited},
}

// PlanByID returns a plan, or Free for an id it does not know.
func PlanByID(id string) Plan {
	for _, p := range Plans {
		if p.ID == id {
			return p
		}
	}
	return Plans[0]
}

// PlanLimitError is a refusal because a workspace's plan does not allow more.
type PlanLimitError struct {
	Limit string // members | rooms | bots | workspaces | credits
	Plan  string
	Used  float64
	Max   float64
}

func (e *PlanLimitError) Error() string {
	names := map[string]string{"members": "thành viên", "rooms": "phòng", "bots": "bot", "workspaces": "workspace", "credits": "credit AI"}
	return fmt.Sprintf("gói %s cho tối đa %s %s (đang dùng %s) — nâng gói để thêm",
		PlanByID(e.Plan).Name, trimFloat(e.Max), names[e.Limit], trimFloat(e.Used))
}

func trimFloat(f float64) string {
	s := fmt.Sprintf("%.2f", f)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	return s
}

// ErrPlanLimit matches any *PlanLimitError with errors.Is.
var ErrPlanLimit = errors.New("coord: plan limit reached")

func (e *PlanLimitError) Is(target error) bool { return target == ErrPlanLimit }

const plansSchema = `CREATE TABLE IF NOT EXISTS workspace_subscriptions (
	workspace_id TEXT PRIMARY KEY,
	plan         TEXT NOT NULL,
	status       TEXT NOT NULL DEFAULT 'active',  -- active | canceled
	period_end   TEXT NOT NULL DEFAULT '',        -- '' = no end (manual)
	note         TEXT NOT NULL DEFAULT '',
	updated_by   TEXT NOT NULL DEFAULT '',
	updated_at   TEXT NOT NULL
) STRICT`

// Subscription is a workspace's plan as recorded.
type Subscription struct {
	WorkspaceID string    `json:"workspace_id"`
	Plan        string    `json:"plan"`
	Status      string    `json:"status"`
	PeriodEnd   time.Time `json:"period_end,omitempty"`
	Note        string    `json:"note,omitempty"`
	UpdatedBy   string    `json:"updated_by,omitempty"`
	UpdatedAt   time.Time `json:"updated_at,omitempty"`
}

// WorkspacePlan is the plan in force for a workspace: its recorded plan while
// active and not past its period, Internal for the default workspace, Free
// otherwise.
func (db *DB) WorkspacePlan(workspaceID string) (Plan, error) {
	s, err := db.WorkspaceSubscription(workspaceID)
	if err != nil {
		return Plan{}, err
	}
	return PlanByID(s.Plan), nil
}

// Trusted reports the one workspace whose turns run on the host, outside any
// sandbox: the operator's own. Every other workspace is a customer's and is
// isolated, whatever its plan says. Until 2026-12 this was read off the plan
// (PlanInternal), so a superadmin who gave a customer the Internal plan — a
// comp, a test — took its sandbox away with it, and a plan that could not be
// read let a preview run on the host (docs/design/byo-agents.md, M1). The
// plan is what a workspace pays; this is what it may touch.
func Trusted(workspaceID string) bool { return workspaceID == DefaultWorkspaceID }

// WorkspaceSubscription is the recorded subscription, with the defaults
// filled in for a workspace that has none.
func (db *DB) WorkspaceSubscription(workspaceID string) (Subscription, error) {
	s := Subscription{WorkspaceID: workspaceID, Plan: PlanFree, Status: "active"}
	if workspaceID == DefaultWorkspaceID {
		s.Plan = PlanInternal
	}
	var end, at string
	err := db.conn.QueryRow(`SELECT plan, status, period_end, note, updated_by, updated_at FROM workspace_subscriptions WHERE workspace_id = ?`,
		workspaceID).Scan(&s.Plan, &s.Status, &end, &s.Note, &s.UpdatedBy, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	s.PeriodEnd, s.UpdatedAt = parseTS(end), parseTS(at)
	if s.Status != "active" || (!s.PeriodEnd.IsZero() && time.Now().After(s.PeriodEnd)) {
		// Lapsed: back to Free, the record kept for the superadmin to see.
		s.Plan = PlanFree
		if workspaceID == DefaultWorkspaceID {
			s.Plan = PlanInternal
		}
	}
	return s, nil
}

// SetWorkspacePlan records a workspace's plan — the superadmin's manual
// assignment until a payment provider writes it. A zero periodEnd means no
// end.
func (db *DB) SetWorkspacePlan(workspaceID, plan string, periodEnd time.Time, note, by string) error {
	known := false
	for _, p := range Plans {
		if p.ID == plan {
			known = true
		}
	}
	if !known {
		return fmt.Errorf("coord: no plan %q", plan)
	}
	if _, err := db.WorkspaceByID(workspaceID); err != nil {
		return ErrNotFound
	}
	end := ""
	if !periodEnd.IsZero() {
		end = ts(periodEnd)
	}
	_, err := db.conn.Exec(`INSERT INTO workspace_subscriptions (workspace_id, plan, status, period_end, note, updated_by, updated_at)
		VALUES (?, ?, 'active', ?, ?, ?, ?)
		ON CONFLICT(workspace_id) DO UPDATE SET plan = excluded.plan, status = 'active', period_end = excluded.period_end,
			note = excluded.note, updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		workspaceID, plan, end, note, by, ts(time.Now()))
	return err
}

// WorkspaceUsageInfo is what a workspace has, against its plan.
type WorkspaceUsageInfo struct {
	Plan     Plan          `json:"plan"`
	Sub      Subscription  `json:"subscription"`
	Members  int           `json:"members"`
	Rooms    int           `json:"rooms"`
	Bots     int           `json:"bots"`
	AIUSD    float64       `json:"ai_usd_this_month"`
	Credits  CreditBalance `json:"credits"`
	MonthEnd time.Time     `json:"month_end"`
}

// WorkspaceUsage counts what a workspace uses.
func (db *DB) WorkspaceUsage(workspaceID string) (*WorkspaceUsageInfo, error) {
	sub, err := db.WorkspaceSubscription(workspaceID)
	if err != nil {
		return nil, err
	}
	u := &WorkspaceUsageInfo{Plan: PlanByID(sub.Plan), Sub: sub}
	if err := db.conn.QueryRow(`SELECT
			(SELECT count(*) FROM workspace_members WHERE workspace_id = ? AND member_kind = ?),
			(SELECT count(*) FROM agents WHERE kind = 'hosted' AND workspace_id = ? AND deleted_at = '' AND is_default = 0),
			(SELECT count(*) FROM channels WHERE workspace_id = ? AND kind = ? AND archived_at = '')`,
		workspaceID, MemberUser, workspaceID, workspaceID, ChannelPublic).Scan(&u.Members, &u.Bots, &u.Rooms); err != nil {
		return nil, err
	}
	now := time.Now()
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	u.MonthEnd = start.AddDate(0, 1, 0)
	if u.AIUSD, err = db.workspaceBurn(workspaceID, start); err != nil {
		return nil, err
	}
	if u.Credits, err = db.CreditBalanceOf(workspaceID); err != nil {
		return nil, err
	}
	return u, nil
}

// workspaceBurn is the model spend since a moment in a workspace's rooms.
func (db *DB) workspaceBurn(workspaceID string, since time.Time) (float64, error) {
	b, err := db.BurnSince(since, "")
	if err != nil {
		return 0, err
	}
	total := 0.0
	for _, c := range b.Channels {
		if c.WorkspaceID == workspaceID {
			total += c.CostUSD
		}
	}
	return total, nil
}

func over(limit, used int) bool { return limit != Unlimited && used >= limit }

// checkPlan refuses one more of something a workspace's plan caps.
func (db *DB) checkPlan(workspaceID, limit string) error {
	if workspaceID == "" {
		return nil
	}
	u, err := db.WorkspaceUsage(workspaceID)
	if err != nil {
		return err
	}
	var max, used int
	switch limit {
	case "members":
		max, used = u.Plan.Members, u.Members
	case "rooms":
		max, used = u.Plan.Rooms, u.Rooms
	case "bots":
		max, used = u.Plan.Bots, u.Bots
	default:
		return nil
	}
	if over(max, used) {
		return &PlanLimitError{Limit: limit, Plan: u.Plan.ID, Used: float64(used), Max: float64(max)}
	}
	return nil
}

// CanCreateWorkspace says whether an account may start one more workspace on
// its own: up to the most its best owned plan allows, and one on Free.
func (db *DB) CanCreateWorkspace(accountID string) error {
	wss, err := db.WorkspacesFor(MemberUser, accountID)
	if err != nil {
		return err
	}
	owned, allowed, best := 0, PlanByID(PlanFree).Workspaces, PlanFree
	for _, w := range wss {
		role, err := db.WorkspaceRole(w.ID, MemberUser, accountID)
		if err != nil || role != RoleOwner {
			continue
		}
		owned++
		p, err := db.WorkspacePlan(w.ID)
		if err != nil {
			return err
		}
		if p.Workspaces == Unlimited || p.Workspaces > allowed {
			allowed, best = p.Workspaces, p.ID
		}
	}
	if allowed != Unlimited && owned >= allowed {
		return &PlanLimitError{Limit: "workspaces", Plan: best, Used: float64(owned), Max: float64(allowed)}
	}
	return nil
}

// DeleteWorkspace removes a workspace and its rooms: their messages,
// mentions, memberships, wiki pages and bindings, its invites and plan, and
// everyone's place in it. The accounts stay — one that is in no other
// workspace can then be deleted on its own.
//
// Refused for the machine's default workspace, and for one whose rooms hold
// work — tasks, schedules, deployments: those are records of what agents did
// and spent, and are not swept away with a room.
func (db *DB) DeleteWorkspace(workspaceID string) error {
	if workspaceID == DefaultWorkspaceID {
		return fmt.Errorf("coord: the default workspace cannot be deleted")
	}
	if _, err := db.WorkspaceByID(workspaceID); err != nil {
		return ErrNotFound
	}
	const inWS = `SELECT id FROM channels WHERE workspace_id = ?`
	var work int
	if err := db.conn.QueryRow(`SELECT
			(SELECT count(*) FROM tasks WHERE channel_id IN (`+inWS+`)) +
			(SELECT count(*) FROM schedules WHERE channel_id IN (`+inWS+`)) +
			(SELECT count(*) FROM deployments WHERE channel_id IN (`+inWS+`))`,
		workspaceID, workspaceID, workspaceID).Scan(&work); err != nil {
		return err
	}
	if work > 0 {
		return fmt.Errorf("coord: this workspace's rooms hold %d tasks, schedules or deployments — not deleted", work)
	}
	tx, err := db.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM channel_mentions WHERE message_id IN (SELECT id FROM channel_messages WHERE channel_id IN (` + inWS + `))`,
		`DELETE FROM channel_messages WHERE channel_id IN (` + inWS + `)`,
		`DELETE FROM channel_members WHERE channel_id IN (` + inWS + `)`,
		`DELETE FROM wiki_versions WHERE channel_id IN (` + inWS + `)`,
		`DELETE FROM wiki_links WHERE channel_id IN (` + inWS + `)`,
		`DELETE FROM wiki_pages WHERE channel_id IN (` + inWS + `)`,
		`DELETE FROM channel_repos WHERE channel_id IN (` + inWS + `)`,
		`DELETE FROM channel_telegram WHERE channel_id IN (` + inWS + `)`,
		`DELETE FROM channel_gateways WHERE channel_id IN (` + inWS + `)`,
		`DELETE FROM channels WHERE workspace_id = ?`,
		`DELETE FROM workspace_members WHERE workspace_id = ?`,
		`DELETE FROM workspace_invites WHERE workspace_id = ?`,
		`DELETE FROM workspace_subscriptions WHERE workspace_id = ?`,
		`DELETE FROM credit_ledger WHERE workspace_id = ?`,
		`UPDATE auth_sessions SET workspace_id = '' WHERE workspace_id = ?`,
		`DELETE FROM workspaces WHERE id = ?`,
	} {
		if _, err := tx.Exec(q, workspaceID); err != nil {
			return fmt.Errorf("delete workspace %s: %w", workspaceID, err)
		}
	}
	return tx.Commit()
}
