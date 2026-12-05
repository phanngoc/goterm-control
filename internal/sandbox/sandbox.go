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
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/egress"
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

// Dirs are a workspace's folders on the host.
func (m *Manager) Dirs(ws string) (projects, home string, err error) {
	if !wsIDRE.MatchString(ws) {
		return "", "", fmt.Errorf("sandbox: workspace id %q", ws)
	}
	base := filepath.Join(m.cfg.Root, ws)
	projects, home = filepath.Join(base, "projects"), filepath.Join(base, "home")
	for _, d := range []string{base, projects, home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return "", "", err
		}
	}
	if uid := m.uid(ws); uid > 0 {
		for _, d := range []string{base, projects, home} {
			_ = os.Chown(d, uid, uid)
		}
	}
	return projects, home, nil
}

// uid is the workspace's own user on Linux, 0 when users are not switched.
func (m *Manager) uid(ws string) int {
	if m.cfg.UIDBase <= 0 || os.Geteuid() != 0 {
		return 0
	}
	h := 0
	for _, c := range ws {
		h = (h*31 + int(c)) % 50000
	}
	return m.cfg.UIDBase + h
}

// Prepare builds the sandbox for one CLI run in workspace ws. bin and argv
// are the CLI and its arguments (argv without the program name); workdir is
// where the turn would have run unsandboxed — its last element names the
// room's folder inside the workspace; env is the environment the CLI would
// have had. The credential is taken out of env and given to the proxy.
func (m *Manager) Prepare(ws, bin string, argv []string, workdir string, env []string) (*Prepared, error) {
	cred, env := TakeCredential(env)
	if cred.Zero() {
		cred = egress.FromValue(os.Getenv("ANTHROPIC_API_KEY"))
	}
	if cred.Zero() {
		return nil, errors.New("sandbox: the chosen account has no API key or token the proxy can use (its login lives in a config dir)")
	}
	projects, home, err := m.Dirs(ws)
	if err != nil {
		return nil, err
	}
	dir := projects
	if name := filepath.Base(workdir); workdir != "" && name != "." && name != "/" {
		dir = filepath.Join(projects, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		if uid := m.uid(ws); uid > 0 {
			_ = os.Chown(dir, uid, uid)
		}
	}
	allow := append(append([]string(nil), egress.DefaultAllow...), m.cfg.Allow...)
	token := m.proxy.Register(egress.Policy{Workspace: ws, Allow: allow, Credential: cred})
	argv = SafeArgs(argv, m.cfg.Bin)
	p, err := m.wrap(turn{ws: ws, token: token, bin: bin, argv: argv, dir: dir, projects: projects, home: home, env: env})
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
	ws, token, bin string
	argv           []string
	dir            string
	projects, home string
	env            []string
}

// credentialVars are how an account's secret reaches the CLI; none may enter
// a sandbox.
var credentialVars = []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CONFIG_DIR"}

// TakeCredential removes every credential variable from env and returns the
// secret they carried (an OAuth token wins over an API key, as in the CLI).
func TakeCredential(env []string) (egress.Credential, []string) {
	var cred egress.Credential
	configDir := ""
	defer func() {
		// A CLI login has no secret in the environment, only its folder:
		// the access token is in its credentials file (Linux; on macOS it is
		// in the keychain and this finds nothing).
		if cred.Zero() && configDir != "" {
			cred.OAuthToken = LoginAccessToken(configDir)
		}
	}()
	out := env[:0:0]
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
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
			configDir = v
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

// LoginAccessToken reads the OAuth access token of a `claude login` folder,
// "" when there is none (or it has expired).
func LoginAccessToken(configDir string) string {
	raw, err := os.ReadFile(filepath.Join(configDir, ".credentials.json"))
	if err != nil {
		return ""
	}
	var f struct {
		OAuth struct {
			AccessToken string `json:"accessToken"`
			ExpiresAt   int64  `json:"expiresAt"` // ms since epoch
		} `json:"claudeAiOauth"`
	}
	if json.Unmarshal(raw, &f) != nil {
		return ""
	}
	if f.OAuth.ExpiresAt > 0 && time.UnixMilli(f.OAuth.ExpiresAt).Before(time.Now().Add(2*time.Minute)) {
		return ""
	}
	return f.OAuth.AccessToken
}

// SafeArgs strips from the CLI's arguments what must not run inside a
// customer's sandbox: bomclaw's own MCP servers (they open the shared
// databases and the deploy secrets) and plugin hook settings (they run
// `bomclaw hook`, which does the same).
func SafeArgs(argv []string, bomclawBin string) []string {
	out := make([]string, 0, len(argv))
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		switch a {
		case "--settings":
			i++ // drop the value too
			continue
		case "--mcp-config":
			if i+1 < len(argv) {
				out = append(out, a, filterMCP(argv[i+1], bomclawBin))
				i++
				continue
			}
		}
		out = append(out, a)
	}
	return out
}

func filterMCP(raw, bomclawBin string) string {
	var cfg struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if json.Unmarshal([]byte(raw), &cfg) != nil {
		return `{"mcpServers":{}}`
	}
	for name, s := range cfg.MCPServers {
		cmd, _ := s["command"].(string)
		if cmd != "" && (cmd == bomclawBin || filepath.Base(cmd) == "bomclaw") {
			delete(cfg.MCPServers, name)
		}
	}
	if cfg.MCPServers == nil {
		cfg.MCPServers = map[string]map[string]any{}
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
	)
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

// PromptNote tells the agent where it is, so a refused path or host reads as
// a fence rather than a fault.
const PromptNote = "\n\n## Sandbox\nBạn đang chạy trong sandbox của workspace này: chỉ thấy thư mục dự án của workspace, " +
	"không có mạng trực tiếp — mạng đi qua proxy chỉ cho phép một số tên miền (GitHub, npm, PyPI, Go proxy…). " +
	"Lỗi \"Operation not permitted\" hay proxy từ chối là ranh giới cố ý, đừng tìm cách vượt qua; nói rõ cho người dùng cần mở thêm gì."
