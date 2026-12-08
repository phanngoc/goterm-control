package sandbox

import "strings"

// What a sandboxed CLI inherits from the gateway's own environment.
//
// The environment a turn's CLI is given is built the way it is for the host:
// the gateway's whole environment, plus what the turn adds. Until 2026-12 the
// sandbox then removed the model credentials it knew by name and kept the
// rest — and the rest held what bomclaw loads from its .env and sets for
// itself: TELEGRAM_TOKEN (the bot), BOMCLAW_COORD_DB, BOMCLAW_OWNER_CHAT_ID,
// and whatever an operator adds there next (docs/design/byo-agents.md, H1).
// A list of what to remove is never finished; a list of what to keep is.
//
// So a variable the turn inherited unchanged from the gateway is dropped
// unless it is named below. What the turn itself set — the plugin kit's
// variables, the session's BOMCLAW_TASK_ID, the CLI's own switches — differs
// from the gateway's environment and is kept: each of those was put there on
// purpose for this turn.

// inheritAllow are the gateway's variables a sandboxed CLI may see: where
// tools are, the locale, the terminal. None carries a secret.
var inheritAllow = map[string]bool{
	"PATH": true, "USER": true, "LOGNAME": true, "SHELL": true,
	"LANG": true, "LANGUAGE": true, "TERM": true, "COLORTERM": true, "TZ": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true, "NODE_EXTRA_CA_CERTS": true,
	// Toolchains on the PATH, which the sandbox mounts read-only.
	"GOROOT": true, "GOPATH": true, "GOTOOLCHAIN": true, "NVM_DIR": true, "NVM_BIN": true,
	"PYENV_ROOT": true, "CARGO_HOME": true, "RUSTUP_HOME": true, "JAVA_HOME": true,
	"BUN_INSTALL": true, "PNPM_HOME": true, "VOLTA_HOME": true, "DENO_INSTALL": true,
	"HOMEBREW_PREFIX": true, "HOMEBREW_CELLAR": true, "HOMEBREW_REPOSITORY": true,
	// Which agent this is and where workspaces live: names, not secrets.
	"BOMCLAW_AGENT_ID": true, "BOMCLAW_WORKSPACES_ROOT": true,
}

// inheritPrefixes are families of harmless switches: the locale, and the
// CLIs' own behaviour flags (CLAUDE_CODE_DISABLE_BACKGROUND_TASKS set for the
// whole gateway must still reach a sandboxed turn).
var inheritPrefixes = []string{"LC_", "CLAUDE_CODE_DISABLE_", "DISABLE_"}

// secretish names a variable that is never inherited, whatever list it
// matches: a switch family must not become a way in for a key.
func secretish(k string) bool {
	u := strings.ToUpper(k)
	for _, w := range []string{"TOKEN", "SECRET", "KEY", "PASSWORD", "PASSWD", "CREDENTIAL", "AUTH", "COOKIE", "SESSION"} {
		if strings.Contains(u, w) {
			return true
		}
	}
	return false
}

func inheritable(k string) bool {
	if secretish(k) {
		return false
	}
	if inheritAllow[k] {
		return true
	}
	for _, p := range inheritPrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// scrubInherited drops from env every variable that came unchanged from
// host (the gateway's own environment) and is not inheritable. A variable
// whose value differs from the host's was set for this turn and stays.
func scrubInherited(env, host []string) []string {
	hostVal := make(map[string]string, len(host))
	for _, kv := range host {
		k, v, _ := strings.Cut(kv, "=")
		hostVal[k] = v
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if hv, inherited := hostVal[k]; inherited && hv == v && !inheritable(k) {
			continue
		}
		out = append(out, kv)
	}
	return out
}
