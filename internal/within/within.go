// Package within opens files that must stay inside a folder.
//
// The gateway reads plugin and skill files to build a turn's prompt, and it
// reads them as itself, not inside any turn's sandbox. What those files are is
// decided by whoever wrote the repo or the folder, so a link in them must not
// reach anything the folder's author could not have put there themselves.
//
// So a file is opened through os.Root: a link inside the folder is followed
// only while it stays inside, and one that leaves — relative or absolute —
// is refused, checked at every step of the open so swapping a link in between
// a check and the read does not help. The folder itself may be a link and is
// followed: a project links a plugin that lives in a repo it vendors (ch_arcade's
// game-studio points into its platform checkout), and what is inside that
// plugin is then judged against where the plugin really is.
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
)

var (
	// ErrOutside is a path that, links followed, leaves its folder.
	ErrOutside = errors.New("leads outside its folder")
	// ErrNotFile is a path that is not a regular file: a folder, a FIFO, a
	// device.
	ErrNotFile = errors.New("is not a regular file")
)

// Check reports whether path, every link in it followed, lies inside dir
// (itself followed when it is a link). A path that does not exist returns
// its fs.ErrNotExist error, so a caller can tell "absent" from "refused".
func Check(dir, path string) error {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	// IsLocal(".") is true: the folder itself is inside.
	if rel, err := filepath.Rel(root, real); err != nil || !filepath.IsLocal(rel) {
		return ErrOutside
	}
	return nil
}

// Open opens rel, a path inside dir, for reading. It fails with ErrOutside
// when rel or a link on the way leaves dir, with ErrNotFile when what it
// names is not a regular file, and with an fs.ErrNotExist error when there is
// nothing there. The caller closes the file.
func Open(dir, rel string) (*os.File, fs.FileInfo, error) {
	if rel == "" || filepath.IsAbs(rel) || !filepath.IsLocal(rel) {
		return nil, nil, fmt.Errorf("%s %w", rel, ErrOutside)
	}
	// The usual refusal — a link out of the folder — worded plainly. os.Root
	// below is what enforces it, races included.
	if err := Check(dir, filepath.Join(dir, rel)); err != nil {
		if errors.Is(err, ErrOutside) {
			return nil, nil, fmt.Errorf("%s %w", rel, ErrOutside)
		}
		return nil, nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	f, err := root.OpenFile(rel, os.O_RDONLY|nonblock, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, err
		}
		// An absolute link back into the folder, or one changed since
		// Check: os.Root refused to leave, whatever the path says now.
		return nil, nil, fmt.Errorf("%s %w: %v", rel, ErrOutside, err)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, nil, fmt.Errorf("%s %w", rel, ErrNotFile)
	}
	return f, info, nil
}

// ReadFile reads rel inside dir as Open allows, at most max bytes of it
// (max <= 0: all of it). size is the file's full size, so a caller that
// bounds a file can say how big the one it refused was.
func ReadFile(dir, rel string, max int64) (data []byte, size int64, err error) {
	f, info, err := Open(dir, rel)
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
