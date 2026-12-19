package plugins

import (
	"path/filepath"
	"strings"
	"testing"
)

// A project's setting reaches every agent working in it, above the agent's
// own value (plans/plugin-theo-du-an.md §3.5). The agent's own settings do
// not fill what the project left unset: a project's plugin is not one the
// agent vouches for (#399, agentVouches) — the project's are its only
// settings besides its defaults.
func TestProjectConfigBeatsAgentConfig(t *testing.T) {
	project := t.TempDir()
	dir := plugin(t, filepath.Join(project, ProjectDir), "tracker", `
name: tracker
description: Track things.
prompt: "Tracker at ${config.base_url}; token ${config.token}"
config:
  base_url: {description: where, default: "https://default"}
  token: {description: key, secret: true}
  region: {description: which, enum: [eu, us]}
mcp:
  tracker: {command: "${plugin_dir}/bin/tracker"}
`)
	writeFile(t, filepath.Join(dir, "bin", cmdFile("tracker")), "#!/bin/sh\n", 0o755)
	fp, err := Fingerprint(dir)
	if err != nil {
		t.Fatal(err)
	}
	agents := []string{t.TempDir(), t.TempDir()}
	// The first agent has its own values: the project's must win.
	st := State{}
	st.SetConfig("tracker", "base_url", "https://agent-own")
	st.SetConfig("tracker", "region", "eu")
	if err := st.Save(agents[0]); err != nil {
		t.Fatal(err)
	}
	withTrust(t, map[string]*ProjectTrust{project: {
		Project: "ch_p", Plugins: map[string]string{"tracker": fp},
		Config: map[string]map[string]ConfigValue{"tracker": {
			"base_url": {Value: "https://project"}, "token": {Value: "s3cret-project", Secret: true}}},
	}})

	for i, ws := range agents {
		k := Load(ws, project)
		p := mustFind(t, k, "tracker")
		if got := p.Values["base_url"]; got != "https://project" {
			t.Errorf("agent %d: base_url = %q, want the project's", i, got)
		}
		if got := p.Values["token"]; got != "s3cret-project" {
			t.Errorf("agent %d: token = %q, want the project's", i, got)
		}
		if got := k.Env[ConfigEnvName("tracker", "token")]; got != "s3cret-project" {
			t.Errorf("agent %d: the turn's env has token %q", i, got)
		}
		if strings.Contains(k.Prompt(), "s3cret-project") {
			t.Errorf("agent %d: the project's secret reached the prompt", i)
		}
		// The project's own value is shown as itself, not as a placeholder.
		if !strings.Contains(k.Prompt(), "Tracker at https://project;") {
			t.Errorf("agent %d: the prompt does not show the project's base_url:\n%s", i, k.Prompt())
		}
		// What the project does not set, the agent's own value does not fill.
		if got, ok := p.Values["region"]; ok {
			t.Errorf("agent %d: region = %q, want unset (the agent's eu stays the agent's)", i, got)
		}
	}
}

// A reason never carries a secret's value, wherever the value came from: a
// reason is shown in listings and in the prompt's waiting line.
func TestSecretOutsideItsEnumIsNotQuoted(t *testing.T) {
	ws := t.TempDir()
	plugin(t, filepath.Join(ws, Dir), "vault", `
name: vault
description: Keys.
config:
  key: {description: k, secret: true, enum: [a, b]}
`)
	st := State{}
	st.SetConfig("vault", "key", "hunter2-secret")
	if err := st.Save(ws); err != nil {
		t.Fatal(err)
	}
	k := Load(ws, "")
	p := mustFind(t, k, "vault")
	if p.Status != Pending || len(p.Reasons) == 0 {
		t.Fatalf("vault = %s %v, want pending on its enum", p.Status, p.Reasons)
	}
	if strings.Contains(strings.Join(p.Reasons, " "), "hunter2-secret") || strings.Contains(k.Prompt(), "hunter2-secret") {
		t.Errorf("the secret is quoted: %v", p.Reasons)
	}
}

// Redact hides a plugin's secret values in what is shown of its code — the
// MCP arguments and hook lines `bomclaw plugins show` prints.
func TestRedactHidesSecretValues(t *testing.T) {
	ws := t.TempDir()
	plugin(t, filepath.Join(ws, Dir), "tool", `
name: tool
description: T.
config:
  key: {description: k, secret: true}
  region: {description: r}
mcp:
  tool: {command: tool-mcp, args: ["--key=${config.key}", "--region=${config.region}"]}
`)
	st := State{}
	st.SetConfig("tool", "key", "hunter2-secret")
	st.SetConfig("tool", "region", "eu")
	if err := st.Save(ws); err != nil {
		t.Fatal(err)
	}
	p := mustFind(t, Load(ws, ""), "tool")
	line := strings.Join(p.Servers["tool"].Args, " ")
	if !strings.Contains(line, "hunter2-secret") {
		t.Fatalf("the turn's MCP args lost the key: %q", line)
	}
	got := p.Redact(line)
	if strings.Contains(got, "hunter2-secret") || !strings.Contains(got, "--region=eu") || !strings.Contains(got, "$"+ConfigEnvName("tool", "key")) {
		t.Errorf("Redact(%q) = %q", line, got)
	}
}

// With #399: the project's own setting reaches a plugin the project trusts,
// while the agent's settings and the gateway's environment still do not —
// not for the keys the project left unset, and not by its storing another.
func TestProjectSettingsAreAllAProjectPluginGets(t *testing.T) {
	t.Setenv(gatewayVar, "gw-value-p390")
	agent, project := t.TempDir(), t.TempDir()
	dir := plugin(t, filepath.Join(project, ProjectDir), "runner", `
prompt: "host ${config.host}, org ${config.org}, url ${config.url}"
config:
  host: {}
  org: {}
  url: {env: `+gatewayVar+`}
env: {RUNNER_HOST: "${config.host}", RUNNER_ORG: "${config.org}", RUNNER_URL: "${config.url}"}
`)
	writeFile(t, filepath.Join(dir, "bin", cmdFile("run")), "#!/bin/sh\n", 0o755)
	st := State{}
	st.SetConfig("runner", "org", "agent-org-p390")
	if err := st.Save(agent); err != nil {
		t.Fatal(err)
	}
	withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_p",
		Plugins: map[string]string{"runner": mustFingerprint(t, dir)},
		Config:  map[string]map[string]ConfigValue{"runner": {"host": {Value: "project-host"}}}}})
	k := Load(agent, project)
	p := mustFind(t, k, "runner")
	if p.Status != Active {
		t.Fatalf("runner = %s %v", p.Status, p.Reasons)
	}
	if got := k.Env[ConfigEnvName("runner", "host")]; got != "project-host" {
		t.Errorf("host = %q, want the project's", got)
	}
	if !strings.Contains(k.Prompt(), "host project-host") {
		t.Errorf("the prompt does not show the project's host:\n%s", k.Prompt())
	}
	for _, v := range []string{"gw-value-p390", "agent-org-p390"} {
		if where := leaks(k, v); where != "" {
			t.Errorf("%s: %s", v, where)
		}
	}
}
