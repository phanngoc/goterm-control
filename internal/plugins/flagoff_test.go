package plugins

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata golden files")

// scopeFixture is one agent and one project laid out the way this machine
// has them (plans/plugin-theo-du-an.md §1): the bundled plugins copied into
// the agent's workspace, a plugin of the agent's own, one pinned to the
// project with `only:`, one marked global, a bare skill, one installed from
// a URL; and a project whose repo brings two plugins of its own and whose
// bomclaw.json declares plugins — a name, an object with a git source, and a
// name no machine has.
type scopeFixture struct {
	agent, project, outside string
}

func newScopeFixture(t *testing.T) scopeFixture {
	t.Helper()
	root := t.TempDir()
	f := scopeFixture{
		agent:   filepath.Join(root, "agent-ws"),
		project: filepath.Join(root, "projects", "trading"),
		outside: filepath.Join(root, "projects", "notes"),
	}
	lib := filepath.Join(f.agent, Dir)
	// Core: skill-only, and one that brings an MCP server.
	skill(t, filepath.Join(plugin(t, lib, "artifacts", "description: File what a task produced.\n"), "skills"), "artifacts", "Use when a run makes a file.")
	plugin(t, lib, "wiki", "description: The room's wiki.\nmcp:\n  bomclaw-wiki: {command: bomclaw, args: [mcp, wiki]}\n")
	skill(t, filepath.Join(plugin(t, lib, "channels", "description: Shared rooms.\n"), "skills"), "channels", "Use when coordinating.")
	// Library: what plan §3.1 moves out of every turn.
	skill(t, filepath.Join(plugin(t, lib, "preview", "description: Make a project runnable.\n"), "skills"), "preview", "Use when a project has a page.")
	skill(t, filepath.Join(plugin(t, lib, "publish", "description: Publish to PROD.\nmcp:\n  bomclaw: {command: bomclaw, args: [mcp]}\n"), "skills"), "publish", "Use when asked to deploy.")
	plugin(t, lib, "business", "description: Business objects.\nmcp:\n  bomclaw-business: {command: bomclaw, args: [mcp, bop]}\n")
	// The agent's own: one global, one pinned to the project, one neither.
	skill(t, filepath.Join(plugin(t, lib, "my-notes", "description: My notes.\n"), "skills"), "my-notes", "Use when noting.")
	skill(t, filepath.Join(plugin(t, lib, "film-kit", "description: Films.\n"), "skills"), "film-make", "Use when making a film.")
	skill(t, filepath.Join(plugin(t, lib, "scratch", "description: Scratch.\n"), "skills"), "scratch", "Use when scratching.")
	// Installed from a URL: someone else's code, in the agent's folder.
	ext := plugin(t, lib, "ext-kit", "description: Someone else's kit.\n")
	writeFile(t, filepath.Join(ext, SourceFile), "url: https://example.com/ext-kit.git\n", 0o644)
	writeFile(t, filepath.Join(ext, "bin", cmdFile("ext")), "#!/bin/sh\n", 0o755)
	// A bare skill folder.
	skill(t, filepath.Join(f.agent, "skills"), "bare-howto", "Use when a howto.")

	var st State
	st.SetOnly("film-kit", []string{f.project})
	if err := st.Save(f.agent); err != nil {
		t.Fatal(err)
	}
	// `global:` is written by hand: an older binary must read the file all
	// the same (yaml ignores a key it does not know).
	b, _ := os.ReadFile(filepath.Join(f.agent, StateFile))
	writeFile(t, filepath.Join(f.agent, StateFile), string(b)+"global:\n    - my-notes\n", 0o600)

	// The project: its repo's own plugins, and its declaration.
	writeFile(t, filepath.Join(f.project, "bomclaw.json"), `{
  "connectors": ["stripe"],
  "preview": {"static": "web"},
  "plugins": [
    "preview",
    {"name": "ext-kit", "source": "github:someone/kits#ext-kit", "ref": "v1.2.0"},
    "ghost"
  ]
}
`, 0o644)
	plugin(t, filepath.Join(f.project, ProjectDir), "game-kit", "description: Game kit.\nmcp:\n  arcade: {command: node, args: [mcp.js]}\n")
	skill(t, filepath.Join(plugin(t, filepath.Join(f.project, Dir), "chart-kit", "description: Charts.\n"), "skills"), "chart", "Use when charting.")
	if err := os.MkdirAll(f.outside, 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

// describe is a kit as plain text, with the fixture's folders replaced by
// names so a golden file does not depend on where the test ran.
func (f scopeFixture) describe(k *Kit) string {
	var b strings.Builder
	for _, p := range k.Plugins {
		fmt.Fprintf(&b, "%s %s %s %s untrusted=%v reasons=%q skills=%d\n",
			p.Name, p.Kind, p.Scope, p.Status, p.Untrusted, p.Reasons, len(p.SkillList))
	}
	fmt.Fprintf(&b, "servers=%v path=%d errors=%q\n", sortedKeys(k.Servers), len(k.Path), k.Errors)
	b.WriteString("--- prompt\n")
	b.WriteString(k.Prompt())
	return f.anon(b.String())
}

func (f scopeFixture) anon(s string) string {
	s = strings.NewReplacer(f.agent, "<agent>", f.project, "<project>", f.outside, "<outside>").Replace(s)
	if filepath.Separator != '/' {
		s = strings.ReplaceAll(s, string(filepath.Separator), "/") // one golden for Windows too
	}
	return s
}

// With plugins.project_scoped off — the default — the loader must answer
// exactly as it did before the flag existed, whatever bomclaw.json declares
// and whatever plugins.yaml marks global. The golden file was written by the
// code before the change (#386, 562d3af) and is not to be regenerated to make
// this pass: a diff here is a change on live.
func TestFlagOffMatchesBefore(t *testing.T) {
	f := newScopeFixture(t)
	got := f.flagOffTurns()
	golden := filepath.Join("testdata", "flag-off.golden")
	if *updateGolden {
		writeFile(t, golden, got, 0o644)
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	// A Windows checkout may hand the golden over with CRLF line ends.
	if got != strings.ReplaceAll(string(want), "\r\n", "\n") {
		t.Errorf("flag off no longer loads as before.\n--- got\n%s\n--- want\n%s", got, want)
	}
}

// flagOffTurns is every turn of the fixture, loaded with the flag off.
func (f scopeFixture) flagOffTurns(opts ...LoadOption) string {
	var got strings.Builder
	for _, turn := range []struct{ name, dir string }{
		{"project", f.project},
		{"project subfolder", filepath.Join(f.project, "web")},
		{"outside", f.outside},
		{"agent workspace", f.agent},
		{"no folder", ""},
	} {
		fmt.Fprintf(&got, "=== turn: %s\n", turn.name)
		got.WriteString(f.describe(Load(f.agent, turn.dir, opts...)))
		got.WriteString("\n")
	}
	return got.String()
}
