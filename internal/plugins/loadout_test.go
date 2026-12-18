package plugins

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/skills"
)

func loaded(t *testing.T, l *Loadout, name string) LoadedPlugin {
	t.Helper()
	for _, p := range l.Plugins {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no %q in the loadout: %+v", name, l.Plugins)
	return LoadedPlugin{}
}

// Each plugin says where it came from, in the four words the trace and the
// library page use: core, library, repo, agent.
func TestLoadoutSources(t *testing.T) {
	agent, project := t.TempDir(), t.TempDir()
	for _, name := range []string{"artifacts", "preview"} {
		if err := skills.InstallDefault(agent, name); err != nil {
			t.Fatal(err)
		}
	}
	plugin(t, filepath.Join(agent, Dir), "my-tool", "name: my-tool\ndescription: mine\n")
	fetched := plugin(t, filepath.Join(agent, Dir), "fetched", "name: fetched\ndescription: from git\n")
	writeFile(t, filepath.Join(fetched, SourceFile), "url: https://example.com/fetched.git\n", 0o644)
	plugin(t, filepath.Join(project, ProjectDir), "repo-kit", "name: repo-kit\ndescription: came with the repo\n")
	skill(t, filepath.Join(agent, "skills"), "agent-note", "Use when noting.")

	l := Load(agent, project).Loadout()
	for name, want := range map[string]string{
		"artifacts":  SourceCore,
		"preview":    SourceLibrary,
		"fetched":    SourceLibrary,
		"my-tool":    SourceAgent,
		"agent-note": SourceAgent,
		"repo-kit":   SourceRepo,
	} {
		if got := loaded(t, l, name).Source; got != want {
			t.Errorf("%s: source %q, want %q", name, got, want)
		}
	}
	// Every plugin with a manifest is fingerprinted, trusted by a project or
	// not: the trace is where a person compares versions.
	if fp := loaded(t, l, "my-tool").Fingerprint; !strings.HasPrefix(fp, FingerprintPrefix) {
		t.Errorf("my-tool fingerprint = %q", fp)
	}
	if fp := loaded(t, l, "agent-note").Fingerprint; fp != "" {
		t.Errorf("a bare skill has no manifest to fingerprint, got %q", fp)
	}
}

// ch_arcade's case: game-studio comes with the repo, the project trusted it,
// and the trace shows that, with the fingerprint the trust row holds.
func TestLoadoutProjectTrusted(t *testing.T) {
	project := t.TempDir()
	link := gameStudio(t, project)
	fp := mustFingerprint(t, link)
	withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_arcade",
		Plugins: map[string]string{"game-studio": fp}}})

	l := Load(t.TempDir(), project).Loadout()
	g := loaded(t, l, "game-studio")
	if g.Source != SourceRepo || g.Status != Active || !g.NeedsTrust || !g.Trusted ||
		g.TrustedBy != TrustedByProject || g.TrustProject != "ch_arcade" || g.Fingerprint != fp {
		t.Fatalf("game-studio = %+v", g)
	}
	if len(g.MCPServers) != 1 || g.MCPServers[0] != "arcade" || g.Commands != 1 || g.Skills == 0 {
		t.Fatalf("game-studio contributions = %+v", g)
	}
	if g.MCPTools != nil {
		t.Fatalf("tool count before the CLI said anything: %d", *g.MCPTools)
	}
}

// Untrusted is said, with why, and the plugin's MCP servers are listed as
// what it would bring — not as started.
func TestLoadoutUntrusted(t *testing.T) {
	project := t.TempDir()
	gameStudio(t, project)
	withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_arcade",
		Plugins: map[string]string{"game-studio": FingerprintPrefix + "old"},
		About:   map[string]TrustRecord{"game-studio": {By: "owner"}}}})

	g := loaded(t, Load(t.TempDir(), project).Loadout(), "game-studio")
	if !g.NeedsTrust || g.Trusted || g.TrustedBy != "" || !strings.Contains(g.UntrustedReason, "cần trust lại") {
		t.Fatalf("stale game-studio = %+v", g)
	}
	if g.Fingerprint == "" || g.Fingerprint == FingerprintPrefix+"old" {
		t.Fatalf("fingerprint should be today's code, got %q", g.Fingerprint)
	}
}

// A plugin that is not loaded is in the list too, with its status and why:
// "why did that turn not have tool X" is answered by exactly these.
func TestLoadoutKeepsWhatDidNotLoad(t *testing.T) {
	agent := t.TempDir()
	plugin(t, filepath.Join(agent, Dir), "needy", "name: needy\ndescription: d\nrequires:\n  env: [LOADOUT_TEST_MISSING_VAR]\n")
	plugin(t, filepath.Join(agent, Dir), "off", "name: off\ndescription: d\n")
	st := State{}
	st.Disabled = []string{"off"}
	if err := st.Save(agent); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(agent, Dir, "broken")
	writeFile(t, filepath.Join(broken, File), "name: [unclosed\n", 0o644)

	l := Load(agent, "").Loadout()
	if p := loaded(t, l, "needy"); p.Status != Pending || len(p.Reasons) == 0 {
		t.Errorf("needy = %+v", p)
	}
	if p := loaded(t, l, "off"); p.Status != Disabled {
		t.Errorf("off = %+v", p)
	}
	if p := loaded(t, l, "broken"); p.Status != Broken || p.Fingerprint != "" {
		t.Errorf("broken = %+v", p)
	}
}

// An agent's copy of a bundled plugin that no longer matches it is marked:
// the fingerprint covers code, not the SKILL.md an agent revises.
func TestLoadoutEdited(t *testing.T) {
	agent := t.TempDir()
	if err := skills.InstallDefault(agent, "artifacts"); err != nil {
		t.Fatal(err)
	}
	if err := skills.InstallDefault(agent, "channels"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(agent, Dir, "artifacts", "SKILL.md")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, string(body)+"\nLearned: file the report before the result.\n", 0o644)

	l := Load(agent, "").Loadout()
	if !loaded(t, l, "artifacts").Edited {
		t.Error("artifacts was revised but not marked edited")
	}
	if loaded(t, l, "channels").Edited {
		t.Error("channels is the bundled copy but marked edited")
	}
}

// The CLI says which MCP servers came up and which tools each brought; the
// loadout counts them per plugin. A server that failed has no tools.
func TestLoadoutSetMCP(t *testing.T) {
	agent := t.TempDir()
	plugin(t, filepath.Join(agent, Dir), "wiki", `
name: wiki
description: d
mcp:
  bomclaw-wiki: {command: "bomclaw", args: [mcp, wiki]}
`)
	plugin(t, filepath.Join(agent, Dir), "odd", `
name: odd
description: d
mcp:
  odd_server: {command: "odd"}
  dead: {command: "dead"}
`)
	k := Load(agent, "")
	l := k.Loadout()
	l.SetMCP(map[string]string{"bomclaw-wiki": "connected", "odd_server": "connected", "dead": "failed"},
		[]string{"Bash", "mcp__bomclaw-wiki__wiki_list", "mcp__bomclaw-wiki__wiki_read", "mcp__odd_server__ping"}, k.Owner)

	w := loaded(t, l, "wiki")
	if w.MCPTools == nil || *w.MCPTools != 2 || w.MCPStatus["bomclaw-wiki"] != "connected" {
		t.Fatalf("wiki = %+v", w)
	}
	o := loaded(t, l, "odd")
	if o.MCPTools == nil || *o.MCPTools != 1 || o.MCPStatus["dead"] != "failed" {
		t.Fatalf("odd = %+v (tools %v)", o, o.MCPTools)
	}
	b, err := json.Marshal(l)
	if err != nil || !strings.Contains(string(b), `"mcp_tools":2`) {
		t.Fatalf("json: %s %v", b, err)
	}
}

func TestLoadoutNilKit(t *testing.T) {
	var k *Kit
	if l := k.Loadout(); l == nil || len(l.Plugins) != 0 {
		t.Fatalf("nil kit gave %+v", l)
	}
}
