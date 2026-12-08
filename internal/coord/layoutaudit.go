package coord

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// FolderFinding is one thing of a customer workspace found outside its tree.
type FolderFinding struct {
	Workspace string `json:"workspace"`
	Kind      string `json:"kind"` // tree | project | runs | artifact
	What      string `json:"what"` // the room, context or artifact
	Where     string `json:"where"`
	// Fixed: --fix brought it into the tree. Note says what was done or what
	// is left for a person.
	Fixed bool   `json:"fixed"`
	Note  string `json:"note,omitempty"`
}

// AuditWorkspaceFolders lists what of each customer workspace lives outside
// its tree (layout.go): run folders and artifacts written to the shared root
// before the tree existed, a project folder somewhere else. With fix it
// brings them in: run folders are COPIED (the old copy stays until a person
// removes it — deleting is the one step here that cannot be undone),
// artifacts are moved and their row repointed. A project folder is reported,
// never moved: it may be a repository something else points at.
func (db *DB) AuditWorkspaceFolders(fix bool) ([]FolderFinding, error) {
	if db.workspacesRoot() == "" {
		return nil, fmt.Errorf("coord: no workspaces root (sandbox.root with sandbox.enabled) — customer workspaces have no tree to audit against")
	}
	list, err := db.ListWorkspaces()
	if err != nil {
		return nil, err
	}
	out := []FolderFinding{}
	for _, w := range list {
		if w.ID == DefaultWorkspaceID {
			continue
		}
		l, err := db.WorkspaceLayout(w.ID)
		if err != nil {
			return out, err
		}
		if _, err := os.Stat(l.Root); err != nil {
			f := FolderFinding{Workspace: w.ID, Kind: "tree", What: w.Slug, Where: l.Root}
			if fix {
				if err := l.Ensure(); err != nil {
					f.Note = err.Error()
				} else {
					f.Fixed = true
				}
			}
			out = append(out, f)
		}
		found, err := db.auditWorkspace(w.ID, l, fix)
		out = append(out, found...)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func (db *DB) auditWorkspace(ws string, l Layout, fix bool) ([]FolderFinding, error) {
	var out []FolderFinding

	// Projects whose folder is not in the tree.
	chans, err := db.ListChannels("", "")
	if err != nil {
		return nil, err
	}
	for _, c := range chans {
		if c.WorkspaceID != ws || c.Workspace == "" || l.Contains(c.Workspace) {
			continue
		}
		out = append(out, FolderFinding{Workspace: ws, Kind: "project", What: c.ID, Where: c.Workspace,
			Note: "not moved: move the folder into " + l.Projects + " and update channels.workspace by hand"})
	}

	// Run folders of the workspace's task trees in the shared root.
	rows, err := db.conn.Query(`SELECT DISTINCT t.context_id FROM tasks t JOIN channels c ON c.id = t.channel_id
		WHERE c.workspace_id = ?`, ws)
	if err != nil {
		return out, err
	}
	var contexts []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return out, err
		}
		contexts = append(contexts, id)
	}
	rows.Close()
	shared := db.RunsDir()
	for _, ctx := range contexts {
		old, ok := underRoot(shared, ctx)
		if !ok {
			continue
		}
		if st, err := os.Stat(old); err != nil || !st.IsDir() {
			continue
		}
		f := FolderFinding{Workspace: ws, Kind: "runs", What: ctx, Where: old}
		if fix {
			dst := filepath.Join(l.Runs, ctx)
			n, err := copyTree(old, dst)
			if err != nil {
				f.Note = err.Error()
			} else {
				f.Fixed = true
				f.Note = fmt.Sprintf("copied %d files to %s; remove the old folder once checked", n, dst)
			}
		}
		out = append(out, f)
	}

	// Artifacts of the workspace still in the shared root.
	arows, err := db.conn.Query(`SELECT a.id, a.path FROM artifacts a JOIN tasks t ON t.id = a.task_id
		JOIN channels c ON c.id = t.channel_id
		WHERE c.workspace_id = ? AND a.workspace_id = '' AND a.path != ''`, ws)
	if err != nil {
		return out, err
	}
	type art struct{ id, path string }
	var arts []art
	for arows.Next() {
		var a art
		if err := arows.Scan(&a.id, &a.path); err != nil {
			arows.Close()
			return out, err
		}
		arts = append(arts, a)
	}
	arows.Close()
	for _, a := range arts {
		old, ok := underRoot(db.ArtifactsDir(), a.path)
		if !ok {
			continue
		}
		f := FolderFinding{Workspace: ws, Kind: "artifact", What: a.id, Where: old}
		if fix {
			if err := db.moveArtifact(a.id, ws, old, filepath.Join(l.Artifacts, a.path)); err != nil {
				f.Note = err.Error()
			} else {
				f.Fixed = true
			}
		}
		out = append(out, f)
	}
	return out, nil
}

// moveArtifact moves one artifact's bytes into its workspace's tree and
// repoints the row. The row is updated only once the new copy is complete,
// and the old file removed only after that, so a failure at any step leaves
// a readable artifact.
func (db *DB) moveArtifact(id, ws, from, to string) error {
	if _, err := os.Stat(from); err != nil {
		return fmt.Errorf("artifact %s: %w", id, err)
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	if err := copyFile(from, to); err != nil {
		return err
	}
	if _, err := db.conn.Exec(`UPDATE artifacts SET workspace_id = ? WHERE id = ?`, ws, id); err != nil {
		_ = os.Remove(to)
		return err
	}
	_ = os.Remove(from)
	os.Remove(filepath.Dir(from))
	os.Remove(filepath.Dir(filepath.Dir(from)))
	return nil
}

// copyTree copies the regular files and folders of src into dst, never
// overwriting a file already there and never following a link.
func copyTree(src, dst string) (int, error) {
	n := 0
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o700)
		case d.Type().IsRegular():
			if _, err := os.Lstat(target); err == nil {
				return nil
			}
			if err := copyFile(p, target); err != nil {
				return err
			}
			n++
		}
		return nil // links and devices are left behind
	})
	return n, err
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, st.Mode().Perm()|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(to)
		return err
	}
	return out.Close()
}
