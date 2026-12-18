package plugins

import (
	"path/filepath"
	"strings"
	"testing"
)

// A project's setting reaches every agent working in it, above the agent's
// own value; outside the project, the agent's own value is what it gets
// (plans/plugin-theo-du-an.md §3.5).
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
	}
	// What the project does not set, the agent's own value still fills.
	if got := mustFind(t, Load(agents[0], project), "tracker").Values["region"]; got != "eu" {
		t.Errorf("region = %q, want the agent's own eu", got)
	}
	// A project plugin with no project value falls back to the default.
	if got := mustFind(t, Load(agents[1], project), "tracker").Values["region"]; got != "" {
		t.Errorf("region = %q for an agent that never set it", got)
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
