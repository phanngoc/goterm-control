package coord

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// A workspace's internet policy: what its sandboxed turns may reach, chosen
// by its owners and admins. The egress proxy enforces it (internal/egress);
// this is where it is kept, read when a turn starts, so a change applies
// from the next turn. Workspaces never set are open: an agent that cannot
// read the web cannot do most of what it is asked.
//
// Blocked destinations are kept per workspace too, so its admins see what
// their policy stopped and can allow it from the same page — the way Devin
// asks for access when its security profile refuses a host.

// Network modes; the same strings as egress.Mode*.
const (
	NetworkOpen      = "open"
	NetworkAllowlist = "allowlist"
	NetworkOff       = "off"
)

// ErrNetworkMode is a mode that is none of the three.
var ErrNetworkMode = errors.New("coord: unknown network mode")

// maxBlockHosts is how many blocked hosts a workspace keeps, newest first.
const maxBlockHosts = 200

const networkSchema = `
CREATE TABLE IF NOT EXISTS workspace_network (
	workspace_id TEXT PRIMARY KEY,
	mode         TEXT NOT NULL DEFAULT 'open',
	allow        TEXT NOT NULL DEFAULT '[]',
	deny         TEXT NOT NULL DEFAULT '[]',
	updated_by   TEXT NOT NULL DEFAULT '',
	updated_at   TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS egress_blocks (
	workspace_id TEXT NOT NULL,
	host         TEXT NOT NULL,
	reason       TEXT NOT NULL,
	count        INTEGER NOT NULL DEFAULT 0,
	first_at     TEXT NOT NULL,
	last_at      TEXT NOT NULL,
	last_agent   TEXT NOT NULL DEFAULT '',
	last_channel TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (workspace_id, host)
);
CREATE INDEX IF NOT EXISTS egress_blocks_recent ON egress_blocks (workspace_id, last_at DESC);
`

// WorkspaceNetwork is a workspace's internet policy.
type WorkspaceNetwork struct {
	WorkspaceID string   `json:"workspace_id"`
	Mode        string   `json:"mode"`
	Allow       []string `json:"allow"`
	Deny        []string `json:"deny"`
	UpdatedBy   string   `json:"updated_by,omitempty"`
	// UpdatedAt is zero for a workspace whose admins never set a policy.
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

// WorkspaceNetwork returns a workspace's policy, open when none was set.
func (db *DB) WorkspaceNetwork(workspaceID string) (WorkspaceNetwork, error) {
	n := WorkspaceNetwork{WorkspaceID: workspaceID, Mode: NetworkOpen, Allow: []string{}, Deny: []string{}}
	var allow, deny, at string
	err := db.conn.QueryRow(`SELECT mode, allow, deny, updated_by, updated_at FROM workspace_network WHERE workspace_id = ?`,
		workspaceID).Scan(&n.Mode, &allow, &deny, &n.UpdatedBy, &at)
	if err == sql.ErrNoRows {
		return n, nil
	}
	if err != nil {
		return n, err
	}
	_ = json.Unmarshal([]byte(allow), &n.Allow)
	_ = json.Unmarshal([]byte(deny), &n.Deny)
	if n.Allow == nil {
		n.Allow = []string{}
	}
	if n.Deny == nil {
		n.Deny = []string{}
	}
	n.UpdatedAt = parseTS(at)
	return n, nil
}

// SetWorkspaceNetwork stores a policy. The lists are taken as given: the
// caller cleans them (egress.CleanPatterns).
func (db *DB) SetWorkspaceNetwork(n WorkspaceNetwork, by string) error {
	switch n.Mode {
	case NetworkOpen, NetworkAllowlist, NetworkOff:
	default:
		return fmt.Errorf("%w: %q (open, allowlist or off)", ErrNetworkMode, n.Mode)
	}
	if _, err := db.WorkspaceByID(n.WorkspaceID); err != nil {
		return err
	}
	if n.Allow == nil {
		n.Allow = []string{}
	}
	if n.Deny == nil {
		n.Deny = []string{}
	}
	allow, _ := json.Marshal(n.Allow)
	deny, _ := json.Marshal(n.Deny)
	_, err := db.conn.Exec(`INSERT INTO workspace_network (workspace_id, mode, allow, deny, updated_by, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(workspace_id) DO UPDATE SET mode = excluded.mode, allow = excluded.allow, deny = excluded.deny,
			updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		n.WorkspaceID, n.Mode, string(allow), string(deny), by, ts(time.Now()))
	return err
}

// EgressBlock is a destination a workspace's turns were refused.
type EgressBlock struct {
	Host        string    `json:"host"`
	Reason      string    `json:"reason"`
	Count       int       `json:"count"`
	FirstAt     time.Time `json:"first_at"`
	LastAt      time.Time `json:"last_at"`
	LastAgent   string    `json:"last_agent,omitempty"`
	LastChannel string    `json:"last_channel,omitempty"`
}

// RecordEgressBlock counts one refusal. Only the newest maxBlockHosts hosts
// of a workspace are kept.
func (db *DB) RecordEgressBlock(workspaceID, host, reason, agent, channel string) error {
	host = strings.ToLower(strings.TrimSpace(host))
	if workspaceID == "" || host == "" {
		return nil
	}
	now := ts(time.Now())
	if _, err := db.conn.Exec(`INSERT INTO egress_blocks (workspace_id, host, reason, count, first_at, last_at, last_agent, last_channel)
		VALUES (?, ?, ?, 1, ?, ?, ?, ?)
		ON CONFLICT(workspace_id, host) DO UPDATE SET reason = excluded.reason, count = count + 1,
			last_at = excluded.last_at, last_agent = excluded.last_agent, last_channel = excluded.last_channel`,
		workspaceID, host, reason, now, now, agent, channel); err != nil {
		return err
	}
	_, err := db.conn.Exec(`DELETE FROM egress_blocks WHERE workspace_id = ? AND host NOT IN
		(SELECT host FROM egress_blocks WHERE workspace_id = ? ORDER BY last_at DESC LIMIT ?)`,
		workspaceID, workspaceID, maxBlockHosts)
	return err
}

// EgressBlocks lists a workspace's refused destinations, most recent first.
func (db *DB) EgressBlocks(workspaceID string, limit int) ([]EgressBlock, error) {
	if limit <= 0 || limit > maxBlockHosts {
		limit = maxBlockHosts
	}
	rows, err := db.conn.Query(`SELECT host, reason, count, first_at, last_at, last_agent, last_channel
		FROM egress_blocks WHERE workspace_id = ? ORDER BY last_at DESC LIMIT ?`, workspaceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EgressBlock{}
	for rows.Next() {
		var b EgressBlock
		var first, last string
		if err := rows.Scan(&b.Host, &b.Reason, &b.Count, &first, &last, &b.LastAgent, &b.LastChannel); err != nil {
			return nil, err
		}
		b.FirstAt, b.LastAt = parseTS(first), parseTS(last)
		out = append(out, b)
	}
	return out, rows.Err()
}

// ClearEgressBlocks forgets refusals of the given hosts: they were allowed,
// or an admin dismissed them.
func (db *DB) ClearEgressBlocks(workspaceID string, hosts ...string) error {
	for _, h := range hosts {
		if _, err := db.conn.Exec(`DELETE FROM egress_blocks WHERE workspace_id = ? AND host = ?`,
			workspaceID, strings.ToLower(strings.TrimSpace(h))); err != nil {
			return err
		}
	}
	return nil
}
