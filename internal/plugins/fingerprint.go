package plugins

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// A fingerprint is what a project's trust is tied to: the content of the
// code a plugin RUNS. Trust given to game-studio is trust in this
// game-studio's code, so a `git pull` that changes any of it makes it a
// different plugin, back to untrusted until somebody looks.
//
// Covered: every file in the plugin folder — a launcher in bin/ that imports
// ../lib runs lib/ just as surely as it runs itself — and every file under
// the bin folder or named by an MCP server's command or args, or by a hook's
// command line, even when a link takes it out of the folder.
//
// Not covered: the skills folder, the prompt file and Markdown, which are
// text an agent reads and need no trust; caches a run writes next to the code
// (__pycache__, .pyc, .pytest_cache…) and a .git folder, which change without
// the code changing; and anything outside the plugin folder that it calls by
// itself — a launcher that runs `node $repo/packages/cli` runs the repo's
// code, and trusting the plugin trusts that repo.

const (
	// fingerprintMaxFiles and fingerprintMaxBytes bound what one fingerprint
	// reads. A plugin past them is not fingerprinted — so never trusted by
	// project — instead of slowing every turn down.
	fingerprintMaxFiles = 2000
	fingerprintMaxBytes = 64 << 20
	// fingerprintMaxDepth bounds how deep folders nest. Deeper is refused
	// rather than skipped: code below it would change unseen.
	fingerprintMaxDepth = 16
)

// FingerprintPrefix marks the algorithm, so it can change without a stored
// fingerprint being mistaken for a current one.
const FingerprintPrefix = "sha256:"

// Fingerprint is the plugin folder's code fingerprint, "sha256:<hex>". The
// folder may be a symlink (a project links a plugin that lives in a repo it
// vendors); it is followed, and so is every link inside it.
func Fingerprint(dir string) (string, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("fingerprint: %w", err)
	}
	root, _ = filepath.Abs(root)
	m, err := ParseManifest(root)
	if err != nil {
		return "", fmt.Errorf("fingerprint: %w", err)
	}

	fp := &fingerprinter{root: root, files: map[string]fileSum{}, seen: map[string]bool{}}
	if err := fp.add(File, filepath.Join(root, File)); err != nil {
		return "", err
	}
	bin := m.Bin
	if bin == "" {
		bin = "bin"
	}
	// bin first, whole: it is on PATH, so nothing in it is text, whatever its
	// name. Then the rest of the folder, less what is read rather than run.
	if err := fp.walk(filepath.Join(root, bin), filepath.ToSlash(filepath.Clean(bin)), 0, nil); err != nil {
		return "", err
	}
	text := map[string]bool{} // ParseManifest defaults Skills to "skills"
	for _, rel := range []string{m.Skills, m.PromptFile} {
		if rel != "" {
			text[filepath.ToSlash(filepath.Clean(rel))] = true
		}
	}
	notCode := func(rel string, isDir bool) bool {
		if text[rel] {
			return true
		}
		base := path.Base(rel)
		if isDir {
			return cacheDirs[base]
		}
		return base == ".DS_Store" || strings.HasSuffix(base, ".md") ||
			strings.HasSuffix(base, ".pyc") || strings.HasSuffix(base, ".pyo")
	}
	if err := fp.walk(root, "", 0, notCode); err != nil {
		return "", err
	}
	// Files the plugin's servers and hooks run, wherever they sit in it.
	// ${plugin_dir} is expanded against both the folder as named and as
	// resolved: a manifest may be read through either.
	for _, base := range []string{dir, root} {
		expand := expander(base, m.Name, nil, nil)
		var words []string
		for _, s := range m.MCP {
			words = append(words, expand(s.Command))
			for _, a := range s.Args {
				words = append(words, expand(a))
			}
		}
		for _, list := range [][]HookSpec{m.Hooks.PreTool, m.Hooks.PostTool} {
			for _, h := range list {
				words = append(words, strings.Fields(expand(h.Run))...)
			}
		}
		for _, w := range words {
			if err := fp.addReferenced(base, w); err != nil {
				return "", err
			}
		}
	}

	names := make([]string, 0, len(fp.files))
	for n := range fp.files {
		names = append(names, n)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, n := range names {
		f := fp.files[n]
		fmt.Fprintf(h, "%s\x00%t\x00%s\n", n, f.exec, f.sum)
	}
	return FingerprintPrefix + hex.EncodeToString(h.Sum(nil)), nil
}

type fileSum struct {
	sum  string
	exec bool
}

type fingerprinter struct {
	root  string
	files map[string]fileSum // path relative to root, slash-separated
	seen  map[string]bool    // resolved directories walked, against loops
	bytes int64
}

// addSum records a sum that was not read from a file, under the same bound.
func (fp *fingerprinter) addSum(rel string, f fileSum) error {
	if _, ok := fp.files[rel]; ok {
		return nil
	}
	if len(fp.files) >= fingerprintMaxFiles {
		return fmt.Errorf("fingerprint: more than %d files", fingerprintMaxFiles)
	}
	fp.files[rel] = f
	return nil
}

// add hashes one file under the name rel. A name already hashed is skipped:
// a script both in bin/ and named by an MCP server counts once.
func (fp *fingerprinter) add(rel, path string) error {
	if _, ok := fp.files[rel]; ok {
		return nil
	}
	if len(fp.files) >= fingerprintMaxFiles {
		return fmt.Errorf("fingerprint: more than %d files", fingerprintMaxFiles)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("fingerprint: %w", err)
	}
	if !info.Mode().IsRegular() {
		// A device, FIFO or socket — a repo can carry a link to one. Read,
		// /dev/zero never ends and a FIFO's open never returns, with a turn
		// waiting on it. Its kind is recorded instead: adding one is a change.
		fp.files[rel] = fileSum{sum: "special:" + info.Mode().Type().String()}
		return nil
	}
	fp.bytes += info.Size()
	if fp.bytes > fingerprintMaxBytes {
		return fmt.Errorf("fingerprint: more than %d MB of code", fingerprintMaxBytes>>20)
	}
	sum, err := fileHash(path, info)
	if err != nil {
		return fmt.Errorf("fingerprint: %w", err)
	}
	fp.files[rel] = fileSum{sum: sum, exec: info.Mode()&0o111 != 0}
	return nil
}

// cacheDirs are folders a run writes next to the code — bytecode, test and
// type-checker caches — and git's own; they change without the code changing.
var cacheDirs = map[string]bool{
	".git": true, "__pycache__": true, ".pytest_cache": true, ".mypy_cache": true,
	".ruff_cache": true,
}

// walk hashes every file under dir, following symlinks, named rel (""
// for the plugin folder itself). skip, when set, leaves out a file or
// folder by its name. A missing folder is simply nothing to hash.
func (fp *fingerprinter) walk(dir, rel string, depth int, skip func(rel string, isDir bool) bool) error {
	if depth > fingerprintMaxDepth {
		return fmt.Errorf("fingerprint: folders nested more than %d deep at %s", fingerprintMaxDepth, rel)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("fingerprint: %w", err)
	}
	if fp.seen[real] {
		return nil
	}
	fp.seen[real] = true
	entries, err := os.ReadDir(real)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		if !isDir(real) {
			return nil // bin is a file, not a folder: nothing goes on PATH
		}
		return fmt.Errorf("fingerprint: %w", err)
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		name := e.Name()
		if rel != "" {
			name = rel + "/" + e.Name()
		}
		info, err := os.Stat(path) // follows links
		if err != nil {
			if skip != nil && skip(name, false) {
				continue
			}
			// A dangling link runs nothing; its name alone still counts, so
			// adding one is a change.
			if err := fp.addSum(name, fileSum{sum: "dangling"}); err != nil {
				return err
			}
			continue
		}
		if skip != nil && skip(name, info.IsDir()) {
			continue
		}
		if info.IsDir() {
			if err := fp.walk(path, name, depth+1, skip); err != nil {
				return err
			}
			continue
		}
		if err := fp.add(name, path); err != nil {
			return err
		}
	}
	return nil
}

// addReferenced hashes word when it names a file inside the plugin folder:
// an absolute path, or one relative to the folder (hooks run there).
func (fp *fingerprinter) addReferenced(base, word string) error {
	word = strings.Trim(word, `"'`)
	if word == "" || strings.ContainsAny(word, "$`*?") {
		return nil
	}
	path := word
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}
	path = filepath.Clean(path)
	rel, ok := relInside(base, path)
	if !ok {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return nil
	}
	return fp.add(rel, path)
}

// relInside is path relative to dir, slash-separated, when it is inside it.
func relInside(dir, path string) (string, bool) {
	rel, err := filepath.Rel(filepath.Clean(dir), path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// fileHashes remembers each file's sum by what stat says about it (path,
// size, mtime, device, inode, ctime), so a turn that loads a trusted plugin
// re-reads only files that changed. Where stat cannot give the inode and
// ctime (statid_other.go) nothing is cached.
var fileHashes sync.Map // key string → sum string

func fileHash(path string, info os.FileInfo) (string, error) {
	id := statID(info)
	key := fmt.Sprintf("%s\x00%d\x00%d\x00%s", path, info.Size(), info.ModTime().UnixNano(), id)
	if v, ok := fileHashes.Load(key); ok && id != "" {
		return v.(string), nil
	}
	f, opened, err := openRegular(path)
	if opened != nil && !opened.Mode().IsRegular() {
		// It stopped being a file since the stat (add checked): its kind,
		// as add records it, and nothing cached.
		return "special:" + opened.Mode().Type().String(), nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if id != "" {
		fileHashes.Store(key, sum)
	}
	return sum, nil
}
