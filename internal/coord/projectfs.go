package coord

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Where a new project's files are written, and how.
//
// A customer's workspace has its own tree (layout.go), and its sandboxed
// turns may write anywhere in it — projects/ included — so a link can be in
// place before the project is made: projects/<slug> pointing at another
// tenant's project, or its AGENTS.md or bomclaw.json pointing at a file of
// the host. Making the project runs on the host (the gateway, or the remote
// CLI), where following that link would read or write outside the tree.
// So in such a tree every path is opened through an os.Root at the
// workspace's own folder, which follows no link out of it — including one
// swapped in between a check and a write. The operator's projects folder is
// theirs, links included (goterm-control is one), and is used as it always was.

// projectFS is the file operations a new project needs, on paths relative
// to its base. *os.Root is one; hostFS is the other.
type projectFS interface {
	MkdirAll(name string, perm fs.FileMode) error
	Lstat(name string) (fs.FileInfo, error)
	ReadFile(name string) ([]byte, error)
	OpenFile(name string, flag int, perm fs.FileMode) (*os.File, error)
	Rename(oldname, newname string) error
	Remove(name string) error
	Close() error
}

// hostFS is plain file access under base.
type hostFS struct{ base string }

func (h hostFS) path(name string) string { return filepath.Join(h.base, name) }
func (h hostFS) MkdirAll(name string, perm fs.FileMode) error {
	return os.MkdirAll(h.path(name), perm)
}
func (h hostFS) Lstat(name string) (fs.FileInfo, error) { return os.Lstat(h.path(name)) }
func (h hostFS) ReadFile(name string) ([]byte, error)   { return os.ReadFile(h.path(name)) }
func (h hostFS) Remove(name string) error               { return os.Remove(h.path(name)) }
func (h hostFS) Close() error                           { return nil }
func (h hostFS) Rename(oldname, newname string) error {
	return os.Rename(h.path(oldname), h.path(newname))
}
func (h hostFS) OpenFile(name string, flag int, perm fs.FileMode) (*os.File, error) {
	return os.OpenFile(h.path(name), flag, perm)
}

// projectPlace is a new project's folder: ws as the room records it, rel
// the same folder relative to fs.
type projectPlace struct {
	ws   string
	fs   projectFS
	rel  string
	tree bool // inside a workspace's own tree, through an os.Root
	base string
}

func (p *projectPlace) Close() error { return p.fs.Close() }

// show is the folder as an error may name it: in a customer's tree, relative
// to it — where the host keeps that tree is not the customer's business.
func (p *projectPlace) show() string {
	if p.tree {
		return p.rel
	}
	return p.ws
}

// clean takes the host's path out of an error about a file in a customer's
// tree.
func (p *projectPlace) clean(err error) error {
	if !p.tree {
		return err
	}
	return stripRoot(err, p.base)
}

// stripRoot is err with a customer tree's root taken out of the paths it
// names: what is under it stays, relative; the root itself reads as ".".
func stripRoot(err error, root string) error {
	if err == nil || root == "" {
		return err
	}
	root = filepath.Clean(root)
	msg := strings.ReplaceAll(err.Error(), root+string(filepath.Separator), "")
	return errors.New(strings.ReplaceAll(msg, root, "."))
}

// readSmall reads a regular file of at most max bytes. One open, then a
// check of what was opened: a FIFO or a device swapped in after an Lstat is
// neither waited on (O_NONBLOCK) nor read, and a file grown huge is refused
// rather than read whole.
func (p *projectPlace) readSmall(name string, max int64) ([]byte, error) {
	f, err := p.fs.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, p.clean(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, p.clean(err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", filepath.Base(name))
	}
	if st.Size() > max {
		return nil, fmt.Errorf("%s is too large (%d bytes, at most %d)", filepath.Base(name), st.Size(), max)
	}
	raw, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, p.clean(err)
	}
	if int64(len(raw)) > max {
		return nil, fmt.Errorf("%s is too large (more than %d bytes)", filepath.Base(name), max)
	}
	return raw, nil
}

// placeProject is where workspaceID's project name gets its folder. The
// default workspace's folders stay where they always were; another
// workspace's live under a folder named for it, so two companies' "website"
// projects are two folders; one with its own tree keeps them in it.
func (db *DB) placeProject(workspaceID, name, projectsDir string) (*projectPlace, error) {
	if projectsDir == "" {
		projectsDir = DefaultProjectsDir()
	}
	ws := filepath.Join(projectsDir, slug(name))
	if workspaceID != "" && workspaceID != DefaultWorkspaceID {
		l, err := db.WorkspaceLayout(workspaceID)
		if err != nil {
			return nil, err
		}
		if l.Isolated() {
			// A customer's projects live in its own tree, where its turns and
			// its publish builds can reach them (layout.go).
			if err := l.Ensure(); err != nil {
				return nil, stripRoot(err, l.Root)
			}
			ws = filepath.Join(l.Projects, slug(name))
			rel, err := filepath.Rel(l.Root, ws)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return nil, fmt.Errorf("project folder is not in the workspace's tree")
			}
			root, err := os.OpenRoot(l.Root)
			if err != nil {
				return nil, fmt.Errorf("workspace %s: %w", workspaceID, stripRoot(err, l.Root))
			}
			return &projectPlace{ws: ws, fs: root, rel: rel, tree: true, base: filepath.Clean(l.Root)}, nil
		}
		w, err := db.WorkspaceByID(workspaceID)
		if err != nil {
			return nil, err
		}
		ws = filepath.Join(projectsDir, w.Slug, slug(name))
	}
	return &projectPlace{ws: ws, fs: hostFS{base: filepath.Dir(ws)}, rel: filepath.Base(ws)}, nil
}

// check refuses, before the room exists, a folder in a customer's tree that
// is a link: whatever it points at is not this project's to write.
func (p *projectPlace) check() error {
	if !p.tree {
		return nil
	}
	st, err := p.fs.Lstat(p.rel)
	switch {
	case err == nil && st.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("project folder %s is a link; a project gets a folder of its own", p.show())
	case err == nil && !st.IsDir():
		return fmt.Errorf("project folder %s is not a folder", p.show())
	case err != nil && !os.IsNotExist(err):
		return fmt.Errorf("project folder %s: %w", p.show(), p.clean(err))
	}
	return nil
}

// pendingFile is a file to put in the project once its folder exists.
type pendingFile struct {
	name string // relative to the place's fs
	data []byte
	perm fs.FileMode
}

// writeNew creates name with data, and only if nothing is there — not a
// file, not a link (dangling or not): a link would be followed, and what is
// there may be the only copy of what someone wrote. Reports whether it wrote.
func (p *projectPlace) writeNew(name string, data []byte) (bool, error) {
	f, err := p.fs.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, p.clean(err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return false, p.clean(err)
	}
	return true, p.clean(f.Close())
}

// replace puts f in place whole, through a temporary file renamed over it,
// so a gateway reading it for a turn never sees half of it. Renaming
// replaces a link rather than writing where it points.
func (p *projectPlace) replace(f *pendingFile) error {
	dir := filepath.Dir(f.name)
	var tmp string
	var out *os.File
	var err error
	for i := 0; i < 5; i++ {
		tmp = filepath.Join(dir, ".bomclaw-json-"+strconv.FormatInt(time.Now().UnixNano(), 36))
		out, err = p.fs.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, f.perm)
		if !errors.Is(err, fs.ErrExist) {
			break
		}
	}
	if err != nil {
		return p.clean(err)
	}
	defer p.fs.Remove(tmp)
	if _, err := out.Write(f.data); err != nil {
		out.Close()
		return p.clean(err)
	}
	if err := out.Chmod(f.perm); err != nil {
		out.Close()
		return p.clean(err)
	}
	if err := out.Close(); err != nil {
		return p.clean(err)
	}
	return p.clean(p.fs.Rename(tmp, f.name))
}
