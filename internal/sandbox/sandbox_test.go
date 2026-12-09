package sandbox

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/egress"
)

func TestTakeCredentialStripsEverySecret(t *testing.T) {
	cred, env := TakeCredential([]string{"PATH=/usr/bin", "ANTHROPIC_API_KEY=sk-ant-api03-k", "CLAUDE_CONFIG_DIR=/x", "HOME=/h"})
	if cred.APIKey != "sk-ant-api03-k" || cred.OAuthToken != "" {
		t.Fatalf("cred %+v", cred)
	}
	if strings.Contains(strings.Join(env, " "), "sk-ant") || strings.Contains(strings.Join(env, " "), "CLAUDE_CONFIG_DIR") {
		t.Fatalf("env still carries a credential: %v", env)
	}
	cred, _ = TakeCredential([]string{"ANTHROPIC_API_KEY=sk-ant-oat01-sub"})
	if cred.OAuthToken != "sk-ant-oat01-sub" || cred.APIKey != "" {
		t.Fatalf("an oat token in ANTHROPIC_API_KEY: %+v", cred)
	}
	cred, _ = TakeCredential([]string{"ANTHROPIC_API_KEY=sk-ant-api03-k", "CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-t"})
	if cred.OAuthToken != "sk-ant-oat01-t" || cred.APIKey != "" {
		t.Fatalf("oauth must win: %+v", cred)
	}
}

func TestGatewayArgsMoveBomclawServersOntoTheGateway(t *testing.T) {
	mcp := `{"mcpServers":{"publish":{"command":"/opt/bomclaw/bomclaw","args":["mcp"]},` +
		`"business":{"command":"/opt/bomclaw/bomclaw","args":["mcp","bop"]},"forge":{"command":"/p/forge-mcp"}}}`
	got := GatewayArgs([]string{"-p", "--mcp-config", mcp, "--settings", `{"hooks":{}}`, "--model", "m"},
		"/opt/bomclaw/bomclaw", "http://127.0.0.1:8080", "turn-abc")
	joined := strings.Join(got, " ")
	for _, want := range []string{`"url":"http://127.0.0.1:8080/mcp/publish"`, `"url":"http://127.0.0.1:8080/mcp/business"`,
		`"Authorization":"Bearer turn-abc"`, `"type":"http"`, "forge-mcp", "--model m"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %s in %s", want, joined)
		}
	}
	if strings.Contains(joined, "--settings") || strings.Contains(joined, "hooks") || strings.Contains(joined, `"command":"/opt/bomclaw/bomclaw"`) {
		t.Fatalf("a stdio bomclaw server or hooks survived: %s", joined)
	}
}

func TestDirsRefuseOddWorkspaceIDs(t *testing.T) {
	m := &Manager{cfg: Config{Root: t.TempDir()}}
	for _, bad := range []string{"../x", "a/b", "", strings.Repeat("x", 70)} {
		if _, _, err := m.Dirs(bad); err == nil {
			t.Errorf("Dirs(%q) accepted", bad)
		}
	}
	p, h, err := m.Dirs("w_acme")
	if err != nil || !strings.HasSuffix(p, filepath.Join("w_acme", "projects")) || !strings.HasSuffix(h, filepath.Join("w_acme", "home")) {
		t.Fatalf("dirs %s %s %v", p, h, err)
	}
}

func TestProxyEnvPointsAtTheProxyOnly(t *testing.T) {
	env := proxyEnv([]string{"HTTPS_PROXY=http://old", "PATH=/bin"}, "127.0.0.1:9", "turn-x")
	j := strings.Join(env, "\n")
	for _, want := range []string{"ANTHROPIC_BASE_URL=http://127.0.0.1:9/anthropic", "ANTHROPIC_API_KEY=turn-x",
		"HTTPS_PROXY=http://turn:turn-x@127.0.0.1:9", "PATH=/bin"} {
		if !strings.Contains(j, want) {
			t.Errorf("missing %s in\n%s", want, j)
		}
	}
	if strings.Contains(j, "http://old") {
		t.Error("an old proxy survived")
	}
}

// A vendor's key leaves the environment for the proxy, and the turn is
// pointed at the proxy with its token in the key's place.
func TestVendorKeysStayWithTheProxy(t *testing.T) {
	cred, env := TakeCredential([]string{"PATH=/bin", "DEEPSEEK_API_KEY=sk-real", "OPENAI_API_KEY=sk-proj-real", "MOONSHOT_API_KEY="})
	if cred.Vendors["deepseek"] != "sk-real" || cred.Vendors["openai"] != "sk-proj-real" || len(cred.Vendors) != 2 {
		t.Fatalf("vendors %v", cred.Vendors)
	}
	for _, kv := range env {
		if strings.Contains(kv, "sk-real") || strings.Contains(kv, "sk-proj-real") || strings.HasPrefix(kv, "MOONSHOT_API_KEY") {
			t.Fatalf("a key stayed in the turn: %s", kv)
		}
	}
	out := strings.Join(vendorEnv(env, "127.0.0.1:9", "turn-x", []string{"deepseek", "openai"}), " ")
	for _, want := range []string{"DEEPSEEK_API_KEY=turn-x", "DEEPSEEK_BASE_URL=http://127.0.0.1:9/v/deepseek",
		"OPENAI_API_KEY=turn-x", "OPENAI_BASE_URL=http://127.0.0.1:9/v/openai"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
}

// A turn takes its workspace's mode and lists; a build keeps the registries
// whatever the mode; no policy, or a policy that cannot be read, leaves the
// allowlist.
func TestPolicyFollowsTheWorkspace(t *testing.T) {
	nets := map[string]egress.Network{
		"w-open": {Mode: egress.ModeOpen, Deny: []string{"bad.example"}},
		"w-list": {Mode: egress.ModeAllowlist, Allow: []string{"tinhte.vn"}},
		"w-off":  {Mode: egress.ModeOff},
	}
	m := &Manager{cfg: Config{Allow: []string{"op.example"}, Network: func(ws string) (egress.Network, error) {
		if n, ok := nets[ws]; ok {
			return n, nil
		}
		return egress.Network{}, errors.New("db down")
	}}}
	sc := func(ws string) egress.Scope { return egress.Scope{Workspace: ws} }

	if p := m.policy(sc("w-open"), egress.Credential{}, false); p.Mode != egress.ModeOpen || len(p.Deny) != 1 {
		t.Errorf("open: %+v", p)
	}
	p := m.policy(sc("w-list"), egress.Credential{}, false)
	if p.Mode != egress.ModeAllowlist || !egress.Allowed(p.Allow, "tinhte.vn") || !egress.Allowed(p.Allow, "op.example") || !egress.Allowed(p.Allow, "registry.npmjs.org") {
		t.Errorf("allowlist: %+v", p)
	}
	if p := m.policy(sc("w-off"), egress.Credential{}, false); p.Mode != egress.ModeOff {
		t.Errorf("off: %+v", p)
	}
	if p := m.policy(sc("w-off"), egress.Credential{}, true); p.Mode != egress.ModeAllowlist || !egress.Allowed(p.Allow, "registry.npmjs.org") {
		t.Errorf("a build with the internet off: %+v", p)
	}
	if p := m.policy(sc("w-broken"), egress.Credential{}, false); p.Mode != egress.ModeAllowlist || egress.Allowed(p.Allow, "tinhte.vn") {
		t.Errorf("unreadable policy: %+v", p)
	}
	if p := (&Manager{}).policy(sc("w-open"), egress.Credential{}, false); p.Mode != egress.ModeAllowlist {
		t.Errorf("no Network hook: %+v", p)
	}
}

// The agent is told the policy its proxy enforces, and who can change it.
func TestPromptNoteFollowsThePolicy(t *testing.T) {
	nets := map[string]egress.Network{
		"w-open": {Mode: egress.ModeOpen, Deny: []string{"bad.example"}},
		"w-list": {Mode: egress.ModeAllowlist, Allow: []string{"tinhte.vn"}},
		"w-off":  {Mode: egress.ModeOff},
	}
	m := &Manager{cfg: Config{Network: func(ws string) (egress.Network, error) { return nets[ws], nil }}}
	for ws, want := range map[string][]string{
		"w-open": {"MỞ Internet", "bad.example"},
		"w-list": {"chỉ cho phép", "tinhte.vn", "github.com"},
		"w-off":  {"TẮT Internet"},
	} {
		note := m.PromptNote(ws)
		for _, w := range append(want, "/app/admin/network", "cổng khác 80/443") {
			if !strings.Contains(note, w) {
				t.Errorf("%s: %q missing from %q", ws, w, note)
			}
		}
	}
}
