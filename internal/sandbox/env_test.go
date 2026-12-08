package sandbox

import (
	"slices"
	"strings"
	"testing"
)

// The gateway's .env goes into its own environment (TELEGRAM_TOKEN, the
// shared databases' paths); none of it may reach a customer's turn
// (docs/design/byo-agents.md, H1).
func TestScrubInheritedKeepsOnlyTheAllowlist(t *testing.T) {
	host := []string{
		"PATH=/usr/bin", "LANG=vi_VN.UTF-8", "LC_ALL=C", "TELEGRAM_TOKEN=123:abc",
		"BOMCLAW_COORD_DB=/Users/op/.goterm-shared/data/coord.db", "BOMCLAW_OWNER_CHAT_ID=42",
		"GITHUB_TOKEN=ghp_x", "AWS_SECRET_ACCESS_KEY=y", "BOMCLAW_AGENT_ID=bomclaw",
		"CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1", "DISABLE_AUTH_TOKEN_REFRESH=z",
		"BOMCLAW_TASK_ID=t_gateway",
	}
	// What the turn set itself: a session's task id (differs from the
	// gateway's), a plugin's variable the gateway does not have.
	env := append(slices.Clone(host), "BOMCLAW_TASK_ID=t_1", "PLUGIN_MODE=fast")
	got := map[string]bool{}
	for _, kv := range scrubInherited(env, host) {
		got[kv] = true
	}
	for _, keep := range []string{"PATH=/usr/bin", "LANG=vi_VN.UTF-8", "LC_ALL=C", "BOMCLAW_AGENT_ID=bomclaw",
		"CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1", "BOMCLAW_TASK_ID=t_1", "PLUGIN_MODE=fast"} {
		if !got[keep] {
			t.Errorf("dropped %s", keep)
		}
	}
	for kv := range got {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "TELEGRAM_TOKEN", "BOMCLAW_COORD_DB", "BOMCLAW_OWNER_CHAT_ID", "GITHUB_TOKEN", "AWS_SECRET_ACCESS_KEY", "DISABLE_AUTH_TOKEN_REFRESH":
			t.Errorf("kept the gateway's %s", kv)
		}
		if kv == "BOMCLAW_TASK_ID=t_gateway" {
			t.Errorf("kept the gateway's own task id")
		}
	}
}

// A codex account's credential, set by credentials.ApplyEnv for the turn, is
// taken out before the sandbox like a claude one.
func TestTakeCredentialDropsCodexIdentity(t *testing.T) {
	_, env := TakeCredential([]string{"PATH=/usr/bin", "CODEX_ACCESS_TOKEN=eyJ.real", "CODEX_API_KEY=sk-real", "CODEX_HOME=/Users/op/.codex-acct"})
	for _, kv := range env {
		if strings.HasPrefix(kv, "CODEX_") {
			t.Errorf("kept %s", kv)
		}
	}
	if len(env) != 1 {
		t.Errorf("env %v", env)
	}
}
