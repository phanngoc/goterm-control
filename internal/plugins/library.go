package plugins

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// The machine library (plans/plugin-theo-du-an.md §3.2): plugins a project
// declares by source in its bomclaw.json — {"name", "source", "ref"} — are
// fetched once into a folder every agent on this machine reads,
// ~/.bomclaw/plugins/<name>@<ref>, not into each agent's workspace. A ref is
// a folder of its own: a project that moves to a new ref gets a new folder,
// and a project still on the old one keeps its own. A folder, once there, is
// never fetched again.
//
// Only a scoped load reads it (plugins.project_scoped on). With the flag off
// nothing here runs, and a turn loads what it loaded before.
//
// What is in it is someone else's code, as an installed plugin always was
// (ScopeInstalled): its skills and prompt apply at once, its commands, env,
// MCP servers and hooks wait for the project's trust (trust.go). The agent's
// own trust list, which is by name, does not reach it inside a project.
//
// On a name collision the project's repo and then the agent's own copy beat
// the library: an agent that revised a plugin keeps its revision.

// LibraryEnv moves the machine library elsewhere — for a test, or a copy of
// the machine.
const LibraryEnv = "BOMCLAW_PLUGIN_LIBRARY"

// DefaultLibraryDir is the machine library: $BOMCLAW_PLUGIN_LIBRARY, else
// ~/.bomclaw/plugins. One folder for every agent on the machine, whichever
// config it runs from.
func DefaultLibraryDir() string {
	if d := os.Getenv(LibraryEnv); d != "" {
		return absOrEmpty(d)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".bomclaw", Dir)
}

var libraryDir atomic.Pointer[string]

// SetLibraryDir sets where this process's scoped loads find the machine
// library; "" is none. Set once at start, as SetProjectScoped is. A process
// that never sets it reads no library — a test does not read the machine's.
func SetLibraryDir(dir string) {
	d := absOrEmpty(dir)
	libraryDir.Store(&d)
}

// LibraryDir is what SetLibraryDir last set.
func LibraryDir() string {
	if p := libraryDir.Load(); p != nil {
		return *p
	}
	return ""
}

// Library reads the machine library from dir for one load, whatever the
// process has set.
func Library(dir string) LoadOption {
	d := absOrEmpty(dir)
	return func(o *loadOptions) { o.library = &d }
}

// headRef names the folder of a plugin declared with no ref: the default
// branch, as it was when it was fetched.
const headRef = "HEAD"

// LibraryFolder is the folder a plugin at a ref has in the library:
// "<name>@<ref>", the ref escaped (a branch may hold a "/"), "<name>@HEAD"
// when no ref is given.
func LibraryFolder(name, ref string) string {
	if ref == "" {
		ref = headRef
	}
	return name + "@" + url.PathEscape(ref)
}

// ParseSource reads the source of a bomclaw.json entry: "github:owner/repo"
// or a git URL, either one followed by "#<path>" when the plugin is a folder
// of the repository. A folder on disk is not a source: the file is committed
// with the project, and a path means nothing on the next machine.
func ParseSource(source, ref string) (Source, error) {
	s := strings.TrimSpace(source)
	repo, sub, _ := strings.Cut(s, "#")
	if rest, ok := strings.CutPrefix(repo, "github:"); ok {
		owner, name, ok := strings.Cut(strings.TrimSuffix(rest, ".git"), "/")
		if !ok || !gitHubName(owner) || !gitHubName(name) {
			return Source{}, fmt.Errorf("source %q: github:<owner>/<repo>[#path]", source)
		}
		repo = "https://github.com/" + owner + "/" + name + ".git"
	}
	if !gitURL(repo) {
		return Source{}, fmt.Errorf("source %q is not a git URL (https://, ssh://, git@host:repo) or github:<owner>/<repo>", source)
	}
	src := Source{URL: repo, Ref: ref, Path: strings.Trim(sub, "/")}
	if src.Path != "" && !local(src.Path) {
		return Source{}, fmt.Errorf("source %q: path %q must stay inside the repository", source, src.Path)
	}
	if ref != "" && !validRef(ref) {
		return Source{}, fmt.Errorf("%q is not a git ref", ref)
	}
	return src, nil
}

func gitHubName(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 100 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

// sameSource says an installed plugin came from where src points.
// No ref and "HEAD" are one folder (LibraryFolder), so one ref.
func sameSource(installed, src Source) bool {
	norm := func(u string) string { return strings.TrimSuffix(strings.TrimSuffix(u, "/"), ".git") }
	ref := func(r string) string {
		if r == headRef {
			return ""
		}
		return r
	}
	return norm(installed.URL) == norm(src.URL) && strings.Trim(installed.Path, "/") == src.Path && ref(installed.Ref) == ref(src.Ref)
}

// libraryEntry is one folder of the library.
type libraryEntry struct {
	name, ref string // from the folder's name
	dir       string
	src       Source // its SourceFile; zero when unreadable
}

// openLibrary reads one folder of the library, pinned like any other plugin
// folder.
func openLibrary(dir string, st State, pt *ProjectTrust) (*Plugin, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return open(root, dir, ScopeInstalled, st, false, true, pt), nil
}

// readLibrary lists the plugin folders of the library: "<name>@<ref>",
// holding a manifest. Anything else there is not the library's.
func readLibrary(root string, errs *[]string) []libraryEntry {
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		*errs = append(*errs, fmt.Sprintf("plugins: read library %s: %v", root, err))
		return nil
	}
	var out []libraryEntry
	for _, e := range entries {
		name, ref, ok := strings.Cut(e.Name(), "@")
		if !ok || !ValidName(name) || !e.IsDir() && e.Type()&os.ModeSymlink == 0 {
			continue
		}
		dir := filepath.Join(root, e.Name())
		if _, err := os.Stat(filepath.Join(dir, File)); err != nil {
			continue
		}
		if r, err := url.PathUnescape(ref); err == nil {
			ref = r
		}
		src, _ := ReadSource(dir)
		out = append(out, libraryEntry{name: name, ref: ref, dir: dir, src: src})
	}
	return out
}

// fromLibrary picks, for each name, the one library folder this turn would
// use: the ref and source the project declares when it gives a source — that
// ref or none, never another — else the one installed last. A folder of the
// declared name and ref that came from another source is a conflict, kept in
// sc.conflict for the pending line: it is not the plugin the project asked
// for, and it is not replaced, since another project uses it.
func (sc *projectScope) fromLibrary(entries []libraryEntry) []libraryEntry {
	byName := map[string][]libraryEntry{}
	var names []string
	for _, e := range entries {
		if _, ok := byName[e.name]; !ok {
			names = append(names, e.name)
		}
		byName[e.name] = append(byName[e.name], e)
	}
	sort.Strings(names)
	var out []libraryEntry
	for _, name := range names {
		list := byName[name]
		if d := sc.declared[name]; d.Source != "" {
			want := LibraryFolder(d.Name, d.Ref)
			src, err := ParseSource(d.Source, d.Ref)
			for _, e := range list {
				base := filepath.Base(e.dir)
				switch {
				case err != nil:
				case base == want && sameSource(e.src, src):
					out = append(out, e)
				case base == want:
					sc.conflict[name] = fmt.Sprintf("thư viện máy đã có %s nhưng từ nguồn khác (%s), không dùng", want, orUnknown(describe(e.src)))
				case strings.EqualFold(base, want) && sameFolder(filepath.Join(filepath.Dir(e.dir), want), e.dir):
					// A file system that folds case — macOS by default — has
					// one folder for both refs: installing would only find it.
					sc.conflict[name] = fmt.Sprintf("thư viện máy đã có %s, cùng một thư mục với %s trên ổ không phân biệt hoa/thường; không dùng — sửa ref trong %s cho khớp", base, want, ProjectFile)
				}
			}
			continue
		}
		sort.SliceStable(list, func(i, j int) bool {
			if !list[i].src.InstalledAt.Equal(list[j].src.InstalledAt) {
				return list[i].src.InstalledAt.After(list[j].src.InstalledAt)
			}
			return list[i].dir > list[j].dir
		})
		out = append(out, list[0])
	}
	return out
}

// sameFolder says two paths name one folder.
func sameFolder(a, b string) bool {
	sa, err := os.Stat(a)
	if err != nil {
		return false
	}
	sb, err := os.Stat(b)
	return err == nil && os.SameFile(sa, sb)
}

func orUnknown(s string) string {
	if s == "" {
		return "không rõ"
	}
	return s
}

// ReadsLibrary says whether a turn in dir reads the machine library: dir is
// in a room of the owner's workspace, by the installed trust lookup.
func ReadsLibrary(dir string) bool {
	pt, err := projectTrustFor(absOrEmpty(dir))
	return err == nil && pt != nil && pt.Owner
}

// LibraryRequest is a plugin a project declares with a source that the
// machine library does not have: what the library listener receives.
type LibraryRequest struct {
	Library string        // the library's folder
	Project string        // the turn's folder, or the room's for a sweep: whose project it is
	Plugin  ProjectPlugin // as declared
}

var libraryListener atomic.Pointer[func(LibraryRequest)]

// SetLibraryListener installs what this process does when a scoped load
// meets a declared plugin with a source that is not in the library — the
// gateway fetches it in the background (gateway/pluginlibrary.go), so the
// turn that met it reports it pending and does not wait, and a later turn has
// it. Called from inside Load, unless Quiet; nil removes it.
func SetLibraryListener(f func(LibraryRequest)) {
	if f == nil {
		libraryListener.Store(nil)
		return
	}
	libraryListener.Store(&f)
}

func requestInstalls(list []LibraryRequest) {
	f := libraryListener.Load()
	if f == nil {
		return
	}
	for _, r := range list {
		(*f)(r)
	}
}

// LibraryOptions are how a plugin is fetched into the library.
type LibraryOptions struct {
	// Anonymous fetches as a stranger would: https only, git without the
	// user's own configuration and with no credential helper at all — no
	// stored token is handed over, and no insteadOf turns the URL into one
	// that uses the user's SSH key. For an install no person asked for — a turn, a
	// gateway start — because it is driven by a file in a repository, and a
	// repository is not the owner.
	Anonymous bool
}

// What became of one declared plugin (LibraryResult.Outcome).
const (
	LibraryInstalled = "installed" // fetched now
	LibraryPresent   = "present"   // already there: not fetched again
	LibraryConflict  = "conflict"  // that name@ref is there, from another source
	LibraryBusy      = "busy"      // another process is fetching it right now
	LibraryFailed    = "failed"
	LibraryNoSource  = "no-source" // declared by name only: nothing to fetch
)

// LibraryResult is what InstallToLibrary did with one declared plugin.
type LibraryResult struct {
	Plugin  ProjectPlugin `json:"plugin"`
	Dir     string        `json:"dir,omitempty"`
	Outcome string        `json:"outcome"`
	Commit  string        `json:"commit,omitempty"`
	Error   string        `json:"error,omitempty"`
	// NeedsTrust: what was fetched brings code, which runs once the project
	// trusts it.
	NeedsTrust bool `json:"needs_trust,omitempty"`
}

// errLibraryBusy: another process holds the folder's install lock.
var errLibraryBusy = errors.New("another process is installing it")

// libraryLockStale is how old a lock may be before it is taken as left by a
// process that died: longer than any fetch is allowed to take.
const libraryLockStale = cloneTimeout + time.Minute

// InstallToLibrary fetches a plugin a project declares into the library at
// root, once: a folder already there is left as it is. Several gateways
// start at once and read the same projects; a lock file lets one of them
// fetch, and the others report busy.
func InstallToLibrary(root string, pp ProjectPlugin, opt LibraryOptions) LibraryResult {
	res := LibraryResult{Plugin: pp}
	fail := func(outcome string, err error) LibraryResult {
		res.Outcome, res.Error = outcome, err.Error()
		return res
	}
	if root == "" {
		return fail(LibraryFailed, errors.New("this machine has no plugin library"))
	}
	if !ValidName(pp.Name) {
		return fail(LibraryFailed, fmt.Errorf("%q is not a plugin name", pp.Name))
	}
	if pp.Source == "" {
		res.Outcome = LibraryNoSource
		return res
	}
	src, err := ParseSource(pp.Source, pp.Ref)
	if err != nil {
		return fail(LibraryFailed, err)
	}
	folder := LibraryFolder(pp.Name, pp.Ref)
	res.Dir = filepath.Join(root, folder)
	if present, outcome := libraryHas(res.Dir, src); present {
		res.Outcome = outcome
		if outcome == LibraryConflict {
			got, _ := ReadSource(res.Dir)
			res.Error = fmt.Sprintf("%s is installed from %s, not %s", folder, orUnknown(describe(got)), describe(src))
		}
		return res
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fail(LibraryFailed, err)
	}
	unlock, err := lockLibraryFolder(root, folder)
	if err != nil {
		if errors.Is(err, errLibraryBusy) {
			return fail(LibraryBusy, err)
		}
		return fail(LibraryFailed, err)
	}
	defer unlock()
	// Between the look above and the lock, another process may have
	// finished it.
	if present, outcome := libraryHas(res.Dir, src); present {
		res.Outcome = outcome
		return res
	}
	inst, err := installInto(installSpec{
		root: root, src: src, name: pp.Name, anon: opt.Anonymous,
		folder: func(string) string { return folder },
	})
	var exists *existsError
	switch {
	case errors.As(err, &exists):
		res.Outcome = LibraryPresent
		return res
	case err != nil:
		return fail(LibraryFailed, err)
	}
	// Every agent on the machine reads it; the staging folder it was renamed
	// from was made private.
	if err := os.Chmod(inst.Dir, 0o755); err != nil {
		return fail(LibraryFailed, err)
	}
	res.Outcome, res.Commit = LibraryInstalled, inst.Source.Commit
	if p, err := openLibrary(res.Dir, State{}, nil); err == nil && p.Status != Broken {
		res.NeedsTrust = p.NeedsTrust()
	}
	return res
}

// libraryHas says whether the library's folder for src is there, and if so
// whether it came from src (present) or not (conflict).
func libraryHas(dir string, src Source) (bool, string) {
	if _, err := os.Stat(filepath.Join(dir, File)); err != nil {
		return false, ""
	}
	got, err := ReadSource(dir)
	if err == nil && sameSource(got, src) {
		return true, LibraryPresent
	}
	return true, LibraryConflict
}

// lockLibraryFolder takes the install lock of one library folder: a file
// created exclusively beside it, dot-named so Load passes it by. The lock
// holds a token of its own, and unlock removes it only while it still holds
// that token: a process that took over a lock it found stale must not have
// it removed by the one it took it from.
func lockLibraryFolder(root, folder string) (func(), error) {
	path := filepath.Join(root, "."+folder+".lock")
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	token := fmt.Sprintf("%d %s %x\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339), b)
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_, werr := f.WriteString(token)
			if cerr := f.Close(); werr == nil {
				werr = cerr
			}
			if werr != nil {
				os.Remove(path)
				return nil, werr
			}
			return func() {
				if got, err := os.ReadFile(path); err == nil && string(got) == token {
					os.Remove(path)
				}
			}, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if !breakStaleLock(path, token) {
			return nil, errLibraryBusy
		}
	}
	return nil, errLibraryBusy
}

// breakStaleLock removes the lock at path when it is older than any install
// may take — left by a process that died mid-fetch — and says whether it did.
func breakStaleLock(path, token string) bool {
	seen, err := os.Lstat(path)
	if err != nil || time.Since(seen.ModTime()) < libraryLockStale {
		return false
	}
	return takeStaleLock(path, seen, token)
}

// takeStaleLock removes the lock at path if it is still the file seen. Two
// processes may find the same stale lock, and one may have broken it and
// taken a fresh one before the other acts: each moves what is at path aside
// under its own name first — only one can — and removes it only when it is
// the very file it found stale; a fresh one is put back (review #396 M2/N1).
func takeStaleLock(path string, seen os.FileInfo, token string) bool {
	os.SameFile(seen, seen) // Windows: read its file id now, while path still names it
	aside := path + ".stale-" + strings.Fields(token)[2]
	if err := os.Rename(path, aside); err != nil {
		return false // another process moved it first
	}
	// The same file, and not a fresh one that was given its number again.
	if moved, err := os.Lstat(aside); err == nil && os.SameFile(seen, moved) && moved.ModTime().Equal(seen.ModTime()) {
		os.Remove(aside)
		return true
	}
	os.Link(aside, path) // back where it was, unless yet another is there by now
	os.Remove(aside)
	return false
}

// CleanLibrary removes what a process that died mid-install left in the
// library — a staging folder (.install-*), a lock, or one moved aside to be
// broken — once it is older than
// any install may take. Load passes them by; nothing else would remove them.
func CleanLibrary(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var gone []string
	for _, e := range entries {
		n := e.Name()
		lock := strings.HasPrefix(n, ".") && (strings.HasSuffix(n, ".lock") || strings.Contains(n, ".lock.stale-"))
		if !strings.HasPrefix(n, ".install-") && !lock {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < libraryLockStale {
			continue
		}
		if os.RemoveAll(filepath.Join(root, n)) == nil {
			gone = append(gone, n)
		}
	}
	return gone
}

// DeclaredPlugins is what a turn in dir reads from bomclaw.json "plugins":
// dir's own file or the nearest above it, a name declared twice being its
// last declaration — in the order names first appear.
func DeclaredPlugins(dir string) ([]ProjectPlugin, error) {
	pf := findProjectFile(absOrEmpty(dir))
	if pf == "" {
		return nil, nil
	}
	list, err := ProjectPlugins(pf)
	if err != nil {
		return nil, err
	}
	last := map[string]ProjectPlugin{}
	var order []string
	for _, pp := range list {
		if _, dup := last[pp.Name]; !dup {
			order = append(order, pp.Name)
		}
		last[pp.Name] = pp
	}
	out := make([]ProjectPlugin, 0, len(order))
	for _, name := range order {
		out = append(out, last[name])
	}
	return out, nil
}

// InstallDeclared fetches into the library at root every plugin the project
// at dir declares with a source and the library lacks — `bomclaw plugins
// install --project`. The declarations are the ones a turn in dir reads
// (DeclaredPlugins).
func InstallDeclared(dir, root string, opt LibraryOptions) ([]LibraryResult, error) {
	list, err := DeclaredPlugins(dir)
	if err != nil {
		return nil, err
	}
	out := make([]LibraryResult, 0, len(list))
	for _, pp := range list {
		out = append(out, InstallToLibrary(root, pp, opt))
	}
	return out, nil
}
