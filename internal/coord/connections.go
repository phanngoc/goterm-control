package coord

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Connections: which external services a workspace's agents and published
// apps may call, and who in the workspace may use each (docs/connectors.md).
//
// A connection is a row here; its secret is never here. Secrets live in the
// write-only vault beside the database (internal/vault) and are read only by
// the connector gateway, which puts them on the outgoing request. Nothing in
// coord.db — the database every bomclaw command opens — can reveal a key.
//
// Three kinds, after Lovable:
//
//   - managed: runs on BomClaw's own account (email, web search/read,
//     storage), charged in credit; one per workspace per connector, on by plan.
//   - workspace: the workspace's own account (Stripe, PayOS, Sheets…), made
//     by a workspace admin, private until shared.
//   - personal: one person's account (Gmail, Calendar): only that person's
//     turns may use it, whatever it is shared with.
//
// Every workspace has them, the operator's own (w_default) included
// (v37, docs/connections.md): a connection has a name the agents use, and
// a project binds one connection per connector and environment.
//
// v28; names, bindings, events and requests v37.

// Connection kinds and sharing.
const (
	ConnManaged   = "managed"
	ConnWorkspace = "workspace"
	ConnPersonal  = "personal"

	SharePrivate   = "private"
	ShareWorkspace = "workspace"
	ShareList      = "list"
)

const connectionsSchema = `CREATE TABLE IF NOT EXISTS connector_connections (
	id            TEXT PRIMARY KEY,
	workspace_id  TEXT NOT NULL,
	connector     TEXT NOT NULL,
	kind          TEXT NOT NULL,
	owner_account TEXT NOT NULL DEFAULT '',
	share         TEXT NOT NULL DEFAULT 'private',
	share_with    TEXT NOT NULL DEFAULT '[]',   -- account ids and channel ids, when share = list
	label         TEXT NOT NULL DEFAULT '',
	account_hint  TEXT NOT NULL DEFAULT '',     -- what verify said: "acct_…42 · live", never a key
	status        TEXT NOT NULL DEFAULT 'active',
	verified_at   TEXT NOT NULL DEFAULT '',
	created_by    TEXT NOT NULL DEFAULT '',
	created_at    TEXT NOT NULL
) STRICT`

const connectorRequestsSchema = `CREATE TABLE IF NOT EXISTS connector_requests (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	connection_id TEXT NOT NULL DEFAULT '',
	workspace_id  TEXT NOT NULL,
	connector     TEXT NOT NULL,
	project       TEXT NOT NULL DEFAULT '',
	requester     TEXT NOT NULL DEFAULT '',
	via           TEXT NOT NULL,                -- turn | app
	method        TEXT NOT NULL DEFAULT '',
	host          TEXT NOT NULL DEFAULT '',
	path          TEXT NOT NULL DEFAULT '',
	status        INTEGER NOT NULL DEFAULT 0,
	bytes         INTEGER NOT NULL DEFAULT 0,
	credits       REAL NOT NULL DEFAULT 0,
	at            TEXT NOT NULL
) STRICT`

const appKeysSchema = `CREATE TABLE IF NOT EXISTS app_keys (
	key_hash     TEXT PRIMARY KEY,
	workspace_id TEXT NOT NULL,
	channel_id   TEXT NOT NULL,
	created_at   TEXT NOT NULL,
	revoked_at   TEXT NOT NULL DEFAULT ''
) STRICT`

const emailDomainsSchema = `CREATE TABLE IF NOT EXISTS email_domains (
	workspace_id TEXT NOT NULL,
	domain       TEXT NOT NULL,
	provider_id  TEXT NOT NULL DEFAULT '',     -- the sending provider's id for it
	records      TEXT NOT NULL DEFAULT '[]',   -- DNS records to add (JSON)
	status       TEXT NOT NULL DEFAULT 'pending',
	created_at   TEXT NOT NULL,
	verified_at  TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (workspace_id, domain)
) STRICT`

var connectionIndexes = []string{
	`CREATE INDEX IF NOT EXISTS connector_connections_ws ON connector_connections(workspace_id, connector)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS connector_connections_managed ON connector_connections(workspace_id, connector) WHERE kind = 'managed'`,
	`CREATE INDEX IF NOT EXISTS connector_requests_ws ON connector_requests(workspace_id, at)`,
	`CREATE INDEX IF NOT EXISTS connector_requests_conn ON connector_requests(connector, workspace_id, at)`,
	`CREATE INDEX IF NOT EXISTS app_keys_channel ON app_keys(channel_id)`,
}

func (db *DB) migrateConnections() error {
	for _, q := range []string{connectionsSchema, connectorRequestsSchema, appKeysSchema, emailDomainsSchema} {
		if _, err := db.conn.Exec(q); err != nil {
			return fmt.Errorf("connections: %w", err)
		}
	}
	for _, q := range connectionIndexes {
		if _, err := db.conn.Exec(q); err != nil {
			return fmt.Errorf("connections index: %w", err)
		}
	}
	if err := db.migrateConnectionsV37(); err != nil {
		return fmt.Errorf("connections v37: %w", err)
	}
	return nil
}

// Connection is one connected account.
type Connection struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	Connector   string    `json:"connector"`
	Kind        string    `json:"kind"`
	Owner       string    `json:"owner,omitempty"`
	Share       string    `json:"share"`
	ShareWith   []string  `json:"share_with,omitempty"`
	Label       string    `json:"label,omitempty"`
	AccountHint string    `json:"account_hint,omitempty"`
	Status      string    `json:"status"`
	VerifiedAt  time.Time `json:"verified_at,omitempty"`
	CreatedBy   string    `json:"created_by,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	// v37
	Name      string    `json:"name"`       // what agents and the bindings call it: stripe-live
	IsDefault bool      `json:"is_default"` // the one a project gets for its connector when it binds none
	Delivery  string    `json:"delivery"`   // proxy (the gateway puts the key on) | env (raw value into PROD, admin only)
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	RotatedAt time.Time `json:"rotated_at,omitempty"`
}

// Deliveries.
const (
	DeliveryProxy = "proxy"
	DeliveryEnv   = "env"
)

func newConnID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "conn_" + hex.EncodeToString(b)
}

// CreateConnection records a connection (its secret goes to the vault
// separately, under the returned id).
func (db *DB) CreateConnection(c Connection) (*Connection, error) {
	switch c.Kind {
	case ConnManaged, ConnWorkspace, ConnPersonal:
	default:
		return nil, fmt.Errorf("coord: connection kind %q", c.Kind)
	}
	if c.Kind == ConnPersonal && c.Owner == "" {
		return nil, errors.New("coord: a personal connection needs its owner")
	}
	if c.Share == "" {
		c.Share = SharePrivate
	}
	if c.Kind == ConnManaged {
		c.Share = ShareWorkspace
	}
	if _, err := db.WorkspaceByID(c.WorkspaceID); err != nil {
		return nil, ErrNotFound
	}
	if c.Delivery == "" {
		c.Delivery = DeliveryProxy
	}
	if c.Delivery != DeliveryProxy && c.Delivery != DeliveryEnv {
		return nil, fmt.Errorf("coord: delivery %q", c.Delivery)
	}
	c.ID, c.Status, c.CreatedAt = newConnID(), "active", time.Now()
	c.UpdatedAt = c.CreatedAt
	if c.Name == "" {
		c.Name = db.SuggestConnectionName(c.WorkspaceID, c.Connector, c.AccountHint)
	} else if err := db.checkConnName(c.WorkspaceID, "", c.Name); err != nil {
		return nil, err
	}
	// The first connection of a connector is its default.
	var others int
	_ = db.conn.QueryRow(`SELECT count(*) FROM connector_connections WHERE workspace_id = ? AND connector = ? AND kind != 'personal'`,
		c.WorkspaceID, c.Connector).Scan(&others)
	c.IsDefault = others == 0 && c.Kind != ConnPersonal
	sw, _ := json.Marshal(nonNil(c.ShareWith))
	if _, err := db.conn.Exec(`INSERT INTO connector_connections
		(id, workspace_id, connector, kind, owner_account, share, share_with, label, account_hint, status, created_by, created_at,
		 name, is_default, delivery, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'active', ?, ?, ?, ?, ?, ?)`,
		c.ID, c.WorkspaceID, c.Connector, c.Kind, c.Owner, c.Share, string(sw), c.Label, c.AccountHint, c.CreatedBy, ts(c.CreatedAt),
		c.Name, boolInt(c.IsDefault), c.Delivery, ts(c.UpdatedAt)); err != nil {
		return nil, err
	}
	return &c, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func scanConnection(sc interface{ Scan(...any) error }) (*Connection, error) {
	var c Connection
	var sw, verified, created, updated, rotated string
	var def int
	if err := sc.Scan(&c.ID, &c.WorkspaceID, &c.Connector, &c.Kind, &c.Owner, &c.Share, &sw, &c.Label,
		&c.AccountHint, &c.Status, &verified, &c.CreatedBy, &created, &c.Name, &def, &c.Delivery, &updated, &rotated); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(sw), &c.ShareWith)
	c.VerifiedAt, c.CreatedAt = parseTS(verified), parseTS(created)
	c.UpdatedAt, c.RotatedAt, c.IsDefault = parseTS(updated), parseTS(rotated), def != 0
	return &c, nil
}

const connCols = `id, workspace_id, connector, kind, owner_account, share, share_with, label, account_hint, status, verified_at, created_by, created_at,
	name, is_default, delivery, updated_at, rotated_at`

// GetConnection reads one connection.
func (db *DB) GetConnection(id string) (*Connection, error) {
	c, err := scanConnection(db.conn.QueryRow(`SELECT `+connCols+` FROM connector_connections WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// WorkspaceConnections lists a workspace's connections, newest first.
func (db *DB) WorkspaceConnections(workspaceID string) ([]Connection, error) {
	rows, err := db.conn.Query(`SELECT `+connCols+` FROM connector_connections WHERE workspace_id = ? ORDER BY created_at DESC`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Connection
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// SetConnectionShare changes who may use a connection. A managed connection
// is always the whole workspace's; a personal one may be shared, but only
// its owner's turns ever use it (UsableConnection).
func (db *DB) SetConnectionShare(id, share string, with []string) error {
	switch share {
	case SharePrivate, ShareWorkspace, ShareList:
	default:
		return fmt.Errorf("coord: share %q", share)
	}
	sw, _ := json.Marshal(nonNil(with))
	res, err := db.conn.Exec(`UPDATE connector_connections SET share = ?, share_with = ? WHERE id = ? AND kind != 'managed'`, share, string(sw), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkConnectionVerified records what a check of the connection said.
func (db *DB) MarkConnectionVerified(id, hint string) error {
	_, err := db.conn.Exec(`UPDATE connector_connections SET account_hint = ?, verified_at = ?, status = 'active' WHERE id = ?`, hint, ts(time.Now()), id)
	return err
}

// SetConnectionStatus sets active | suspended.
func (db *DB) SetConnectionStatus(id, status string) error {
	_, err := db.conn.Exec(`UPDATE connector_connections SET status = ? WHERE id = ?`, status, id)
	return err
}

// DeleteConnection removes a connection row (the caller removes its secret).
func (db *DB) DeleteConnection(id string) error {
	if _, err := db.conn.Exec(`DELETE FROM connection_bindings WHERE connection_id = ?`, id); err != nil {
		return err
	}
	_, err := db.conn.Exec(`DELETE FROM connector_connections WHERE id = ?`, id)
	return err
}

// Scope is who is asking, as the gateway knows it from a turn or an app key:
// never from anything a model or an app put in a request.
type Scope struct {
	Workspace string `json:"workspace"`
	Channel   string `json:"channel,omitempty"`
	Agent     string `json:"agent,omitempty"`
	Task      string `json:"task,omitempty"`
	Requester string `json:"requester,omitempty"` // account id of the person who asked; "" for schedules and agents
	Via       string `json:"via"`                 // turn | app
	// Env is the environment a connector path resolves in (v37): preview for
	// a turn and a preview server, prod for a published app.
	Env string `json:"env,omitempty"`
}

// ErrNoConnection is a call with no connection the scope may use.
var ErrNoConnection = errors.New("coord: no connection this workspace may use for that connector")

// UsableConnection is the connection a scope may use for a connector:
//
//   - only the scope's own workspace;
//   - a personal connection only when the scope's requester owns it, and
//     never from a published app;
//   - otherwise one shared with the whole workspace, or listed for the
//     requester or the project (channel), or the requester's own.
//
// Personal connections win for their owner (their own Gmail over a shared
// one); then workspace, then managed.
func (db *DB) UsableConnection(s Scope, connector string) (*Connection, error) {
	if s.Workspace == "" {
		return nil, ErrNoConnection
	}
	all, err := db.WorkspaceConnections(s.Workspace)
	if err != nil {
		return nil, err
	}
	rank := func(c Connection) int {
		switch {
		case c.Kind == ConnPersonal:
			return 0
		case c.Kind == ConnWorkspace && c.IsDefault:
			return 1
		case c.Kind == ConnWorkspace:
			return 2
		}
		return 3
	}
	var best *Connection
	for i := range all {
		c := all[i]
		if c.Connector != connector || c.Status != "active" || !connAllowed(c, s) {
			continue
		}
		if best == nil || rank(c) < rank(*best) {
			best = &all[i]
		}
	}
	if best == nil {
		return nil, ErrNoConnection
	}
	return best, nil
}

// ConnAllowed reports whether scope s may use connection c (connAllowed).
func ConnAllowed(c Connection, s Scope) bool { return connAllowed(c, s) }

func connAllowed(c Connection, s Scope) bool {
	if c.WorkspaceID != s.Workspace {
		return false
	}
	if c.Kind == ConnPersonal {
		return s.Via != "app" && s.Requester != "" && c.Owner == s.Requester
	}
	switch c.Share {
	case ShareWorkspace:
		return true
	case ShareList:
		for _, w := range c.ShareWith {
			if (s.Requester != "" && w == s.Requester) || (s.Channel != "" && w == s.Channel) {
				return true
			}
		}
	}
	return s.Requester != "" && c.Owner == s.Requester
}

// ConnectorRequest is one call through the gateway, for the log.
type ConnectorRequest struct {
	ConnectionID, Workspace, Connector, Project, Requester, Via, Method, Host, Path string
	Status                                                                          int
	Bytes                                                                           int64
	Credits                                                                         float64
}

// LogConnectorRequest records a call — never its headers or body.
func (db *DB) LogConnectorRequest(r ConnectorRequest) error {
	_, err := db.conn.Exec(`INSERT INTO connector_requests
		(connection_id, workspace_id, connector, project, requester, via, method, host, path, status, bytes, credits, at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ConnectionID, r.Workspace, r.Connector, r.Project, r.Requester, r.Via, r.Method, r.Host, r.Path, r.Status, r.Bytes, r.Credits, ts(time.Now()))
	return err
}

// ConnectorCallsToday counts a workspace's calls of a connector since local
// midnight (a managed connector's daily cap).
func (db *DB) ConnectorCallsToday(workspaceID, connector string) (int, error) {
	now := time.Now()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	var n int
	err := db.conn.QueryRow(`SELECT count(*) FROM connector_requests WHERE workspace_id = ? AND connector = ? AND at >= ? AND status BETWEEN 200 AND 299`,
		workspaceID, connector, ts(start)).Scan(&n)
	return n, err
}

// PruneConnectorRequests drops log lines older than six months.
func (db *DB) PruneConnectorRequests() error {
	_, err := db.conn.Exec(`DELETE FROM connector_requests WHERE at < ?`, ts(time.Now().AddDate(0, -6, 0)))
	return err
}

// --- app keys: what a published app holds instead of any secret ---

// AppKeyPrefix starts every app key, so a leaked one is recognisable.
const AppKeyPrefix = "bca_"

func hashKey(k string) string {
	h := sha256.Sum256([]byte(k))
	return hex.EncodeToString(h[:])
}

// IssueAppKey makes a new key for a project's published app. Earlier keys
// stay valid for an hour, so a deploy in flight does not break.
//
// env is the environment the key stands for (preview | prod): a connector
// path resolves through the project's binding for that environment.
func (db *DB) IssueAppKey(workspaceID, channelID, env string) (string, error) {
	env = normEnv(env)
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	key := AppKeyPrefix + hex.EncodeToString(b)
	now := time.Now()
	tx, err := db.conn.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE app_keys SET revoked_at = ? WHERE channel_id = ? AND revoked_at = '' AND (env = ? OR (env = '' AND ? = 'prod'))`,
		ts(now.Add(time.Hour)), channelID, env, env); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`INSERT INTO app_keys (key_hash, workspace_id, channel_id, created_at, env) VALUES (?, ?, ?, ?, ?)`,
		hashKey(key), workspaceID, channelID, ts(now), env); err != nil {
		return "", err
	}
	return key, tx.Commit()
}

// AppKeyScope is the scope an app key stands for, or ErrNotFound.
func (db *DB) AppKeyScope(key string) (*Scope, error) {
	if !strings.HasPrefix(key, AppKeyPrefix) {
		return nil, ErrNotFound
	}
	var ws, ch, revoked, env string
	err := db.conn.QueryRow(`SELECT workspace_id, channel_id, revoked_at, env FROM app_keys WHERE key_hash = ?`, hashKey(key)).Scan(&ws, &ch, &revoked, &env)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if revoked != "" && time.Now().After(parseTS(revoked)) {
		return nil, ErrNotFound
	}
	return &Scope{Workspace: ws, Channel: ch, Via: "app", Env: normEnv(env)}, nil
}

// --- email sending domains ---

// EmailDomain is a workspace's own domain for the managed email connector.
type EmailDomain struct {
	WorkspaceID string            `json:"workspace_id"`
	Domain      string            `json:"domain"`
	ProviderID  string            `json:"provider_id,omitempty"`
	Records     []json.RawMessage `json:"records"`
	Status      string            `json:"status"`
	CreatedAt   time.Time         `json:"created_at"`
	VerifiedAt  time.Time         `json:"verified_at,omitempty"`
}

// SaveEmailDomain records (or updates) a workspace's sending domain.
func (db *DB) SaveEmailDomain(d EmailDomain) error {
	recs, _ := json.Marshal(d.Records)
	if d.Records == nil {
		recs = []byte("[]")
	}
	verified := ""
	if !d.VerifiedAt.IsZero() {
		verified = ts(d.VerifiedAt)
	}
	_, err := db.conn.Exec(`INSERT INTO email_domains (workspace_id, domain, provider_id, records, status, created_at, verified_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(workspace_id, domain) DO UPDATE SET provider_id = excluded.provider_id, records = excluded.records,
			status = excluded.status, verified_at = excluded.verified_at`,
		d.WorkspaceID, strings.ToLower(d.Domain), d.ProviderID, string(recs), d.Status, ts(time.Now()), verified)
	return err
}

// EmailDomains lists a workspace's sending domains.
func (db *DB) EmailDomains(workspaceID string) ([]EmailDomain, error) {
	rows, err := db.conn.Query(`SELECT workspace_id, domain, provider_id, records, status, created_at, verified_at
		FROM email_domains WHERE workspace_id = ? ORDER BY created_at`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EmailDomain
	for rows.Next() {
		var d EmailDomain
		var recs, created, verified string
		if err := rows.Scan(&d.WorkspaceID, &d.Domain, &d.ProviderID, &recs, &d.Status, &created, &verified); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(recs), &d.Records)
		d.CreatedAt, d.VerifiedAt = parseTS(created), parseTS(verified)
		out = append(out, d)
	}
	return out, rows.Err()
}

// VerifiedEmailDomain is the workspace's verified sending domain, "" if none.
func (db *DB) VerifiedEmailDomain(workspaceID string) string {
	var d string
	_ = db.conn.QueryRow(`SELECT domain FROM email_domains WHERE workspace_id = ? AND status = 'verified' ORDER BY verified_at LIMIT 1`, workspaceID).Scan(&d)
	return d
}

// DeleteEmailDomain removes a sending domain.
func (db *DB) DeleteEmailDomain(workspaceID, domain string) error {
	_, err := db.conn.Exec(`DELETE FROM email_domains WHERE workspace_id = ? AND domain = ?`, workspaceID, strings.ToLower(domain))
	return err
}

// --- scope checks for tools ---

// ScopeChannel resolves a project a tool was asked about, inside a scope: an
// id, ch_<name> or a name, only among the scope's workspace's rooms. An empty
// ref means the scope's own room.
func (db *DB) ScopeChannel(s Scope, ref string) (*Channel, error) {
	ref = strings.TrimPrefix(strings.TrimSpace(ref), "#")
	if ref == "" {
		ref = s.Channel
	}
	if ref == "" {
		return nil, errors.New("which project? pass project (ch_<name>)")
	}
	try := func(id string) *Channel {
		c, err := db.GetChannel(id)
		if err != nil || c.WorkspaceID != s.Workspace {
			return nil
		}
		return c
	}
	if c := try(ref); c != nil {
		return c, nil
	}
	if !strings.HasPrefix(ref, "ch_") {
		if c := try("ch_" + ref); c != nil {
			return c, nil
		}
	}
	chs, err := db.ListWorkspaceChannels(s.Workspace, "")
	if err == nil {
		for i := range chs {
			if strings.EqualFold(chs[i].Name, ref) {
				return &chs[i], nil
			}
		}
	}
	return nil, fmt.Errorf("no project room %q in this workspace", ref)
}
