package plugins

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Installing a plugin from somewhere else: a git repository, or a folder on
// this machine.
//
// What arrives is someone else's code, so an installed plugin is its own
// scope (ScopeInstalled): its skills and prompt apply at once, but its
// commands, environment and MCP servers stay off until the owner trusts it —
// the same rule as a plugin that came with a repository. Installing or
// updating also WITHDRAWS any trust the name had: trust was given to the code
// that was there, not to whatever is fetched under the same name next.

// SourceFile records where an installed plugin came from, inside its folder.
const SourceFile = ".source.yaml"

// Install limits. A plugin is a manifest, some scripts and some instructions;
// anything past these is a repository that wants to be a dependency the
// plugin fetches, not something copied into every agent's workspace.
const (
	MaxInstallBytes = 64 << 20
	MaxInstallFiles = 5000
	cloneTimeout    = 2 * time.Minute
)

// Source is where a plugin is installed from.
type Source struct {
	// URL is a git URL (https://, ssh://, git@host:path) or a local folder.
	URL string `yaml:"url" json:"url"`
	// Ref is a branch or tag; empty is the repository's default branch.
	Ref string `yaml:"ref,omitempty" json:"ref,omitempty"`
	// Path is the plugin's folder inside the repository; empty is the root.
	Path string `yaml:"path,omitempty" json:"path,omitempty"`
	// Commit is what was installed, filled by Install.
	Commit      string    `yaml:"commit,omitempty" json:"commit,omitempty"`
	InstalledAt time.Time `yaml:"installed_at" json:"installed_at"`
}

// InstallOptions are the choices a person makes at install time.
type InstallOptions struct {
	// Name overrides the manifest's name for the installed folder.
	Name string
	// Replace allows overwriting an existing plugin of that name.
	Replace bool
	// Trust grants the plugin's code the right to run immediately.
	Trust bool
}

// Installed reports what Install did.
type Installed struct {
	Name     string   `json:"name"`
	Dir      string   `json:"dir"`
	Source   Source   `json:"source"`
	Trusted  bool     `json:"trusted"`
	Skipped  []string `json:"skipped,omitempty"` // symlinks left out
	Replaced bool     `json:"replaced"`
}

// Install fetches a plugin into an agent's workspace.
func Install(workspace string, src Source, opt InstallOptions) (*Installed, error) {
	if workspace == "" {
		return nil, fmt.Errorf("plugins: this agent has no workspace")
	}
	inst, err := installInto(installSpec{
		root: filepath.Join(workspace, Dir), src: src, name: opt.Name, replace: opt.Replace,
		folder: func(name string) string { return name },
	})
	if err != nil {
		return nil, err
	}
	st, err := LoadState(workspace)
	if err != nil {
		return nil, err
	}
	st.SetTrusted(inst.Name, opt.Trust)
	if err := st.Save(workspace); err != nil {
		return nil, err
	}
	inst.Trusted = opt.Trust
	return inst, nil
}

// installSpec is where and how installInto puts a plugin.
type installSpec struct {
	root string // the folder plugins are installed in
	src  Source
	// name overrides the manifest's name; "" keeps it.
	name string
	// folder is the plugin's folder in root, from its name.
	folder  func(name string) string
	replace bool
	anon    bool // fetch as a stranger would (LibraryOptions.Anonymous)
}

// existsError: the plugin's folder is there already and was not to be
// replaced.
type existsError struct{ dest, name string }

func (e *existsError) Error() string {
	return fmt.Sprintf("plugins: %s already exists (replace it with --replace, or `plugins update %s`)", e.dest, e.name)
}

// installInto fetches src and puts the plugin it holds in spec.root.
func installInto(spec installSpec) (*Installed, error) {
	src := spec.src
	if src.Path != "" && !local(src.Path) {
		return nil, fmt.Errorf("plugins: path %q must stay inside the repository", src.Path)
	}

	fetched, commit, cleanup, err := fetch(src, spec.anon)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	src.Commit = commit

	// What was fetched is someone else's tree, links included. The plugin is
	// read from inside it, never through a link out of it: "#kits/x" with
	// kits a link to a folder of this machine would install that folder, and
	// a plugin.yaml linked to /dev/zero would be read until memory runs out
	// — by a gateway fetching on its own, at every start (review #396 C1).
	from, err := insideFetched(fetched, filepath.Join(fetched, src.Path))
	if err != nil {
		return nil, fmt.Errorf("plugins: %s is not a usable plugin: %w", describe(src), err)
	}
	if info, err := os.Lstat(filepath.Join(from, File)); err != nil || !info.Mode().IsRegular() {
		if err == nil {
			err = fmt.Errorf("%s is not a regular file", File)
		}
		return nil, fmt.Errorf("plugins: %s is not a usable plugin: %w", describe(src), err)
	}
	m, err := ParseManifest(from)
	if err != nil {
		return nil, fmt.Errorf("plugins: %s is not a usable plugin: %w", describe(src), err)
	}
	name := m.Name
	if spec.name != "" {
		name = spec.name
	}
	if !ValidName(name) {
		return nil, fmt.Errorf("plugins: %q is not usable — lowercase letters, digits, - and _", name)
	}

	root := spec.root
	dest := filepath.Join(root, spec.folder(name))
	_, statErr := os.Stat(dest)
	exists := statErr == nil
	if exists && !spec.replace {
		return nil, &existsError{dest, name}
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}

	// Copy beside the destination and swap in with renames, so an agent's turn
	// reading this folder sees the old plugin or the new one, never half of it.
	stage, err := os.MkdirTemp(root, ".install-"+name+"-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stage)
	skipped, err := copyTree(from, stage)
	if err != nil {
		return nil, fmt.Errorf("plugins: copy %s: %w", describe(src), err)
	}
	src.InstalledAt = time.Now().UTC().Truncate(time.Second)
	if err := writeSource(stage, src); err != nil {
		return nil, err
	}
	if spec.name != "" && spec.name != m.Name {
		if err := renameManifest(stage, spec.name); err != nil {
			return nil, err
		}
	}
	if err := swapIn(stage, dest, exists); err != nil {
		if !exists && isDir(dest) {
			// Someone else put it there while this one was fetching.
			return nil, &existsError{dest, name}
		}
		return nil, err
	}
	return &Installed{Name: name, Dir: dest, Source: src, Skipped: skipped, Replaced: exists}, nil
}

// Update re-installs a plugin from the source it was installed from.
func Update(workspace, name string, trust bool) (*Installed, error) {
	src, err := ReadSource(filepath.Join(workspace, Dir, name))
	if err != nil {
		return nil, fmt.Errorf("plugins: %s was not installed from a source (%v) — nothing to update from", name, err)
	}
	return Install(workspace, Source{URL: src.URL, Ref: src.Ref, Path: src.Path},
		InstallOptions{Name: name, Replace: true, Trust: trust})
}

// Uninstall removes a plugin folder from an agent's workspace and forgets the
// agent's switches for it. Its settings are forgotten too: a later install
// of the same name may be different code, and secrets meant for this one
// should not silently flow to it.
func Uninstall(workspace, name string) error {
	if !ValidName(name) {
		return fmt.Errorf("plugins: %q is not a plugin name", name)
	}
	dir := filepath.Join(workspace, Dir, name)
	if _, err := os.Stat(filepath.Join(dir, File)); err != nil {
		return fmt.Errorf("plugins: this agent has no plugin %q in %s", name, filepath.Join(workspace, Dir))
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	st, err := LoadState(workspace)
	if err != nil {
		return err
	}
	st.SetTrusted(name, false)
	st.SetEnabled(name, true)
	delete(st.Config, name)
	return st.Save(workspace)
}

// Copy gives one agent's plugin to another, the way skills.Copy does for a
// skill. The receiving agent does not inherit trust: whether to run code is
// decided per agent.
func Copy(fromWorkspace, toWorkspace, name string) (*Installed, error) {
	if fromWorkspace == toWorkspace {
		return nil, fmt.Errorf("plugins: that is the same agent")
	}
	dir := filepath.Join(fromWorkspace, Dir, name)
	if !ValidName(name) || !isDir(dir) {
		return nil, fmt.Errorf("plugins: no plugin %q in %s", name, filepath.Join(fromWorkspace, Dir))
	}
	inst, err := Install(toWorkspace, Source{URL: dir}, InstallOptions{Name: name, Replace: true})
	if err != nil {
		return nil, err
	}
	// Keep the true origin, so `update` on the copy fetches upstream rather
	// than the peer's folder.
	if orig, err := ReadSource(dir); err == nil {
		inst.Source.URL, inst.Source.Ref, inst.Source.Path, inst.Source.Commit = orig.URL, orig.Ref, orig.Path, orig.Commit
		if err := writeSource(inst.Dir, inst.Source); err != nil {
			return nil, err
		}
	}
	return inst, nil
}

// ReadSource returns where an installed plugin came from.
func ReadSource(dir string) (Source, error) {
	var s Source
	// A few lines, read on every scoped turn and every library listing: not
	// through a link, not a FIFO or a device, not without end (review #396
	// N3).
	path := filepath.Join(dir, SourceFile)
	info, err := os.Lstat(path)
	if err != nil {
		return s, err
	}
	if !info.Mode().IsRegular() {
		return s, fmt.Errorf("%s is not a regular file", SourceFile)
	}
	f, err := os.Open(path)
	if err != nil {
		return s, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxSourceFile+1))
	if err != nil {
		return s, err
	}
	if len(data) > maxSourceFile {
		return s, fmt.Errorf("%s is over %d bytes", SourceFile, maxSourceFile)
	}
	return s, yaml.Unmarshal(data, &s)
}

// maxSourceFile bounds what ReadSource reads.
const maxSourceFile = 64 << 10

func writeSource(dir string, s Source) error {
	data, err := yaml.Marshal(s)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, SourceFile), data, 0o644)
}

// fetch makes the source available as a local folder. anon fetches as a
// stranger would: see LibraryOptions.Anonymous.
func fetch(src Source, anon bool) (dir, commit string, cleanup func(), err error) {
	cleanup = func() {}
	u := strings.TrimSpace(src.URL)
	if u == "" {
		return "", "", cleanup, fmt.Errorf("plugins: nothing to install from")
	}
	if anon && !anonymousURL(u) {
		return "", "", cleanup, fmt.Errorf("plugins: %q is not fetched without a person: only %s URLs are — install it with `bomclaw plugins install --project`", u, strings.Join(anonymousSchemes, ", "))
	}
	localDir := !anon && isDir(u)
	if localDir && src.Ref == "" {
		abs, _ := filepath.Abs(u)
		return abs, "", cleanup, nil
	}
	if !localDir && !gitURL(u) {
		return "", "", cleanup, fmt.Errorf("plugins: %q is neither a folder nor a git URL (https://, ssh://, git@host:repo)", u)
	}
	if src.Ref != "" && !validRef(src.Ref) {
		return "", "", cleanup, fmt.Errorf("plugins: %q is not a git ref", src.Ref)
	}
	tmp, err := os.MkdirTemp("", "bomclaw-plugin-*")
	if err != nil {
		return "", "", cleanup, err
	}
	cleanup = func() { os.RemoveAll(tmp) }

	ctx, cancel := context.WithTimeout(context.Background(), cloneTimeout)
	defer cancel()
	var anonHome string
	if anon {
		// An empty home: git and curl find no .gitconfig, no .netrc there.
		if anonHome, err = os.MkdirTemp("", "bomclaw-anon-home-*"); err != nil {
			cleanup()
			return "", "", func() {}, err
		}
		defer os.RemoveAll(anonHome)
	}
	git := func(args ...string) error {
		// ext:: runs arbitrary commands, and a URL is user input.
		pre := []string{"-c", "protocol.ext.allow=never"}
		if anon {
			// No credential helper — the user's, or the machine's
			// (osxkeychain sits in the system config) — hands over a stored
			// token, and no protocol but the anonymous ones is spoken, so an
			// insteadOf cannot turn the URL into one that uses an SSH key.
			// The system config is otherwise kept: on Windows it is where
			// https finds its certificates.
			pre = append(pre, "-c", "credential.helper=", "-c", "protocol.allow=never")
			for _, scheme := range anonymousSchemes {
				pre = append(pre, "-c", "protocol."+strings.TrimSuffix(scheme, "://")+".allow=always")
			}
		}
		cmd := exec.CommandContext(ctx, "git", append(pre, args...)...)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0") // never hang on a password prompt
		if anon {
			cmd.Env = append(anonymousEnv(os.Environ(), anonHome), "GIT_TERMINAL_PROMPT=0")
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	args := []string{"clone", "--depth", "1", "--quiet"}
	if src.Ref != "" {
		args = append(args, "--branch", src.Ref)
	}
	err = git(append(args, "--", u, tmp)...)
	if err != nil && isCommitID(src.Ref) {
		// A commit is not a branch or a tag: fetch it by its id.
		if rerr := os.RemoveAll(tmp); rerr == nil {
			err = git("init", "--quiet", tmp)
		}
		if err == nil {
			err = git("-C", tmp, "fetch", "--depth", "1", "--quiet", "--", u, src.Ref)
		}
		if err == nil {
			err = git("-C", tmp, "checkout", "--quiet", "--detach", "FETCH_HEAD")
		}
	}
	if err != nil {
		cleanup()
		return "", "", func() {}, fmt.Errorf("plugins: git clone %s: %v", describe(Source{URL: u, Ref: src.Ref}), err)
	}
	if out, err := exec.Command("git", "-C", tmp, "rev-parse", "HEAD").Output(); err == nil {
		commit = strings.TrimSpace(string(out))
	}
	return tmp, commit, cleanup, nil
}

// anonymousEnv is the environment of an anonymous git: the process's,
// less everything that would let git or curl act as the user — the home it
// reads .gitconfig and .netrc from (curl sends a .netrc login to whatever
// host asks, credential helper or not), and every GIT_* variable: the
// configuration passed in the environment, the programs it would ask for a
// password, a client certificate (GIT_SSL_CERT/KEY), and GIT_ALLOW_PROTOCOL,
// which overrides protocol.allow and would let an insteadOf reach ssh or a
// file again (review #396 M6). Only the certificates git is to believe are
// kept, and the protocols are set again from anonymousSchemes.
func anonymousEnv(env []string, home string) []string {
	out := make([]string, 0, len(env)+4)
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		switch u := strings.ToUpper(k); {
		case u == "GIT_SSL_CAINFO", u == "GIT_SSL_CAPATH":
			// whom to believe, not who this is
		case strings.HasPrefix(u, "GIT_"),
			u == "HOME", u == "XDG_CONFIG_HOME", u == "USERPROFILE", u == "HOMEDRIVE", u == "HOMEPATH",
			u == "NETRC", u == "CURL_HOME", u == "SSH_ASKPASS":
			continue
		}
		out = append(out, kv)
	}
	protocols := make([]string, 0, len(anonymousSchemes))
	for _, scheme := range anonymousSchemes {
		protocols = append(protocols, strings.TrimSuffix(scheme, "://"))
	}
	out = append(out, "HOME="+home, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ALLOW_PROTOCOL="+strings.Join(protocols, ":"))
	if runtime.GOOS == "windows" {
		out = append(out, "USERPROFILE="+home)
	}
	return out
}

// insideFetched resolves path, which names something in the fetched tree
// root, and refuses it when a link takes it out of root.
func insideFetched(root, path string) (string, error) {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(realRoot, real)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%s leads outside the repository (a link)", filepath.ToSlash(strings.TrimPrefix(strings.TrimPrefix(path, root), string(filepath.Separator))))
	}
	return real, nil
}

// anonymousSchemes are the URLs an anonymous fetch takes. A variable so a
// test can fetch a repository on disk.
var anonymousSchemes = []string{"https://"}

func anonymousURL(u string) bool {
	for _, p := range anonymousSchemes {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	return false
}

// validRef is a ref git would take, and one that cannot be read as an
// option or reach outside a folder name (LibraryFolder).
func validRef(ref string) bool {
	if ref == "" || len(ref) > 200 || strings.HasPrefix(ref, "-") || strings.HasPrefix(ref, ".") ||
		strings.Contains(ref, "..") || strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ".lock") {
		return false
	}
	for _, r := range ref {
		if r <= ' ' || r == 0x7f || strings.ContainsRune("~^:?*[\\", r) {
			return false
		}
	}
	return true
}

// isCommitID says ref is a whole commit id, SHA-1 or SHA-256.
func isCommitID(ref string) bool {
	if len(ref) != 40 && len(ref) != 64 {
		return false
	}
	for _, r := range ref {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

func gitURL(u string) bool {
	if strings.HasPrefix(u, "-") {
		return false
	}
	for _, p := range []string{"https://", "http://", "ssh://", "git://", "file://"} {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	// scp-like: git@github.com:owner/repo.git
	at, colon := strings.Index(u, "@"), strings.Index(u, ":")
	return at > 0 && colon > at && !strings.Contains(u[:colon], "/")
}

// ShownURL is a source URL as it may be shown — on a panel, in a reason, in
// a prompt: no user or password (https://x-access-token:ghp_…@github.com/…),
// no query (?access_token=…). .source.yaml and bomclaw.json keep the URL as
// given, since a fetch needs it; nothing shows it as is.
func ShownURL(raw string) string {
	s := strings.TrimSpace(raw)
	scheme, rest := "", s
	if i := strings.Index(s, "://"); i > 0 {
		scheme, rest = s[:i+3], s[i+3:]
	} else if strings.ContainsRune(s, '\\') {
		return s // a Windows folder
	}
	// User and password are everything up to the last @ before the path,
	// cut by hand before url.Parse sees them: a person types bomclaw.json,
	// and a # or ? in a password ends the host for url.Parse — with a port
	// it accepts (none, or digits) it parses, and keeps the token as the
	// fragment or the query. Without a scheme this is scp-like git
	// (user@host:path) or user:pass@host/path.
	host := rest
	if j := strings.IndexByte(rest, '/'); j >= 0 {
		host = rest[:j]
	}
	if at := strings.LastIndexByte(host, '@'); at >= 0 {
		rest = rest[at+1:]
	}
	if scheme == "" {
		return rest
	}
	s = scheme + rest
	if u, err := url.Parse(s); err == nil && u.Scheme != "" && u.Host != "" {
		u.User, u.RawQuery, u.ForceQuery = nil, "", false
		return u.String()
	}
	// What url.Parse refuses (a bad port) loses its query by hand.
	if q := strings.IndexByte(s, '?'); q >= 0 {
		s = s[:q]
	}
	return s
}

func describe(s Source) string {
	out := s.URL
	if s.Ref != "" {
		out += "@" + s.Ref
	}
	if s.Path != "" {
		out += " (" + s.Path + ")"
	}
	return out
}

// copyTree copies a plugin folder, leaving out .git and every symlink: a
// link can point anywhere on the disk, and following it would install a file
// the manifest never mentioned. Executable bits are kept — bin/ depends on
// them.
func copyTree(from, to string) (skipped []string, err error) {
	var bytes int64
	files := 0
	err = filepath.WalkDir(from, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, _ := filepath.Rel(from, path)
		if rel == "." {
			return nil
		}
		if d.Name() == ".git" || rel == SourceFile {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			skipped = append(skipped, rel)
			return nil
		}
		dest := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(dest, 0o755)
		}
		if !d.Type().IsRegular() {
			skipped = append(skipped, rel)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files++
		bytes += info.Size()
		if files > MaxInstallFiles || bytes > MaxInstallBytes {
			return fmt.Errorf("larger than %d files / %d MB", MaxInstallFiles, MaxInstallBytes>>20)
		}
		return copyFile(path, dest, info.Mode().Perm()&0o755|0o644)
	})
	return skipped, err
}

func copyFile(from, to string, mode os.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// renameManifest rewrites the name field when a plugin is installed under a
// name of the installer's choosing, so the folder and the manifest agree.
func renameManifest(dir, name string) error {
	path := filepath.Join(dir, File)
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("plugins: %s is not a mapping", path)
	}
	m := doc.Content[0]
	set := false
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == "name" {
			m.Content[i+1].Value, m.Content[i+1].Tag, set = name, "!!str", true
		}
	}
	if !set {
		m.Content = append([]*yaml.Node{
			{Kind: yaml.ScalarNode, Value: "name"},
			{Kind: yaml.ScalarNode, Value: name},
		}, m.Content...)
	}
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o644)
}

// swapIn moves a staged folder into place, replacing what is there.
func swapIn(stage, dest string, exists bool) error {
	if !exists {
		return os.Rename(stage, dest)
	}
	// Dot-prefixed, so Load never mistakes the outgoing copy for a plugin.
	old := filepath.Join(filepath.Dir(dest), fmt.Sprintf(".old-%s-%d", filepath.Base(dest), time.Now().UnixNano()))
	if err := os.Rename(dest, old); err != nil {
		return err
	}
	if err := os.Rename(stage, dest); err != nil {
		_ = os.Rename(old, dest) // put the previous version back
		return err
	}
	return os.RemoveAll(old)
}
