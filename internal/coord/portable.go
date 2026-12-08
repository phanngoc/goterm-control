package coord

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

// Folders the database points at are stored portably, so the database can
// move to another machine — the Mac to a Linux VPS — without rewriting rows:
//
//	~/goterm-projects/trading            under the home of whoever runs bomclaw
//	@ws/w_3d8…/projects/du-an-1          under the workspaces root (sandbox.root)
//	/srv/elsewhere                       anything else, as it was
//
// The Mac's /Users/ngocp/goterm-projects/trading and the VPS's
// /home/bomclaw/goterm-projects/trading are then one row, read differently on
// each. Only folders the system works in are stored this way
// (channels.workspace, channel_repos.path). Text — messages, run logs —
// keeps the paths it was written with: it is history, not configuration.
// docs/workspace-folders.md, "Moving to another machine".

const wsPathPrefix = "@ws/"

// storedRoot is the workspaces root seen from the database (meta), cached
// for code that has no *DB in hand when it reads a row (scanChannel).
var storedRoot atomic.Pointer[string]

// pathRoots are the roots a stored path is resolved against on this machine.
func pathRoots() (home, wsRoot string) {
	home, _ = os.UserHomeDir()
	wsRoot = WorkspacesRoot()
	if wsRoot == "" {
		if p := storedRoot.Load(); p != nil {
			wsRoot = *p
		}
	}
	return filepath.Clean(home), wsRoot
}

// StorePath is the portable form of an absolute folder.
func StorePath(abs string) string {
	if abs == "" || !filepath.IsAbs(abs) {
		return abs
	}
	abs = filepath.Clean(abs)
	home, root := pathRoots()
	// The workspaces root first: it usually sits under the home on a Mac,
	// and its own root is what moves on a VPS (/srv/bomclaw/ws).
	if root != "" {
		if rel, ok := relUnder(abs, root); ok {
			return wsPathPrefix + filepath.ToSlash(rel)
		}
	}
	if home != "" && home != "/" && home != "." {
		if rel, ok := relUnder(abs, home); ok {
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return abs
}

// LoadPath is the folder a stored path names on this machine.
func LoadPath(stored string) string {
	home, root := pathRoots()
	switch {
	case strings.HasPrefix(stored, wsPathPrefix):
		if root == "" {
			return stored // unresolvable here; a caller's stat fails visibly
		}
		return filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(stored, wsPathPrefix)))
	case stored == "~":
		return home
	case strings.HasPrefix(stored, "~/"):
		return filepath.Join(home, filepath.FromSlash(stored[2:]))
	}
	return stored
}

// relUnder is p relative to dir when p is strictly inside it.
func relUnder(p, dir string) (string, bool) {
	dir = filepath.Clean(dir)
	if !strings.HasPrefix(p, dir+string(filepath.Separator)) {
		return "", false
	}
	rel, err := filepath.Rel(dir, p)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", false
	}
	return rel, true
}

// migratePortablePaths (v33) rewrites the folders stored before this as
// absolute paths into the portable form. Idempotent: a portable row stays.
func (db *DB) migratePortablePaths() error {
	db.loadStoredRoot()
	for _, t := range []struct{ table, key, col string }{
		{"channels", "id", "workspace"},
		{"channel_repos", "id", "path"},
	} {
		rows, err := db.conn.Query(`SELECT ` + t.key + `, ` + t.col + ` FROM ` + t.table + ` WHERE ` + t.col + ` != '' AND ` + t.col + ` NOT LIKE '~%' AND ` + t.col + ` NOT LIKE '@ws/%'`)
		if err != nil {
			return err
		}
		type change struct{ key, to string }
		var changes []change
		for rows.Next() {
			var key, p string
			if err := rows.Scan(&key, &p); err != nil {
				rows.Close()
				return err
			}
			if !filepath.IsAbs(p) {
				continue
			}
			if to := StorePath(p); to != p {
				changes = append(changes, change{key, to})
			}
		}
		rows.Close()
		for _, c := range changes {
			if _, err := db.conn.Exec(`UPDATE `+t.table+` SET `+t.col+` = ? WHERE `+t.key+` = ?`, c.to, c.key); err != nil {
				return err
			}
		}
	}
	return nil
}

// loadStoredRoot caches the root a gateway recorded, for LoadPath.
func (db *DB) loadStoredRoot() {
	if r := strings.TrimSpace(db.Meta(workspacesRootKey)); r != "" {
		storedRoot.Store(&r)
	}
}

// MachinePaths lists the folders the database still names by an absolute
// path under this machine's home or workspaces root — rows that would point
// nowhere after a move. Empty once v33 has run.
func (db *DB) MachinePaths() ([]string, error) {
	var out []string
	for _, t := range []struct{ table, key, col string }{
		{"channels", "id", "workspace"},
		{"channel_repos", "id", "path"},
	} {
		rows, err := db.conn.Query(`SELECT ` + t.key + `, ` + t.col + ` FROM ` + t.table + ` WHERE ` + t.col + ` != '' AND ` + t.col + ` NOT LIKE '~%' AND ` + t.col + ` NOT LIKE '@ws/%'`)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var key, p string
			if err := rows.Scan(&key, &p); err != nil {
				rows.Close()
				return nil, err
			}
			if filepath.IsAbs(p) && StorePath(p) != p {
				out = append(out, t.table+"."+t.col+" "+key+": "+p)
			}
		}
		rows.Close()
	}
	return out, nil
}
