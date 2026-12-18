package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/plugins"
)

// `bomclaw plugins enable preview --project ch_trading` adds "preview" to the
// project's bomclaw.json, found through its room id, and leaves every other
// key as it was, where it was.
func TestEnableForProjectWritesBomclawJSON(t *testing.T) {
	db := threadTestDB(t)
	p, dir := testProject(t, db, "trading")
	orig := `{
  "connectors": [
    "stripe"
  ],
  "preview": {
    "static": "web"
  }
}
`
	if err := os.WriteFile(filepath.Join(dir, plugins.ProjectFile), []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir() // an agent with the bundled preview
	if err := os.MkdirAll(filepath.Join(ws, plugins.Dir, "preview"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, plugins.Dir, "preview", plugins.File), []byte("description: Make it runnable.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, notes, err := enableForProject(db, p.ID, "preview", true, ws)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "preview enabled for "+p.ID) {
		t.Errorf("out = %q", out)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "project_scoped is off") {
		t.Errorf("notes = %q, want the flag-off note only", notes)
	}
	got, _ := os.ReadFile(filepath.Join(dir, plugins.ProjectFile))
	if string(got) != `{
  "connectors": [
    "stripe"
  ],
  "preview": {
    "static": "web"
  },
  "plugins": [
    "preview"
  ]
}
` {
		t.Fatalf("bomclaw.json:\n%s", got)
	}

	// Again: nothing changes. Then off, by folder: back to the original.
	if out, _, err := enableForProject(db, p.ID, "preview", true, ws); err != nil || !strings.Contains(out, "already enabled") {
		t.Fatalf("twice: %q %v", out, err)
	}
	if out, _, err := enableForProject(db, dir, "preview", false, ws); err != nil || !strings.Contains(out, "disabled for") {
		t.Fatalf("disable by folder: %q %v", out, err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, plugins.ProjectFile)); string(got) != orig {
		t.Fatalf("after disable:\n%s", got)
	}
}

func TestEnableForProjectRefusals(t *testing.T) {
	db := threadTestDB(t)
	p, dir := testProject(t, db, "arcade")
	ws := t.TempDir()
	// The repo's own plugin needs no entry, and core needs none either.
	if err := os.MkdirAll(filepath.Join(dir, plugins.ProjectDir, "game-studio"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, plugins.ProjectDir, "game-studio", plugins.File), []byte("description: Games.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"game-studio", "wiki"} {
		out, _, err := enableForProject(db, p.ID, name, true, ws)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(dir, plugins.ProjectFile)); err == nil {
			t.Fatalf("%s: bomclaw.json written (%s)", name, out)
		}
	}
	// Unknown room, bad name.
	if _, _, err := enableForProject(db, "ch_nope", "preview", true, ws); err == nil {
		t.Error("an unknown room was accepted")
	}
	if _, _, err := enableForProject(db, p.ID, "../x", true, ws); err == nil {
		t.Error("a bad name was accepted")
	}
	// A name no agent has is written, with a note that it is missing.
	_, notes, err := enableForProject(db, p.ID, "ghost", true, ws)
	if err != nil || !strings.Contains(strings.Join(notes, ";"), "no plugin named ghost") {
		t.Fatalf("ghost: %q %v", notes, err)
	}
}

// testProject is a project room and its folder, made.
func testProject(t *testing.T, db *coord.DB, name string) (*coord.Channel, string) {
	t.Helper()
	p, err := db.CreateProject(name, "", "owner", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.Workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	return p, p.Workspace
}

func TestCLIProjectScoped(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfg, []byte("plugins:\n  project_scoped: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(plugins.ScopedEnv, "")
	os.Unsetenv(plugins.ScopedEnv)
	t.Setenv(plugins.WorkspaceEnv, "")
	os.Unsetenv(plugins.WorkspaceEnv)
	if !cliProjectScoped(cfg) {
		t.Error("the config's flag is not read")
	}
	if cliProjectScoped(filepath.Join(t.TempDir(), "none.yaml")) {
		t.Error("no config is on")
	}
	// In a turn: the gateway's word, never a config.yaml in the project.
	t.Setenv(plugins.WorkspaceEnv, t.TempDir())
	if cliProjectScoped(cfg) {
		t.Error("a turn of a gateway with the flag off read the folder's config")
	}
	t.Setenv(plugins.ScopedEnv, "1")
	if !cliProjectScoped(filepath.Join(t.TempDir(), "none.yaml")) {
		t.Error("the turn's variable is not read")
	}
}

// Inside a turn, `enable --project <room>` reaches only the rooms of the
// turn's workspace: the file it edits is read by every agent working there
// (review #388 M5).
func TestEnableForProjectHeldToTheTurnsWorkspace(t *testing.T) {
	db := threadTestDB(t)
	p, dir := testProject(t, db, "trading")
	ws := t.TempDir()
	scopeOnce.Do(func() {})
	t.Cleanup(func() { scopeVal = nil })

	scopeVal = &coord.Scope{Workspace: "w_guest", Agent: "bomclaw"}
	if _, _, err := enableForProject(db, p.ID, "preview", true, ws); err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("a guest workspace's turn edited %s: %v", p.ID, err)
	}
	if _, err := os.Stat(filepath.Join(dir, plugins.ProjectFile)); !os.IsNotExist(err) {
		t.Fatal("the refused call wrote bomclaw.json")
	}

	scopeVal = &coord.Scope{Workspace: coord.DefaultWorkspaceID, Agent: "bomclaw"}
	if out, _, err := enableForProject(db, p.ID, "preview", true, ws); err != nil || !strings.Contains(out, "enabled for") {
		t.Fatalf("own workspace's turn: %q %v", out, err)
	}
}
