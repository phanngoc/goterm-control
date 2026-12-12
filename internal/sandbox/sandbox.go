// Package sandbox runs a customer workspace's agent turn so that it cannot
// read another workspace, the gateway's databases or the pool's tokens, and
// cannot reach the network except through the egress proxy.
//
// One sandbox per turn, not per workspace: it starts in milliseconds and is
// gone when the turn ends, so a workspace with nothing running costs nothing
// but its disk. Five layers (docs/sandbox.md):
//
//  1. a Linux uid per workspace, when the gateway may switch users;
//  2. namespaces (bubblewrap): only the workspace's own folders are mounted,
//     /usr read-only, a private /tmp and /proc, no view of other processes;
//  3. a cgroup (systemd-run --scope) capping memory, CPU and processes;
//  4. no network device: the proxy, reached over a per-turn Unix socket, is
//     the only way out, with an allowlist and no private addresses;
//  5. the real credential stays in the gateway: the CLI holds a token valid
//     for this turn only, which the proxy swaps for the real one.
//
// macOS gets the same shape with sandbox-exec (no uid or cgroup layer), for
// developing and testing on the operator's machine.
package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/ngocp/goterm-control/internal/egress"
	"github.com/ngocp/goterm-control/internal/providers"
)

// Config is the sandbox's part of the agent config.
type Config struct {
	Enabled    bool
	Root       string   // <root>/<workspace>/{projects,home}
	Allow      []string // egress allowlist on top of egress.DefaultAllow
	MemoryMB   int
	CPUPercent int
	UIDBase    int
	// Bin is the bomclaw executable (sandbox-relay runs inside on Linux).
	Bin string
	// Deny are host paths a sandboxed turn may never read, on top of the
	// built-in list (macOS; on Linux nothing outside the mounts is visible).
	Deny []string
	// Routes are the gateway paths a turn reaches through its proxy with its
	// token: "/mcp/" (bomclaw's tools, scoped) and "/connect/" (connectors).
	Routes map[string]egress.Route
	// AgentID names this gateway's agent in every scope it registers.
	AgentID string
	// Network reads a workspace's internet policy when a turn starts
	// (coord.WorkspaceNetwork), so a change applies from the next turn. nil,
	// or an error, leaves the turn on the allowlist above, as before
	// workspaces chose.
	Network func(ws string) (egress.Network, error)
	// OnBlocked hears every destination the proxy refused a turn
	// (coord.RecordEgressBlock), for the workspace's admins to see.
	OnBlocked func(sc egress.Scope, host, reason string)
}

// Manager prepares sandboxed turns for one gateway.
type Manager struct {
	cfg   Config
	proxy *egress.Proxy
	// internal reports a workspace that is the operator's own and never
	// sandboxed.
	internal func(ws string) bool
}

// New starts the egress proxy and returns a manager, or nil when the sandbox
// is off.
func New(cfg Config, internal func(ws string) bool) (*Manager, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if cfg.Root == "" {
		return nil, errors.New("sandbox: no root")
	}
	if err := supported(); err != nil {
		return nil, err
	}
	if cfg.Bin == "" {
		if exe, err := os.Executable(); err == nil {
			cfg.Bin = exe
		}
	}
	p := egress.New()
	p.Routes = cfg.Routes
	p.OnBlocked = cfg.OnBlocked
	if err := p.Listen(""); err != nil {
		return nil, fmt.Errorf("sandbox: egress proxy: %w", err)
	}
	return &Manager{cfg: cfg, proxy: p, internal: internal}, nil
}

// Close stops the proxy.
func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	return m.proxy.Close()
}

// Active reports whether a turn in workspace ws runs sandboxed.
func (m *Manager) Active(ws string) bool {
	if m == nil || ws == "" {
		return false
	}
	return m.internal == nil || !m.internal(ws)
}

// Prepared is one turn's sandbox: how to start the CLI inside it.
type Prepared struct {
	Path string   // the executable to run
	Args []string // argv, Args[0] included
	Dir  string   // working directory on the host
	Env  []string
	// Close ends the turn's network access; call when the CLI has exited.
	Close func()
}

var wsIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// treeDirs are the folders of a workspace's tree, as coord.Layout names them
// (coord/layout.go; TestTreeMatchesLayout keeps the two lists equal).
var treeDirs = []string{"projects", "rooms", "runs", "artifacts", "uploads", "home", "tmp", "agents"}

// Dirs are a workspace's folders on the host: its projects and its home. The
// whole tree is made, private to the workspace.
func (m *Manager) Dirs(ws string) (projects, home string, err error) {
	if !wsIDRE.MatchString(ws) {
		return "", "", fmt.Errorf("sandbox: workspace id %q", ws)
	}
	base := filepath.Join(m.cfg.Root, ws)
	dirs := []string{base}
	for _, d := range treeDirs {
		dirs = append(dirs, filepath.Join(base, d))
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return "", "", err
		}
		// MkdirAll leaves an existing folder's mode alone; a tree made
		// before this was 0755 in places.
		_ = os.Chmod(d, 0o700)
	}
	uid := m.uid(ws)
	if uid < 0 {
		return "", "", fmt.Errorf("sandbox: no uid of its own for workspace %s", ws)
	}
	if uid > 0 {
		// A tree made under another uid — the hashed one before uidmap.go —
		// is handed over whole, once: the new uid must read its own files.
		if owner(base) != uid {
			_ = filepath.WalkDir(base, func(p string, _ fs.DirEntry, err error) error {
				if err == nil {
					_ = os.Lchown(p, uid, uid)
				}
				return nil
			})
		}
		for _, d := range dirs {
			_ = os.Chown(d, uid, uid)
		}
	}
	return filepath.Join(base, "projects"), filepath.Join(base, "home"), nil
}

// uid is the workspace's own user on Linux, 0 when users are not switched.
//
// It used to be uid_base + a hash of the id mod 50000. Two workspaces whose
// ids hashed alike shared a uid, and with it every folder the other had made
// 0700: at a few hundred workspaces a collision is more likely than not
// (docs/design/byo-agents.md, L3). Each workspace now gets the next free uid
// once, recorded beside the workspaces (uidmap.go), and keeps it.
func (m *Manager) uid(ws string) int {
	if m.cfg.UIDBase <= 0 || os.Geteuid() != 0 {
		return 0
	}
	uid, err := allocUID(m.cfg.Root, ws, m.cfg.UIDBase)
	if err != nil {
		// No uid of its own is no isolation between workspaces: refuse
		// rather than run it as the gateway (uid 0).
		return -1
	}
	return uid
}

// Prepare builds the sandbox for one CLI run of the turn sc. bin and argv
// are the CLI and its arguments (argv without the program name); workdir is
// where the turn would have run unsandboxed — its last element names the
// room's folder inside the workspace; env is the environment the CLI would
// have had. The credential is taken out of env and given to the proxy, and
// bomclaw's own MCP servers become HTTP servers served by the gateway with
// the turn's token.
func (m *Manager) Prepare(sc egress.Scope, bin string, argv []string, workdir string, env []string) (*Prepared, error) {
	cred, env := TakeCredential(env)
	if cred.Zero() {
		cred = egress.FromValue(os.Getenv("ANTHROPIC_API_KEY"))
	}
	if cred.Zero() {
		return nil, errors.New("sandbox: the chosen account has no API key or token the proxy can use (its login lives in a config dir)")
	}
	projects, home, err := m.Dirs(sc.Workspace)
	if err != nil {
		return nil, err
	}
	dir, err := inTree(filepath.Dir(projects), projects, workdir)
	if err != nil {
		return nil, err
	}
	t := turn{bin: bin, argv: argv, dir: dir, projects: projects, home: home, env: env, rewriteMCP: true}
	if sc.Hosted {
		// A workspace's own agent: its own home, and no other agent's
		// folder in sight (owner, 2026-12-10: an agent's memory is its own).
		agentRoot, agentHome, err := m.agentDirs(sc.Workspace, sc.Agent)
		if err != nil {
			return nil, err
		}
		t.home, t.agentRoot = agentHome, agentRoot
	}
	return m.start(sc, cred, t)
}

// agentDirNames are the folders of agents/<id>, as coord.AgentDirNames names
// them (TestAgentDirsMatchLayout keeps the two equal).
var agentDirNames = []string{"home", "state", "transcripts", "logs"}

// agentIDRE is what a hosted agent's id must be to name its folder (the same
// rule as coord.Layout.AgentDirs).
var agentIDRE = regexp.MustCompile(`^[a-z][a-z0-9-]{1,63}$`)

// agentDirs makes hosted agent id's folders under agents/ and returns its
// root and home.
func (m *Manager) agentDirs(ws, id string) (root, home string, err error) {
	if !agentIDRE.MatchString(id) {
		return "", "", fmt.Errorf("sandbox: agent id %q cannot name a folder", id)
	}
	root = filepath.Join(m.cfg.Root, ws, "agents", id)
	dirs := []string{root}
	for _, d := range agentDirNames {
		dirs = append(dirs, filepath.Join(root, d))
	}
	uid := m.uid(ws)
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return "", "", err
		}
		_ = os.Chmod(d, 0o700)
		if uid > 0 {
			_ = os.Chown(d, uid, uid)
		}
	}
	return root, filepath.Join(root, "home"), nil
}

// inTree is the folder a turn starts in: workdir when it lies inside the
// workspace's tree base, the projects folder when there is none, and a
// refusal otherwise. Until 2026-12 a folder outside was mapped by its last
// element into projects/ — so a task's run folder in the shared root became
// projects/ctx_… for a sandboxed agent and stayed ~/goterm-shared/runs/ctx_…
// for the others, and two agents of one task worked in two places. Every
// folder of a customer's turn is chosen inside its tree now (coord/layout.go);
// one that is not is a bug to see.
func inTree(base, projects, workdir string) (string, error) {
	if workdir == "" {
		return projects, nil
	}
	dir := filepath.Clean(workdir)
	rb, rd := realPath(base), realPath(dir)
	if rd != rb && !strings.HasPrefix(rd, rb+string(filepath.Separator)) {
		return "", fmt.Errorf("sandbox: working folder %s is outside the workspace's folder %s", workdir, base)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// realPath resolves symlinks in the longest existing prefix of p: the
// kernel compares resolved paths, and /var, /tmp are symlinks on macOS.
func realPath(p string) string {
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

// Command builds the sandbox for one of a project's own commands outside an
// agent turn — a publish's install and build. No model credential: the
// proxy refuses /anthropic for it. dir is bound as the working folder
// whether or not it lies inside the workspace (a publish checkout).
func (m *Manager) Command(sc egress.Scope, dir string, env []string, name string, args ...string) (*Prepared, error) {
	_, env = TakeCredential(env)
	projects, home, err := m.Dirs(sc.Workspace)
	if err != nil {
		return nil, err
	}
	return m.start(sc, egress.Credential{}, turn{bin: name, argv: args, dir: dir, projects: projects, home: home, env: env, extra: []string{dir}, build: true})
}

// policy is what a turn may reach: the workspace's mode and lists on top of
// the registries and the operator's allow_domains. A build (a publish's
// install) always reaches the registries whatever the mode — it fetches
// packages, nothing else — the way Devin gives snapshot builds a profile of
// their own; the workspace's deny list still applies to it.
func (m *Manager) policy(sc egress.Scope, cred egress.Credential, build bool) egress.Policy {
	pol := egress.Policy{Workspace: sc.Workspace, Mode: egress.ModeAllowlist, Credential: cred, Scope: sc,
		Allow: append(append([]string(nil), egress.DefaultAllow...), m.cfg.Allow...)}
	if m.cfg.Network == nil {
		return pol
	}
	n, err := m.cfg.Network(sc.Workspace)
	if err != nil {
		log.Printf("sandbox: network policy of %s: %v; using the default allowlist", sc.Workspace, err)
		return pol
	}
	pol.Allow = append(pol.Allow, n.Allow...)
	pol.Deny = n.Deny
	if !build && egress.ValidMode(n.Mode) {
		pol.Mode = n.Mode
	}
	return pol
}

func (m *Manager) start(sc egress.Scope, cred egress.Credential, t turn) (*Prepared, error) {
	if sc.Agent == "" {
		sc.Agent = m.cfg.AgentID
	}
	token := m.proxy.Register(m.policy(sc, cred, t.build))
	t.ws, t.token = sc.Workspace, token
	// Nothing of the gateway's own environment but an allowlist (env.go):
	// its .env holds the bot's token and the paths of the shared databases.
	t.env = scrubInherited(t.env, os.Environ())
	for id := range cred.Vendors {
		t.vendors = append(t.vendors, id)
	}
	sort.Strings(t.vendors)
	t.env = append(t.env, "BOMCLAW_WORKSPACE_ID="+sc.Workspace, "BOMCLAW_TURN_TOKEN="+token)
	p, err := m.wrap(t)
	if err != nil {
		m.proxy.Unregister(token)
		return nil, err
	}
	inner := p.Close
	p.Close = func() {
		m.proxy.Unregister(token)
		if inner != nil {
			inner()
		}
	}
	return p, nil
}

type turn struct {
	// build: a project's own command (Command), not an agent turn.
	build          bool
	ws, token, bin string
	argv           []string
	dir            string
	projects, home string
	env            []string
	// agentRoot is a hosted agent's own folder (agents/<id>): the only one
	// under agents/ the turn may see. "" for every other turn.
	agentRoot string
	// rewriteMCP: an agent turn, whose bomclaw MCP servers are moved onto
	// the gateway. extra: more folders the command may use (a checkout).
	rewriteMCP bool
	extra      []string
	// vendors are the model providers whose keys the proxy holds for this
	// turn (egress.Credential.Vendors).
	vendors []string
}

// base is the workspace's whole tree: <root>/<workspace>.
func (t turn) base() string { return filepath.Dir(t.projects) }

// agents is the folder of every hosted agent of the workspace.
func (t turn) agents() string { return filepath.Join(t.base(), "agents") }

// args is the command's arguments with the gateway reachable at base
// ("http://127.0.0.1:8080").
func (t turn) args(base, bomclawBin string) []string {
	if !t.rewriteMCP {
		return t.argv
	}
	return GatewayArgs(t.argv, bomclawBin, base, t.token)
}

// credentialVars are how an account's secret reaches the CLI; none may enter
// a sandbox.
//
// The codex ones are what credentials.ApplyEnv sets for a codex account. No
// codex turn runs sandboxed yet; when one does, its token must reach the
// proxy, never the CLI (docs/design/byo-agents.md, 5.1). Until then they are
// dropped, so a CLI started here has no codex identity at all.
var credentialVars = []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CONFIG_DIR",
	"CODEX_ACCESS_TOKEN", "CODEX_API_KEY", "CODEX_HOME"}

// TakeCredential removes every credential variable from env and returns the
// secret they carried (an OAuth token wins over an API key, as in the CLI).
func TakeCredential(env []string) (egress.Credential, []string) {
	var cred egress.Credential
	out := env[:0:0]
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		// Another model provider's key: held by the proxy, like Anthropic's.
		if p, ok := providers.ByEnv(k); ok && !p.CLI {
			if v != "" {
				if cred.Vendors == nil {
					cred.Vendors = map[string]string{}
				}
				cred.Vendors[p.ID] = v
			}
			continue
		}
		drop := false
		for _, c := range credentialVars {
			if k == c {
				drop = true
			}
		}
		if !drop {
			out = append(out, kv)
			continue
		}
		switch k {
		case "CLAUDE_CONFIG_DIR":
			// A CLI login's folder carries no secret the proxy can hold, and
			// logins are no longer part of a pool: dropped, nothing more.
		case "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_AUTH_TOKEN":
			if v != "" {
				cred.OAuthToken = v
			}
		case "ANTHROPIC_API_KEY":
			if v != "" {
				c := egress.FromValue(v)
				if c.OAuthToken != "" && cred.OAuthToken == "" {
					cred.OAuthToken = c.OAuthToken
				} else if c.APIKey != "" {
					cred.APIKey = c.APIKey
				}
			}
		}
	}
	if cred.OAuthToken != "" {
		cred.APIKey = ""
	}
	return cred, out
}

// GatewayArgs rewrites the CLI's arguments for a customer's sandbox:
// bomclaw's own MCP servers — which over stdio would open the shared
// databases and deploy secrets inside the sandbox — become HTTP servers the
// gateway serves at base/mcp/<set>, scoped to the turn by its token. Plugin
// hook settings are dropped: they run `bomclaw hook`, which opens the same
// files. Other MCP servers (a plugin's own binary) are kept and run inside.
func GatewayArgs(argv []string, bomclawBin, base, token string) []string {
	out := make([]string, 0, len(argv))
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		switch a {
		case "--settings":
			i++ // drop the value too
			continue
		case "--mcp-config":
			if i+1 < len(argv) {
				out = append(out, a, gatewayMCP(argv[i+1], bomclawBin, base, token))
				i++
				continue
			}
		}
		out = append(out, a)
	}
	return out
}

// mcpSet names the tool set a `bomclaw mcp …` command line serves.
func mcpSet(args []any) string {
	var words []string
	for _, a := range args {
		if s, ok := a.(string); ok {
			words = append(words, s)
		}
	}
	if len(words) == 0 || words[0] != "mcp" {
		return ""
	}
	if len(words) == 1 {
		return "publish"
	}
	switch words[1] {
	case "connectors":
		return "connectors"
	case "bop":
		return "business"
	case "wiki":
		return "wiki"
	}
	return ""
}

func gatewayMCP(raw, bomclawBin, base, token string) string {
	var cfg struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if json.Unmarshal([]byte(raw), &cfg) != nil || cfg.MCPServers == nil {
		return `{"mcpServers":{}}`
	}
	for name, s := range cfg.MCPServers {
		cmd, _ := s["command"].(string)
		if cmd == "" || (cmd != bomclawBin && filepath.Base(cmd) != "bomclaw") {
			continue
		}
		args, _ := s["args"].([]any)
		set := mcpSet(args)
		if set == "" || base == "" {
			delete(cfg.MCPServers, name)
			continue
		}
		cfg.MCPServers[name] = map[string]any{
			"type":    "http",
			"url":     base + "/mcp/" + set,
			"headers": map[string]string{"Authorization": "Bearer " + token},
		}
	}
	b, _ := json.Marshal(cfg)
	return string(b)
}

// proxyEnv is the environment that points a CLI at the proxy reachable at
// addr ("127.0.0.1:port").
func proxyEnv(env []string, addr, token string) []string {
	drop := map[string]bool{"HTTP_PROXY": true, "HTTPS_PROXY": true, "http_proxy": true, "https_proxy": true,
		"ALL_PROXY": true, "all_proxy": true, "NO_PROXY": true, "no_proxy": true, "ANTHROPIC_BASE_URL": true}
	out := make([]string, 0, len(env)+8)
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if !drop[k] {
			out = append(out, kv)
		}
	}
	proxyURL := "http://turn:" + token + "@" + addr
	return append(out,
		"ANTHROPIC_BASE_URL=http://"+addr+egress.APIPrefix,
		"ANTHROPIC_API_KEY="+token,
		"HTTPS_PROXY="+proxyURL, "HTTP_PROXY="+proxyURL, "https_proxy="+proxyURL, "http_proxy="+proxyURL,
		"NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost",
		// Telemetry and update checks have nowhere to go; say so up front
		// instead of letting them time out against the proxy.
		"DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"BOMCLAW_SANDBOX=1",
		// The connector gateway: curl -H "Authorization: Bearer $BOMCLAW_TURN_TOKEN" "$BOMCLAW_CONNECT_URL/stripe/v1/…"
		"BOMCLAW_CONNECT_URL=http://"+addr+"/connect",
		// bomclaw ch / task / artifact, run by the gateway as this turn
		// (cmd/bomclaw/remotecli.go).
		"BOMCLAW_OPS_URL=http://"+addr+"/ops",
	)
}

// vendorEnv points each provider whose key the proxy holds at the proxy:
// its key variable is the turn token, its base-URL variable the proxy path.
// OPENAI_BASE_URL is what OpenAI's SDKs read; the others follow the same
// <ID>_BASE_URL pattern, which opencode's provider config and most
// OpenAI-compatible clients accept.
func vendorEnv(env []string, addr, token string, ids []string) []string {
	for _, id := range ids {
		p, ok := providers.ByID(id)
		if !ok {
			continue
		}
		env = setEnv(env, p.Env, token)
		env = setEnv(env, strings.ToUpper(id)+"_BASE_URL", "http://"+addr+egress.VendorPrefix+id)
	}
	return env
}

// setEnv replaces or adds one variable.
func setEnv(env []string, key, value string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if k, _, _ := strings.Cut(kv, "="); k != key {
			out = append(out, kv)
		}
	}
	return append(out, key+"="+value)
}

// PromptNote tells the agent where it is and what its workspace's internet
// policy lets it reach, so a refused path or host reads as a fence rather
// than a fault — and the person is told who can open it, and where. Read
// when the turn starts, like the policy the proxy enforces.
func (m *Manager) PromptNote(ws string) string {
	var b strings.Builder
	b.WriteString("\n\n## Sandbox\nBạn đang chạy trong sandbox của workspace này: chỉ thấy thư mục của workspace ($BOMCLAW_WORKSPACE_DIR — projects/, rooms/, runs/), " +
		"không có mạng trực tiếp — mọi kết nối ra ngoài đi qua proxy của hệ thống, theo chính sách Internet của workspace. ")
	pol := m.policy(egress.Scope{Workspace: ws}, egress.Credential{}, false)
	switch pol.Mode {
	case egress.ModeOpen:
		b.WriteString("Workspace đang MỞ Internet: bạn đọc được mọi trang web công khai qua HTTP/HTTPS (cổng 80/443), cứ dùng WebFetch, curl, git, npm bình thường")
		if len(pol.Deny) > 0 {
			b.WriteString(", trừ các tên miền bị chặn: " + strings.Join(clip(pol.Deny, 20), ", "))
		}
		b.WriteString(". ")
	case egress.ModeOff:
		b.WriteString("Workspace đã TẮT Internet: không mở được trang web nào (model và tool của bomclaw vẫn dùng được). ")
	default:
		b.WriteString("Workspace chỉ cho phép các tên miền: " + strings.Join(clip(pol.Allow, 30), ", ") + ". ")
	}
	b.WriteString("Mạng nội bộ, địa chỉ private và cổng khác 80/443 luôn bị chặn. " +
		"Lỗi \"Operation not permitted\" hay proxy từ chối (403, \"CONNECT tunnel failed\") là ranh giới cố ý, đừng tìm cách vượt qua. " +
		"Khi một trang bị chặn, nói rõ tên miền cho người dùng và rằng owner/admin của workspace mở được ở Workspace → Bảo mật Internet (/app/admin/network).")
	return b.String()
}

// clip keeps the first n entries of a list, noting how many it left out.
func clip(xs []string, n int) []string {
	if len(xs) <= n {
		return xs
	}
	return append(append([]string(nil), xs[:n]...), fmt.Sprintf("… (+%d)", len(xs)-n))
}

// installRoot is the folder to mount for a CLI installed under a home or
// /opt: the directory two levels above a versioned binary
// (~/.local/share/claude/versions/X → ~/.local/share/claude), else its own.
func installRoot(bin string) string {
	dir := filepath.Dir(bin)
	if filepath.Base(dir) == "versions" || filepath.Base(filepath.Dir(dir)) == "versions" {
		for filepath.Base(dir) != "versions" && dir != "/" {
			dir = filepath.Dir(dir)
		}
		return filepath.Dir(dir)
	}
	return dir
}

// HostToken gives a turn that runs on the host — the operator's own, in
// w_default — a token for the gateway's routes on this machine's proxy
// (/connect/, /mcp/), the way a sandboxed turn has one: the same connection
// rules, decided by the gateway from the token. No model credential and no
// internet through it. The returned func ends it.
func (m *Manager) HostToken(sc egress.Scope) (env []string, done func()) {
	if m == nil {
		return nil, func() {}
	}
	if sc.Agent == "" {
		sc.Agent = m.cfg.AgentID
	}
	token := m.proxy.Register(egress.Policy{Workspace: sc.Workspace, Mode: egress.ModeAllowlist, Scope: sc})
	addr := m.proxy.Addr()
	return []string{
			"BOMCLAW_TURN_TOKEN=" + token,
			"BOMCLAW_CONNECT_URL=http://" + addr + "/connect",
		}, func() {
			m.proxy.Unregister(token)
		}
}
