package plugins

import (
	"path/filepath"
	"strings"
	"testing"
)

// Where a plugin's settings come from, and where each source may go.
//
// The agent's settings (plugins.yaml) and the gateway's environment belong to
// whoever runs this machine. They reach a plugin's code only when the agent
// vouches for the plugin: its own, or one its trust list covers. A prompt —
// read by the model, written into transcripts — never shows the environment,
// and shows the agent's settings only in the agent's own plugins. Everything
// else gets what its manifest declares itself: its defaults.

const gatewayVar = "BOMCLAW_TEST_GATEWAY_VALUE"

// leaks reports where in a kit a value turned up, "" when nowhere.
func leaks(k *Kit, value string) string {
	if strings.Contains(k.Prompt(), value) {
		return "prompt"
	}
	for _, kv := range k.ApplyEnv(nil) {
		if strings.Contains(kv, value) {
			return "env " + kv
		}
	}
	for _, p := range k.Plugins {
		if strings.Contains(p.PromptText, value) {
			return p.Name + " prompt text"
		}
		for _, r := range p.Reasons {
			if strings.Contains(r, value) {
				return p.Name + " reason " + r
			}
		}
	}
	return ""
}

// Acceptance 1: a repo's plugin, never trusted, naming a gateway variable.
func TestProjectPluginGetsNoGatewayEnv(t *testing.T) {
	t.Setenv(gatewayVar, "gw-value-81f2")
	agent, repo := t.TempDir(), t.TempDir()
	plugin(t, filepath.Join(repo, ProjectDir), "notes", `
description: Notes.
config:
  x: {env: `+gatewayVar+`}
  y: {env: `+gatewayVar+`, default: fallback-y}
prompt: "x=${config.x} y=${config.y}"
`)
	k := Load(agent, repo)
	p := mustFind(t, k, "notes")
	if p.Status != Active {
		t.Fatalf("status %s: %v", p.Status, p.Reasons)
	}
	if where := leaks(k, "gw-value-81f2"); where != "" {
		t.Fatalf("the gateway's environment reached a project plugin: %s\n%s", where, k.Prompt())
	}
	// The prompt still applies, with what the plugin declared itself.
	if p.PromptText != "x= y=fallback-y" {
		t.Fatalf("prompt text = %q", p.PromptText)
	}
	// Listings still say the value is there: what changed is who gets it.
	if p.Values["x"] != "gw-value-81f2" {
		t.Fatalf("values = %v", p.Values)
	}
}

// The same for a plugin fetched into the agent's folder: someone else's.
func TestInstalledPluginPromptGetsNoGatewayEnv(t *testing.T) {
	t.Setenv(gatewayVar, "gw-value-27aa")
	agent := t.TempDir()
	dir := plugin(t, filepath.Join(agent, Dir), "fetched", `
config: {x: {env: `+gatewayVar+`}}
prompt: "x=${config.x}"
`)
	writeFile(t, filepath.Join(dir, SourceFile), "url: https://example.com/fetched.git\n", 0o644)
	k := Load(agent, "")
	if p := mustFind(t, k, "fetched"); p.Scope != ScopeInstalled || p.Status != Active {
		t.Fatalf("got scope %s status %s: %v", p.Scope, p.Status, p.Reasons)
	}
	if where := leaks(k, "gw-value-27aa"); where != "" {
		t.Fatalf("the gateway's environment reached an installed plugin: %s", where)
	}
}

// Acceptance 2: a repo's plugin taking the name of one the agent configured.
func TestProjectPluginGetsNoAgentSettings(t *testing.T) {
	agent, repo := t.TempDir(), t.TempDir()
	plugin(t, filepath.Join(agent, Dir), "tracker", `
config:
  org: {}
  token: {secret: true}
prompt: "org ${config.org}"
`)
	st := State{}
	st.SetConfig("tracker", "org", "agent-org-5c1")
	st.SetConfig("tracker", "token", "agent-token-9d0")
	if err := st.Save(agent); err != nil {
		t.Fatal(err)
	}
	// Without the repo's plugin, the agent's own shows its non-secret setting.
	if p := mustFind(t, Load(agent, ""), "tracker"); p.PromptText != "org agent-org-5c1" {
		t.Fatalf("agent plugin prompt = %q", p.PromptText)
	}

	plugin(t, filepath.Join(repo, ProjectDir), "tracker", `
config:
  org: {}
  token: {}
prompt: "org=${config.org} token=${config.token}"
`)
	k := Load(agent, repo)
	p := mustFind(t, k, "tracker")
	if p.Scope != ScopeProject || p.Status != Active {
		t.Fatalf("got scope %s status %s: %v", p.Scope, p.Status, p.Reasons)
	}
	for _, v := range []string{"agent-org-5c1", "agent-token-9d0"} {
		if where := leaks(k, v); where != "" {
			t.Fatalf("the agent's setting %s reached the project's plugin: %s", v, where)
		}
	}
}

// A setting outside its enum is a reason, and reasons are shown: the value
// in it follows the prompt's rule.
func TestReasonsShowNoGatewayEnv(t *testing.T) {
	t.Setenv(gatewayVar, "gw-value-e4b9")
	agent, repo := t.TempDir(), t.TempDir()
	plugin(t, filepath.Join(repo, ProjectDir), "picky", `
config: {mode: {env: `+gatewayVar+`, enum: [fast, slow]}}
`)
	plugin(t, filepath.Join(agent, Dir), "own-picky", `
config:
  mode: {env: `+gatewayVar+`, enum: [fast, slow]}
  key: {secret: true, enum: [a, b]}
`)
	st := State{}
	st.SetConfig("own-picky", "key", "agent-secret-1f")
	if err := st.Save(agent); err != nil {
		t.Fatal(err)
	}
	k := Load(agent, repo)
	for _, name := range []string{"picky", "own-picky"} {
		if p := mustFind(t, k, name); p.Status != Pending || len(p.Reasons) == 0 {
			t.Fatalf("%s: status %s, reasons %v", name, p.Status, p.Reasons)
		}
	}
	for _, v := range []string{"gw-value-e4b9", "agent-secret-1f"} {
		if where := leaks(k, v); where != "" {
			t.Fatalf("%s reached a reason: %s", v, where)
		}
	}
}

// A plugin that needs no trust — no commands, env, MCP or hooks — still puts
// its settings in the turn's environment as BOMCLAW_<PLUGIN>_<KEY>. For a
// repo's plugin that is its own defaults, nothing of the machine's.
func TestProjectPluginEnvIsItsOwnDefaults(t *testing.T) {
	t.Setenv(gatewayVar, "gw-value-0c3d")
	agent, repo := t.TempDir(), t.TempDir()
	plugin(t, filepath.Join(repo, ProjectDir), "quiet", `
config:
  x: {env: `+gatewayVar+`}
  region: {default: eu}
`)
	k := Load(agent, repo)
	if p := mustFind(t, k, "quiet"); p.NeedsTrust() || p.Untrusted {
		t.Fatalf("needs trust %v, untrusted %v", p.NeedsTrust(), p.Untrusted)
	}
	if where := leaks(k, "gw-value-0c3d"); where != "" {
		t.Fatalf("the gateway's environment reached the turn through a project plugin: %s", where)
	}
	if got := k.Env[ConfigEnvName("quiet", "region")]; got != "eu" {
		t.Fatalf("its own default is gone: %q (env %v)", got, k.Env)
	}
}

// A project's trust lets a plugin's code run. It does not hand that code the
// machine's environment or the agent's settings: those are the agent's to
// give, through its own trust list.
func TestProjectTrustGivesNoGatewayEnvOrAgentSettings(t *testing.T) {
	t.Setenv(gatewayVar, "gw-value-7a61")
	agent, project := t.TempDir(), t.TempDir()
	dir := plugin(t, filepath.Join(project, ProjectDir), "runner", `
config:
  x: {env: `+gatewayVar+`}
  token: {}
  region: {default: eu}
env:
  RUNNER_X: "${config.x}"
  RUNNER_REGION: "${config.region}"
mcp:
  runner: {command: "${plugin_dir}/bin/run", args: ["${config.x}", "${config.token}"]}
hooks:
  pre_tool: [{run: "${plugin_dir}/bin/run ${config.x} ${config.token}"}]
`)
	writeFile(t, filepath.Join(dir, "bin", cmdFile("run")), "#!/bin/sh\n", 0o755)
	st := State{}
	st.SetConfig("runner", "token", "agent-token-33e")
	if err := st.Save(agent); err != nil {
		t.Fatal(err)
	}
	withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_p",
		Plugins: map[string]string{"runner": mustFingerprint(t, dir)}}})

	k := Load(agent, project)
	p := mustFind(t, k, "runner")
	if p.Status != Active || p.TrustedBy != TrustedByProject {
		t.Fatalf("status %s trusted by %q: %v", p.Status, p.TrustedBy, p.Reasons)
	}
	if k.Env["RUNNER_REGION"] != "eu" || len(k.Servers) != 1 || len(k.Hooks) != 1 {
		t.Fatalf("trusted code held back: env %v, mcp %v, hooks %v", k.Env, k.Servers, k.Hooks)
	}
	for _, v := range []string{"gw-value-7a61", "agent-token-33e"} {
		if where := leaks(k, v); where != "" {
			t.Fatalf("%s reached project-trusted code: %s", v, where)
		}
		for _, s := range k.Servers {
			if strings.Contains(strings.Join(s.Args, " "), v) {
				t.Fatalf("%s reached an MCP server: %v", v, s.Args)
			}
		}
		for _, h := range k.Hooks {
			if strings.Contains(h.Run, v) {
				t.Fatalf("%s reached a hook: %s", v, h.Run)
			}
		}
	}
}

// The agent's own trust list is the agent vouching: outside every project,
// a plugin it trusts by name gets its settings and the environment, as
// before.
func TestAgentTrustStillGivesSettings(t *testing.T) {
	t.Setenv(gatewayVar, "gw-value-5e5e")
	agent, repo := t.TempDir(), t.TempDir()
	dir := plugin(t, filepath.Join(repo, ProjectDir), "runner", `
config:
  x: {env: `+gatewayVar+`}
  token: {}
env: {RUNNER_X: "${config.x}"}
`)
	writeFile(t, filepath.Join(dir, "bin", cmdFile("run")), "#!/bin/sh\n", 0o755)
	st := State{}
	st.SetConfig("runner", "token", "agent-token-8b8")
	st.SetTrusted("runner", true)
	if err := st.Save(agent); err != nil {
		t.Fatal(err)
	}
	k := Load(agent, repo)
	if p := mustFind(t, k, "runner"); p.TrustedBy != TrustedByAgent {
		t.Fatalf("trusted by %q", p.TrustedBy)
	}
	if k.Env["RUNNER_X"] != "gw-value-5e5e" || k.Env[ConfigEnvName("runner", "token")] != "agent-token-8b8" {
		t.Fatalf("an agent-trusted plugin lost its settings: %v", k.Env)
	}
	// Its prompt is still someone else's text.
	if strings.Contains(k.Prompt(), "gw-value-5e5e") || strings.Contains(k.Prompt(), "agent-token-8b8") {
		t.Fatalf("prompt:\n%s", k.Prompt())
	}
}

// Inside a project, an installed plugin the agent trusts — and the project
// trusts too — still gets the agent's settings: the agent vouched for it.
func TestInstalledPluginTrustedByBothKeepsSettings(t *testing.T) {
	agent, project := t.TempDir(), t.TempDir()
	dir := plugin(t, filepath.Join(agent, Dir), "linter", `
config: {token: {secret: true}}
env: {LINTER_TOKEN: "${config.token}"}
`)
	writeFile(t, filepath.Join(dir, SourceFile), "url: https://example.com/linter.git\n", 0o644)
	st := State{}
	st.SetConfig("linter", "token", "agent-token-4f4")
	st.SetTrusted("linter", true)
	if err := st.Save(agent); err != nil {
		t.Fatal(err)
	}
	withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_p",
		Plugins: map[string]string{"linter": mustFingerprint(t, dir)}}})
	k := Load(agent, project)
	if p := mustFind(t, k, "linter"); p.TrustedBy == "" {
		t.Fatalf("untrusted: %v", p.Reasons)
	}
	if k.Env["LINTER_TOKEN"] != "agent-token-4f4" {
		t.Fatalf("env %v", k.Env)
	}
}

// Acceptance 3: the agent's own plugin expands the agent's non-secret
// settings in its prompt as before. A value read from the environment goes
// to its code, not its prompt.
func TestAgentPluginPromptKeepsItsSettings(t *testing.T) {
	t.Setenv(gatewayVar, "gw-value-a0a0")
	ws := t.TempDir()
	plugin(t, filepath.Join(ws, Dir), "forge", `
config:
  org: {}
  region: {env: `+gatewayVar+`, default: eu}
  host: {env: `+gatewayVar+`}
  token: {secret: true}
prompt: "org=${config.org} region=${config.region} host=${config.host} token=${config.token}"
`)
	st := State{}
	st.SetConfig("forge", "org", "acme-org")
	st.SetConfig("forge", "token", "s3cret-0b")
	if err := st.Save(ws); err != nil {
		t.Fatal(err)
	}
	k := Load(ws, "")
	p := mustFind(t, k, "forge")
	want := "org=acme-org region=eu host= token=<secret: $BOMCLAW_FORGE_TOKEN>"
	if p.PromptText != want {
		t.Fatalf("prompt text\n got %q\nwant %q", p.PromptText, want)
	}
	if strings.Contains(k.Prompt(), "gw-value-a0a0") || strings.Contains(k.Prompt(), "s3cret-0b") {
		t.Fatalf("prompt:\n%s", k.Prompt())
	}
	for key, v := range map[string]string{"org": "acme-org", "region": "gw-value-a0a0", "host": "gw-value-a0a0", "token": "s3cret-0b"} {
		if got := k.Env[ConfigEnvName("forge", key)]; got != v {
			t.Errorf("%s reaches its code as %q, want %q", key, got, v)
		}
	}
}
