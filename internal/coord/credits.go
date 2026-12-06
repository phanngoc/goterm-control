package coord

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// AI credit: what a workspace's turns cost it.
//
// A customer never sees a model or a dollar. A turn spends credit, and
// credit is what the plan includes each month plus what was bought. One
// credit is 1.000đ at sale. A run's credit is its tokens at API list price
// (models.CostUSD), converted at CreditVNDPerUSD and marked up by
// CreditMarkup, plus the minutes the turn's sandbox ran at
// SandboxCreditsPerMinute. Which account in the pool served the turn does
// not matter: a subscription-served turn is charged the same.
//
// The ledger is append-only. Spending is written by SettleCredits, which
// walks finished runs in the trace store and puts each down to the workspace
// it was for (through the same attribution as the token-burn page), once —
// a unique index on (run_id, kind) makes three gateways settling at the same
// time harmless. Each spend records how much came out of the month's
// included credit and how much out of bought credit, so a balance is a sum,
// never a recomputation of who should have paid what.
//
// The default workspace is Internal: its runs are recorded (the owner sees
// what everything cost) but nothing is ever refused for credit there.
//
// v27.

// Credit economics. Constants in code, like plan limits: changing them is a
// deploy, not a migration.
const (
	CreditVNDPerUSD         = 26300.0 // planning rate: Vietcombank sell 26.090 (2026-10-15) + headroom
	CreditMarkup            = 1.6     // AI margin 37.5%
	CreditVND               = 1000.0  // sale value of one credit
	SandboxCreditsPerMinute = 0.1     // one sandbox slot (1 vCPU, 1GB) for a minute
)

// CreditsPerUSD is how many credits one dollar of API cost is charged as.
const CreditsPerUSD = CreditVNDPerUSD * CreditMarkup / CreditVND

// Ledger kinds.
const (
	CreditToken     = "token"     // a model call
	CreditSandbox   = "sandbox"   // the minutes a turn ran
	CreditPurchase  = "purchase"  // bought (a pack, recorded by the superadmin)
	CreditTrial     = "trial"     // the plan's one-time trial credit
	CreditAdjust    = "adjust"    // a manual correction, either sign
	CreditConnector = "connector" // a managed connector call (email, search, storage)
	CreditBuild     = "build"     // a publish build's sandbox minutes
	CreditAsk       = "ask"       // a one-shot model answer outside a turn (Hỏi wiki)
)

// spendKinds are the ledger kinds that spend credit.
const spendKinds = `'token', 'sandbox', 'connector', 'build', 'ask'`

const creditsSchema = `CREATE TABLE IF NOT EXISTS credit_ledger (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	workspace_id   TEXT NOT NULL,
	kind           TEXT NOT NULL,
	run_id         TEXT NOT NULL DEFAULT '',
	trace_id       TEXT NOT NULL DEFAULT '',
	channel_id     TEXT NOT NULL DEFAULT '',
	requester      TEXT NOT NULL DEFAULT '',
	tier           TEXT NOT NULL DEFAULT '',
	model          TEXT NOT NULL DEFAULT '',
	usd            REAL NOT NULL DEFAULT 0,
	credits        REAL NOT NULL,              -- + added, - spent
	from_included  REAL NOT NULL DEFAULT 0,    -- the part of a spend taken from the month's included credit (<= 0)
	from_purchased REAL NOT NULL DEFAULT 0,    -- the part taken from bought/trial credit (<= 0)
	note           TEXT NOT NULL DEFAULT '',
	created_by     TEXT NOT NULL DEFAULT '',
	created_at     TEXT NOT NULL
) STRICT`

var creditIndexes = []string{
	`CREATE UNIQUE INDEX IF NOT EXISTS credit_ledger_run ON credit_ledger(run_id, kind) WHERE run_id != ''`,
	`CREATE UNIQUE INDEX IF NOT EXISTS credit_ledger_trial ON credit_ledger(workspace_id) WHERE kind = 'trial'`,
	`CREATE INDEX IF NOT EXISTS credit_ledger_ws ON credit_ledger(workspace_id, created_at)`,
	`CREATE INDEX IF NOT EXISTS credit_ledger_trace ON credit_ledger(trace_id) WHERE trace_id != ''`,
}

// creditsSinceKey is when charging began on this database: runs before it
// were never charged and are not settled now.
const creditsSinceKey = "credits_since"

func (db *DB) migrateCredits() error {
	if _, err := db.conn.Exec(creditsSchema); err != nil {
		return fmt.Errorf("credits: %w", err)
	}
	for _, q := range creditIndexes {
		if _, err := db.conn.Exec(q); err != nil {
			return fmt.Errorf("credits index: %w", err)
		}
	}
	// A room's default mode for the router: "" (router decides) | nhanh | ky.
	if err := db.ensureColumn("channels", "ai_mode", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	_, err := db.conn.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO NOTHING`,
		creditsSinceKey, ts(time.Now()))
	return err
}

// CreditBalance is what a workspace may still spend.
type CreditBalance struct {
	Unlimited      bool      `json:"unlimited"`
	Included       float64   `json:"included"`       // this month's allowance
	IncludedLeft   float64   `json:"included_left"`  // of it, not yet spent
	PurchasedLeft  float64   `json:"purchased_left"` // bought + trial, not yet spent
	Total          float64   `json:"total"`          // IncludedLeft + PurchasedLeft
	SpentThisMonth float64   `json:"spent_this_month"`
	MonthEnd       time.Time `json:"month_end"`
}

func monthStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, t.Location())
}

// CreditBalanceOf adds up a workspace's ledger against its plan.
func (db *DB) CreditBalanceOf(workspaceID string) (CreditBalance, error) {
	plan, err := db.WorkspacePlan(workspaceID)
	if err != nil {
		return CreditBalance{}, err
	}
	return db.creditBalance(workspaceID, plan, time.Now())
}

func (db *DB) creditBalance(workspaceID string, plan Plan, now time.Time) (CreditBalance, error) {
	start := monthStart(now)
	b := CreditBalance{MonthEnd: start.AddDate(0, 1, 0), Unlimited: plan.IncludedCredits == Unlimited}
	var incUsed, spent, added, purUsed float64
	if err := db.conn.QueryRow(`SELECT
			COALESCE(SUM(CASE WHEN created_at >= ? THEN -from_included ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN created_at >= ? AND credits < 0 AND kind IN (`+spendKinds+`) THEN -credits ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN kind IN ('purchase', 'trial', 'adjust') THEN credits ELSE 0 END), 0),
			COALESCE(SUM(-from_purchased), 0)
		FROM credit_ledger WHERE workspace_id = ?`, ts(start), ts(start), workspaceID).
		Scan(&incUsed, &spent, &added, &purUsed); err != nil {
		return b, err
	}
	b.SpentThisMonth = round2(spent)
	if b.Unlimited {
		return b, nil
	}
	b.Included = plan.IncludedCredits
	b.IncludedLeft = round2(math.Max(0, plan.IncludedCredits-incUsed))
	b.PurchasedLeft = round2(added - purUsed)
	b.Total = round2(b.IncludedLeft + b.PurchasedLeft)
	return b, nil
}

func round2(f float64) float64 { return math.Round(f*100) / 100 }

// CreditError is a turn refused because the workspace has too little credit.
type CreditError struct {
	Have, Need float64
}

func (e *CreditError) Error() string {
	if e.Have <= 0 {
		return "workspace đã hết credit AI — mua thêm credit hoặc nâng gói để agent làm tiếp"
	}
	return fmt.Sprintf("workspace còn %s credit AI, lượt này cần khoảng %s — mua thêm credit hoặc gõ #nhanh cho việc nhẹ",
		trimFloat(e.Have), trimFloat(e.Need))
}

func (e *CreditError) Is(target error) bool { return target == ErrPlanLimit }

// CheckCredits refuses a turn that the workspace cannot pay for: need is the
// router's estimate of what the turn will spend. Internal and the operator's
// own conversations ("" workspace) are never refused. The plan's trial credit
// is granted here, on the first turn that needs it.
func (db *DB) CheckCredits(workspaceID string, need float64) error {
	if workspaceID == "" {
		return nil
	}
	plan, err := db.WorkspacePlan(workspaceID)
	if err != nil {
		return err
	}
	if plan.IncludedCredits == Unlimited {
		return nil
	}
	if plan.TrialCredits > 0 {
		if err := db.grantTrial(workspaceID, plan); err != nil {
			return err
		}
	}
	b, err := db.creditBalance(workspaceID, plan, time.Now())
	if err != nil {
		return err
	}
	if b.Total <= 0 || b.Total < need {
		return &CreditError{Have: b.Total, Need: need}
	}
	return nil
}

func (db *DB) grantTrial(workspaceID string, plan Plan) error {
	_, err := db.conn.Exec(`INSERT INTO credit_ledger (workspace_id, kind, credits, note, created_by, created_at)
		VALUES (?, 'trial', ?, ?, 'system', ?) ON CONFLICT DO NOTHING`,
		workspaceID, plan.TrialCredits, "credit dùng thử của gói "+plan.Name, ts(time.Now()))
	return err
}

// Charge spends credit outside a model run: a managed connector call or a
// publish build. Split between included and bought credit like any spend.
// Internal workspaces are recorded, never limited.
func (db *DB) Charge(workspaceID, kind string, credits, usd float64, channelID, requester, note string) error {
	if kind != CreditConnector && kind != CreditBuild {
		return fmt.Errorf("coord: charge kind %q", kind)
	}
	return db.chargeLine(workspaceID, kind, "", "", "", credits, usd, channelID, requester, note)
}

// ChargeAsk spends what one model answer outside a turn cost (Hỏi wiki).
// The line gets a trace id of its own, so it is listed as a turn.
func (db *DB) ChargeAsk(workspaceID, model string, credits, usd float64, channelID, requester, note string) error {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return db.chargeLine(workspaceID, CreditAsk, "ask_"+hex.EncodeToString(b), "T0", model, credits, usd, channelID, requester, note)
}

func (db *DB) chargeLine(workspaceID, kind, traceID, tier, model string, credits, usd float64, channelID, requester, note string) error {
	if credits <= 0 || workspaceID == "" {
		return nil
	}
	plan, err := db.WorkspacePlan(workspaceID)
	if err != nil {
		return err
	}
	credits = round4(credits)
	fromInc, fromPur := 0.0, 0.0
	if plan.IncludedCredits != Unlimited {
		b, err := db.creditBalance(workspaceID, plan, time.Now())
		if err != nil {
			return err
		}
		fromInc = math.Min(credits, b.IncludedLeft)
		fromPur = credits - fromInc
	}
	_, err = db.conn.Exec(`INSERT INTO credit_ledger
		(workspace_id, kind, trace_id, tier, model, channel_id, requester, usd, credits, from_included, from_purchased, note, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'system', ?)`,
		workspaceID, kind, traceID, tier, model, channelID, requester, usd, -credits, -fromInc, -fromPur, note, ts(time.Now()))
	return err
}

// GrantCredits records credit added to a workspace — a pack bought
// (CreditPurchase) or a correction (CreditAdjust, either sign).
func (db *DB) GrantCredits(workspaceID, kind string, credits float64, note, by string) error {
	if kind != CreditPurchase && kind != CreditAdjust {
		return fmt.Errorf("coord: grant kind %q", kind)
	}
	if credits == 0 || (kind == CreditPurchase && credits < 0) {
		return fmt.Errorf("coord: grant %v credits", credits)
	}
	if _, err := db.WorkspaceByID(workspaceID); err != nil {
		return ErrNotFound
	}
	_, err := db.conn.Exec(`INSERT INTO credit_ledger (workspace_id, kind, credits, note, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, workspaceID, kind, credits, note, by, ts(time.Now()))
	return err
}

// CreditEntry is one ledger line.
type CreditEntry struct {
	ID        int64     `json:"id"`
	Kind      string    `json:"kind"`
	ChannelID string    `json:"channel_id,omitempty"`
	TraceID   string    `json:"trace_id,omitempty"`
	Requester string    `json:"requester,omitempty"`
	Tier      string    `json:"tier,omitempty"`
	Model     string    `json:"model,omitempty"`
	USD       float64   `json:"usd,omitempty"`
	Credits   float64   `json:"credits"`
	Note      string    `json:"note,omitempty"`
	CreatedBy string    `json:"created_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// CreditTurn is one turn's spend, the many calls of a trace added together.
type CreditTurn struct {
	TraceID   string    `json:"trace_id"`
	ChannelID string    `json:"channel_id,omitempty"`
	Requester string    `json:"requester,omitempty"`
	Tier      string    `json:"tier,omitempty"`
	Kind      string    `json:"kind,omitempty"` // "ask" for a Hỏi wiki answer; "" for an agent turn
	Credits   float64   `json:"credits"`
	At        time.Time `json:"at"`
}

// CreditActivity is a workspace's recent spending per turn and its additions.
func (db *DB) CreditActivity(workspaceID string, limit int) (turns []CreditTurn, grants []CreditEntry, err error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := db.conn.Query(`SELECT trace_id, MAX(channel_id), MAX(requester), MAX(tier),
			MAX(CASE WHEN kind = 'ask' THEN 'ask' ELSE '' END), -SUM(credits), MAX(created_at)
		FROM credit_ledger WHERE workspace_id = ? AND kind IN ('token', 'sandbox', 'ask') AND trace_id != ''
		GROUP BY trace_id ORDER BY MAX(created_at) DESC LIMIT ?`, workspaceID, limit)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var t CreditTurn
		var at string
		if err := rows.Scan(&t.TraceID, &t.ChannelID, &t.Requester, &t.Tier, &t.Kind, &t.Credits, &at); err != nil {
			rows.Close()
			return nil, nil, err
		}
		t.Credits, t.At = round2(t.Credits), parseTS(at)
		turns = append(turns, t)
	}
	rows.Close()
	rows, err = db.conn.Query(`SELECT id, kind, credits, note, created_by, created_at FROM credit_ledger
		WHERE workspace_id = ? AND kind IN ('purchase', 'trial', 'adjust') ORDER BY id DESC LIMIT ?`, workspaceID, limit)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e CreditEntry
		var at string
		if err := rows.Scan(&e.ID, &e.Kind, &e.Credits, &e.Note, &e.CreatedBy, &at); err != nil {
			return nil, nil, err
		}
		e.CreatedAt = parseTS(at)
		grants = append(grants, e)
	}
	return turns, grants, rows.Err()
}

// TraceCredits is what one turn spent so far.
func (db *DB) TraceCredits(traceID string) (float64, error) {
	var c float64
	err := db.conn.QueryRow(`SELECT COALESCE(-SUM(credits), 0) FROM credit_ledger WHERE trace_id = ? AND kind IN ('token', 'sandbox')`,
		traceID).Scan(&c)
	return round2(c), err
}

// TierEstimate is what a turn of a router tier usually spends: the 90th
// percentile of recent turns of that tier, or fallback with too few of them.
func (db *DB) TierEstimate(tier string, fallback float64) float64 {
	rows, err := db.conn.Query(`SELECT -SUM(credits) FROM credit_ledger
		WHERE tier = ? AND kind IN ('token', 'sandbox') AND trace_id != '' AND created_at >= ?
		GROUP BY trace_id`, tier, ts(time.Now().AddDate(0, 0, -30)))
	if err != nil {
		return fallback
	}
	defer rows.Close()
	var xs []float64
	for rows.Next() {
		var x float64
		if rows.Scan(&x) == nil && x > 0 {
			xs = append(xs, x)
		}
	}
	if len(xs) < 5 {
		return fallback
	}
	sort.Float64s(xs)
	return round2(xs[int(math.Ceil(0.9*float64(len(xs))))-1])
}

// PriceFunc turns a call's tokens into USD at API prices; ok false = no price
// known for the model.
type PriceFunc func(model string, input, output, cacheRead, cacheWrite, context int) (usd float64, ok bool)

// SettleCredits charges every finished run that has not been charged yet:
// model calls by their tokens, turn roots by their minutes. It returns how
// many ledger lines it wrote.
func (db *DB) SettleCredits(price PriceFunc) (int, error) {
	var since string
	if err := db.conn.QueryRow(`SELECT value FROM meta WHERE key = ?`, creditsSinceKey).Scan(&since); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, err
	}
	n1, err := db.settleTokens(price, since)
	if err != nil {
		return n1, err
	}
	n2, err := db.settleSandbox(since)
	return n1 + n2, err
}

type settleRun struct {
	id, trace, model, tags, rootTyp, agent string
	in, out, cr, cw, ctx                   int
	cliUSD                                 float64
	durMS                                  int64
	started                                time.Time
}

func (db *DB) settleTokens(price PriceFunc, since string) (int, error) {
	rows, err := db.conn.Query(`SELECT r.id, r.trace_id, r.model, COALESCE(root.tags, ''), COALESCE(root.run_type, ''), r.agent_id,
			r.input_tokens, r.output_tokens, r.cache_read_tokens, r.cache_write_tokens, r.context_tokens, r.cost_usd, r.started_at
		FROM runs r LEFT JOIN runs root ON root.id = r.trace_id
		LEFT JOIN credit_ledger l ON l.run_id = r.id AND l.kind = 'token'
		WHERE r.run_type IN (?, ?) AND r.status != ? AND r.started_at >= ? AND l.id IS NULL
		ORDER BY r.started_at LIMIT 2000`, RunTypeLLM, RunTypeMemory, StatusPending, since)
	if err != nil {
		return 0, fmt.Errorf("settle tokens: %w", err)
	}
	var runs []settleRun
	for rows.Next() {
		var r settleRun
		var started string
		if err := rows.Scan(&r.id, &r.trace, &r.model, &r.tags, &r.rootTyp, &r.agent,
			&r.in, &r.out, &r.cr, &r.cw, &r.ctx, &r.cliUSD, &started); err != nil {
			rows.Close()
			return 0, err
		}
		r.started = parseTS(started)
		runs = append(runs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	at := newBurnAttributor(db)
	n := 0
	for _, r := range runs {
		usd, ok := 0.0, false
		if price != nil {
			usd, ok = price(r.model, r.in, r.out, r.cr, r.cw, r.ctx)
		}
		if !ok {
			// No list price for the model (a custom one): the CLI's own figure
			// is the best there is.
			usd = r.cliUSD
		}
		wrote, err := db.spend(at, r, CreditToken, usd, usd*CreditsPerUSD)
		if err != nil {
			return n, err
		}
		if wrote {
			n++
		}
	}
	return n, nil
}

// settleSandbox charges the minutes of every finished turn root: a room or
// chat turn's chain run, or a task run.
func (db *DB) settleSandbox(since string) (int, error) {
	rows, err := db.conn.Query(`SELECT r.id, r.id, r.tags, r.run_type, r.agent_id, r.duration_ms, r.started_at
		FROM runs r LEFT JOIN credit_ledger l ON l.run_id = r.id AND l.kind = 'sandbox'
		WHERE r.parent_run_id = '' AND r.run_type IN (?, ?) AND r.status != ? AND r.started_at >= ?
		  AND r.duration_ms > 0 AND l.id IS NULL
		ORDER BY r.started_at LIMIT 2000`, RunTypeChain, RunTypeTask, StatusPending, since)
	if err != nil {
		return 0, fmt.Errorf("settle sandbox: %w", err)
	}
	var runs []settleRun
	for rows.Next() {
		var r settleRun
		var started string
		if err := rows.Scan(&r.id, &r.trace, &r.tags, &r.rootTyp, &r.agent, &r.durMS, &started); err != nil {
			rows.Close()
			return 0, err
		}
		r.started = parseTS(started)
		runs = append(runs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	at := newBurnAttributor(db)
	n := 0
	for _, r := range runs {
		minutes := float64(r.durMS) / 60000
		wrote, err := db.spend(at, r, CreditSandbox, 0, minutes*SandboxCreditsPerMinute)
		if err != nil {
			return n, err
		}
		if wrote {
			n++
		}
	}
	return n, nil
}

// spend writes one charge, splitting it between the month's included credit
// and bought credit. A run the operator's own conversations made goes to the
// default workspace.
func (db *DB) spend(at *burnAttributor, r settleRun, kind string, usd, credits float64) (bool, error) {
	where, who := at.attribute(burnCall{agent: r.agent, tags: r.tags, rootTyp: r.rootTyp, trace: r.trace})
	ws := where.workspace
	if ws == "" {
		ws = DefaultWorkspaceID
	}
	channel := ""
	if where.kind == "room" || where.kind == "dm" {
		channel = where.key
	}
	tier := tagValue(r.tags, "tier:")
	credits = round4(credits)

	plan, err := db.WorkspacePlan(ws)
	if err != nil {
		return false, err
	}
	fromInc, fromPur := 0.0, 0.0
	if plan.IncludedCredits != Unlimited && credits > 0 {
		b, err := db.creditBalance(ws, plan, r.started)
		if err != nil {
			return false, err
		}
		fromInc = math.Min(credits, b.IncludedLeft)
		fromPur = credits - fromInc
	}
	res, err := db.conn.Exec(`INSERT INTO credit_ledger
		(workspace_id, kind, run_id, trace_id, channel_id, requester, tier, model, usd, credits, from_included, from_purchased, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'system', ?) ON CONFLICT DO NOTHING`,
		ws, kind, r.id, r.trace, channel, who.key, tier, r.model, usd, -credits, -fromInc, -fromPur, ts(r.started))
	if err != nil {
		return false, fmt.Errorf("charge %s: %w", r.id, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func round4(f float64) float64 { return math.Round(f*10000) / 10000 }

func tagValue(tags, prefix string) string {
	for _, t := range splitTags(tags) {
		if strings.HasPrefix(t, prefix) {
			return strings.TrimPrefix(t, prefix)
		}
	}
	return ""
}

// ChannelAIMode is a room's default router mode: "" (router decides), "nhanh"
// or "ky".
func (db *DB) ChannelAIMode(channelID string) string {
	var mode string
	_ = db.conn.QueryRow(`SELECT ai_mode FROM channels WHERE id = ?`, channelID).Scan(&mode)
	return mode
}

// SetChannelAIMode sets a room's default router mode.
func (db *DB) SetChannelAIMode(channelID, mode string) error {
	switch mode {
	case "", "nhanh", "ky":
	default:
		return fmt.Errorf("coord: ai mode %q (want \"\", nhanh or ky)", mode)
	}
	res, err := db.conn.Exec(`UPDATE channels SET ai_mode = ? WHERE id = ?`, mode, channelID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
