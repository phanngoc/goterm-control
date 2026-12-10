package sandbox

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ngocp/goterm-control/internal/fsguard"
)

const sandboxExec = "/usr/bin/sandbox-exec"

func supported() error {
	if _, err := os.Stat(sandboxExec); err != nil {
		return errors.New("sandbox: sandbox-exec not found")
	}
	return nil
}

// wrap on macOS: sandbox-exec with a profile that allows the CLI to talk to
// the proxy's loopback port and nothing else on the network, and denies the
// operator's whole home except the workspace's own tree and the toolchains a
// CLI needs to start (read-only).
//
// Until 2026-12 the profile denied a list of known folders and allowed the
// rest of the home. The list missed ~/goterm-shared — every workspace's
// artifacts, run folders and uploads — and the agents' own workspaces, and a
// customer's turn could read and write them. A list of what to hide is never
// finished; a list of what to show is (docs/workspace-folders.md).
func (m *Manager) wrap(t turn) (*Prepared, error) {
	addr := m.proxy.Addr()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	self := m.cfg.Bin
	if r, err := filepath.EvalSymlinks(self); err == nil {
		self = r
	}
	prof := darwinPolicy{
		home:      home,
		root:      filepath.Dir(t.base()),
		base:      t.base(),
		port:      port,
		deny:      m.denied(t.ws),
		readOnly:  readOnlyDirs(home, os.Getenv("PATH")),
		pinned:    cliInstall(home, t.bin),
		readFiles: []string{self},
		hostTmp:   os.TempDir(),
		extra:     t.extra,
		agents:    t.agents(),
		agentRoot: t.agentRoot,
	}
	profile := prof.render()
	env := vendorEnv(proxyEnv(t.env, addr, t.token), addr, t.token, t.vendors)
	env = setEnv(env, "HOME", t.home)
	env = setEnv(env, "TMPDIR", filepath.Join(t.base(), "tmp")+"/")
	// The claude CLI keeps its own scratch in /tmp/claude-<uid> whatever
	// TMPDIR says — a folder every turn and the operator share, and shut
	// here — unless told otherwise.
	env = setEnv(env, "CLAUDE_CODE_TMPDIR", filepath.Join(t.base(), "tmp"))
	env = setEnv(env, "BOMCLAW_WORKSPACE_DIR", t.base())
	argv := append([]string{sandboxExec, "-p", profile, t.bin}, t.args("http://"+addr, m.cfg.Bin)...)
	return &Prepared{Path: sandboxExec, Args: argv, Dir: t.dir, Env: env}, nil
}

// denied are host paths no customer turn may touch even where a read-only
// toolchain folder would otherwise let it in: the gateways' state, logins,
// keys. Most are under the home, which is denied as a whole; naming them
// again keeps them shut if a toolchain folder ever covers one.
func (m *Manager) denied(ws string) []string {
	home, _ := os.UserHomeDir()
	var out []string
	if home != "" {
		for _, p := range sensitiveHome {
			out = append(out, filepath.Join(home, p))
		}
	}
	out = append(out, fsguard.Paths()...)
	out = append(out, m.cfg.Deny...)
	return out
}

// sensitiveHome are folders under the home that hold state, logins or keys.
var sensitiveHome = []string{".bomclaw", ".bomclaw2", ".bomclaw3", ".goterm", ".goterm2", ".goterm3",
	".goterm-shared", "goterm-shared", ".claude", ".claude.json", ".codex", ".ssh", ".aws", ".config", ".gnupg",
	".docker", ".orbstack", ".kube", ".netrc", ".npmrc", ".pypirc", ".git-credentials", ".gitconfig",
	".local/share", ".cargo/credentials.toml", ".cargo/credentials", ".gem/credentials",
	"goterm-projects", "Documents", "Desktop", "Downloads", "Library"}

// broadToolchains are version managers whose whole folder a tool on the PATH
// needs (shims resolve into versions/), and which hold no credential.
var broadToolchains = map[string]bool{
	".nvm": true, ".pyenv": true, ".rbenv": true, ".rubies": true, ".rustup": true,
	".volta": true, ".bun": true, ".deno": true, "go": true, ".sdkman": true,
}

// readOnlyDirs are the folders under home a sandboxed command may read to
// run at all: each PATH entry under home, or a version manager's whole
// folder. Nothing under a sensitive folder.
func readOnlyDirs(home, path string) []string {
	if home == "" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(d string) {
		d = filepath.Clean(d)
		if !under(d, home) || d == home || isSensitive(home, d) || seen[d] {
			return
		}
		seen[d] = true
		out = append(out, d)
	}
	for _, e := range filepath.SplitList(path) {
		if e == "" || !filepath.IsAbs(e) {
			continue
		}
		rel, err := filepath.Rel(home, filepath.Clean(e))
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		first := strings.Split(rel, string(filepath.Separator))[0]
		if broadToolchains[first] {
			add(filepath.Join(home, first))
		} else {
			add(e)
		}
	}
	sort.Strings(out)
	return out
}

// cliInstall is the install folder of the CLI a turn runs, when it lives under
// home — ~/.local/share/claude/versions/X → ~/.local/share/claude. It is
// allowed after the sensitive folders are shut, because the CLI's own folder
// may sit inside one (~/.local/share, beside other apps' logins); only that
// folder is opened, never its parent. A folder that is itself a login store
// (~/.codex, ~/.claude) is not opened at all.
func cliInstall(home, bin string) []string {
	if home == "" || bin == "" {
		return nil
	}
	if r, err := filepath.EvalSymlinks(bin); err == nil {
		bin = r
	}
	if !under(bin, home) {
		return nil
	}
	root := installRoot(bin)
	for _, s := range []string{".local/share"} {
		parent := filepath.Join(home, s)
		if under(root, parent) && root != parent {
			return []string{root}
		}
	}
	if isSensitive(home, root) {
		return nil
	}
	return []string{root}
}

func under(p, dir string) bool {
	p, dir = filepath.Clean(p), filepath.Clean(dir)
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

func isSensitive(home, p string) bool {
	for _, s := range sensitiveHome {
		if under(p, filepath.Join(home, s)) {
			return true
		}
	}
	return false
}

// darwinPolicy is one turn's profile, built in an order where later rules win.
type darwinPolicy struct {
	home, root, base, port string
	deny, readOnly         []string
	pinned                 []string // read-only, allowed after deny: the CLI's install
	readFiles              []string // single files to read, e.g. bomclaw itself
	hostTmp                string   // the gateway's own TMPDIR
	extra                  []string
	// agents is every hosted agent's folder of the workspace, shut; agentRoot
	// is this turn's agent's own, open again ("" for other turns).
	agents, agentRoot string
}

func (p darwinPolicy) render() string {
	var b strings.Builder
	rule := func(s string) { b.WriteString(s + "\n") }
	rule("(version 1)\n(allow default)")
	rule("(deny network-outbound)")
	rule(`(allow network-outbound (remote ip "localhost:` + p.port + `"))`)
	// 1. The home, whole, and the shared temporary folders: other turns,
	// the gateways and the operator keep things there.
	if p.home != "" {
		rule("(deny file-read* file-write* (subpath " + quote(real(p.home)) + "))")
	}
	rule(`(deny file-read* file-write* (subpath "/private/tmp"))`)
	if p.hostTmp != "" {
		rule("(deny file-read* file-write* (subpath " + quote(real(p.hostTmp)) + "))")
	}
	// 2. Toolchains, read-only.
	for _, d := range p.readOnly {
		rule("(allow file-read* (subpath " + quote(real(d)) + "))")
	}
	// 3. What is never shown, even inside a toolchain folder.
	for _, d := range p.deny {
		rule("(deny file-read* file-write* (subpath " + quote(real(d)) + "))")
	}
	for _, d := range p.pinned {
		rule("(allow file-read* (subpath " + quote(real(d)) + "))")
	}
	for _, f := range p.readFiles {
		if f != "" {
			rule("(allow file-read* (literal " + quote(real(f)) + "))")
		}
	}
	// 4. Every workspace's tree is off limits but this one's.
	rule("(deny file-read* file-write* (subpath " + quote(real(p.root)) + "))")
	rule("(allow file-read* file-write* (subpath " + quote(real(p.base)) + "))")
	// 4b. Inside it, each agent's folder is its own.
	if p.agents != "" {
		rule("(deny file-read* file-write* (subpath " + quote(real(p.agents)) + "))")
		if p.agentRoot != "" {
			rule("(allow file-read* file-write* (subpath " + quote(real(p.agentRoot)) + "))")
		}
	}
	for _, d := range p.extra {
		rule("(allow file-read* file-write* (subpath " + quote(real(d)) + "))")
	}
	// 6. Other processes. "allow default" left them open, and every turn
	// runs as the operator's uid: a turn read the gateway's environment
	// (its .env: the bot's token, the model key) and another turn's token
	// from its argv through sysctl kern.procargs2 — measured 2026-12-08 —
	// and could hand a command to launchd, LaunchServices or AppleEvents,
	// which run it outside the sandbox (docs/design/byo-agents.md, C2).
	// What the turn started itself stays reachable: same-sandbox covers its
	// children, which the CLI must be able to wait on and stop.
	for _, r := range processRules {
		rule(r)
	}
	// 5. A program checks each component of a path it opens (realpath, the
	// CLI's settings lookup); stat on the folders above what it may use —
	// not their listing — lets that pass.
	for _, l := range p.metadataLiterals() {
		rule("(allow file-read-metadata (literal " + quote(l) + "))")
	}
	return b.String()
}

// metadataLiterals are the ancestors of every allowed path, resolved.
func (p darwinPolicy) metadataLiterals() []string {
	seen := map[string]bool{}
	var out []string
	walk := func(path string) {
		for d := filepath.Dir(real(path)); d != "/" && d != "." && !seen[d]; d = filepath.Dir(d) {
			seen[d] = true
			out = append(out, d)
		}
	}
	all := append([]string{p.base, p.root}, p.readOnly...)
	all = append(all, p.pinned...)
	all = append(all, p.readFiles...)
	all = append(all, p.extra...)
	for _, d := range all {
		if d != "" {
			walk(d)
		}
	}
	sort.Strings(out)
	return out
}

// real is the path the kernel sees: the sandbox matches resolved paths, and
// /var, /tmp and friends are symlinks into /private on macOS.
func real(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}

// processRules shut a turn off from every process but its own (render, 6).
var processRules = []string{
	"(deny process-info*)",
	"(allow process-info* (target self))",
	"(allow process-info* (target same-sandbox))",
	`(deny sysctl-read (sysctl-name-prefix "kern.procargs"))`,
	"(deny signal)",
	"(allow signal (target self))",
	"(allow signal (target same-sandbox))",
	"(deny lsopen)",
	"(deny appleevent-send)",
	// The keychain (the vault's key, CLI logins) and LaunchServices.
	`(deny mach-lookup (global-name "com.apple.SecurityServer") (global-name "com.apple.securityd.xpc") (global-name "com.apple.security.agent") (global-name "com.apple.coreservices.launchservicesd"))`,
	// The tools that start a program outside the sandbox or read the keychain.
	`(deny process-exec (literal "/usr/bin/osascript") (literal "/usr/bin/open") (literal "/bin/launchctl") (literal "/usr/bin/security") (literal "/usr/bin/sudo") (literal "/usr/bin/login"))`,
}
