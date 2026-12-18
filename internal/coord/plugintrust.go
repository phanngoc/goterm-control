package coord

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Project plugin trust (v40): one decision per (project, plugin), for every
// agent, tied to the plugin's content.
//
// Trust used to live in each agent's plugins.yaml, by name. Two faults came
// with that: the owner trusted game-studio for one agent and the other two
// had its skill without its MCP server, and trusting "game-studio" trusted
// every plugin of that name in every repo, through every `git pull`. A row
// here is the owner's yes for this project's copy of the plugin as it was
// when they said it: the fingerprint (plugins.Fingerprint) is checked on
// every turn, and a plugin whose code changed is back to untrusted.
//
// notified_fingerprint (v41) is the changed code the project's room was told
// about since this trust, empty while it has not been told: a trust that went
// stale is announced once, not on every turn and not once per copy of the
// code (ClaimPluginTrustNotice). Trusting again clears it.
const pluginTrustSchema = `
CREATE TABLE IF NOT EXISTS project_plugin_trust (
	channel_id  TEXT NOT NULL,
	plugin      TEXT NOT NULL,
	fingerprint TEXT NOT NULL,
	trusted_by  TEXT NOT NULL DEFAULT '',
	trusted_at  TEXT NOT NULL,
	PRIMARY KEY (channel_id, plugin)
);
`

// PluginTrust is one project's yes for one plugin.
type PluginTrust struct {
	ChannelID   string    `json:"channel_id"`
	Plugin      string    `json:"plugin"`
	Fingerprint string    `json:"fingerprint"`
	TrustedBy   string    `json:"trusted_by"`
	TrustedAt   time.Time `json:"trusted_at"`
	// NotifiedFingerprint is the changed code the room was told needs
	// trusting again; "" when nothing has been announced since this trust.
	NotifiedFingerprint string `json:"notified_fingerprint,omitempty"`
}

func (t PluginTrust) valid() error {
	if strings.TrimSpace(t.ChannelID) == "" || strings.TrimSpace(t.Plugin) == "" || strings.TrimSpace(t.Fingerprint) == "" {
		return fmt.Errorf("plugin trust: channel, plugin and fingerprint are required")
	}
	return nil
}

// TrustProjectPlugin records (or replaces) a project's trust in a plugin. A
// new trust forgets what was announced about the old one: the next change
// to the code is news again.
func (db *DB) TrustProjectPlugin(t PluginTrust) error {
	if err := t.valid(); err != nil {
		return err
	}
	if t.TrustedAt.IsZero() {
		t.TrustedAt = time.Now()
	}
	_, err := db.conn.Exec(`INSERT INTO project_plugin_trust (channel_id, plugin, fingerprint, trusted_by, trusted_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(channel_id, plugin) DO UPDATE SET
			fingerprint = excluded.fingerprint, trusted_by = excluded.trusted_by, trusted_at = excluded.trusted_at,
			notified_fingerprint = ''`,
		t.ChannelID, t.Plugin, t.Fingerprint, t.TrustedBy, ts(t.TrustedAt))
	return err
}

// AddProjectPluginTrust records a trust only where the project has made no
// decision about that plugin yet, and says whether it did. What a migration
// uses: a person's later choice is never overwritten by an old default.
func (db *DB) AddProjectPluginTrust(t PluginTrust) (bool, error) {
	if err := t.valid(); err != nil {
		return false, err
	}
	if t.TrustedAt.IsZero() {
		t.TrustedAt = time.Now()
	}
	res, err := db.conn.Exec(`INSERT INTO project_plugin_trust (channel_id, plugin, fingerprint, trusted_by, trusted_at)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT(channel_id, plugin) DO NOTHING`,
		t.ChannelID, t.Plugin, t.Fingerprint, t.TrustedBy, ts(t.TrustedAt))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// UntrustProjectPlugin withdraws a project's trust; false when there was none.
func (db *DB) UntrustProjectPlugin(channelID, plugin string) (bool, error) {
	res, err := db.conn.Exec(`DELETE FROM project_plugin_trust WHERE channel_id = ? AND plugin = ?`, channelID, plugin)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ProjectPluginTrust lists what one project trusts, by plugin name.
func (db *DB) ProjectPluginTrust(channelID string) ([]PluginTrust, error) {
	return db.queryPluginTrust(`WHERE channel_id = ?`, channelID)
}

// AllProjectPluginTrust lists every project's trust, for listings.
func (db *DB) AllProjectPluginTrust() ([]PluginTrust, error) {
	return db.queryPluginTrust(``)
}

func (db *DB) queryPluginTrust(where string, args ...any) ([]PluginTrust, error) {
	rows, err := db.conn.Query(`SELECT channel_id, plugin, fingerprint, trusted_by, trusted_at, notified_fingerprint
		FROM project_plugin_trust `+where+` ORDER BY channel_id, plugin`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PluginTrust
	for rows.Next() {
		var t PluginTrust
		var at string
		if err := rows.Scan(&t.ChannelID, &t.Plugin, &t.Fingerprint, &t.TrustedBy, &at, &t.NotifiedFingerprint); err != nil {
			return nil, err
		}
		t.TrustedAt = parseTS(at)
		out = append(out, t)
	}
	return out, rows.Err()
}

// ClaimPluginTrustNotice takes the one announcement owed for a trust the
// code moved away from: the project trusted the plugin at fingerprint
// trusted, a load found it at now. True for exactly one caller per trust,
// however many gateways load it at once — the claim is a single conditional
// UPDATE. False when the room was already told since this trust, when the
// trust has since been renewed (the row no longer holds trusted), or when
// now is the trusted code again.
//
// Once per trust, not once per fingerprint: two copies of the plugin that
// differ (two worktrees of the repo, a plugin being edited) would otherwise
// take turns announcing themselves on every load, and after the first notice
// any later change asks for the same thing — trust it again. Trusting again
// (TrustProjectPlugin) clears the record, so the next change is news.
//
// A process that dies between the claim and the post leaves the trust
// claimed and unannounced until it is trusted again; the plugin still shows
// why it is untrusted in `bomclaw plugins show`.
func (db *DB) ClaimPluginTrustNotice(channelID, plugin, trusted, now string) (bool, error) {
	if now == "" || now == trusted {
		return false, nil
	}
	res, err := db.conn.Exec(`UPDATE project_plugin_trust SET notified_fingerprint = ?
		WHERE channel_id = ? AND plugin = ? AND fingerprint = ? AND notified_fingerprint = ''`,
		now, channelID, plugin, trusted)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ReleasePluginTrustNotice hands a claimed announcement back, for when it
// could not be posted: the next load claims it again.
func (db *DB) ReleasePluginTrustNotice(channelID, plugin, now string) error {
	_, err := db.conn.Exec(`UPDATE project_plugin_trust SET notified_fingerprint = ''
		WHERE channel_id = ? AND plugin = ? AND notified_fingerprint = ?`, channelID, plugin, now)
	return err
}

// ProjectRooms lists every project room — a room with a folder — that is
// not archived, in every workspace.
func (db *DB) ProjectRooms() ([]*Channel, error) {
	rows, err := db.conn.Query(`SELECT id, name, kind, purpose, created_by, created_at, archived_at, workspace, workspace_id
		FROM channels WHERE workspace != '' AND archived_at = ''`)
	if err != nil {
		return nil, err
	}
	var rooms []*Channel
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		rooms = append(rooms, c)
	}
	return rooms, rows.Close()
}

// ProjectForDir is the project room a folder belongs to: the room, not
// archived, whose folder is dir or holds it — the deepest one when projects
// nest. Paths are compared as given and with symlinks resolved, so a turn
// that reached the project through a link is still in it. No room: nil, nil.
func (db *DB) ProjectForDir(dir string) (*Channel, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, nil
	}
	rooms, err := db.ProjectRooms()
	if err != nil {
		return nil, err
	}
	forms := pathForms(dir)
	var best *Channel
	bestLen := -1
	for _, c := range rooms {
		for _, root := range pathForms(c.Workspace) {
			for _, d := range forms {
				if pathInside(d, root) && len(root) > bestLen {
					best, bestLen = c, len(root)
				}
			}
		}
	}
	return best, nil
}

// caseInsensitivePaths: the usual file systems of macOS (APFS) and Windows
// ignore case, so ~/goterm-projects/ARCADE is the arcade folder, and a
// comparison that minded case would put a turn there in no project at all.
var caseInsensitivePaths = runtime.GOOS == "darwin" || runtime.GOOS == "windows"

// pathInside says d is root or a folder inside it.
func pathInside(d, root string) bool {
	if len(d) < len(root) {
		return false
	}
	head := d[:len(root)]
	if head != root && !(caseInsensitivePaths && strings.EqualFold(head, root)) {
		return false
	}
	return len(d) == len(root) || d[len(root)] == filepath.Separator || strings.HasSuffix(root, string(filepath.Separator))
}

// pathForms is a folder as written and with its symlinks resolved.
func pathForms(p string) []string {
	if !filepath.IsAbs(p) {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
	}
	p = filepath.Clean(p)
	out := []string{p}
	if real, err := filepath.EvalSymlinks(p); err == nil && real != p {
		out = append(out, real)
	}
	return out
}

// MetaDone says a one-time job recorded under key has run on this database.
func (db *DB) MetaDone(key string) (bool, error) {
	var v string
	err := db.conn.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

// MarkMetaDone records that the one-time job under key has run.
func (db *DB) MarkMetaDone(key string) error {
	_, err := db.conn.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO NOTHING`,
		key, ts(time.Now()))
	return err
}
