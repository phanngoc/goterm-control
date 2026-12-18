package main

import (
	"os"
	"os/exec"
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

// `bomclaw plugins install --project <room>` fetches what the project's
// bomclaw.json declares by source into the machine library, once; a scoped
// listing in the project then has it active, untrusted until the project
// trusts it (the task's acceptance, through the real command).
func TestPluginsInstallForProjectCLI(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "coord.db")
	db, err := coord.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	p, proj := testProject(t, db, "kits")

	repo := t.TempDir()
	gitIn := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	gitIn("init", "-q", "-b", "main")
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(repo, "kits", "forge", plugins.File), "name: forge\ndescription: Forge.\nmcp:\n  forge: {command: \"${plugin_dir}/bin/forge\"}\n", 0o644)
	write(filepath.Join(repo, "kits", "forge", "bin", "forge"), "#!/bin/sh\n", 0o755)
	gitIn("add", ".")
	gitIn("commit", "-q", "-m", "v1")
	gitIn("tag", "v1.0.0")
	write(filepath.Join(proj, plugins.ProjectFile), `{"plugins": [{"name": "forge", "source": "file://`+filepath.ToSlash(repo)+`#kits/forge", "ref": "v1.0.0"}]}`, 0o644)

	lib := filepath.Join(dir, "library")
	ws := t.TempDir()
	// A person in their own terminal: runCLI is an agent's turn otherwise.
	env := []string{plugins.LibraryEnv + "=" + lib, "BOMCLAW_AGENT_ID="}

	// A guest workspace's turn does not fetch for another workspace's room:
	// the library is the whole machine's (as enable, review #388 M5)…
	guest := append([]string{`BOMCLAW_SCOPE={"workspace":"w_guest","agent":"bomclaw","via":"turn"}`}, env...)
	if out, errOut, code := runCLIEnv(t, dbPath, guest, "plugins", "install", "--project", p.ID); code == 0 || !strings.Contains(errOut, "not reachable") {
		t.Fatalf("a guest turn installed for %s: exit %d\n%s\n%s", p.ID, code, out, errOut)
	}
	// …nor for a folder: the owner's turns read what it would put there
	// (review #396 I2).
	if out, errOut, code := runCLIEnv(t, dbPath, guest, "plugins", "install", "--project", proj); code == 0 || !strings.Contains(errOut, "owner's projects only") {
		t.Fatalf("a guest turn installed for a folder: exit %d\n%s\n%s", code, out, errOut)
	}
	// An agent's turn fetches anonymously: https only, so the file:// source
	// here is refused, with a word on who installs it (review #396 I4).
	turn := []string{plugins.LibraryEnv + "=" + lib}
	if out, errOut, code := runCLIEnv(t, dbPath, turn, "plugins", "install", "--project", p.ID); code != 1 ||
		!strings.Contains(out, "failed") || !strings.Contains(errOut, "installed by a person") {
		t.Fatalf("a turn fetched with the user's git: exit %d\n%s\n%s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(lib, "forge@v1.0.0")); !os.IsNotExist(err) {
		t.Fatalf("the refused installs touched the library: %v", err)
	}

	out, errOut, code := runCLIEnv(t, dbPath, env, "plugins", "install", "--project", p.ID)
	if code != 0 || !strings.Contains(out, "forge@v1.0.0") || !strings.Contains(out, "installed") {
		t.Fatalf("install: exit %d\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(errOut, "plugins trust forge --project "+p.ID) {
		t.Errorf("no word on trusting its code: %q", errOut)
	}
	if _, err := os.Stat(filepath.Join(lib, "forge@v1.0.0", plugins.File)); err != nil {
		t.Fatalf("not in the library: %v", err)
	}

	out, errOut, code = runCLIEnv(t, dbPath, env, "plugins", "list", "--scoped", "--project", p.ID, "--workspace", ws)
	if code != 0 {
		t.Fatalf("list: exit %d: %s", code, errOut)
	}
	var row string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "forge ") {
			row = line
		}
	}
	if !strings.Contains(row, "installed") || !strings.Contains(row, "active (untrusted)") {
		t.Fatalf("scoped list row = %q\n%s", row, out)
	}

	out, errOut, code = runCLIEnv(t, dbPath, env, "plugins", "install", "--project", p.ID)
	if code != 0 || !strings.Contains(out, "present") || strings.Contains(errOut, "no room of the owner's") {
		t.Fatalf("second install: exit %d\n%s\n%s", code, out, errOut)
	}
	// A folder that is no room: installed, but its turns will not read it.
	loose := t.TempDir()
	write(filepath.Join(loose, plugins.ProjectFile), `{"plugins": [{"name": "forge", "source": "file://`+filepath.ToSlash(repo)+`#kits/forge", "ref": "v1.0.0"}]}`, 0o644)
	if out, errOut, code := runCLIEnv(t, dbPath, env, "plugins", "install", "--project", loose); code != 0 || !strings.Contains(errOut, "no room of the owner's workspace") {
		t.Fatalf("a folder that is no room: exit %d\n%s\n%s", code, out, errOut)
	}

	// A source that cannot be used: exit 1, and the reason.
	write(filepath.Join(proj, plugins.ProjectFile), `{"plugins": [{"name": "bad", "source": "/a/folder"}]}`, 0o644)
	out, _, code = runCLIEnv(t, dbPath, env, "plugins", "install", "--project", proj)
	if code != 1 || !strings.Contains(out, "failed") {
		t.Fatalf("bad source: exit %d\n%s", code, out)
	}
}
