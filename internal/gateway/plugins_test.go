package gateway

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/plugins"
)

func pluginsCall(t *testing.T, deps Deps, method string, params any) (json.RawMessage, error) {
	t.Helper()
	raw, _ := json.Marshal(params)
	if method == "plugins.list" {
		return handlePluginsList(deps, raw)
	}
	return handlePluginsMutate(deps, method, raw)
}

func writePlugin(t *testing.T, dir, manifest string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
}

func findHub(t *testing.T, list []HubPlugin, name string) HubPlugin {
	t.Helper()
	for _, p := range list {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no %q in %+v", name, list)
	return HubPlugin{}
}

func TestPluginsHubConfiguresWithoutLeakingSecrets(t *testing.T) {
	deps, wsA, _ := hubFixture(t)
	writePlugin(t, filepath.Join(wsA, "plugins", "forge"), `
description: forge
config:
  token: {required: true, secret: true}
  org: {default: acme}
`)
	var rows []AgentPlugins
	out, err := pluginsCall(t, deps, "plugins.list", nil)
	if err != nil || json.Unmarshal(out, &rows) != nil {
		t.Fatalf("list: %v", err)
	}
	var mine AgentPlugins
	for _, r := range rows {
		if r.AgentID == "bomclaw" {
			mine = r
		}
	}
	forge := findHub(t, mine.Plugins, "forge")
	if forge.Status != "pending" || !strings.Contains(strings.Join(forge.Reasons, ";"), "token") {
		t.Fatalf("forge: %+v", forge)
	}
	// Bundled defaults ship as plugins, and are in the same list.
	if b := findHub(t, mine.Plugins, "browser"); b.Kind != "plugin" || len(b.Skills) != 1 || b.Skills[0].Name != "browser" {
		t.Fatalf("bundled browser plugin: %+v", b)
	}

	if _, err := pluginsCall(t, deps, "plugins.config", map[string]any{
		"agent_id": "bomclaw", "name": "forge", "values": map[string]string{"tokn": "x"}}); err == nil {
		t.Fatal("an undeclared setting was accepted")
	}
	out, err = pluginsCall(t, deps, "plugins.config", map[string]any{
		"agent_id": "bomclaw", "name": "forge", "values": map[string]string{"token": "s3cret"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "s3cret") {
		t.Fatalf("a secret left the server: %s", out)
	}
	var res struct{ Plugins []HubPlugin }
	_ = json.Unmarshal(out, &res)
	forge = findHub(t, res.Plugins, "forge")
	if forge.Status != "active" {
		t.Fatalf("configured plugin still %s: %v", forge.Status, forge.Reasons)
	}
	for _, s := range forge.Settings {
		if s.Key == "token" && (!s.Set || s.Value != "") {
			t.Fatalf("token setting: %+v", s)
		}
		if s.Key == "org" && s.Value != "acme" {
			t.Fatalf("org default not shown: %+v", s)
		}
	}
}

func TestPluginsHubInstallTrustCopyUninstall(t *testing.T) {
	deps, wsA, wsB := hubFixture(t)
	src := filepath.Join(t.TempDir(), "tool")
	writePlugin(t, src, "name: tool\nenv: {X: '1'}\n")

	out, err := pluginsCall(t, deps, "plugins.install", map[string]any{"agent_id": "bomclaw", "url": src})
	if err != nil {
		t.Fatal(err)
	}
	var res struct{ Plugins []HubPlugin }
	_ = json.Unmarshal(out, &res)
	tool := findHub(t, res.Plugins, "tool")
	if tool.Scope != "installed" || !tool.NeedsTrust || !tool.Untrusted || tool.Source == nil {
		t.Fatalf("installed: %+v", tool)
	}

	yes := true
	out, err = pluginsCall(t, deps, "plugins.set", map[string]any{"agent_id": "bomclaw", "name": "tool", "trusted": yes})
	if err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(out, &res)
	if tool = findHub(t, res.Plugins, "tool"); tool.Untrusted || !tool.Trusted {
		t.Fatalf("after trust: %+v", tool)
	}

	if _, err := pluginsCall(t, deps, "plugins.copy", map[string]any{"from": "bomclaw", "agent_id": "bomclaw3", "name": "tool"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wsB, "plugins", "tool", "plugin.yaml")); err != nil {
		t.Fatal("copy did not reach the other agent")
	}

	if _, err := pluginsCall(t, deps, "plugins.uninstall", map[string]any{"agent_id": "bomclaw", "name": "tool"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wsA, "plugins", "tool")); !os.IsNotExist(err) {
		t.Fatal("uninstall left the folder")
	}
	if _, err := pluginsCall(t, deps, "plugins.set", map[string]any{"agent_id": "nobody", "name": "tool", "enabled": yes}); err == nil {
		t.Fatal("an unknown agent was accepted")
	}
}

func TestPluginsHubBrowsesAPluginsFiles(t *testing.T) {
	deps, wsA, _ := hubFixture(t)
	writePlugin(t, filepath.Join(wsA, "plugins", "forge"), "name: forge\n")
	if err := os.WriteFile(filepath.Join(wsA, "plugins.yaml"), []byte("config: {forge: {token: s3cret}}"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"agent_id": "bomclaw", "name": "forge"})
	out, err := handlePluginFiles(deps, raw)
	if err != nil || !strings.Contains(string(out), `"path":"plugin.yaml"`) {
		t.Fatalf("tree: %s %v", out, err)
	}
	raw, _ = json.Marshal(map[string]any{"agent_id": "bomclaw", "name": "forge", "path": "plugin.yaml"})
	if out, err = handlePluginFiles(deps, raw); err != nil || !strings.Contains(string(out), "name: forge") {
		t.Fatalf("read: %s %v", out, err)
	}
	raw, _ = json.Marshal(map[string]any{"agent_id": "bomclaw", "name": "forge", "path": "../../plugins.yaml"})
	if _, err := handlePluginFiles(deps, raw); err == nil {
		t.Fatal("read outside the plugin")
	}
}

// A repo plugin folder in the agent's workspace that links out of it was not
// read by the loader; the hub does not read it either.
func TestPluginsHubDoesNotBrowseAFolderLinkedOut(t *testing.T) {
	deps, wsA, _ := hubFixture(t)
	outside := t.TempDir()
	writePlugin(t, filepath.Join(outside, "theirs"), "name: theirs\n")
	if err := os.MkdirAll(filepath.Join(wsA, ".agents", "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "theirs"), filepath.Join(wsA, ".agents", "plugins", "theirs")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	for _, path := range []string{"", "plugin.yaml"} {
		raw, _ := json.Marshal(map[string]any{"agent_id": "bomclaw", "name": "theirs", "path": path})
		if out, err := handlePluginFiles(deps, raw); err == nil {
			t.Errorf("path %q: the hub read a folder the loader refused: %s", path, out)
		}
	}
}

// A plugin folder, or the folder holding it, swapped for a link out after the
// hub found the plugin: the hub reads the folder it found, never where the
// link leads now — not its listing, not a file.
func TestPluginsHubReadsOnlyTheFolderItFound(t *testing.T) {
	for _, tc := range []struct{ name, plugins, swap string }{
		{"a project plugin's folder", ".agents/plugins", "forge"},
		{"the project's plugins folder", ".agents/plugins", "."},
		{"an agent plugin's folder", "plugins", "forge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, wsA, _ := hubFixture(t)
			parent := filepath.Join(wsA, filepath.FromSlash(tc.plugins))
			dir := filepath.Join(parent, "forge")
			writePlugin(t, dir, "name: forge\n")
			if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("found\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			there := filepath.Join(outside, "forge")
			writePlugin(t, there, "name: forge\n")
			for name, body := range map[string]string{"notes.md": "OUTSIDE\n", "stolen.txt": "OUTSIDE\n"} {
				if err := os.WriteFile(filepath.Join(there, name), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(there, filepath.Join(t.TempDir(), "probe")); err != nil {
				t.Skipf("no symlinks here: %v", err)
			}

			// What is swapped: the plugin's folder, or the plugins folder it
			// is in. The original is moved aside, not deleted, so whatever the
			// hub holds open of it is still there to read.
			swapped, target := dir, there
			if tc.swap == "." {
				swapped, target = parent, outside
			}
			aside := swapped + ".aside"
			swap := func() {
				if err := os.Rename(swapped, aside); err != nil {
					if runtime.GOOS == "windows" {
						// A folder held open cannot be renamed there: the
						// swap this test makes is one Windows refuses.
						t.Skipf("the open folder cannot be swapped: %v", err)
					}
					t.Fatal(err)
				}
				if err := os.Symlink(target, swapped); err != nil {
					t.Fatal(err)
				}
			}
			restore := func() {
				beforePluginRead = nil
				if _, err := os.Lstat(aside); err == nil {
					os.Remove(swapped)
					if err := os.Rename(aside, swapped); err != nil {
						t.Fatal(err)
					}
				}
			}
			t.Cleanup(restore)

			beforePluginRead = swap
			raw, _ := json.Marshal(map[string]any{"agent_id": "bomclaw", "name": "forge"})
			out, err := handlePluginFiles(deps, raw)
			restore()
			if strings.Contains(string(out), "stolen.txt") {
				t.Errorf("the hub listed the folder the link leads to: %s", out)
			} else if err != nil || !strings.Contains(string(out), `"path":"notes.md"`) {
				t.Errorf("tree of the folder found: %s %v", out, err)
			}

			beforePluginRead = swap
			raw, _ = json.Marshal(map[string]any{"agent_id": "bomclaw", "name": "forge", "path": "notes.md"})
			out, err = handlePluginFiles(deps, raw)
			restore()
			if strings.Contains(string(out), "OUTSIDE") {
				t.Fatalf("the hub read a file where the link leads: %s", out)
			}
			if err != nil || !strings.Contains(string(out), `"body":"found\n"`) {
				t.Fatalf("read in the folder found: %s %v", out, err)
			}
		})
	}
}

// Skills are managed from the plugins hub now: each plugin lists its skills
// with the edited mark, and a removed default is offered back.
func TestPluginsHubManagesSkills(t *testing.T) {
	deps, wsA, _ := hubFixture(t)
	// The agent revises its browser skill and loses its preview plugin.
	if err := os.WriteFile(filepath.Join(wsA, "plugins", "browser", "SKILL.md"),
		[]byte("---\nname: browser\ndescription: mine\n---\nlearned\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(wsA, "plugins", "preview")); err != nil {
		t.Fatal(err)
	}
	out, err := pluginsCall(t, deps, "plugins.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	var rows []AgentPlugins
	_ = json.Unmarshal(out, &rows)
	var mine AgentPlugins
	for _, r := range rows {
		if r.AgentID == "bomclaw" {
			mine = r
		}
	}
	b := findHub(t, mine.Plugins, "browser")
	if len(b.Skills) != 1 || !b.Skills[0].Bundled || !b.Skills[0].Edited || b.Skills[0].Description != "mine" {
		t.Fatalf("browser skill: %+v", b.Skills)
	}
	if a := findHub(t, mine.Plugins, "artifacts"); a.Skills[0].Edited {
		t.Fatal("an untouched default is marked edited")
	}
	if len(mine.Missing) != 1 || mine.Missing[0] != "preview" {
		t.Fatalf("missing = %v", mine.Missing)
	}
}

// Per-project plugins, both kinds: an agent plugin pinned to a room shows
// where it applies (and is active there, not "elsewhere"), and a plugin that
// lives in a project's repo shows under that project — it never appeared in
// the hub before, though it is what the room's turns actually load.
func TestPluginsHubShowsPerProjectPlugins(t *testing.T) {
	deps, wsA, _ := hubFixture(t)
	root := t.TempDir()
	film, err := deps.Coord.CreateProject("Phim", "films", "owner", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	writePlugin(t, filepath.Join(wsA, "plugins", "game-kit"), "description: games\n")
	writePlugin(t, filepath.Join(film.Workspace, "plugins", "film-studio"), "description: films\n")

	yes := []string{film.ID}
	if _, err := pluginsCall(t, deps, "plugins.set", map[string]any{"agent_id": "bomclaw", "name": "game-kit", "projects": yes}); err != nil {
		t.Fatal(err)
	}
	mine := func() []HubPlugin {
		var rows []AgentPlugins
		out, err := pluginsCall(t, deps, "plugins.list", nil)
		if err != nil || json.Unmarshal(out, &rows) != nil {
			t.Fatalf("list: %v", err)
		}
		for _, r := range rows {
			if r.AgentID == "bomclaw" {
				return r.Plugins
			}
		}
		return nil
	}
	g := findHub(t, mine(), "game-kit")
	if g.Status != "active" || len(g.Only) != 1 || g.Only[0].ChannelID != film.ID {
		t.Fatalf("pinned plugin: %+v", g)
	}
	f := findHub(t, mine(), "film-studio")
	if f.Project == nil || f.Project.ChannelID != film.ID || f.Scope != "project" {
		t.Fatalf("project plugin: %+v", f)
	}

	none := []string{}
	if _, err := pluginsCall(t, deps, "plugins.set", map[string]any{"agent_id": "bomclaw", "name": "game-kit", "projects": none}); err != nil {
		t.Fatal(err)
	}
	if g := findHub(t, mine(), "game-kit"); len(g.Only) != 0 {
		t.Fatalf("not global again: %+v", g)
	}
	// The hub's "global (mọi nơi)" is the CLI's `scope --global`: it also
	// holds with plugins.project_scoped on, and a pin takes it off again.
	if st, _ := plugins.LoadState(wsA); !slices.Contains(st.Global, "game-kit") {
		t.Fatalf("hub global left no global mark: %+v", st)
	}
	if _, err := pluginsCall(t, deps, "plugins.set", map[string]any{"agent_id": "bomclaw", "name": "game-kit", "projects": yes}); err != nil {
		t.Fatal(err)
	}
	if st, _ := plugins.LoadState(wsA); slices.Contains(st.Global, "game-kit") || len(st.Only["game-kit"]) != 1 {
		t.Fatalf("a hub pin kept the global mark: %+v", st)
	}
	if _, err := pluginsCall(t, deps, "plugins.set", map[string]any{"agent_id": "bomclaw", "name": "game-kit", "projects": []string{"ch_general"}}); err == nil {
		t.Error("pinned to a room with no folder")
	}
}
