package coord

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The deployments ledger: every publish, rollback and preview a project ever
// had, with its log. It is also the queue and the lock — whoever wants a
// deploy (the Publish button, an agent's tool, the CLI, a pipeline, a GitHub
// push) only inserts a row, and exactly one process at a time runs the rows
// of one project. Before this each process kept its own in-memory "a deploy
// is running" flag, so the dashboard and an agent could publish the same
// project at once, and nothing was left of a deploy once the next one began.
//
// The lock is the partial unique index below: a second row of the same
// (channel, slot) cannot become 'running', whichever process tries.

// Deployment statuses.
const (
	DeployQueued    = "queued"
	DeployRunning   = "running"
	DeploySucceeded = "succeeded"
	DeployFailed    = "failed"
	DeployCancelled = "cancelled"
)

// Deployment kinds.
const (
	DeployKindDeploy   = "deploy"
	DeployKindRollback = "rollback" // back to an earlier deployment
	DeployKindDestroy  = "destroy"  // remove a preview
)

// deployLogMax caps a stored log; the tail is what explains a failure.
const deployLogMax = 512 << 10

var deploySchema = []string{
	`CREATE TABLE IF NOT EXISTS deployments (
		id           TEXT PRIMARY KEY,
		channel_id   TEXT NOT NULL,
		slot         TEXT NOT NULL DEFAULT '',
		kind         TEXT NOT NULL DEFAULT 'deploy',
		status       TEXT NOT NULL DEFAULT 'queued',
		priority     INTEGER NOT NULL DEFAULT 0,
		trigger      TEXT NOT NULL DEFAULT '',
		actor_kind   TEXT NOT NULL DEFAULT '',
		actor_id     TEXT NOT NULL DEFAULT '',
		commit_sha   TEXT NOT NULL DEFAULT '',
		branch       TEXT NOT NULL DEFAULT '',
		subject      TEXT NOT NULL DEFAULT '',
		source       TEXT NOT NULL DEFAULT '',
		dirty        INTEGER NOT NULL DEFAULT 0,
		with_db      INTEGER NOT NULL DEFAULT 0,
		dry_run      INTEGER NOT NULL DEFAULT 0,
		allow_dirty  INTEGER NOT NULL DEFAULT 0,
		target_id    TEXT NOT NULL DEFAULT '',
		pr           INTEGER NOT NULL DEFAULT 0,
		repo         TEXT NOT NULL DEFAULT '',
		provider     TEXT NOT NULL DEFAULT '',
		name         TEXT NOT NULL DEFAULT '',
		url          TEXT NOT NULL DEFAULT '',
		version_id   TEXT NOT NULL DEFAULT '',
		health       TEXT NOT NULL DEFAULT '',
		error        TEXT NOT NULL DEFAULT '',
		log          TEXT NOT NULL DEFAULT '',
		cancel       INTEGER NOT NULL DEFAULT 0,
		worker       TEXT NOT NULL DEFAULT '',
		heartbeat_at TEXT NOT NULL DEFAULT '',
		created_at   TEXT NOT NULL,
		started_at   TEXT NOT NULL DEFAULT '',
		finished_at  TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE INDEX IF NOT EXISTS idx_deployments_channel ON deployments(channel_id, created_at)`,
	`CREATE INDEX IF NOT EXISTS idx_deployments_status ON deployments(status, priority, created_at)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_deployments_running ON deployments(channel_id, slot) WHERE status = 'running'`,
	// PROD as the monitor last saw it: one row per project.
	`CREATE TABLE IF NOT EXISTS deploy_health (
		channel_id TEXT PRIMARY KEY,
		status     TEXT NOT NULL DEFAULT '',
		fails      INTEGER NOT NULL DEFAULT 0,
		since      TEXT NOT NULL DEFAULT '',
		checked_at TEXT NOT NULL DEFAULT '',
		error      TEXT NOT NULL DEFAULT ''
	)`,
}

// Deployment is one row of the ledger.
type Deployment struct {
	ID        string `json:"id"`
	ChannelID string `json:"channel_id"`
	// Slot is which copy of the project this is: "" is PROD, "dev" the
	// project's DEV on this machine (DevSlot), "pr-12" the preview of pull
	// request 12.
	Slot     string `json:"slot,omitempty"`
	Kind     string `json:"kind"`
	Status   string `json:"status"`
	Priority int    `json:"-"`
	// Trigger is what asked: button, agent, cli, pipeline, webhook, auto
	// (a rollback the health gate ordered), schedule.
	Trigger   string `json:"trigger"`
	ActorKind string `json:"actor_kind,omitempty"`
	ActorID   string `json:"actor_id,omitempty"`
	// Commit is what was (or is to be) built. Empty on a queued row means
	// "HEAD when it starts".
	Commit  string `json:"commit,omitempty"`
	Branch  string `json:"branch,omitempty"`
	Subject string `json:"subject,omitempty"`
	// Source is where the files came from: "commit" (a clean checkout of
	// Commit) or "workdir" (the project folder as it was, Dirty files and all).
	Source     string `json:"source,omitempty"`
	Dirty      int    `json:"dirty,omitempty"`
	WithDB     bool   `json:"with_db,omitempty"`
	DryRun     bool   `json:"dry_run,omitempty"`
	AllowDirty bool   `json:"allow_dirty,omitempty"`
	// TargetID is the deployment a rollback goes back to.
	TargetID string `json:"target_id,omitempty"`
	// SkipDev publishes a commit DEV has not passed: a hotfix, when the
	// person said so. ReleaseID is the DEV deployment PROD's version passed as.
	SkipDev   bool   `json:"skip_dev,omitempty"`
	ReleaseID string `json:"release_id,omitempty"`
	PR        int    `json:"pr,omitempty"`
	Repo      string `json:"repo,omitempty"`
	Provider  string `json:"provider,omitempty"`
	Name      string `json:"name,omitempty"`
	URL       string `json:"url,omitempty"`
	// VersionID is the provider's own name for what went live, which is what
	// a rollback hands back to it.
	VersionID string `json:"version_id,omitempty"`
	Health    string `json:"health,omitempty"`
	Error     string `json:"error,omitempty"`
	Cancel    bool   `json:"cancel_requested,omitempty"`
	Worker    string `json:"worker,omitempty"`
	Created   string `json:"created_at"`
	Started   string `json:"started_at,omitempty"`
	Finished  string `json:"finished_at,omitempty"`
}

// Done reports whether the deployment has ended.
func (d *Deployment) Done() bool {
	return d.Status == DeploySucceeded || d.Status == DeployFailed || d.Status == DeployCancelled
}

const deployCols = `id, channel_id, slot, kind, status, priority, trigger, actor_kind, actor_id,
	commit_sha, branch, subject, source, dirty, with_db, dry_run, allow_dirty, target_id, pr, repo,
	provider, name, url, version_id, health, error, cancel, worker, created_at, started_at, finished_at,
	skip_dev, release_id`

func scanDeployment(row interface{ Scan(...any) error }) (*Deployment, error) {
	var d Deployment
	err := row.Scan(&d.ID, &d.ChannelID, &d.Slot, &d.Kind, &d.Status, &d.Priority, &d.Trigger, &d.ActorKind, &d.ActorID,
		&d.Commit, &d.Branch, &d.Subject, &d.Source, &d.Dirty, &d.WithDB, &d.DryRun, &d.AllowDirty, &d.TargetID, &d.PR, &d.Repo,
		&d.Provider, &d.Name, &d.URL, &d.VersionID, &d.Health, &d.Error, &d.Cancel, &d.Worker, &d.Created, &d.Started, &d.Finished,
		&d.SkipDev, &d.ReleaseID)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func newDeployID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "dep_" + hex.EncodeToString(b)
}

func deployNow() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// EnqueueDeployment adds a deployment to the queue. Only what the caller
// asks for is set; the rest is filled in as it runs.
func (db *DB) EnqueueDeployment(d Deployment) (*Deployment, error) {
	if strings.TrimSpace(d.ChannelID) == "" {
		return nil, fmt.Errorf("deployment: channel_id is required")
	}
	if d.Kind == "" {
		d.Kind = DeployKindDeploy
	}
	d.ID, d.Status, d.Created = newDeployID(), DeployQueued, deployNow()
	_, err := db.conn.Exec(`INSERT INTO deployments
		(id, channel_id, slot, kind, status, priority, trigger, actor_kind, actor_id, commit_sha, branch,
		 with_db, dry_run, allow_dirty, target_id, pr, repo, created_at, skip_dev)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.ChannelID, d.Slot, d.Kind, d.Status, d.Priority, d.Trigger, d.ActorKind, d.ActorID, d.Commit, d.Branch,
		d.WithDB, d.DryRun, d.AllowDirty, d.TargetID, d.PR, d.Repo, d.Created, d.SkipDev)
	if err != nil {
		return nil, err
	}
	return db.GetDeployment(d.ID)
}

// GetDeployment reads one row (without its log).
func (db *DB) GetDeployment(id string) (*Deployment, error) {
	d, err := scanDeployment(db.conn.QueryRow(`SELECT `+deployCols+` FROM deployments WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("no deployment %s", id)
	}
	return d, err
}

// DeploymentFilter narrows ListDeployments. Zero fields do not filter.
type DeploymentFilter struct {
	ChannelID string
	Slot      *string // nil: every slot
	Status    string
	Limit     int
}

// ListDeployments returns deployments, newest first.
func (db *DB) ListDeployments(f DeploymentFilter) ([]Deployment, error) {
	q := `SELECT ` + deployCols + ` FROM deployments WHERE 1=1`
	var args []any
	if f.ChannelID != "" {
		q += ` AND channel_id = ?`
		args = append(args, f.ChannelID)
	}
	if f.Slot != nil {
		q += ` AND slot = ?`
		args = append(args, *f.Slot)
	}
	if f.Status != "" {
		q += ` AND status = ?`
		args = append(args, f.Status)
	}
	q += ` ORDER BY created_at DESC, rowid DESC`
	if f.Limit <= 0 {
		f.Limit = 50
	}
	q += fmt.Sprintf(` LIMIT %d`, f.Limit)
	rows, err := db.conn.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Deployment{}
	for rows.Next() {
		d, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// ClaimDeployment makes a queued deployment this worker's, if no other
// deployment of the same project and slot is running. False without an error
// means someone else has it, or the slot is busy: leave it queued.
func (db *DB) ClaimDeployment(id, worker string) (bool, error) {
	now := deployNow()
	res, err := db.conn.Exec(`UPDATE deployments SET status = 'running', worker = ?, started_at = ?, heartbeat_at = ?
		WHERE id = ? AND status = 'queued'`, worker, now, now, id)
	if err != nil {
		// The unique index refusing a second running row is the lock doing
		// its job, not a failure.
		if strings.Contains(strings.ToLower(err.Error()), "unique") || strings.Contains(strings.ToLower(err.Error()), "constraint") {
			return false, nil
		}
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// NextDeployment claims the oldest queued deployment whose slot is free:
// highest priority first, so a rollback the health gate ordered runs before
// publishes that were waiting behind the one that failed. Nil: nothing to do.
func (db *DB) NextDeployment(worker string) (*Deployment, error) {
	rows, err := db.conn.Query(`SELECT d.id FROM deployments d
		WHERE d.status = 'queued' AND NOT EXISTS (
			SELECT 1 FROM deployments r WHERE r.status = 'running' AND r.channel_id = d.channel_id AND r.slot = d.slot)
		ORDER BY d.priority DESC, d.created_at, d.rowid LIMIT 8`)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		ok, err := db.ClaimDeployment(id, worker)
		if err != nil {
			return nil, err
		}
		if ok {
			return db.GetDeployment(id)
		}
	}
	return nil, nil
}

// DeploymentProgress is what a running deployment learns about itself.
type DeploymentProgress struct {
	Commit, Branch, Subject, Source string
	Dirty                           int
	Provider, Name                  string
}

// SetDeploymentProgress records what is being built, once it is known.
func (db *DB) SetDeploymentProgress(id string, p DeploymentProgress) error {
	_, err := db.conn.Exec(`UPDATE deployments SET commit_sha = ?, branch = ?, subject = ?, source = ?, dirty = ?,
		provider = ?, name = ? WHERE id = ?`, p.Commit, p.Branch, p.Subject, p.Source, p.Dirty, p.Provider, p.Name, id)
	return err
}

// BeatDeployment keeps a running deployment alive, stores its log so far,
// and reports whether someone asked for it to be cancelled.
func (db *DB) BeatDeployment(id, logText string) (cancel bool, err error) {
	if _, err = db.conn.Exec(`UPDATE deployments SET heartbeat_at = ?, log = ? WHERE id = ? AND status = 'running'`,
		deployNow(), tailBytes(logText, deployLogMax), id); err != nil {
		return false, err
	}
	err = db.conn.QueryRow(`SELECT cancel FROM deployments WHERE id = ?`, id).Scan(&cancel)
	return cancel, err
}

// DeploymentResult is how a deployment ended.
type DeploymentResult struct {
	Status, URL, VersionID, Health, Error, Log string
}

// FinishDeployment ends a running deployment.
func (db *DB) FinishDeployment(id string, r DeploymentResult) error {
	_, err := db.conn.Exec(`UPDATE deployments SET status = ?, url = ?, version_id = ?, health = ?, error = ?, log = ?,
		finished_at = ? WHERE id = ? AND status = 'running'`,
		r.Status, r.URL, r.VersionID, r.Health, r.Error, tailBytes(r.Log, deployLogMax), deployNow(), id)
	return err
}

// CancelDeployment cancels a queued deployment at once, and asks a running
// one to stop; its worker ends it.
func (db *DB) CancelDeployment(id string) (*Deployment, error) {
	if _, err := db.conn.Exec(`UPDATE deployments SET status = 'cancelled', finished_at = ?, error = 'cancelled before it started'
		WHERE id = ? AND status = 'queued'`, deployNow(), id); err != nil {
		return nil, err
	}
	if _, err := db.conn.Exec(`UPDATE deployments SET cancel = 1 WHERE id = ? AND status = 'running'`, id); err != nil {
		return nil, err
	}
	return db.GetDeployment(id)
}

// DeploymentLog is a deployment's output.
func (db *DB) DeploymentLog(id string) (string, error) {
	var s string
	err := db.conn.QueryRow(`SELECT log FROM deployments WHERE id = ?`, id).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("no deployment %s", id)
	}
	return s, err
}

// ReapDeployments fails running deployments whose worker stopped beating —
// the process was killed mid-deploy — so their project is not locked forever.
func (db *DB) ReapDeployments(stale time.Duration) (int, error) {
	cut := time.Now().UTC().Add(-stale).Format(time.RFC3339Nano)
	res, err := db.conn.Exec(`UPDATE deployments SET status = 'failed', finished_at = ?,
		error = 'the process running this deploy stopped before it finished',
		log = log || char(10) || '✗ the process running this deploy stopped before it finished' || char(10)
		WHERE status = 'running' AND heartbeat_at < ?`, deployNow(), cut)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// LastGoodDeployment is the newest successful real deployment of a slot
// before the given one ("" for the newest of all): what a rollback returns to.
func (db *DB) LastGoodDeployment(channelID, slot, beforeID string) (*Deployment, error) {
	q := `SELECT ` + deployCols + ` FROM deployments WHERE channel_id = ? AND slot = ? AND status = 'succeeded'
		AND dry_run = 0 AND kind != 'destroy'`
	args := []any{channelID, slot}
	if beforeID != "" {
		q += ` AND rowid < (SELECT rowid FROM deployments WHERE id = ?)`
		args = append(args, beforeID)
	}
	q += ` ORDER BY rowid DESC LIMIT 1`
	d, err := scanDeployment(db.conn.QueryRow(q, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return d, err
}

// PruneDeployments keeps the newest keep rows of each project and drops the
// logs of all but the newest keepLogs: a ledger is for reading, not hoarding.
func (db *DB) PruneDeployments(keep, keepLogs int) error {
	if _, err := db.conn.Exec(`DELETE FROM deployments WHERE status IN ('succeeded','failed','cancelled') AND rowid IN (
		SELECT rowid FROM (SELECT rowid, ROW_NUMBER() OVER (PARTITION BY channel_id ORDER BY rowid DESC) AS n FROM deployments)
		WHERE n > ?)`, keep); err != nil {
		return err
	}
	_, err := db.conn.Exec(`UPDATE deployments SET log = '' WHERE log != '' AND rowid IN (
		SELECT rowid FROM (SELECT rowid, ROW_NUMBER() OVER (PARTITION BY channel_id ORDER BY rowid DESC) AS n FROM deployments)
		WHERE n > ?)`, keepLogs)
	return err
}

func tailBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	s = s[len(s)-max:]
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return "… (earlier output dropped)\n" + s
}

// --- ship worker liveness ----------------------------------------------------

// ShipWorkerBeat says a process is serving the deploy queue.
func (db *DB) ShipWorkerBeat(worker string) error {
	_, err := db.conn.Exec(`INSERT INTO meta (key, value) VALUES ('ship_worker', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, worker+"|"+deployNow())
	return err
}

// ShipWorkerAlive reports whether some process served the queue within d.
func (db *DB) ShipWorkerAlive(d time.Duration) bool {
	var v string
	if db.conn.QueryRow(`SELECT value FROM meta WHERE key = 'ship_worker'`).Scan(&v) != nil {
		return false
	}
	_, at, ok := strings.Cut(v, "|")
	if !ok {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	return err == nil && time.Since(t) < d
}

// Meta reads a value kept beside the schema version; "" when unset.
func (db *DB) Meta(key string) string {
	var v string
	_ = db.conn.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	return v
}

// SetMeta stores one.
func (db *DB) SetMeta(key, value string) error {
	_, err := db.conn.Exec(`INSERT INTO meta (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// --- PROD monitor --------------------------------------------------------------

// DeployHealth is PROD as the monitor last saw it.
type DeployHealth struct {
	ChannelID string `json:"channel_id"`
	Status    string `json:"status"` // up | down | ""
	Fails     int    `json:"fails"`
	Since     string `json:"since,omitempty"`
	CheckedAt string `json:"checked_at,omitempty"`
	Error     string `json:"error,omitempty"`
}

// GetDeployHealth reads a project's monitor row; a zero value when unseen.
func (db *DB) GetDeployHealth(channelID string) DeployHealth {
	h := DeployHealth{ChannelID: channelID}
	_ = db.conn.QueryRow(`SELECT status, fails, since, checked_at, error FROM deploy_health WHERE channel_id = ?`,
		channelID).Scan(&h.Status, &h.Fails, &h.Since, &h.CheckedAt, &h.Error)
	return h
}

// SetDeployHealth stores it.
func (db *DB) SetDeployHealth(h DeployHealth) error {
	_, err := db.conn.Exec(`INSERT INTO deploy_health (channel_id, status, fails, since, checked_at, error)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(channel_id) DO UPDATE SET status = excluded.status, fails = excluded.fails,
			since = excluded.since, checked_at = excluded.checked_at, error = excluded.error`,
		h.ChannelID, h.Status, h.Fails, h.Since, h.CheckedAt, h.Error)
	return err
}

// TouchDeployment is a heartbeat without a log write, for the seconds a
// deploy says nothing. It reports a cancel request the same way.
func (db *DB) TouchDeployment(id string) (cancel bool, err error) {
	if _, err = db.conn.Exec(`UPDATE deployments SET heartbeat_at = ? WHERE id = ? AND status = 'running'`,
		deployNow(), id); err != nil {
		return false, err
	}
	err = db.conn.QueryRow(`SELECT cancel FROM deployments WHERE id = ?`, id).Scan(&cancel)
	return cancel, err
}

// PendingDeployments counts a project's queued and running deployments.
func (db *DB) PendingDeployments(channelID string) int {
	var n int
	_ = db.conn.QueryRow(`SELECT COUNT(*) FROM deployments WHERE channel_id = ? AND status IN ('queued','running')`,
		channelID).Scan(&n)
	return n
}
