// Package safefs opens files that a sandboxed agent may have planted, from
// the gateway, which runs outside the sandbox.
//
// A customer's turn can write anything inside its workspace's tree, symlinks
// included. The gateway serves parts of that tree back (managed storage,
// uploads) and reads from it (a project's .env when it publishes). Plain
// os.Open follows a link wherever it points, so a link the agent made to
// ~/.bomclaw/coord.db was served as if it were the workspace's own file —
// every workspace's data and the vault key with it (docs/design/byo-agents.md,
// finding C1).
//
// The rule here: a path is opened through an os.Root at a folder the agent
// cannot replace, so no link, ".." or absolute name leads out of it, and only
// a regular file is handed back.
package safefs

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrNotRegular refuses a directory, device, socket or pipe where a file was
// expected.
var ErrNotRegular = errors.New("safefs: not a regular file")

// Open opens rel inside base for reading. base must be a folder the sandbox
// cannot swap for a link — a workspace's root, not a folder inside it — and
// rel is everything below it the agent could have touched.
func Open(base, rel string) (*os.File, fs.FileInfo, error) {
	r, err := os.OpenRoot(base)
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()
	f, err := r.Open(rel)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return nil, nil, fmt.Errorf("%w: %s", ErrNotRegular, rel)
	}
	return f, fi, nil
}

// ReadFile reads rel inside base, as Open.
func ReadFile(base, rel string) ([]byte, error) {
	f, _, err := Open(base, rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// Confined refuses a path that lies, by its name, in a workspace's tree under
// root but resolves somewhere else: <root>/<ws>/projects/app where the agent
// replaced projects/ or app with a link to the operator's folders. A path not
// under root, or an empty root, is not this check's business and passes.
func Confined(root, path string) error {
	if root == "" || path == "" {
		return nil
	}
	root = filepath.Clean(root)
	rel, err := filepath.Rel(root, filepath.Clean(path))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil
	}
	ws, _, _ := strings.Cut(rel, string(filepath.Separator))
	base := RealPath(filepath.Join(root, ws))
	full := RealPath(path)
	if full != base && !strings.HasPrefix(full, base+string(filepath.Separator)) {
		return fmt.Errorf("safefs: %s leads out of its workspace's folder (to %s)", path, full)
	}
	return nil
}

// RealPath resolves symlinks in the longest existing prefix of p.
func RealPath(p string) string {
	rest := ""
	cur := filepath.Clean(p)
	for {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(p)
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}
