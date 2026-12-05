package sandbox

import (
	"path/filepath"
	"strings"
	"testing"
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

func TestSafeArgsDropsBomclawServersAndHooks(t *testing.T) {
	mcp := `{"mcpServers":{"publish":{"command":"/opt/bomclaw/bomclaw","args":["mcp"]},"forge":{"command":"/p/forge-mcp"}}}`
	got := SafeArgs([]string{"-p", "--mcp-config", mcp, "--settings", `{"hooks":{}}`, "--model", "m"}, "/opt/bomclaw/bomclaw")
	joined := strings.Join(got, " ")
	if strings.Contains(joined, "publish") || !strings.Contains(joined, "forge") || strings.Contains(joined, "--settings") ||
		strings.Contains(joined, "hooks") || !strings.Contains(joined, "--model m") {
		t.Fatalf("safe args %v", got)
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
