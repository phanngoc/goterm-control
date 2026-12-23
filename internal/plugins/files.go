package plugins

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ngocp/goterm-control/internal/within"
)

// Browsing a plugin's folder: what it is made of, before deciding to trust
// it — the manifest, the scripts that would run before every tool call, the
// skill text the agent will read. Read-only on purpose: editing someone's
// plugin from a browser is how you end up trusting code you did not read.

// MaxFileBytes is how much of one file is shown.
const MaxFileBytes = 512 << 10

// maxTreeEntries bounds one listing. A plugin is a handful of files; past
// this it is vendored dependencies, and the listing says it stopped.
const maxTreeEntries = 2000

// Entry is one file or folder in a plugin.
type Entry struct {
	Path  string `json:"path"` // relative to the plugin folder, forward slashes
	Name  string `json:"name"`
	Dir   bool   `json:"dir"`
	Bytes int64  `json:"bytes,omitempty"`
	Mode  string `json:"mode,omitempty"` // "x" for an executable file
	// Link is set for a symlink, which is listed but never followed: a link
	// can point anywhere on the disk.
	Link string `json:"link,omitempty"`
}

// Tree lists every file and folder in the plugin folder dir. See TreeIn —
// and prefer it: dir is opened here once more, by its path, which may lead
// somewhere else by now than when the plugin was loaded.
func Tree(dir string) (entries []Entry, truncated bool, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, false, nil // nothing there to list, as a walk of it finds
	}
	defer root.Close()
	return TreeIn(root)
}

// TreeIn lists every file and folder in a plugin, pinned as root (see Pin),
// directories first at each level. Everything is looked at through root —
// the walk, the sizes, a link's target — so a folder inside swapped for a
// link out of it is not walked into: the listing is of the folder that was
// pinned. .git is skipped — history is not what someone deciding to trust a
// plugin is looking at.
func TreeIn(root *os.Root) (entries []Entry, truncated bool, err error) {
	fsys := root.FS()
	err = fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil // an unreadable corner is skipped, not fatal
		}
		if path == "." {
			return nil
		}
		if d.Name() == ".git" && d.IsDir() {
			return fs.SkipDir
		}
		if len(entries) >= maxTreeEntries {
			truncated = true
			return fs.SkipAll
		}
		e := Entry{Path: path, Name: d.Name(), Dir: d.IsDir()}
		if d.Type()&fs.ModeSymlink != 0 {
			e.Dir = false
			if target, err := fs.ReadLink(fsys, path); err == nil {
				e.Link = target
			}
		} else if !d.IsDir() {
			// Not d.Info(): Go stats a DirEntry by its path, outside root.
			if info, err := fs.Lstat(fsys, path); err == nil {
				e.Bytes = info.Size()
				if runnable(d.Name(), info.Mode()) {
					e.Mode = "x"
				}
			}
		}
		entries = append(entries, e)
		return nil
	})
	sortTree(entries)
	return entries, truncated, err
}

// sortTree orders a flat listing the way a tree reads: each folder followed
// by its contents, folders before files at every level.
func sortTree(entries []Entry) {
	key := func(e Entry) string {
		parts := strings.Split(e.Path, "/")
		var b strings.Builder
		for i, p := range parts {
			// Every ancestor is a folder ("0"); the last part is a folder or a
			// file ("1"), so files sort after folders that share their level.
			if i < len(parts)-1 || e.Dir {
				b.WriteString("0")
			} else {
				b.WriteString("1")
			}
			b.WriteString(strings.ToLower(p))
			b.WriteString("\x00")
		}
		return b.String()
	}
	sort.SliceStable(entries, func(i, j int) bool { return key(entries[i]) < key(entries[j]) })
}

// ReadFile returns one file of the plugin folder dir. See ReadFileIn — and
// prefer it, for the reason Tree gives.
func ReadFile(dir, rel string) (body string, truncated, binary bool, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", false, false, fmt.Errorf("plugins: %w", err)
	}
	defer root.Close()
	return ReadFileIn(root, rel)
}

// ReadFileIn returns one file of a plugin, pinned as root (see Pin),
// confined to it: no "..", no absolute paths, and no symlink that resolves
// outside it — held through the open itself, not checked beforehand (see
// within). Only regular files: a folder or a FIFO is refused rather than
// shown, or waited on.
func ReadFileIn(root *os.Root, rel string) (body string, truncated, binary bool, err error) {
	rel = filepath.FromSlash(strings.TrimPrefix(rel, "/"))
	f, info, err := within.OpenIn(root, rel)
	if err != nil {
		return "", false, false, fmt.Errorf("plugins: %w", err)
	}
	defer f.Close()
	buf := make([]byte, MaxFileBytes)
	n, _ := io.ReadFull(f, buf)
	data := buf[:n]
	// A NUL in the first block is the reliable tell of a binary file, which
	// is reported rather than shown as mojibake.
	if bytes.IndexByte(data, 0) >= 0 {
		return "", false, true, nil
	}
	return string(data), info.Size() > int64(n), false, nil
}
