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
	repoKit := plugin(t, filepath.Join(project, ProjectDir), "repo-kit", "name: repo-kit\ndescription: came with the repo\n")
	writeFile(t, filepath.Join(repoKit, "bin", cmdFile("kit")), "#!/bin/sh\necho kit\n", 0o755)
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
	// Code that needs trust is fingerprinted, trusted or not — the trace is
	// where a person compares it with the trust. A plugin with no code that
	// needs trust is not: nothing is decided by its fingerprint.
	if g := loaded(t, l, "repo-kit"); !strings.HasPrefix(g.Fingerprint, FingerprintPrefix) || !g.NeedsTrust || g.Trusted {
		t.Errorf("repo-kit = %+v", g)
	}
	for _, name := range []string{"my-tool", "agent-note", "artifacts", "fetched"} {
		if fp := loaded(t, l, name).Fingerprint; fp != "" {
			t.Errorf("%s needs no trust but was fingerprinted: %q", name, fp)
		}
	}
}

// A plugin bomclaw.json declares and this machine does not have has no
// folder: it is not fingerprinted (Fingerprint("") would read the gateway's
// working directory) and it comes from the library, not the repo.
func TestLoadoutDeclaredButMissing(t *testing.T) {
	agent, project := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(project, ProjectFile),
		`{"plugins":["named-only",{"name":"far","source":"github:a/b#far","ref":"v2"}]}`, 0o644)
	l := Load(agent, project, ProjectScoped(true)).Loadout()
	for _, name := range []string{"named-only", "far"} {
		p := loaded(t, l, name)
		if p.Source != SourceLibrary || p.Status != Pending || p.Fingerprint != "" || p.FingerprintError != "" || p.Dir != "" {
			t.Errorf("%s = %+v", name, p)
		}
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
	plugin(t, filepath.Join(agent, Dir), "slow", `
name: slow
description: d
mcp:
  slow-server: {command: "slow"}
`)
	plugin(t, filepath.Join(agent, Dir), "mixed", `
name: mixed
description: d
mcp:
  mixed-up: {command: "up"}
  mixed-late: {command: "late"}
`)
	k := Load(agent, "")
	l := k.Loadout()
	l.SetMCP(map[string]string{"bomclaw-wiki": "connected", "odd_server": "connected", "dead": "failed",
		"slow-server": "pending", "mixed-up": "connected", "mixed-late": "pending"},
		[]string{"Bash", "mcp__bomclaw-wiki__wiki_list", "mcp__bomclaw-wiki__wiki_read", "mcp__odd_server__ping",
			"mcp__mixed-up__a"}, k.Owner)

	// Still coming up at init: its tools are not known, which is not zero.
	if s := loaded(t, l, "slow"); s.MCPTools != nil || s.MCPStatus["slow-server"] != "pending" {
		t.Errorf("slow = %+v (tools %v)", s, s.MCPTools)
	}
	if m := loaded(t, l, "mixed"); m.MCPTools == nil || *m.MCPTools != 1 || m.MCPStatus["mixed-late"] != "pending" {
		t.Errorf("mixed = %+v (tools %v)", m, m.MCPTools)
	}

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

// Two plugins name the same MCP server and only one of them got to start
// it (the other is untrusted): what the CLI says of that server is the
// starter's, not pinned on the other as well.
func TestLoadoutSetMCPSharedServerName(t *testing.T) {
	agent, project := t.TempDir(), t.TempDir()
	plugin(t, filepath.Join(agent, Dir), "mine", "name: mine\ndescription: d\nmcp:\n  shared: {command: mine}\n")
	plugin(t, filepath.Join(project, ProjectDir), "theirs", "name: theirs\ndescription: d\nmcp:\n  shared: {command: theirs}\n")
	k := Load(agent, project)
	if k.Owner["shared"] != "mine" || !mustFind(t, k, "theirs").Untrusted {
		t.Fatalf("setup: owner %v, theirs untrusted=%v", k.Owner, mustFind(t, k, "theirs").Untrusted)
	}
	l := k.Loadout()
	l.SetMCP(map[string]string{"shared": "connected"}, []string{"mcp__shared__x"}, k.Owner)
	if m := loaded(t, l, "mine"); m.MCPStatus["shared"] != "connected" || m.MCPTools == nil || *m.MCPTools != 1 {
		t.Errorf("mine = %+v", m)
	}
	if th := loaded(t, l, "theirs"); len(th.MCPStatus) != 0 || th.MCPTools != nil {
		t.Errorf("theirs never started the server but got %+v (tools %v)", th.MCPStatus, th.MCPTools)
	}
}
