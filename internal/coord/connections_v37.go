package coord

import (
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Connections, unified (v37; docs/connections.md). Every workspace — the
// operator's w_default too — keeps its accounts as named connections:
//
//   - a name the agents and the dashboard use (stripe-live), suggested by
//     the system from the connector and what verify said, unique in the
//     workspace, renamable;
//   - bindings: a project picks, per connector and environment (all |
//     preview | prod), which connection it uses. A connector path
//     (/connect/stripe/…) resolves through the binding; a name path
//     (/connect/c/stripe-test/…) is explicit and still needs the connection
//     shared with the project;
//   - an event log of what people and agents did to connections (never a
//     value), and requests an agent leaves for an admin when a connection
//     it needs does not exist yet.

const connectionsV37Schema = `
CREATE TABLE IF NOT EXISTS connection_bindings (
	channel_id    TEXT NOT NULL,
	env           TEXT NOT NULL,                -- all | preview | prod
	connector     TEXT NOT NULL,
	connection_id TEXT NOT NULL,
	bound_by      TEXT NOT NULL DEFAULT '',
	bound_kind    TEXT NOT NULL DEFAULT 'person', -- person | agent
	bound_at      TEXT NOT NULL,
	PRIMARY KEY (channel_id, env, connector)
) STRICT;
CREATE INDEX IF NOT EXISTS connection_bindings_conn ON connection_bindings(connection_id);
CREATE TABLE IF NOT EXISTS connection_events (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	workspace_id  TEXT NOT NULL,
	connection_id TEXT NOT NULL DEFAULT '',
	connector     TEXT NOT NULL DEFAULT '',
	action        TEXT NOT NULL,                -- create rotate rename share default delivery bind unbind disable enable delete reveal_env request
	actor         TEXT NOT NULL DEFAULT '',
	actor_kind    TEXT NOT NULL DEFAULT 'person', -- person | agent | system
	project       TEXT NOT NULL DEFAULT '',
	detail        TEXT NOT NULL DEFAULT '',
	at            TEXT NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS connection_events_ws ON connection_events(workspace_id, at);
CREATE TABLE IF NOT EXISTS connection_requests (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	workspace_id  TEXT NOT NULL,
	channel_id    TEXT NOT NULL DEFAULT '',
	connector     TEXT NOT NULL,
	why           TEXT NOT NULL DEFAULT '',
	requested_by  TEXT NOT NULL DEFAULT '',
	status        TEXT NOT NULL DEFAULT 'open',  -- open | done | declined
	connection_id TEXT NOT NULL DEFAULT '',
	created_at    TEXT NOT NULL,
	closed_at     TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX IF NOT EXISTS connection_requests_ws ON connection_requests(workspace_id, status);
`

func (db *DB) migrateConnectionsV37() error {
	for _, c := range []struct{ table, name, decl string }{
		{"connector_connections", "name", "TEXT NOT NULL DEFAULT ''"},
		{"connector_connections", "is_default", "INTEGER NOT NULL DEFAULT 0"},
		{"connector_connections", "delivery", "TEXT NOT NULL DEFAULT 'proxy'"},
		{"connector_connections", "updated_at", "TEXT NOT NULL DEFAULT ''"},
		{"connector_connections", "rotated_at", "TEXT NOT NULL DEFAULT ''"},
		{"app_keys", "env", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := db.ensureColumn(c.table, c.name, c.decl); err != nil {
			return err
		}
	}
	if _, err := db.conn.Exec(connectionsV37Schema); err != nil {
		return err
	}
	// Name the connections made before names existed, oldest first.
	rows, err := db.conn.Query(`SELECT id, workspace_id, connector, account_hint FROM connector_connections WHERE name = '' ORDER BY created_at`)
	if err != nil {
		return err
	}
	type unnamed struct{ id, ws, connector, hint string }
	var todo []unnamed
	for rows.Next() {
		var u unnamed
		if err := rows.Scan(&u.id, &u.ws, &u.connector, &u.hint); err != nil {
			rows.Close()
			return err
		}
		todo = append(todo, u)
	}
	rows.Close()
	for _, u := range todo {
		if _, err := db.conn.Exec(`UPDATE connector_connections SET name = ? WHERE id = ?`,
			db.SuggestConnectionName(u.ws, u.connector, u.hint), u.id); err != nil {
			return err
		}
	}
	// A connector's oldest shared connection is its default, where none is.
	if _, err := db.conn.Exec(`UPDATE connector_connections SET is_default = 1
		WHERE kind != 'personal' AND id IN (
			SELECT c.id FROM connector_connections c
			WHERE c.kind != 'personal' AND NOT EXISTS (
				SELECT 1 FROM connector_connections d WHERE d.workspace_id = c.workspace_id AND d.connector = c.connector AND d.is_default = 1)
			AND c.created_at = (SELECT min(e.created_at) FROM connector_connections e
				WHERE e.workspace_id = c.workspace_id AND e.connector = c.connector AND e.kind != 'personal'))`); err != nil {
		return err
	}
	_, err = db.conn.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS connector_connections_name ON connector_connections(workspace_id, name) WHERE name != ''`)
	return err
}

// Environments a binding is for.
const (
	EnvAll     = "all"
	EnvPreview = "preview"
	EnvProd    = "prod"
)

// normEnv is preview or prod; anything else (an old app key) is prod.
func normEnv(env string) string {
	if env == EnvPreview {
		return EnvPreview
	}
	return EnvProd
}

// ValidBindingEnv reports all | preview | prod.
func ValidBindingEnv(env string) bool {
	return env == EnvAll || env == EnvPreview || env == EnvProd
}

var connNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// ValidConnectionName: lower-case letters, digits and dashes, at most 40.
func ValidConnectionName(n string) bool { return connNameRE.MatchString(n) }

// connMode is what an account hint says about the key's mode.
func connMode(connector, hint string) string {
	h := strings.ToLower(hint)
	switch {
	case strings.Contains(h, "test") || strings.Contains(h, "sandbox"):
		return "test"
	case strings.Contains(h, "live") || strings.Contains(h, "prod"):
		return "live"
	}
	return "main"
}

// SuggestConnectionName is <connector>-<mode>, numbered when the workspace
// already has that name: stripe-live, stripe-live-2.
func (db *DB) SuggestConnectionName(workspaceID, connector, hint string) string {
	base := strings.ToLower(connector) + "-" + connMode(connector, hint)
	if len(base) > 36 {
		base = base[:36]
	}
	name := base
	for i := 2; ; i++ {
		var n int
		_ = db.conn.QueryRow(`SELECT count(*) FROM connector_connections WHERE workspace_id = ? AND name = ?`, workspaceID, name).Scan(&n)
		if n == 0 {
			return name
		}
		name = fmt.Sprintf("%s-%d", base, i)
	}
}

func (db *DB) checkConnName(workspaceID, selfID, name string) error {
	if !ValidConnectionName(name) {
		return fmt.Errorf("tên kết nối %q không hợp lệ: chữ thường, số và dấu gạch, tối đa 40 ký tự", name)
	}
	var id string
	err := db.conn.QueryRow(`SELECT id FROM connector_connections WHERE workspace_id = ? AND name = ?`, workspaceID, name).Scan(&id)
	if err == nil && id != selfID {
		return fmt.Errorf("workspace đã có kết nối tên %q", name)
	}
	return nil
}

// RenameConnection gives a connection a new name, unique in its workspace.
func (db *DB) RenameConnection(id, name string) error {
	c, err := db.GetConnection(id)
	if err != nil {
		return err
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if err := db.checkConnName(c.WorkspaceID, id, name); err != nil {
		return err
	}
	_, err = db.conn.Exec(`UPDATE connector_connections SET name = ?, updated_at = ? WHERE id = ?`, name, ts(time.Now()), id)
	return err
}

// ConnectionByName is a workspace's connection of that name.
func (db *DB) ConnectionByName(workspaceID, name string) (*Connection, error) {
	c, err := scanConnection(db.conn.QueryRow(`SELECT `+connCols+` FROM connector_connections WHERE workspace_id = ? AND name = ?`,
		workspaceID, strings.ToLower(name)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// SetConnectionDefault makes a connection its connector's default in its
// workspace (and no other one). A personal connection is never a default.
func (db *DB) SetConnectionDefault(id string) error {
	c, err := db.GetConnection(id)
	if err != nil {
		return err
	}
	if c.Kind == ConnPersonal {
		return errors.New("a personal connection cannot be the workspace's default")
	}
	tx, err := db.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE connector_connections SET is_default = 0 WHERE workspace_id = ? AND connector = ?`, c.WorkspaceID, c.Connector); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE connector_connections SET is_default = 1, updated_at = ? WHERE id = ?`, ts(time.Now()), id); err != nil {
		return err
	}
	return tx.Commit()
}

// SetConnectionDelivery sets proxy | env. Whether the caller may (env is
// for workspace admins) is the gateway's to check.
func (db *DB) SetConnectionDelivery(id, delivery string) error {
	if delivery != DeliveryProxy && delivery != DeliveryEnv {
		return fmt.Errorf("delivery %q: proxy or env", delivery)
	}
	res, err := db.conn.Exec(`UPDATE connector_connections SET delivery = ?, updated_at = ? WHERE id = ? AND kind = 'workspace'`, delivery, ts(time.Now()), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("only a workspace connection can be delivered as env")
	}
	return nil
}

// MarkConnectionRotated records that a connection's secret was replaced.
func (db *DB) MarkConnectionRotated(id string) error {
	now := ts(time.Now())
	_, err := db.conn.Exec(`UPDATE connector_connections SET rotated_at = ?, updated_at = ? WHERE id = ?`, now, now, id)
	return err
}

// --- bindings ---

// Binding is a project's choice of connection for a connector in an env.
type Binding struct {
	ChannelID    string    `json:"channel_id"`
	Env          string    `json:"env"`
	Connector    string    `json:"connector"`
	ConnectionID string    `json:"connection_id"`
	BoundBy      string    `json:"bound_by"`
	BoundKind    string    `json:"bound_kind"`
	BoundAt      time.Time `json:"bound_at"`
	// Filled when read: the connection's name and whether it is usable.
	Name   string `json:"name,omitempty"`
	Status string `json:"status,omitempty"`
}

// ErrNotShared is a binding to a connection not shared with the project.
var ErrNotShared = errors.New("connection is not shared with this project — an admin shares it on the Connections page")

// BindConnection makes connectionID the project's connection for its
// connector in env (all | preview | prod). The connection must be the
// project's workspace's, active, not personal, and shared with the project.
func (db *DB) BindConnection(channelID, env, connectionID, by, byKind string) (*Binding, error) {
	if !ValidBindingEnv(env) {
		return nil, fmt.Errorf("env %q: all, preview or prod", env)
	}
	ch, err := db.GetChannel(channelID)
	if err != nil {
		return nil, err
	}
	c, err := db.GetConnection(connectionID)
	if err != nil {
		return nil, err
	}
	ws := ch.WorkspaceID
	if ws == "" {
		ws = DefaultWorkspaceID
	}
	if c.WorkspaceID != ws {
		return nil, ErrNotFound
	}
	if c.Kind == ConnPersonal {
		return nil, errors.New("a personal connection is its owner's: a project cannot bind it")
	}
	if c.Status != "active" {
		return nil, fmt.Errorf("connection %s is %s", c.Name, c.Status)
	}
	if !connAllowed(*c, Scope{Workspace: ws, Channel: channelID, Via: "app"}) {
		return nil, ErrNotShared
	}
	if byKind == "" {
		byKind = "person"
	}
	b := Binding{ChannelID: channelID, Env: env, Connector: c.Connector, ConnectionID: c.ID, BoundBy: by, BoundKind: byKind, BoundAt: time.Now(), Name: c.Name, Status: c.Status}
	_, err = db.conn.Exec(`INSERT INTO connection_bindings (channel_id, env, connector, connection_id, bound_by, bound_kind, bound_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(channel_id, env, connector) DO UPDATE SET connection_id = excluded.connection_id,
			bound_by = excluded.bound_by, bound_kind = excluded.bound_kind, bound_at = excluded.bound_at`,
		b.ChannelID, b.Env, b.Connector, b.ConnectionID, b.BoundBy, b.BoundKind, ts(b.BoundAt))
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// UnbindConnection removes a project's binding for a connector in env.
func (db *DB) UnbindConnection(channelID, env, connector string) error {
	_, err := db.conn.Exec(`DELETE FROM connection_bindings WHERE channel_id = ? AND env = ? AND connector = ?`, channelID, env, connector)
	return err
}

// ProjectBindings lists a project's bindings, with each connection's name.
func (db *DB) ProjectBindings(channelID string) ([]Binding, error) {
	return db.bindings(`WHERE b.channel_id = ?`, channelID)
}

// WorkspaceBindings lists the bindings of every project in a workspace.
func (db *DB) WorkspaceBindings(workspaceID string) ([]Binding, error) {
	return db.bindings(`WHERE c.workspace_id = ?`, workspaceID)
}

func (db *DB) bindings(where string, arg string) ([]Binding, error) {
	rows, err := db.conn.Query(`SELECT b.channel_id, b.env, b.connector, b.connection_id, b.bound_by, b.bound_kind, b.bound_at,
		coalesce(c.name, ''), coalesce(c.status, 'deleted')
		FROM connection_bindings b LEFT JOIN connector_connections c ON c.id = b.connection_id `+where+`
		ORDER BY b.channel_id, b.connector, b.env`, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Binding{}
	for rows.Next() {
		var b Binding
		var at string
		if err := rows.Scan(&b.ChannelID, &b.Env, &b.Connector, &b.ConnectionID, &b.BoundBy, &b.BoundKind, &at, &b.Name, &b.Status); err != nil {
			return nil, err
		}
		b.BoundAt = parseTS(at)
		out = append(out, b)
	}
	return out, rows.Err()
}

// binding is the project's connection id for a connector in env: the
// env's own binding, else the all-env one; "" when there is none.
func (db *DB) binding(channelID, env, connector string) string {
	if channelID == "" {
		return ""
	}
	var id string
	_ = db.conn.QueryRow(`SELECT connection_id FROM connection_bindings WHERE channel_id = ? AND connector = ? AND env IN (?, 'all')
		ORDER BY CASE env WHEN 'all' THEN 1 ELSE 0 END LIMIT 1`, channelID, connector, normEnv(env)).Scan(&id)
	return id
}

// ProjectConnectors are the connectors a project has a binding for.
func (db *DB) ProjectConnectors(channelID string) []string {
	rows, err := db.conn.Query(`SELECT DISTINCT connector FROM connection_bindings WHERE channel_id = ? ORDER BY connector`, channelID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if rows.Scan(&c) == nil {
			out = append(out, c)
		}
	}
	return out
}

// ResolveConnection is the connection a scope gets for ref, which is
// either a connector id (stripe) or a connection's name (stripe-test):
//
//   - a name is explicit: the workspace's connection of that name, if the
//     scope may use it (connAllowed);
//   - a connector goes through the project's binding for the scope's env,
//     then the workspace's default, then UsableConnection's ranking.
//
// It returns the connector the connection is for.
func (db *DB) ResolveConnection(s Scope, ref string) (*Connection, error) {
	ref = strings.ToLower(strings.TrimSpace(ref))
	if s.Workspace == "" || ref == "" {
		return nil, ErrNoConnection
	}
	if c, err := db.ConnectionByName(s.Workspace, ref); err == nil && c.Name != c.Connector {
		if c.Status != "active" || !connAllowed(*c, s) {
			return nil, fmt.Errorf("%w: %s is not shared with this project or is disabled", ErrNoConnection, ref)
		}
		return c, nil
	}
	if id := db.binding(s.Channel, s.Env, ref); id != "" {
		c, err := db.GetConnection(id)
		if err == nil && c.Status == "active" && connAllowed(*c, s) {
			return c, nil
		}
	}
	return db.UsableConnection(s, ref)
}

// --- events ---

// ConnectionEvent is one thing done to a connection. Never a value.
type ConnectionEvent struct {
	ID           int64     `json:"id"`
	WorkspaceID  string    `json:"workspace_id"`
	ConnectionID string    `json:"connection_id,omitempty"`
	Connector    string    `json:"connector,omitempty"`
	Action       string    `json:"action"`
	Actor        string    `json:"actor,omitempty"`
	ActorKind    string    `json:"actor_kind"`
	Project      string    `json:"project,omitempty"`
	Detail       string    `json:"detail,omitempty"`
	At           time.Time `json:"at"`
}

// LogConnectionEvent records an event; failures are the caller's to log.
func (db *DB) LogConnectionEvent(e ConnectionEvent) error {
	if e.ActorKind == "" {
		e.ActorKind = "person"
	}
	_, err := db.conn.Exec(`INSERT INTO connection_events (workspace_id, connection_id, connector, action, actor, actor_kind, project, detail, at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, e.WorkspaceID, e.ConnectionID, e.Connector, e.Action, e.Actor, e.ActorKind, e.Project, e.Detail, ts(time.Now()))
	return err
}

// ConnectionEvents lists a workspace's newest events.
func (db *DB) ConnectionEvents(workspaceID string, limit int) ([]ConnectionEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := db.conn.Query(`SELECT id, workspace_id, connection_id, connector, action, actor, actor_kind, project, detail, at
		FROM connection_events WHERE workspace_id = ? ORDER BY id DESC LIMIT ?`, workspaceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConnectionEvent{}
	for rows.Next() {
		var e ConnectionEvent
		var at string
		if err := rows.Scan(&e.ID, &e.WorkspaceID, &e.ConnectionID, &e.Connector, &e.Action, &e.Actor, &e.ActorKind, &e.Project, &e.Detail, &at); err != nil {
			return nil, err
		}
		e.At = parseTS(at)
		out = append(out, e)
	}
	return out, rows.Err()
}

// --- requests ---

// ConnectionRequest is an agent's (or a member's) ask for a connection an
// admin has to make.
type ConnectionRequest struct {
	ID           int64     `json:"id"`
	WorkspaceID  string    `json:"workspace_id"`
	ChannelID    string    `json:"channel_id,omitempty"`
	Connector    string    `json:"connector"`
	Why          string    `json:"why,omitempty"`
	RequestedBy  string    `json:"requested_by,omitempty"`
	Status       string    `json:"status"`
	ConnectionID string    `json:"connection_id,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	ClosedAt     time.Time `json:"closed_at,omitempty"`
}

// RequestConnection records an ask; an open ask for the same connector and
// project is reused, not doubled.
func (db *DB) RequestConnection(r ConnectionRequest) (*ConnectionRequest, error) {
	if r.WorkspaceID == "" || r.Connector == "" {
		return nil, errors.New("a request needs its workspace and connector")
	}
	var id int64
	err := db.conn.QueryRow(`SELECT id FROM connection_requests WHERE workspace_id = ? AND channel_id = ? AND connector = ? AND status = 'open'`,
		r.WorkspaceID, r.ChannelID, r.Connector).Scan(&id)
	if err == nil {
		r.ID, r.Status = id, "open"
		return &r, nil
	}
	r.Status, r.CreatedAt = "open", time.Now()
	res, err := db.conn.Exec(`INSERT INTO connection_requests (workspace_id, channel_id, connector, why, requested_by, status, created_at)
		VALUES (?, ?, ?, ?, ?, 'open', ?)`, r.WorkspaceID, r.ChannelID, r.Connector, r.Why, r.RequestedBy, ts(r.CreatedAt))
	if err != nil {
		return nil, err
	}
	r.ID, _ = res.LastInsertId()
	return &r, nil
}

// ConnectionRequests lists a workspace's requests; status "" means all.
func (db *DB) ConnectionRequests(workspaceID, status string) ([]ConnectionRequest, error) {
	rows, err := db.conn.Query(`SELECT id, workspace_id, channel_id, connector, why, requested_by, status, connection_id, created_at, closed_at
		FROM connection_requests WHERE workspace_id = ? AND (? = '' OR status = ?) ORDER BY id DESC LIMIT 200`, workspaceID, status, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConnectionRequest{}
	for rows.Next() {
		var r ConnectionRequest
		var created, closed string
		if err := rows.Scan(&r.ID, &r.WorkspaceID, &r.ChannelID, &r.Connector, &r.Why, &r.RequestedBy, &r.Status, &r.ConnectionID, &created, &closed); err != nil {
			return nil, err
		}
		r.CreatedAt, r.ClosedAt = parseTS(created), parseTS(closed)
		out = append(out, r)
	}
	return out, rows.Err()
}

// CloseConnectionRequest marks a request done (with the connection made)
// or declined.
func (db *DB) CloseConnectionRequest(workspaceID string, id int64, status, connectionID string) error {
	if status != "done" && status != "declined" {
		return fmt.Errorf("status %q: done or declined", status)
	}
	res, err := db.conn.Exec(`UPDATE connection_requests SET status = ?, connection_id = ?, closed_at = ? WHERE id = ? AND workspace_id = ?`,
		status, connectionID, ts(time.Now()), id, workspaceID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// closeRequestsFor marks every open request for a connector done once a
// connection for it exists.
func (db *DB) CloseRequestsFor(workspaceID, connector, connectionID string) {
	_, _ = db.conn.Exec(`UPDATE connection_requests SET status = 'done', connection_id = ?, closed_at = ?
		WHERE workspace_id = ? AND connector = ? AND status = 'open'`, connectionID, ts(time.Now()), workspaceID, connector)
}

// SetConnectionLabel sets a connection's free-text note.
func (db *DB) SetConnectionLabel(id, label string) error {
	_, err := db.conn.Exec(`UPDATE connector_connections SET label = ?, updated_at = ? WHERE id = ?`, label, ts(time.Now()), id)
	return err
}
