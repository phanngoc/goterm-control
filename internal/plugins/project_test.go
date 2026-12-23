package plugins

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The resolve rules of plans/plugin-theo-du-an.md §3.3, with
// plugins.project_scoped on, one case per line of the table:
//
//	p is core                                  → loads
//	p is in the repo of this turn's project    → loads (code: needs trust)
//	p is in bomclaw.json "plugins"             → loads (third-party code: needs trust)
//	p is marked global by the agent            → loads
//	otherwise                                  → available: not loaded, named only
func TestScopedRules(t *testing.T) {
	f := newScopeFixture(t)
	inProject := Load(f.agent, f.project, ProjectScoped(true))
	outside := Load(f.agent, f.outside, ProjectScoped(true))

	for _, c := range []struct {
		rule, name string
		k          *Kit
		status     Status
		untrusted  bool
		reason     string // a substring of the reasons, when not loaded
	}{
		{"core, skill only", "artifacts", inProject, Active, false, ""},
		{"core, MCP server", "wiki", inProject, Active, false, ""},
		{"core, outside every project", "channels", outside, Active, false, ""},
		{"repo of the project: .agents/plugins, code untrusted", "game-kit", inProject, Active, true, ""},
		{"repo of the project: plugins/", "chart-kit", inProject, Active, false, ""},
		{"declared in bomclaw.json by name", "preview", inProject, Active, false, ""},
		{"declared as an object, third-party code untrusted", "ext-kit", inProject, Active, true, ""},
		{"global, in a project", "my-notes", inProject, Active, false, ""},
		{"global, outside every project", "my-notes", outside, Active, false, ""},
		{"only: inside its project (only: is a list of projects)", "film-kit", inProject, Active, false, ""},
		{"otherwise: library plugin the project does not declare", "publish", inProject, Available, false, "bomclaw.json"},
		{"otherwise: MCP-only library plugin", "business", inProject, Available, false, "bomclaw.json"},
		{"otherwise: the agent's own plugin, neither global nor declared", "scratch", inProject, Available, false, "bomclaw.json"},
		{"otherwise: a bare skill of the agent", "bare-howto", inProject, Available, false, "bomclaw.json"},
		{"otherwise: outside every project", "preview", outside, Available, false, "ngoài dự án"},
		{"otherwise: only: in another project", "film-kit", outside, Available, false, "trading"},
	} {
		t.Run(c.rule, func(t *testing.T) {
			p := mustFind(t, c.k, c.name)
			if p.Status != c.status || p.Untrusted != c.untrusted {
				t.Fatalf("%s: %s untrusted=%v %v, want %s untrusted=%v", c.name, p.Status, p.Untrusted, p.Reasons, c.status, c.untrusted)
			}
			if c.reason != "" && !strings.Contains(strings.Join(p.Reasons, "; "), c.reason) {
				t.Fatalf("%s: reasons %q do not say %q", c.name, p.Reasons, c.reason)
			}
			if c.status == Available && strings.Contains(c.k.Prompt(), "`"+p.Dir) {
				t.Errorf("%s is available, yet the prompt points at it", c.name)
			}
		})
	}

	// What reaches the turn: core and declared servers only; the untrusted
	// project plugin's server is held back as it always was.
	if got := strings.Join(sortedKeys(inProject.Servers), ","); got != "bomclaw-wiki" {
		t.Errorf("servers in the project = %s, want bomclaw-wiki", got)
	}
	if got := strings.Join(sortedKeys(outside.Servers), ","); got != "bomclaw-wiki" {
		t.Errorf("servers outside = %s, want bomclaw-wiki", got)
	}
	// A project's repo plugins do not follow the agent out of the project.
	for _, name := range []string{"game-kit", "chart-kit", "ghost"} {
		if outside.Find(name) != nil {
			t.Errorf("%s is listed outside its project", name)
		}
	}
}

// A name bomclaw.json declares that this machine does not have is pending,
// with the reason, so the person learns of a typo or of a plugin to install
// instead of nothing happening.
func TestScopedDeclaredButMissing(t *testing.T) {
	f := newScopeFixture(t)
	k := Load(f.agent, f.project, ProjectScoped(true))
	p := mustFind(t, k, "ghost")
	if p.Status != Pending || !strings.Contains(strings.Join(p.Reasons, ";"), "bomclaw.json") {
		t.Fatalf("ghost: %s %v", p.Status, p.Reasons)
	}
	if !strings.Contains(k.Prompt(), "**ghost** (pending)") {
		t.Errorf("the prompt does not tell the agent ghost is missing:\n%s", k.Prompt())
	}

	// With a git source not installed yet, the reason names the source.
	writeFile(t, filepath.Join(f.project, ProjectFile), `{"plugins":[{"name":"far","source":"github:a/b#far","ref":"v2"}]}`, 0o644)
	p = mustFind(t, Load(f.agent, f.project, ProjectScoped(true)), "far")
	if p.Status != Pending || !strings.Contains(strings.Join(p.Reasons, ";"), "github:a/b#far") {
		t.Fatalf("far: %s %v", p.Status, p.Reasons)
	}
}

// The agent's own switch still wins: a plugin it turned off stays off in a
// project that declares it.
func TestScopedDisabledBeatsDeclared(t *testing.T) {
	f := newScopeFixture(t)
	st, _ := LoadState(f.agent)
	st.SetEnabled("preview", false)
	if err := st.Save(f.agent); err != nil {
		t.Fatal(err)
	}
	if p := mustFind(t, Load(f.agent, f.project, ProjectScoped(true)), "preview"); p.Status != Disabled {
		t.Fatalf("preview: %s", p.Status)
	}
}

// A name collision resolves as it always has — the project's copy wins — and
// the winner, being the project's own, loads without being declared.
func TestScopedProjectCopyWins(t *testing.T) {
	f := newScopeFixture(t)
	plugin(t, filepath.Join(f.project, ProjectDir), "publish", "description: The project's own publish.\n")
	p := mustFind(t, Load(f.agent, f.project, ProjectScoped(true)), "publish")
	if p.Status != Active || p.Scope != ScopeProject || p.Description != "The project's own publish." {
		t.Fatalf("publish: %s %s %q", p.Status, p.Scope, p.Description)
	}
}

// A turn in a subfolder of the project is in the project: the nearest
// bomclaw.json above it is the project's.
func TestScopedSubfolderIsInTheProject(t *testing.T) {
	f := newScopeFixture(t)
	k := Load(f.agent, filepath.Join(f.project, "web", "src"), ProjectScoped(true))
	if p := mustFind(t, k, "preview"); p.Status != Active {
		t.Fatalf("preview in a subfolder: %s %v", p.Status, p.Reasons)
	}
	if p := mustFind(t, k, "publish"); p.Status != Available {
		t.Fatalf("publish in a subfolder: %s", p.Status)
	}
}

// A bomclaw.json that cannot be read declares nothing, and says so — it
// must not take the turn down, nor turn every plugin on.
func TestScopedBrokenProjectFile(t *testing.T) {
	f := newScopeFixture(t)
	writeFile(t, filepath.Join(f.project, ProjectFile), "{not json", 0o644)
	k := Load(f.agent, f.project, ProjectScoped(true))
	if p := mustFind(t, k, "preview"); p.Status != Available {
		t.Fatalf("preview with a broken bomclaw.json: %s", p.Status)
	}
	if !strings.Contains(strings.Join(k.Errors, ";"), ProjectFile) {
		t.Errorf("errors do not name the file: %q", k.Errors)
	}
}

// The prompt names what is in the library and how to turn it on, in one
// line, and only when the flag is on.
func TestScopedPromptLine(t *testing.T) {
	f := newScopeFixture(t)
	p := Load(f.agent, f.project, ProjectScoped(true)).Prompt()
	want := "Có trong thư viện, không nạp ở đây: bare-howto, business, publish, scratch. Bật: `bomclaw plugins enable <tên> --project " + f.project + "`"
	if !strings.Contains(p, want) {
		t.Fatalf("prompt lacks %q:\n%s", want, p)
	}
	for _, gone := range []string{"Use when asked to deploy.", "bomclaw-business", "Use when scratching."} {
		if strings.Contains(p, gone) {
			t.Errorf("an available plugin reached the prompt: %q", gone)
		}
	}
	if strings.Contains(Load(f.agent, f.project).Prompt(), "Có trong thư viện") {
		t.Error("the library line is there with the flag off")
	}
	// Room ids, when the turn's project is known, beat folders.
	SetTrustLookup(func(string) (*ProjectTrust, error) { return &ProjectTrust{Project: "ch_trading"}, nil })
	defer SetTrustLookup(nil)
	if p := Load(f.agent, f.project, ProjectScoped(true), Quiet()).Prompt(); !strings.Contains(p, "--project ch_trading`") {
		t.Errorf("prompt does not name the room:\n%s", p)
	}
}

// The flag reaches the agent's own `bomclaw plugins` inside its turn, which
// cannot read the gateway's config from the project's folder.
func TestScopedEnvReachesTheTurn(t *testing.T) {
	f := newScopeFixture(t)
	has := func(env []string) bool {
		for _, kv := range env {
			if kv == ScopedEnv+"=1" {
				return true
			}
		}
		return false
	}
	if !has(Load(f.agent, f.project, ProjectScoped(true)).ApplyEnv(nil)) {
		t.Error("scoped kit does not export " + ScopedEnv)
	}
	if env := Load(f.agent, f.project).ApplyEnv(nil); has(env) || strings.Contains(strings.Join(env, "\n"), ScopedEnv) {
		t.Errorf("flag off exports %s: %v", ScopedEnv, env)
	}
}

// SetProjectScoped is the process's default; a load's option beats it.
func TestProjectScopedDefault(t *testing.T) {
	f := newScopeFixture(t)
	SetProjectScoped(true)
	defer SetProjectScoped(false)
	if p := mustFind(t, Load(f.agent, f.project), "publish"); p.Status != Available {
		t.Fatalf("process default on: publish %s", p.Status)
	}
	if p := mustFind(t, Load(f.agent, f.project, ProjectScoped(false)), "publish"); p.Status != Active {
		t.Fatalf("option off beats the default: publish %s", p.Status)
	}
}

func TestProjectPluginsReadsNamesAndObjects(t *testing.T) {
	dir := t.TempDir()
	if list, err := ProjectPlugins(dir); err != nil || list != nil {
		t.Fatalf("no file: %v %v", list, err)
	}
	writeFile(t, filepath.Join(dir, ProjectFile), `{"plugins":["preview",{"name":"remotion-video","source":"github:p/agent-plugins#remotion-video","ref":"v1.2.0"}]}`, 0o644)
	list, err := ProjectPlugins(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0] != (ProjectPlugin{Name: "preview"}) ||
		list[1] != (ProjectPlugin{Name: "remotion-video", Source: "github:p/agent-plugins#remotion-video", Ref: "v1.2.0"}) {
		t.Fatalf("got %+v", list)
	}
	for _, bad := range []string{`{"plugins":[3]}`, `{"plugins":[{"source":"x"}]}`, `{"plugins":"preview"}`, `[]`} {
		writeFile(t, filepath.Join(dir, ProjectFile), bad, 0o644)
		if _, err := ProjectPlugins(dir); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}

// SetProjectPlugin edits one key of a file people and other tools edit too:
// everything else — values, objects in the list, the order of keys — stays.
func TestSetProjectPluginKeepsTheRest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ProjectFile)
	writeFile(t, path, `{
  "preview": {"static": "web", "base": "strip"},
  "connectors": ["stripe"],
  "deploy": {"target": "cf"},
  "plugins": [{"name": "ext-kit", "source": "github:a/b#ext", "ref": "v1"}]
}
`, 0o644)

	changed, err := SetProjectPlugin(dir, "preview", true)
	if err != nil || !changed {
		t.Fatalf("enable: %v %v", changed, err)
	}
	want := `{
  "preview": {
    "static": "web",
    "base": "strip"
  },
  "connectors": [
    "stripe"
  ],
  "deploy": {
    "target": "cf"
  },
  "plugins": [
    {
      "name": "ext-kit",
      "source": "github:a/b#ext",
      "ref": "v1"
    },
    "preview"
  ]
}
`
	if got := read(t, path); got != want {
		t.Fatalf("after enable:\n%s\nwant:\n%s", got, want)
	}
	if changed, err := SetProjectPlugin(dir, "preview", true); err != nil || changed {
		t.Fatalf("enabling twice changed the file: %v %v", changed, err)
	}
	// Disabling an object entry removes it whole.
	if changed, err := SetProjectPlugin(dir, "ext-kit", false); err != nil || !changed {
		t.Fatalf("disable ext-kit: %v %v", changed, err)
	}
	if list, _ := ProjectPlugins(dir); len(list) != 1 || list[0].Name != "preview" {
		t.Fatalf("after disabling ext-kit: %+v", list)
	}
	// The last one out takes the key with it; the rest stays.
	if changed, err := SetProjectPlugin(dir, "preview", false); err != nil || !changed {
		t.Fatalf("disable preview: %v %v", changed, err)
	}
	if got := read(t, path); strings.Contains(got, `"plugins"`) || !strings.Contains(got, `"connectors"`) || !strings.HasPrefix(got, "{\n  \"preview\"") {
		t.Fatalf("after the last disable:\n%s", got)
	}
	if changed, err := SetProjectPlugin(dir, "preview", false); err != nil || changed {
		t.Fatalf("disabling what is off changed the file: %v %v", changed, err)
	}
}

func TestSetProjectPluginEdges(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ProjectFile)
	// No file: one is made.
	if changed, err := SetProjectPlugin(dir, "preview", true); err != nil || !changed {
		t.Fatalf("no file: %v %v", changed, err)
	}
	if got := read(t, path); got != "{\n  \"plugins\": [\n    \"preview\"\n  ]\n}\n" {
		t.Fatalf("new file:\n%s", got)
	}
	// Not a JSON object: refused, untouched.
	writeFile(t, path, "[1,2]\n", 0o644)
	if _, err := SetProjectPlugin(dir, "preview", true); err == nil {
		t.Fatal("a non-object file was edited")
	}
	if got := read(t, path); got != "[1,2]\n" {
		t.Fatalf("refused file changed: %q", got)
	}
	// Not a plugin name: refused.
	for _, bad := range []string{"", "../etc", "a b", strings.Repeat("x", 200)} {
		if _, err := SetProjectPlugin(t.TempDir(), bad, true); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
	// No folder: refused rather than created.
	if _, err := SetProjectPlugin(filepath.Join(dir, "nope"), "preview", true); err == nil {
		t.Error("a missing project folder was created")
	}
}

func TestIsCore(t *testing.T) {
	for _, n := range []string{"artifacts", "channels", "projects", "wiki", "browser", "plugins"} {
		if !IsCore(n) {
			t.Errorf("%s is not core", n)
		}
	}
	for _, n := range []string{"preview", "publish", "connectors", "business", "game-studio", ""} {
		if IsCore(n) {
			t.Errorf("%s is core", n)
		}
	}
}

func TestStateGlobal(t *testing.T) {
	ws := t.TempDir()
	var st State
	st.SetGlobal("my-notes", true)
	st.SetGlobal("my-notes", true)
	st.SetGlobal("other", true)
	st.SetGlobal("other", false)
	if err := st.Save(ws); err != nil {
		t.Fatal(err)
	}
	got, err := LoadState(ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Global) != 1 || !got.global("my-notes") || got.global("other") {
		t.Fatalf("global = %v", got.Global)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A bomclaw.json past the bound is refused, not read whole into memory.
func TestOversizedProjectFileIsRefused(t *testing.T) {
	project := t.TempDir()
	big := `{"plugins": ["good"], "pad": "` + strings.Repeat("x", MaxProjectFileBytes) + `"}`
	writeFile(t, filepath.Join(project, ProjectFile), big, 0o644)
	if _, err := ProjectPlugins(project); err == nil || !strings.Contains(err.Error(), "max") {
		t.Fatalf("ProjectPlugins on a %d-byte %s: err %v, want a size error", len(big), ProjectFile, err)
	}
	if _, err := SetProjectPlugin(project, "good", false); err == nil {
		t.Fatal("SetProjectPlugin edited an oversized bomclaw.json")
	}
	before := []byte(big)
	if after, _ := os.ReadFile(filepath.Join(project, ProjectFile)); string(after) != string(before) {
		t.Fatal("SetProjectPlugin changed an oversized bomclaw.json")
	}
}
