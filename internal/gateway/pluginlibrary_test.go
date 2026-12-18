package gateway

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/plugins"
)

func library(t *testing.T, deps Deps) Library {
	t.Helper()
	out, err := handlePluginsLibrary(deps, nil)
	if err != nil {
		t.Fatalf("plugins.library: %v", err)
	}
	var lib Library
	if err := json.Unmarshal(out, &lib); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	return lib
}

func findLib(t *testing.T, lib Library, name string) LibraryPlugin {
	t.Helper()
	for _, p := range lib.Plugins {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no %q in the library", name)
	return LibraryPlugin{}
}

func copyOf(t *testing.T, p LibraryPlugin, agent string) LibraryCopy {
	t.Helper()
	for _, c := range p.Copies {
		if c.AgentID == agent {
			return c
		}
	}
	t.Fatalf("%s has no copy of %s: %+v", agent, p.Name, p.Copies)
	return LibraryCopy{}
}

func agentIDs(list []LibraryAgentStatus) []string {
	var out []string
	for _, s := range list {
		out = append(out, s.AgentID)
	}
	return out
}

// Two agents with the same bundled plugin are one row with two copies, not
// two rows: the library is laid out by plugin.
func TestLibraryOneRowPerPluginWithEveryCopy(t *testing.T) {
	deps, _, _ := hubFixture(t)
	lib := library(t, deps)

	names := map[string]int{}
	for _, p := range lib.Plugins {
		names[p.Name]++
	}
	for n, k := range names {
		if k != 1 {
			t.Errorf("%s listed %d times", n, k)
		}
	}
	pv := findLib(t, lib, "preview")
	if len(pv.Copies) != 2 || pv.Tier != TierLibrary || !pv.Bundled || pv.Variants != 1 {
		t.Fatalf("preview: tier=%s bundled=%v variants=%d copies=%d", pv.Tier, pv.Bundled, pv.Variants, len(pv.Copies))
	}
	for _, a := range []string{"bomclaw", "bomclaw3"} {
		if c := copyOf(t, pv, a); !c.Original || len(c.Changes) != 0 || c.Variant != 1 {
			t.Errorf("%s's fresh copy: original=%v changes=%v variant=%d", a, c.Original, c.Changes, c.Variant)
		}
	}
	if a := findLib(t, lib, "artifacts"); a.Tier != TierCore {
		t.Errorf("artifacts tier = %s, want core", a.Tier)
	}
	// Core first, then the library, then what only a project carries.
	if lib.Plugins[0].Tier != TierCore {
		t.Errorf("first row is %s (%s)", lib.Plugins[0].Name, lib.Plugins[0].Tier)
	}
	if !reflect.DeepEqual(lib.Core, plugins.Core()) || len(lib.Agents) != 2 {
		t.Errorf("core=%v agents=%+v", lib.Core, lib.Agents)
	}
}

// "Dùng ở": a plugin in a project's repo is used there; a plugin a project's
// bomclaw.json names is used there — even one no agent has yet, which shows
// with where the project says to get it.
func TestLibraryUsedInRepoAndDeclared(t *testing.T) {
	deps, _, _ := hubFixture(t)
	root := t.TempDir()
	arcade, err := deps.Coord.CreateProject("arcade", "games", "owner", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	trading, err := deps.Coord.CreateProject("trading", "money", "owner", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	writePlugin(t, filepath.Join(arcade.Workspace, ".agents", "plugins", "game-studio"), "description: games\n")
	manifest := `{
  "preview": {"command": "npm start"},
  "plugins": ["preview", {"name": "remotion-video", "source": "github:o/r#remotion-video", "ref": "v1.2.0"}]
}`
	if err := os.WriteFile(filepath.Join(trading.Workspace, "bomclaw.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	lib := library(t, deps)

	gs := findLib(t, lib, "game-studio")
	if gs.Tier != TierProject || len(gs.Copies) != 1 || gs.Copies[0].AgentID != "" ||
		gs.Copies[0].Project == nil || gs.Copies[0].Project.ChannelID != arcade.ID {
		t.Fatalf("game-studio: tier=%s copies=%+v", gs.Tier, gs.Copies)
	}
	if len(gs.UsedIn) != 1 || gs.UsedIn[0].How != UseRepo || gs.UsedIn[0].Project.ChannelID != arcade.ID {
		t.Fatalf("game-studio used in: %+v", gs.UsedIn)
	}
	if got := agentIDs(gs.UsedIn[0].Agents); !reflect.DeepEqual(got, []string{"bomclaw", "bomclaw3"}) {
		t.Errorf("game-studio statuses for %v", got)
	}

	pv := findLib(t, lib, "preview")
	if len(pv.UsedIn) != 1 || pv.UsedIn[0].How != UseDeclared || pv.UsedIn[0].Project.ChannelID != trading.ID {
		t.Fatalf("preview used in: %+v", pv.UsedIn)
	}
	for _, s := range pv.UsedIn[0].Agents {
		if s.Status != plugins.Active {
			t.Errorf("preview in trading for %s: %s %v", s.AgentID, s.Status, s.Reasons)
		}
	}

	rv := findLib(t, lib, "remotion-video")
	if len(rv.Copies) != 0 || rv.Tier != TierLibrary || len(rv.UsedIn) != 1 {
		t.Fatalf("remotion-video: %+v", rv)
	}
	if u := rv.UsedIn[0]; u.How != UseDeclared || u.Source != "github:o/r#remotion-video" || u.Ref != "v1.2.0" {
		t.Errorf("declared entry: %+v", u)
	}
	// Nobody uses what nobody names.
	if b := findLib(t, lib, "business"); len(b.UsedIn) != 0 {
		t.Errorf("business used in %+v", b.UsedIn)
	}
}

// A room inside a repo is governed by the repo's bomclaw.json, the nearest one
// at or above its folder — as the loader reads it, so does "dùng ở".
func TestLibraryUsedInReadsTheNearestBomclawJSON(t *testing.T) {
	plugins.SetProjectScoped(true)
	t.Cleanup(func() { plugins.SetProjectScoped(false) })
	deps, wsA, _ := hubFixture(t)
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "bomclaw.json"), []byte(`{"plugins":["preview"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	web, err := deps.Coord.CreateProject("web", "sub app", "owner", repo, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p := plugins.Load(wsA, web.Workspace, plugins.Quiet()).Find("preview"); p == nil || p.Status != plugins.Active {
		t.Fatalf("a turn in #web does not load preview: %+v", p)
	}
	pv := findLib(t, library(t, deps), "preview")
	if len(pv.UsedIn) != 1 || pv.UsedIn[0].Project.ChannelID != web.ID || pv.UsedIn[0].How != UseDeclared {
		t.Fatalf("preview used in: %+v", pv.UsedIn)
	}
	if want := filepath.Join(repo, "bomclaw.json"); !samePath(pv.UsedIn[0].File, want) {
		t.Errorf("declared in %q, want %q", pv.UsedIn[0].File, want)
	}
}

// With plugins.project_scoped on, a declared plugin loads in its project
// and nowhere else — the statuses say so per agent.
func TestLibraryStatusesFollowTheFlag(t *testing.T) {
	plugins.SetProjectScoped(true)
	t.Cleanup(func() { plugins.SetProjectScoped(false) })
	deps, _, _ := hubFixture(t)
	root := t.TempDir()
	trading, err := deps.Coord.CreateProject("trading", "money", "owner", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.SetProjectPlugin(trading.Workspace, "preview", true); err != nil {
		t.Fatal(err)
	}
	lib := library(t, deps)
	if !lib.Scoped {
		t.Error("scoped = false with the flag on")
	}
	pv := findLib(t, lib, "preview")
	if len(pv.UsedIn) != 1 || len(pv.UsedIn[0].Agents) != 2 {
		t.Fatalf("preview used in: %+v", pv.UsedIn)
	}
	for _, s := range pv.UsedIn[0].Agents {
		if s.Status != plugins.Active {
			t.Errorf("%s: preview in trading is %s", s.AgentID, s.Status)
		}
	}
	// Standing kit (no project): the library tier is only available.
	if c := copyOf(t, pv, "bomclaw"); c.Status != plugins.Available {
		t.Errorf("preview outside a project: %s", c.Status)
	}
}

// An agent that edited its copy of a bundled plugin is the drift the library
// exists to show: its copy is not the original, says what changed, and is a
// second variant.
func TestLibraryEditedCopyIsDrift(t *testing.T) {
	deps, wsA, wsB := hubFixture(t)
	skill := filepath.Join(wsB, "plugins", "preview", "SKILL.md")
	body, err := os.ReadFile(skill)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, append(body, "\nLearned: run the build first.\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsA, "plugins", "browser", "notes.md"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	lib := library(t, deps)

	pv := findLib(t, lib, "preview")
	a, b := copyOf(t, pv, "bomclaw"), copyOf(t, pv, "bomclaw3")
	if !a.Original || b.Original || !reflect.DeepEqual(b.Changes, []string{"SKILL.md"}) {
		t.Errorf("bomclaw original=%v; bomclaw3 original=%v changes=%v", a.Original, b.Original, b.Changes)
	}
	if pv.Variants != 2 || a.Variant == b.Variant || a.Variant == 0 || b.Variant == 0 {
		t.Errorf("variants=%d (%d, %d)", pv.Variants, a.Variant, b.Variant)
	}
	// The per-skill mark the hub always had is still there.
	if len(b.Skills) == 0 || !b.Skills[0].Edited {
		t.Errorf("skill not marked edited: %+v", b.Skills)
	}

	br := findLib(t, lib, "browser")
	if c := copyOf(t, br, "bomclaw"); c.Original || !reflect.DeepEqual(c.Changes, []string{"+1 file"}) {
		t.Errorf("browser with an added file: original=%v changes=%v", c.Original, c.Changes)
	}
	if br.Variants != 2 {
		t.Errorf("browser variants = %d", br.Variants)
	}
}

// An agent's old `only:` pin is a use too, the pinning agent's alone; a
// global mark is listed by agent. A plugin of an agent's own is not bundled
// and its copy has nothing to be the original of.
func TestLibraryPinsAndGlobal(t *testing.T) {
	deps, wsA, _ := hubFixture(t)
	root := t.TempDir()
	film, err := deps.Coord.CreateProject("Phim", "films", "owner", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	writePlugin(t, filepath.Join(wsA, "plugins", "game-kit"), "description: games\n")
	st, err := plugins.LoadState(wsA)
	if err != nil {
		t.Fatal(err)
	}
	st.SetOnly("game-kit", []string{film.Workspace})
	st.SetGlobal("preview", true)
	if err := st.Save(wsA); err != nil {
		t.Fatal(err)
	}
	lib := library(t, deps)

	gk := findLib(t, lib, "game-kit")
	if gk.Bundled || gk.Tier != TierLibrary || len(gk.UsedIn) != 1 {
		t.Fatalf("game-kit: %+v", gk)
	}
	u := gk.UsedIn[0]
	if u.How != UsePinned || u.By != "bomclaw" || u.Project.ChannelID != film.ID {
		t.Fatalf("pin: %+v", u)
	}
	if len(u.Agents) != 1 || u.Agents[0].AgentID != "bomclaw" || u.Agents[0].Status != plugins.Active {
		t.Errorf("pinned status: %+v", u.Agents)
	}
	if c := copyOf(t, gk, "bomclaw"); c.Original || c.Changes != nil {
		t.Errorf("own plugin: original=%v changes=%v", c.Original, c.Changes)
	}
	if pv := findLib(t, lib, "preview"); !reflect.DeepEqual(pv.Global, []string{"bomclaw"}) {
		t.Errorf("preview global = %v", pv.Global)
	}

	// The plugin goes, the pin stays: said once, as a warning, not a row.
	if err := os.RemoveAll(filepath.Join(wsA, "plugins", "game-kit")); err != nil {
		t.Fatal(err)
	}
	lib = library(t, deps)
	for _, p := range lib.Plugins {
		if p.Name == "game-kit" {
			t.Errorf("a pin with no plugin is a row: %+v", p)
		}
	}
	want := `bomclaw: plugins.yaml ghim "game-kit" vào Phim, nhưng agent không còn plugin này`
	if !reflect.DeepEqual(lib.Warnings, []string{want}) {
		t.Errorf("warnings = %q", lib.Warnings)
	}
}

// An agent registered before workspaces were recorded is listed with why it
// has nothing, and does not take the page down.
func TestLibraryAgentWithoutWorkspace(t *testing.T) {
	deps, _, _ := hubFixture(t)
	if err := deps.Coord.RegisterAgent(coord.Agent{ID: "ghost", DisplayName: "ghost"}); err != nil {
		t.Fatal(err)
	}
	lib := library(t, deps)
	var ghost *LibraryAgent
	for i := range lib.Agents {
		if lib.Agents[i].AgentID == "ghost" {
			ghost = &lib.Agents[i]
		}
	}
	if ghost == nil || ghost.Error == "" {
		t.Fatalf("ghost: %+v", lib.Agents)
	}
	if pv := findLib(t, lib, "preview"); len(pv.Copies) != 2 {
		t.Errorf("preview copies = %d", len(pv.Copies))
	}
}

// The library names every agent's workspace and every workspace's projects:
// answered by the dashboard, and the operator's alone, like plugins.list.
func TestLibraryIsDetachedAndOperatorOnly(t *testing.T) {
	if !DetachedMethods["plugins.library"] {
		t.Error("plugins.library is not answered by the dashboard")
	}
	if memberMethods["plugins.library"] {
		t.Error("plugins.library is open to workspace members")
	}
	deps, _, _ := hubFixture(t)
	member := &auth.Identity{AccountID: "binh", WorkspaceID: coord.DefaultWorkspaceID, Role: coord.RoleMember}
	if err := Authorize(deps, member, "plugins.library", nil); !errors.Is(err, ErrForbidden) {
		t.Errorf("member: %v", err)
	}
}

func TestContentDigest(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	for _, d := range []string{a, b} {
		writePlugin(t, d, "description: x\n")
		if err := os.MkdirAll(filepath.Join(d, "node_modules", "dep"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(b, "node_modules", "dep", "index.js"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if contentDigest(a) == "" || contentDigest(a) != contentDigest(b) {
		t.Errorf("dependencies counted: %q vs %q", contentDigest(a), contentDigest(b))
	}
	if err := os.WriteFile(filepath.Join(b, "SKILL.md"), []byte("---\nname: x\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if contentDigest(a) == contentDigest(b) {
		t.Error("a SKILL.md changed nothing")
	}
	// A plugin a project links in is read through the link.
	link := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(b, link); err != nil {
		t.Fatal(err)
	}
	if contentDigest(link) != contentDigest(b) {
		t.Error("link read differently")
	}
	if contentDigest(filepath.Join(t.TempDir(), "missing")) != "" {
		t.Error("a missing folder has a digest")
	}
}
