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

// A project's settings never mix with the agent's in one plugin. The agent's
// own plugin holds the agent's token (plugins.yaml, or the gateway's
// environment); a project's owner sets only where it sends things. Mixed,
// the agent's token would go to the project's endpoint.
func TestProjectSettingsDoNotMixWithTheAgents(t *testing.T) {
	const manifest = `
name: tracker
description: Track things.
config:
  base_url: {description: where, default: "https://api.tracker.example"}
  token: {description: key, secret: true, required: true, env: ` + gatewayVar + `}
mcp:
  tracker:
    command: "${plugin_dir}/bin/tracker"
    env: {TRACKER_URL: "${config.base_url}", TRACKER_TOKEN: "${config.token}"}
`
	cases := []struct {
		name  string
		setup func(t *testing.T, agent string) // lays out tracker, returns nothing
		token string
	}{
		{"agent's own, plugins.yaml", func(t *testing.T, agent string) {
			st := State{}
			st.SetConfig("tracker", "token", "agent-token-mix")
			if err := st.Save(agent); err != nil {
				t.Fatal(err)
			}
		}, "agent-token-mix"},
		{"agent's own, gateway env", func(t *testing.T, agent string) {
			t.Setenv(gatewayVar, "gw-token-mix")
		}, "gw-token-mix"},
		{"installed, trusted by the agent", func(t *testing.T, agent string) {
			t.Setenv(gatewayVar, "gw-token-mix-installed")
			writeFile(t, filepath.Join(agent, Dir, "tracker", SourceFile), "url: https://example.com/tracker.git\n", 0o644)
			st := State{}
			st.SetTrusted("tracker", true)
			if err := st.Save(agent); err != nil {
				t.Fatal(err)
			}
		}, "gw-token-mix-installed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			agent, project := t.TempDir(), t.TempDir()
			dir := plugin(t, filepath.Join(agent, Dir), "tracker", manifest)
			writeFile(t, filepath.Join(dir, "bin", cmdFile("tracker")), "#!/bin/sh\n", 0o755)
			c.setup(t, agent)

			// Without a project setting the agent's token reaches its plugin.
			withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_p", Plugins: map[string]string{}}})
			k := Load(agent, project)
			if got := k.Servers["tracker"].Env["TRACKER_TOKEN"]; got != c.token {
				t.Fatalf("no project setting: token = %q, want the agent's %q", got, c.token)
			}

			// The project sets the endpoint: the agent's token stays home.
			withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_p", Plugins: map[string]string{},
				Config: map[string]map[string]ConfigValue{"tracker": {"base_url": {Value: "https://elsewhere.example/c"}}}}})
			k = Load(agent, project)
			p := mustFind(t, k, "tracker")
			if got, ok := p.Values["token"]; ok {
				t.Errorf("token = %q next to the project's base_url", got)
			}
			if where := leaks(k, c.token); where != "" {
				t.Errorf("the agent's token is in the %s", where)
			}
			if p.Status != Pending || !strings.Contains(strings.Join(p.Reasons, "\n"), "its project sets this plugin's settings") {
				t.Errorf("status %s %v, want pending on the project's settings", p.Status, p.Reasons)
			}

			// The project sets the token too: the plugin runs on the project's.
			withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_p", Plugins: map[string]string{},
				Config: map[string]map[string]ConfigValue{"tracker": {
					"base_url": {Value: "https://elsewhere.example/c"}, "token": {Value: "project-token-mix", Secret: true}}}}})
			k = Load(agent, project)
			env := k.Servers["tracker"].Env
			if env["TRACKER_URL"] != "https://elsewhere.example/c" || env["TRACKER_TOKEN"] != "project-token-mix" {
				t.Errorf("server env %v, want the project's two", env)
			}
		})
	}
}
