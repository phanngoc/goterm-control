// Package within opens files that must stay inside a folder.
//
// The gateway reads plugin and skill files to build a turn's prompt, and it
// reads them as itself, not inside any turn's sandbox. What those files are is
// decided by whoever wrote the repo or the folder, so a link in them must not
// reach anything the folder's author could not have put there themselves.
//
// So a folder is pinned once, as an os.Root, and everything in it is read
// through that handle: a link inside is followed only while it stays inside,
// one that leaves — relative or absolute, whether its target exists or not —
// is refused, at every step of every open. Swapping a link, or the folder
// itself, while a reader is busy does not move it somewhere else. The folder
// may itself be a link and is followed when it is pinned: a project links a
// plugin that lives in a repo it vendors (ch_arcade's game-studio points into
// its platform checkout), and what is inside that plugin is then judged
// against where the plugin really is.
//
// Only regular files are opened, and without blocking: a FIFO dropped into a
// plugin would otherwise hang the gateway building the prompt.
package within

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

var (
	// ErrOutside is a path that, links followed, leaves its folder.
	ErrOutside = errors.New("leads outside its folder")
	// ErrNotFile is a path that is not a regular file: a folder, a FIFO, a
	// device.
	ErrNotFile = errors.New("is not a regular file")
)

// escapes is the text of os.Root's refusal to leave its folder (os
// errPathEscapes, unexported; checked against Go 1.26). If its wording ever
// changes, TestReadFileStaysInside fails, and until then a refusal is still a
// refusal — it is only reported with os.Root's words instead of ErrOutside.
const escapes = "path escapes from parent"

// Open opens rel, a path inside dir, for reading. See OpenIn.
func Open(dir, rel string) (*os.File, fs.FileInfo, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	return OpenIn(root, rel)
}

// OpenIn opens rel, a path inside root, for reading. It fails with
// ErrOutside when rel or a link on the way leaves root, with ErrNotFile when
// what it names is not a regular file; any other error — nothing there, no
// permission — is os.Root's own, naming rel and never a link's target. The
// caller closes the file.
func OpenIn(root *os.Root, rel string) (*os.File, fs.FileInfo, error) {
	if !local(rel) {
		return nil, nil, fmt.Errorf("%s %w", filepath.ToSlash(rel), ErrOutside)
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|nonblock, 0)
	if err != nil {
		return nil, nil, classify(rel, err)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, nil, fmt.Errorf("%s %w", filepath.ToSlash(rel), ErrNotFile)
	}
	return f, info, nil
}

// ReadFile reads rel inside dir. See ReadFileIn.
func ReadFile(dir, rel string, max int64) (data []byte, size int64, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, 0, err
	}
	defer root.Close()
	return ReadFileIn(root, rel, max)
}

// ReadFileIn reads rel inside root as OpenIn allows, at most max bytes of it
// (max <= 0: all of it). size is the file's full size, so a caller that
// bounds a file can say how big the one it refused was.
func ReadFileIn(root *os.Root, rel string, max int64) (data []byte, size int64, err error) {
	f, info, err := OpenIn(root, rel)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	var r io.Reader = f
	if max > 0 {
		r = io.LimitReader(f, max)
	}
	data, err = io.ReadAll(r)
	return data, info.Size(), err
}

// Sub pins the folder rel inside root as a root of its own. A link on the way
// is followed only while it stays inside root, so a project's plugin folder
// that links into the project opens, and one that links out of it fails with
// ErrOutside — before anything in it is looked at.
func Sub(root *os.Root, rel string) (*os.Root, error) {
	if !local(rel) {
		return nil, fmt.Errorf("%s %w", filepath.ToSlash(rel), ErrOutside)
	}
	r, err := root.OpenRoot(rel)
	if err != nil {
		return nil, classify(rel, err)
	}
	return r, nil
}

// List returns the entries of the folder rel inside root, sorted by name.
// The entries themselves are not followed: a link is listed as a link. Do
// not call Info on them: Go stats a DirEntry by its path, outside root —
// stat through root (root.Lstat) instead.
func List(root *os.Root, rel string) ([]fs.DirEntry, error) {
	if !local(rel) {
		return nil, fmt.Errorf("%s %w", filepath.ToSlash(rel), ErrOutside)
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|nonblock, 0)
	if err != nil {
		return nil, classify(rel, err)
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries, nil
}

// classify turns os.Root's refusal to leave its folder into ErrOutside and
// leaves every other error as it was: a file the gateway may not read is
// unreadable, not foreign.
func classify(rel string, err error) error {
	for e := err; e != nil; e = errors.Unwrap(e) {
		if e.Error() == escapes {
			return fmt.Errorf("%s %w", filepath.ToSlash(rel), ErrOutside)
		}
	}
	return err
}

// local: a relative path that does not climb out ("." is the folder itself).
func local(rel string) bool {
	return rel != "" && !filepath.IsAbs(rel) && filepath.IsLocal(rel)
}
