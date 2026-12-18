package coord

import (
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Hosted agents: a workspace's own agents (coord v36).
//
// Every agent used to be a gateway process: its own service, config, port
// and database, registered here at startup. Only the operator could make
// one, from a terminal. A hosted agent is a row and nothing more. Its
// workspace's admins add, change and remove it from the dashboard, and
// whichever gateway holds the hosted-runner lease runs its turns (gateway/
// hosted.go), as that agent: its own name, core, model, instructions and
// folder in the workspace's tree (agents/<id>/, layout.go).
//
// Owner decisions of 2026-12-10, which the code below holds to:
//   - a new customer workspace has hosted agents only, one made with it;
//   - a plan caps how many, never which core; the default one is free;
//   - a member never reads an agent's instructions;
//   - a deleted agent can come back for HostedPurgeAfter, then its folder
//     and its rows go;
//   - a workspace holds no key: every turn draws on the owner's pool.

// Agent kinds: a gateway process, or a workspace's hosted agent.
const (
	AgentKindHost   = "host"
	AgentKindHosted = "hosted"
)

// HostedPurgeAfter is how long a deleted hosted agent can be restored.
const HostedPurgeAfter = 7 * 24 * time.Hour

// DefaultCore is what a workspace's first agent runs on.
const DefaultCore = "claude-code"

// Errors a caller turns into a sentence for a person.
var (
	ErrAgentNameTaken  = errors.New("tên agent này đã có trong workspace")
	ErrLastAgent       = errors.New("không xoá được agent cuối cùng của workspace — thêm agent khác trước")
	ErrNotHostedAgent  = errors.New("không phải agent của workspace này")
	ErrAgentNotDeleted = errors.New("agent này chưa bị xoá")
	ErrAgentPurged     = errors.New("agent này đã bị xoá vĩnh viễn")
)

// v36AgentColumns make an agent row able to be a workspace's own.
var v36AgentColumns = []struct{ name, decl string }{
	{"kind", "TEXT NOT NULL DEFAULT 'host'"},
	{"workspace_id", "TEXT NOT NULL DEFAULT ''"},
	{"handle", "TEXT NOT NULL DEFAULT ''"},
	{"core", "TEXT NOT NULL DEFAULT ''"},
	{"system_prompt", "TEXT NOT NULL DEFAULT ''"},
	{"is_default", "INTEGER NOT NULL DEFAULT 0"},
	{"created_by", "TEXT NOT NULL DEFAULT ''"},
	{"created_at", "TEXT NOT NULL DEFAULT ''"},
	{"deleted_at", "TEXT NOT NULL DEFAULT ''"},
	{"purge_at", "TEXT NOT NULL DEFAULT ''"},
	{"purged_at", "TEXT NOT NULL DEFAULT ''"},
}

// HostedAgent is a workspace's own agent.
type HostedAgent struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspace_id"`
	// Handle is what @ names it with inside its workspace: "@claude" in a
	// room of acme is claude-acme. Fixed when the agent is made.
	Handle string `json:"handle"`
	Name   string `json:"name"`
	Core   string `json:"core"`
	Model  string `json:"model"`
	// SystemPrompt is the instructions its admins wrote. Never sent to a
	// workspace member (gateway/hostedagents.go clears it).
	SystemPrompt string    `json:"system_prompt,omitempty"`
	IsDefault    bool      `json:"is_default"`
	CreatedBy    string    `json:"created_by,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	DeletedAt    time.Time `json:"deleted_at,omitzero"`
	PurgeAt      time.Time `json:"purge_at,omitzero"`
	// Paused says why it takes no turns although it is not deleted:
	// "over_plan" — the plan was lowered below the agents it has.
	Paused string `json:"paused,omitempty"`
	// LastSeen is when a runner last carried it.
	LastSeen time.Time `json:"last_seen,omitzero"`
}

// Deleted reports whether it is in the bin (or gone).
func (a *HostedAgent) Deleted() bool { return !a.DeletedAt.IsZero() }

// HostedAgentInput is what an admin sets.
type HostedAgentInput struct {
	Name, Core, Model, SystemPrompt string
}

const hostedCols = `id, workspace_id, handle, display_name, core, model, system_prompt, is_default,
	created_by, created_at, deleted_at, purge_at, last_seen_at`

func scanHosted(s scanner) (*HostedAgent, error) {
	var a HostedAgent
	var def int
	var created, deleted, purge, seen string
	if err := s.Scan(&a.ID, &a.WorkspaceID, &a.Handle, &a.Name, &a.Core, &a.Model, &a.SystemPrompt, &def,
		&a.CreatedBy, &created, &deleted, &purge, &seen); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotHostedAgent
		}
		return nil, err
	}
	a.IsDefault = def != 0
	a.CreatedAt, a.DeletedAt, a.PurgeAt, a.LastSeen = parseTS(created), parseTS(deleted), parseTS(purge), parseTS(seen)
	return &a, nil
}

var handleUnsafe = regexp.MustCompile(`[^a-z0-9]+`)

// AgentHandle turns a name into what @ names it with: "Trợ lý Dev" → tro-ly-dev.
// Always starts with a letter and leaves room for the workspace's slug in the
// id, which a mention must match whole (mentionPattern: at most 32).
func AgentHandle(name string) string {
	h := strings.Trim(handleUnsafe.ReplaceAllString(fold(name), "-"), "-")
	if h == "" || h[0] < 'a' || h[0] > 'z' {
		h = "a" + h
	}
	if len(h) > 16 {
		h = strings.TrimRight(h[:16], "-")
	}
	if len(h) < 2 {
		h += "gent"
	}
	return h
}

// hostedID is the global id of handle in a workspace: <handle>-<slug>, cut to
// what a mention can name, and numbered when that is taken.
func (db *DB) hostedID(ex hostedExec, handle, wsSlug string) (string, error) {
	base := handle + "-" + wsSlug
	if len(base) > 29 {
		base = strings.TrimRight(base[:29], "-")
	}
	for i := 1; i < 100; i++ {
		id := base
		if i > 1 {
			id = fmt.Sprintf("%s-%d", base, i)
		}
		var n int
		if err := ex.QueryRow(`SELECT count(*) FROM agents WHERE id = ?`, id).Scan(&n); err != nil {
			return "", err
		}
		if n == 0 {
			return id, nil
		}
	}
	return "", fmt.Errorf("coord: no free agent id for %s", base)
}

// hostedExec is what both *sql.DB and *sql.Tx offer.
type hostedExec = Execer

// CreateHostedAgent adds an agent to a workspace. The default agent is the one
// a workspace is made with: it does not count against the plan.
func (db *DB) CreateHostedAgent(workspaceID string, in HostedAgentInput, createdBy string, isDefault bool) (*HostedAgent, error) {
	tx, err := db.conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	a, err := db.createHosted(tx, workspaceID, in, createdBy, isDefault)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return db.HostedAgentByID(a.ID)
}

func (db *DB) createHosted(tx *sql.Tx, workspaceID string, in HostedAgentInput, createdBy string, isDefault bool) (*HostedAgent, error) {
	if workspaceID == "" || workspaceID == DefaultWorkspaceID {
		return nil, fmt.Errorf("coord: hosted agents belong to a customer workspace")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len([]rune(name)) > 40 {
		return nil, fmt.Errorf("tên agent phải có 1–40 ký tự")
	}
	if len(in.SystemPrompt) > 20000 {
		return nil, fmt.Errorf("hướng dẫn (system prompt) tối đa 20.000 ký tự")
	}
	core := strings.TrimSpace(in.Core)
	if core == "" {
		core = DefaultCore
	}
	var wsSlug string
	if err := tx.QueryRow(`SELECT slug FROM workspaces WHERE id = ?`, workspaceID).Scan(&wsSlug); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var taken int
	if err := tx.QueryRow(`SELECT count(*) FROM agents WHERE kind = 'hosted' AND workspace_id = ? AND deleted_at = ''
		AND lower(display_name) = lower(?)`, workspaceID, name).Scan(&taken); err != nil {
		return nil, err
	}
	if taken > 0 {
		return nil, ErrAgentNameTaken
	}
	if !isDefault {
		if err := db.checkHostedCap(tx, workspaceID, ""); err != nil {
			return nil, err
		}
	}
	handle := AgentHandle(name)
	// Two agents of one workspace never answer to one @handle.
	for i := 2; ; i++ {
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM agents WHERE kind = 'hosted' AND workspace_id = ? AND purged_at = '' AND handle = ?`,
			workspaceID, handle).Scan(&n); err != nil {
			return nil, err
		}
		if n == 0 {
			break
		}
		handle = fmt.Sprintf("%s%d", strings.TrimRight(AgentHandle(name), "-"), i)
	}
	id, err := db.hostedID(tx, handle, wsSlug)
	if err != nil {
		return nil, err
	}
	now := ts(time.Now())
	def := 0
	if isDefault {
		def = 1
	}
	if _, err := tx.Exec(`INSERT INTO agents (id, display_name, provider, model, ws_addr, workspace, started_at, last_seen_at,
			kind, workspace_id, handle, core, system_prompt, is_default, created_by, created_at)
		VALUES (?, ?, ?, ?, '', '', ?, '', 'hosted', ?, ?, ?, ?, ?, ?, ?)`,
		id, name, CoreProvider(core), strings.TrimSpace(in.Model), now, workspaceID, handle, core, in.SystemPrompt, def, createdBy, now); err != nil {
		return nil, fmt.Errorf("create agent: %w", err)
	}
	if err := joinWorkspace(tx, workspaceID, id, now); err != nil {
		return nil, err
	}
	return &HostedAgent{ID: id, WorkspaceID: workspaceID, Handle: handle, Name: name, Core: core}, nil
}

// joinWorkspace makes agent a member of the workspace and of its #general.
func joinWorkspace(tx *sql.Tx, workspaceID, agent, now string) error {
	if _, err := tx.Exec(`INSERT INTO workspace_members (workspace_id, member_kind, member_id, role, joined_at)
		VALUES (?, 'agent', ?, ?, ?) ON CONFLICT DO NOTHING`, workspaceID, agent, RoleMember, now); err != nil {
		return err
	}
	var gen string
	err := tx.QueryRow(`SELECT id FROM channels WHERE workspace_id = ? AND name = 'general' AND kind = ?
		ORDER BY created_at LIMIT 1`, workspaceID, ChannelPublic).Scan(&gen)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO channel_members (channel_id, member_kind, member_id, joined_at)
		VALUES (?, 'agent', ?, ?) ON CONFLICT DO NOTHING`, gen, agent, now)
	return err
}

// CoreProvider is the agents.provider a core runs as: the name its CLI
// sessions are stored under.
func CoreProvider(core string) string {
	switch core {
	case "claude-code", "":
		return "claude"
	}
	return core
}

// checkHostedCap refuses one more counted agent (all but the default, and
// all but except) on the workspace's plan.
func (db *DB) checkHostedCap(ex hostedExec, workspaceID, except string) error {
	sub, err := db.WorkspaceSubscription(workspaceID)
	if err != nil {
		return err
	}
	plan := PlanByID(sub.Plan)
	var used int
	if err := ex.QueryRow(`SELECT count(*) FROM agents WHERE kind = 'hosted' AND workspace_id = ?
		AND deleted_at = '' AND is_default = 0 AND id != ?`, workspaceID, except).Scan(&used); err != nil {
		return err
	}
	if over(plan.Bots, used) {
		return &PlanLimitError{Limit: "bots", Plan: plan.ID, Used: float64(used), Max: float64(plan.Bots)}
	}
	return nil
}

// HostedAgentByID reads one hosted agent, deleted or not.
func (db *DB) HostedAgentByID(id string) (*HostedAgent, error) {
	a, err := scanHosted(db.conn.QueryRow(`SELECT `+hostedCols+` FROM agents WHERE id = ? AND kind = 'hosted'`, id))
	if err != nil {
		return nil, err
	}
	if err := db.markPaused([]*HostedAgent{a}, a.WorkspaceID); err != nil {
		return nil, err
	}
	return a, nil
}

// HostedAgentIn reads a workspace's agent; one of another workspace is not found.
func (db *DB) HostedAgentIn(workspaceID, id string) (*HostedAgent, error) {
	a, err := db.HostedAgentByID(id)
	if err != nil {
		return nil, err
	}
	if a.WorkspaceID != workspaceID {
		return nil, ErrNotHostedAgent
	}
	return a, nil
}

// HostedAgents lists a workspace's agents, oldest first; withDeleted adds the
// ones in the bin (never the purged).
func (db *DB) HostedAgents(workspaceID string, withDeleted bool) ([]*HostedAgent, error) {
	q := `SELECT ` + hostedCols + ` FROM agents WHERE kind = 'hosted' AND workspace_id = ? AND purged_at = ''`
	if !withDeleted {
		q += ` AND deleted_at = ''`
	}
	rows, err := db.conn.Query(q+` ORDER BY is_default DESC, created_at, id`, workspaceID)
	if err != nil {
		return nil, err
	}
	out, err := scanHostedRows(rows)
	if err != nil {
		return nil, err
	}
	if err := db.markPaused(out, workspaceID); err != nil {
		return nil, err
	}
	return out, nil
}

// ActiveHostedAgents is every hosted agent a runner should carry: not
// deleted, not paused by its plan, in every workspace.
func (db *DB) ActiveHostedAgents() ([]*HostedAgent, error) {
	rows, err := db.conn.Query(`SELECT ` + hostedCols + ` FROM agents WHERE kind = 'hosted' AND deleted_at = ''
		ORDER BY workspace_id, is_default DESC, created_at, id`)
	if err != nil {
		return nil, err
	}
	all, err := scanHostedRows(rows)
	if err != nil {
		return nil, err
	}
	byWS := map[string][]*HostedAgent{}
	var order []string
	for _, a := range all {
		if _, ok := byWS[a.WorkspaceID]; !ok {
			order = append(order, a.WorkspaceID)
		}
		byWS[a.WorkspaceID] = append(byWS[a.WorkspaceID], a)
	}
	var out []*HostedAgent
	for _, ws := range order {
		if err := db.markPaused(byWS[ws], ws); err != nil {
			return nil, err
		}
		for _, a := range byWS[ws] {
			if a.Paused == "" {
				out = append(out, a)
			}
		}
	}
	return out, nil
}

func scanHostedRows(rows *sql.Rows) ([]*HostedAgent, error) {
	defer rows.Close()
	var out []*HostedAgent
	for rows.Next() {
		a, err := scanHosted(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// markPaused sets Paused on the counted agents past the plan's cap, newest
// first: a plan lowered below what a workspace has stops some agents rather
// than deleting any. agents are one workspace's, oldest first.
func (db *DB) markPaused(agents []*HostedAgent, workspaceID string) error {
	if len(agents) == 0 {
		return nil
	}
	sub, err := db.WorkspaceSubscription(workspaceID)
	if err != nil {
		return err
	}
	limit := PlanByID(sub.Plan).Bots
	if limit == Unlimited {
		return nil
	}
	counted := 0
	for _, a := range agents {
		if a.Deleted() || a.IsDefault {
			continue
		}
		counted++
		if counted > limit {
			a.Paused = "over_plan"
		}
	}
	return nil
}

// UpdateHostedAgent changes what an admin may change. The handle and id stay:
// they are how a room's history names it.
func (db *DB) UpdateHostedAgent(workspaceID, id string, in HostedAgentInput) (*HostedAgent, error) {
	a, err := db.HostedAgentIn(workspaceID, id)
	if err != nil {
		return nil, err
	}
	if a.Deleted() {
		return nil, fmt.Errorf("agent này đang ở thùng rác — khôi phục trước khi sửa")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len([]rune(name)) > 40 {
		return nil, fmt.Errorf("tên agent phải có 1–40 ký tự")
	}
	if len(in.SystemPrompt) > 20000 {
		return nil, fmt.Errorf("hướng dẫn (system prompt) tối đa 20.000 ký tự")
	}
	var taken int
	if err := db.conn.QueryRow(`SELECT count(*) FROM agents WHERE kind = 'hosted' AND workspace_id = ? AND deleted_at = ''
		AND lower(display_name) = lower(?) AND id != ?`, workspaceID, name, id).Scan(&taken); err != nil {
		return nil, err
	}
	if taken > 0 {
		return nil, ErrAgentNameTaken
	}
	core := strings.TrimSpace(in.Core)
	if core == "" {
		core = a.Core
	}
	if _, err := db.conn.Exec(`UPDATE agents SET display_name = ?, core = ?, provider = ?, model = ?, system_prompt = ?
		WHERE id = ? AND kind = 'hosted'`, name, core, CoreProvider(core), strings.TrimSpace(in.Model), in.SystemPrompt, id); err != nil {
		return nil, err
	}
	return db.HostedAgentByID(id)
}

// DeleteHostedAgent puts an agent in the bin. It leaves every room at once,
// its unread mentions are dropped and the work queued for it goes back to the
// workspace; its folder and rows stay until PurgeAt. The workspace's last
// agent cannot go, and the default mark moves to the oldest one left.
func (db *DB) DeleteHostedAgent(workspaceID, id string) (*HostedAgent, error) {
	a, err := db.HostedAgentIn(workspaceID, id)
	if err != nil {
		return nil, err
	}
	if a.Deleted() {
		return a, nil
	}
	tx, err := db.conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var left int
	if err := tx.QueryRow(`SELECT count(*) FROM agents WHERE kind = 'hosted' AND workspace_id = ? AND deleted_at = '' AND id != ?`,
		workspaceID, id).Scan(&left); err != nil {
		return nil, err
	}
	if left == 0 {
		return nil, ErrLastAgent
	}
	now := time.Now()
	if _, err := tx.Exec(`UPDATE agents SET deleted_at = ?, purge_at = ?, is_default = 0 WHERE id = ?`,
		ts(now), ts(now.Add(HostedPurgeAfter)), id); err != nil {
		return nil, err
	}
	if a.IsDefault {
		if _, err := tx.Exec(`UPDATE agents SET is_default = 1 WHERE id = (SELECT id FROM agents
			WHERE kind = 'hosted' AND workspace_id = ? AND deleted_at = '' ORDER BY created_at, id LIMIT 1)`, workspaceID); err != nil {
			return nil, err
		}
	}
	if err := leaveEverything(tx, id); err != nil {
		return nil, err
	}
	// Work queued for it — or still in the backlog — is the workspace's
	// again; what it is running ends with its lease (RelaxDeadAssignments),
	// as for any agent that goes away.
	if _, err := tx.Exec(`UPDATE tasks SET assigned_to = '' WHERE assigned_to = ? AND state IN (?, ?)`,
		id, TaskSubmitted, TaskBacklog); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return db.HostedAgentByID(id)
}

func leaveEverything(tx *sql.Tx, id string) error {
	for _, q := range []string{
		`DELETE FROM workspace_members WHERE member_kind = 'agent' AND member_id = ?`,
		`DELETE FROM channel_members WHERE member_kind = 'agent' AND member_id = ?`,
		`UPDATE channel_mentions SET read_at = '` + ts(time.Now()) + `' WHERE member_kind = 'agent' AND member_id = ? AND read_at = ''`,
	} {
		if _, err := tx.Exec(q, id); err != nil {
			return err
		}
	}
	return nil
}

// RestoreHostedAgent takes an agent out of the bin, back into the workspace
// and its #general, if the plan still has room for it.
func (db *DB) RestoreHostedAgent(workspaceID, id string) (*HostedAgent, error) {
	var deleted, purged string
	err := db.conn.QueryRow(`SELECT deleted_at, purged_at FROM agents WHERE id = ? AND kind = 'hosted' AND workspace_id = ?`,
		id, workspaceID).Scan(&deleted, &purged)
	if err == sql.ErrNoRows {
		return nil, ErrNotHostedAgent
	}
	if err != nil {
		return nil, err
	}
	if purged != "" {
		return nil, ErrAgentPurged
	}
	if deleted == "" {
		return nil, ErrAgentNotDeleted
	}
	tx, err := db.conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := db.checkHostedCap(tx, workspaceID, id); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE agents SET deleted_at = '', purge_at = '' WHERE id = ?`, id); err != nil {
		return nil, err
	}
	if err := joinWorkspace(tx, workspaceID, id, ts(time.Now())); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return db.HostedAgentByID(id)
}

// PurgeHostedAgentNow moves a deleted agent's purge to now: the runner's next
// sweep erases it.
func (db *DB) PurgeHostedAgentNow(workspaceID, id string) error {
	res, err := db.conn.Exec(`UPDATE agents SET purge_at = ? WHERE id = ? AND kind = 'hosted' AND workspace_id = ?
		AND deleted_at != '' AND purged_at = ''`, ts(time.Now()), id, workspaceID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAgentNotDeleted
	}
	return nil
}

// HostedAgentsDue are deleted agents whose time to be erased has come.
func (db *DB) HostedAgentsDue(now time.Time) ([]*HostedAgent, error) {
	rows, err := db.conn.Query(`SELECT `+hostedCols+` FROM agents WHERE kind = 'hosted' AND deleted_at != ''
		AND purged_at = '' AND purge_at != '' AND purge_at <= ?`, ts(now))
	if err != nil {
		return nil, err
	}
	return scanHostedRows(rows)
}

// MarkHostedPurged erases what the shared database holds of an agent whose
// folder is gone: its thread sessions, its mentions, its memberships and its
// instructions. The row stays, nameless of anything private, so a room's
// history still says who spoke.
func (db *DB) MarkHostedPurged(id string) error {
	tx, err := db.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM channel_sessions WHERE agent_id = ?`,
		`DELETE FROM channel_mentions WHERE member_kind = 'agent' AND member_id = ?`,
		`DELETE FROM workspace_members WHERE member_kind = 'agent' AND member_id = ?`,
		`DELETE FROM channel_members WHERE member_kind = 'agent' AND member_id = ?`,
	} {
		if _, err := tx.Exec(q, id); err != nil {
			return fmt.Errorf("purge %s: %w", id, err)
		}
	}
	if _, err := tx.Exec(`UPDATE agents SET system_prompt = '', purged_at = ? WHERE id = ? AND kind = 'hosted'`,
		ts(time.Now()), id); err != nil {
		return err
	}
	return tx.Commit()
}

// IsHostedAgent reports whether id is a workspace's agent (in the bin or not).
func (db *DB) IsHostedAgent(id string) bool {
	var n int
	_ = db.conn.QueryRow(`SELECT count(*) FROM agents WHERE id = ? AND kind = 'hosted'`, id).Scan(&n)
	return n > 0
}

// TouchHostedAgents marks agents as carried by a runner now, so the dashboard
// shows them online for as long as one is.
func (db *DB) TouchHostedAgents(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	now := ts(time.Now())
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := []any{now}
	for _, id := range ids {
		args = append(args, id)
	}
	_, err := db.conn.Exec(`UPDATE agents SET last_seen_at = ? WHERE kind = 'hosted' AND id IN (`+ph+`)`, args...)
	return err
}

// workspaceHandles maps the @handles of a room's workspace's agents to ids.
func (db *DB) workspaceHandles(channelID string) (map[string]string, error) {
	rows, err := db.conn.Query(`SELECT a.handle, a.id FROM agents a JOIN channels c ON c.workspace_id = a.workspace_id
		WHERE c.id = ? AND a.kind = 'hosted' AND a.deleted_at = '' AND a.handle != ''`, channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var h, id string
		if err := rows.Scan(&h, &id); err != nil {
			return nil, err
		}
		out[strings.ToLower(h)] = id
	}
	return out, rows.Err()
}

// The hosted runner lease: which gateway runs the workspaces' agents. Held in
// meta as "<agent id>|<expiry>"; renewed by its holder, taken by any eligible
// gateway once it has lapsed. One holder at a time is what keeps two
// gateways from answering one mention.
const hostedRunnerKey = "hosted_runner"

// ClaimHostedRunner takes or renews the lease for agentID; it reports whether
// agentID holds it now.
func (db *DB) ClaimHostedRunner(agentID string, ttl time.Duration) (bool, error) {
	now := time.Now()
	tx, err := db.conn.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var cur string
	err = tx.QueryRow(`SELECT value FROM meta WHERE key = ?`, hostedRunnerKey).Scan(&cur)
	if err != nil && err != sql.ErrNoRows {
		return false, err
	}
	holder, exp := parseLease(cur)
	if holder != "" && holder != agentID && now.Before(exp) {
		return false, nil
	}
	val := agentID + "|" + ts(now.Add(ttl))
	if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, hostedRunnerKey, val); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// ReleaseHostedRunner gives the lease up, so another gateway takes it now
// rather than when it lapses.
func (db *DB) ReleaseHostedRunner(agentID string) error {
	_, err := db.conn.Exec(`DELETE FROM meta WHERE key = ? AND value LIKE ?`, hostedRunnerKey, agentID+"|%")
	return err
}

// HostedRunner names the gateway holding the lease, "" when none does.
func (db *DB) HostedRunner() string {
	var cur string
	if err := db.conn.QueryRow(`SELECT value FROM meta WHERE key = ?`, hostedRunnerKey).Scan(&cur); err != nil {
		return ""
	}
	holder, exp := parseLease(cur)
	if time.Now().After(exp) {
		return ""
	}
	return holder
}

func parseLease(v string) (string, time.Time) {
	holder, exp, ok := strings.Cut(v, "|")
	if !ok {
		return "", time.Time{}
	}
	return holder, parseTS(exp)
}

// migrateHostedAgents (v36) gives every customer workspace made before hosted
// agents its default one, so none is left without an agent of its own.
func (db *DB) migrateHostedAgents() error {
	for _, c := range v36AgentColumns {
		if err := db.ensureColumn("agents", c.name, c.decl); err != nil {
			return err
		}
	}
	if _, err := db.conn.Exec(`CREATE INDEX IF NOT EXISTS idx_agents_workspace ON agents(workspace_id, kind)`); err != nil {
		return err
	}
	rows, err := db.conn.Query(`SELECT w.id, w.created_by FROM workspaces w WHERE w.id != ?
		AND NOT EXISTS (SELECT 1 FROM agents a WHERE a.kind = 'hosted' AND a.workspace_id = w.id)`, DefaultWorkspaceID)
	if err != nil {
		return err
	}
	type ws struct{ id, by string }
	var todo []ws
	for rows.Next() {
		var w ws
		if err := rows.Scan(&w.id, &w.by); err != nil {
			rows.Close()
			return err
		}
		todo = append(todo, w)
	}
	rows.Close()
	for _, w := range todo {
		if _, err := db.CreateHostedAgent(w.id, DefaultHostedAgent(), w.by, true); err != nil {
			return fmt.Errorf("default agent of %s: %w", w.id, err)
		}
	}
	return nil
}

// DefaultHostedAgent is the agent a workspace is made with.
func DefaultHostedAgent() HostedAgentInput {
	return HostedAgentInput{Name: "Claude", Core: DefaultCore}
}
