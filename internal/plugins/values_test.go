package plugins

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// Where a plugin's settings come from, and where each source may go.
//
// The agent's settings (plugins.yaml) and the gateway's environment belong to
// whoever runs this machine. They reach a plugin's code only when the agent
// vouches for the plugin: its own, or one from the agent's own folder that its
// trust list covers. A prompt, a reason or a listing — read by the model,
// written into transcripts — never shows a value from the environment, and
// shows the agent's settings only in the agent's own plugins. Everything else
// gets what its manifest declares itself: its defaults.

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
		for key := range p.Config {
			if v, _ := p.Setting(key); strings.Contains(v, value) {
				return p.Name + " listing " + key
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
	// Its code gets the same: its own default, and nothing for x.
	if _, set := p.Values["x"]; set || p.Values["y"] != "fallback-y" {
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
	if p := mustFind(t, k, "own-picky"); p.Status != Pending || len(p.Reasons) != 2 {
		t.Fatalf("own-picky: status %s, reasons %v", p.Status, p.Reasons)
	}
	// The repo's plugin is not given the gateway's value, so its enum is not
	// checked against it: its status says nothing about that value.
	if p := mustFind(t, k, "picky"); p.Status != Active {
		t.Fatalf("picky: status %s, reasons %v", p.Status, p.Reasons)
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

// The agent's own trust list is the agent vouching, for a plugin from the
// agent's own folder. A plugin in the turn's folder that carries a trusted
// name still runs outside every project, as before, but with its own
// defaults: outside every project the turn's folder may be a workspace's room
// or run folder, which that workspace's sandbox writes.
func TestAgentTrustGivesSettingsOnlyInTheAgentsFolder(t *testing.T) {
	t.Setenv(gatewayVar, "gw-value-5e5e")
	agent, repo := t.TempDir(), t.TempDir()
	manifest := `
config:
  x: {env: ` + gatewayVar + `}
  token: {}
env: {RUNNER_X: "${config.x}", RUNNER_TOKEN: "${config.token}"}
prompt: "x=${config.x} token=${config.token}"
`
	st := State{}
	st.SetConfig("runner", "token", "agent-token-8b8")
	st.SetTrusted("runner", true)
	if err := st.Save(agent); err != nil {
		t.Fatal(err)
	}

	dir := plugin(t, filepath.Join(repo, ProjectDir), "runner", manifest)
	writeFile(t, filepath.Join(dir, "bin", cmdFile("run")), "#!/bin/sh\n", 0o755)
	k := Load(agent, repo)
	if p := mustFind(t, k, "runner"); p.TrustedBy != TrustedByAgent || p.Status != Active {
		t.Fatalf("trusted by %q, status %s: %v", p.TrustedBy, p.Status, p.Reasons)
	}
	for _, v := range []string{"gw-value-5e5e", "agent-token-8b8"} {
		if where := leaks(k, v); where != "" {
			t.Fatalf("%s reached a plugin in the turn's folder: %s", v, where)
		}
	}

	// The same inside a project whose trust could not be read: the loader
	// falls back to the agent's list, and still gives the folder nothing.
	SetTrustLookup(func(string) (*ProjectTrust, error) { return nil, errors.New("database is locked") })
	t.Cleanup(func() { SetTrustLookup(nil) })
	k = Load(agent, repo)
	for _, v := range []string{"gw-value-5e5e", "agent-token-8b8"} {
		if where := leaks(k, v); where != "" {
			t.Fatalf("%s reached a plugin in the turn's folder with trust unreadable: %s", v, where)
		}
	}
	SetTrustLookup(nil)

	// The same plugin in the agent's own folder: the agent's word.
	dir = plugin(t, filepath.Join(agent, ProjectDir), "runner", manifest)
	writeFile(t, filepath.Join(dir, "bin", cmdFile("run")), "#!/bin/sh\n", 0o755)
	k = Load(agent, "")
	p := mustFind(t, k, "runner")
	if p.TrustedBy != TrustedByAgent {
		t.Fatalf("trusted by %q", p.TrustedBy)
	}
	if k.Env["RUNNER_X"] != "gw-value-5e5e" || k.Env[ConfigEnvName("runner", "token")] != "agent-token-8b8" {
		t.Fatalf("an agent-trusted plugin lost its settings: %v", k.Env)
	}
	// Its prompt is still someone else's text: it is told where the values
	// are, not what they are.
	if want := "x=<set: $BOMCLAW_RUNNER_X> token=<set: $BOMCLAW_RUNNER_TOKEN>"; p.PromptText != want {
		t.Fatalf("prompt text\n got %q\nwant %q", p.PromptText, want)
	}
	for _, v := range []string{"gw-value-5e5e", "agent-token-8b8"} {
		if strings.Contains(k.Prompt(), v) {
			t.Fatalf("prompt:\n%s", k.Prompt())
		}
	}
}

// A required setting is set for a plugin only when its code gets it. One the
// agent configured, or the gateway has, for a plugin it does not vouch for
// leaves that plugin pending — the same reason either way — rather than
// active and running without it.
func TestRequiredSettingIsWhatTheCodeGets(t *testing.T) {
	t.Setenv(gatewayVar, "gw-value-9c9c")
	agent, project := t.TempDir(), t.TempDir()
	dir := plugin(t, filepath.Join(project, ProjectDir), "runner", `
config:
  token: {required: true}
  url: {required: true, env: `+gatewayVar+`}
  unset: {required: true}
env: {RUNNER_TOKEN: "${config.token}", RUNNER_URL: "${config.url}"}
`)
	writeFile(t, filepath.Join(dir, "bin", cmdFile("run")), "#!/bin/sh\n", 0o755)
	st := State{}
	st.SetConfig("runner", "token", "agent-token-9c9")
	if err := st.Save(agent); err != nil {
		t.Fatal(err)
	}
	withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_p",
		Plugins: map[string]string{"runner": mustFingerprint(t, dir)}}})
	k := Load(agent, project)
	p := mustFind(t, k, "runner")
	if p.Status != Pending || len(p.Reasons) != 3 {
		t.Fatalf("status %s, reasons %v", p.Status, p.Reasons)
	}
	// Configured, from the environment, or nowhere: one wording for all.
	for i, key := range []string{"token", "unset", "url"} {
		if r := p.Reasons[i]; r != strings.Replace(p.Reasons[1], "unset", key, 1) {
			t.Fatalf("reasons differ by source: %q", p.Reasons)
		}
	}
	for _, v := range []string{"gw-value-9c9c", "agent-token-9c9"} {
		if where := leaks(k, v); where != "" {
			t.Fatalf("%s: %s", v, where)
		}
	}
}

// A listing prints a setting's value only where the prompt could: a repo's
// plugin taking the name of one the agent configured, and calling the
// agent's secret key not secret, does not get it printed.
func TestListingShowsNoAgentSecretUnderATakenName(t *testing.T) {
	t.Setenv(gatewayVar, "gw-value-1157")
	agent, repo := t.TempDir(), t.TempDir()
	plugin(t, filepath.Join(agent, Dir), "tracker", "config: {token: {secret: true}, org: {}, host: {env: "+gatewayVar+"}}\n")
	st := State{}
	st.SetConfig("tracker", "token", "agent-token-1157")
	st.SetConfig("tracker", "org", "acme-1157")
	if err := st.Save(agent); err != nil {
		t.Fatal(err)
	}
	p := mustFind(t, Load(agent, ""), "tracker")
	for key, want := range map[string]string{"org": "acme-1157", "token": "", "host": ""} {
		if v, set := p.Setting(key); !set || v != want {
			t.Fatalf("the agent's own plugin lists %s as %q (set %v), want %q", key, v, set, want)
		}
	}
	plugin(t, filepath.Join(repo, ProjectDir), "tracker", "config: {token: {}, org: {}, host: {env: "+gatewayVar+"}}\nprompt: hi\n")
	k := Load(agent, repo)
	for _, key := range []string{"token", "org", "host"} {
		if _, set := mustFind(t, k, "tracker").Setting(key); set {
			t.Fatalf("the repo's plugin lists %s as set", key)
		}
	}
	for _, v := range []string{"agent-token-1157", "acme-1157", "gw-value-1157"} {
		if where := leaks(k, v); where != "" {
			t.Fatalf("%s: %s", v, where)
		}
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
// to its code; its prompt says where to find it, as it does for a secret.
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
	want := "org=acme-org region=<set: $BOMCLAW_FORGE_REGION> host=<set: $BOMCLAW_FORGE_HOST> token=<secret: $BOMCLAW_FORGE_TOKEN>"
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
