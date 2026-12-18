package gateway

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/plugins"
)

func writeTestFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// codePlugin writes a project plugin with a command in bin/ and, when mcp is
// set, an MCP server running it.
func codePlugin(t *testing.T, project, name string, mcp bool) string {
	t.Helper()
	dir := filepath.Join(project, plugins.ProjectDir, name)
	manifest := "name: " + name + "\ndescription: " + name + " tools\n"
	if mcp {
		manifest += "mcp:\n  " + name + ": {command: \"${plugin_dir}/bin/" + name + "\", args: [mcp]}\n"
	}
	writeTestFile(t, filepath.Join(dir, plugins.File), manifest, 0o644)
	writeTestFile(t, filepath.Join(dir, "bin", name), "#!/bin/sh\necho "+name+"\n", 0o755)
	return dir
}

// linkedGameStudio lays game-studio out as ch_arcade does: in a vendored
// repo, linked from the project's .agents/plugins.
func linkedGameStudio(t *testing.T, project string) {
	t.Helper()
	codePlugin(t, filepath.Join(project, "platform"), "game-studio", true)
	if err := os.MkdirAll(filepath.Join(project, plugins.ProjectDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "..", "platform", plugins.ProjectDir, "game-studio"),
		filepath.Join(project, plugins.ProjectDir, "game-studio")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
}

func registerAgent(t *testing.T, db *coord.DB, id string, trust ...string) string {
	t.Helper()
	ws := t.TempDir()
	if len(trust) > 0 {
		st := plugins.State{}
		for _, n := range trust {
			st.SetTrusted(n, true)
		}
		if err := st.Save(ws); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.RegisterAgent(coord.Agent{ID: id, Workspace: ws}); err != nil {
		t.Fatal(err)
	}
	return ws
}

func project(t *testing.T, db *coord.DB, name string) *coord.Channel {
	t.Helper()
	c, err := db.CreateProject(name, "", coord.OwnerUserID, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// trustedIn says whether the agent's turn in dir may run plugin's code.
func trustedIn(t *testing.T, ws, dir, plugin string) bool {
	t.Helper()
	p := plugins.Load(ws, dir).Find(plugin)
	if p == nil {
		t.Fatalf("no %s in %s", plugin, dir)
	}
	return !p.Untrusted
}

// One `bomclaw plugins trust game-studio --project ch_arcade` and every
// agent in the arcade has game-studio's MCP server.
func TestTrustPluginForProjectReachesEveryAgent(t *testing.T) {
	db := testCoordDB(t)
	plugins.SetTrustLookup(PluginTrustLookup(db))
	t.Cleanup(func() { plugins.SetTrustLookup(nil) })
	arcade := project(t, db, "arcade")
	linkedGameStudio(t, arcade.Workspace)
	agents := []string{registerAgent(t, db, "bomclaw"), registerAgent(t, db, "bomclaw2"), registerAgent(t, db, "bomclaw3")}
	for _, ws := range agents {
		if trustedIn(t, ws, arcade.Workspace, "game-studio") {
			t.Fatal("trusted before anybody trusted it")
		}
	}

	tr, err := TrustPluginForProject(db, "ch_arcade", "game-studio", coord.OwnerUserID, "")
	if err != nil {
		t.Fatal(err)
	}
	if tr.ChannelID != "ch_arcade" || !strings.HasPrefix(tr.Fingerprint, plugins.FingerprintPrefix) || tr.TrustedBy != coord.OwnerUserID {
		t.Fatalf("row = %+v", tr)
	}
	for i, ws := range agents {
		k := plugins.Load(ws, arcade.Workspace)
		if p := k.Find("game-studio"); p.Status != plugins.Active || p.Untrusted || p.TrustedBy != plugins.TrustedByProject {
			t.Fatalf("agent %d: %s untrusted=%v by=%q", i+1, p.Status, p.Untrusted, p.TrustedBy)
		}
		if _, ok := k.Servers["game-studio"]; !ok {
			t.Fatalf("agent %d: no MCP server: %v", i+1, k.Servers)
		}
	}
	// The hub shows it as the turns see it.
	rows, _ := hubPlugins(agents[1], projectRooms(Deps{Coord: db}))
	found := false
	for _, h := range rows {
		if h.Name == "game-studio" && h.Project != nil {
			found = true
			if !h.Trusted || h.Untrusted || h.TrustedBy != plugins.TrustedByProject {
				t.Errorf("hub row: trusted=%v untrusted=%v by=%q", h.Trusted, h.Untrusted, h.TrustedBy)
			}
		}
	}
	if !found {
		t.Error("the hub does not list the project's game-studio")
	}

	// Untrust withdraws it from everyone; a folder names the project too.
	if _, gone, err := UntrustPluginForProject(db, arcade.Workspace, "game-studio", coord.OwnerUserID); err != nil || !gone {
		t.Fatalf("untrust: %v %v", gone, err)
	}
	for _, ws := range agents {
		if trustedIn(t, ws, arcade.Workspace, "game-studio") {
			t.Fatal("still trusted after the project withdrew it")
		}
	}
}

// Who may say yes: an owner or admin of the project's workspace.
func TestTrustPluginForProjectNeedsAnAdmin(t *testing.T) {
	db := testCoordDB(t)
	arcade := project(t, db, "arcade")
	codePlugin(t, arcade.Workspace, "game-studio", true)
	writeTestFile(t, filepath.Join(arcade.Workspace, plugins.ProjectDir, "notes", plugins.File),
		"name: notes\nprompt: Read the notes.\n", 0o644)
	if err := db.AddWorkspaceMember(coord.DefaultWorkspaceID, coord.MemberUser, "u_admin", coord.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := db.AddWorkspaceMember(coord.DefaultWorkspaceID, coord.MemberUser, "u_member", coord.RoleMember); err != nil {
		t.Fatal(err)
	}

	for _, by := range []string{"u_member", "u_stranger", ""} {
		if _, err := TrustPluginForProject(db, "ch_arcade", "game-studio", by, ""); !errors.Is(err, ErrNotProjectAdmin) {
			t.Errorf("%q trusted a plugin: %v", by, err)
		}
		if _, _, err := UntrustPluginForProject(db, "ch_arcade", "game-studio", by); !errors.Is(err, ErrNotProjectAdmin) {
			t.Errorf("%q untrusted a plugin: %v", by, err)
		}
	}
	if list, _ := db.ProjectPluginTrust("ch_arcade"); len(list) != 0 {
		t.Fatalf("a refused trust was recorded: %+v", list)
	}
	if _, err := TrustPluginForProject(db, "arcade", "game-studio", "u_admin", ""); err != nil {
		t.Errorf("an admin was refused: %v", err)
	}
	for _, c := range []struct{ name, want string }{
		{"missing", "no plugin"},
		{"notes", "nothing to trust"},
	} {
		if _, err := TrustPluginForProject(db, "ch_arcade", c.name, coord.OwnerUserID, ""); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	if _, err := TrustPluginForProject(db, "ch_nowhere", "game-studio", coord.OwnerUserID, ""); err == nil {
		t.Error("a room that does not exist was accepted")
	}
}

// The migration keeps every trust that was in effect: any agent whose turn
// in a project could run a plugin's code before can after — and so can
// every other agent there, since the decision is now the project's.
func TestMigratePluginTrustKeepsWhatWasTrusted(t *testing.T) {
	db := testCoordDB(t)
	arcade, film, docs := project(t, db, "arcade"), project(t, db, "phim"), project(t, db, "docs")
	linkedGameStudio(t, arcade.Workspace)
	codePlugin(t, film.Workspace, "film-studio", true)
	codePlugin(t, film.Workspace, "remotion-video", false) // nobody trusts it
	writeTestFile(t, filepath.Join(docs.Workspace, plugins.ProjectDir, "task-flow", plugins.File),
		"name: task-flow\nprompt: Work by ticket.\n", 0o644) // no code: needs no trust
	// A customer's repo with a plugin bearing a trusted name.
	guest, err := db.CreateWorkspace("Khach", "khach-test", "u_guest")
	if err != nil {
		t.Fatal(err)
	}
	guestProj, err := db.CreateProjectIn(guest.ID, "du-an", "", "u_guest", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	codePlugin(t, guestProj.Workspace, "film-studio", true)

	agents := map[string]string{
		"bomclaw":  registerAgent(t, db, "bomclaw", "film-studio", "game-studio", "task-flow", "gone-plugin"),
		"bomclaw2": registerAgent(t, db, "bomclaw2", "film-studio"),
		"bomclaw3": registerAgent(t, db, "bomclaw3"),
	}
	owned := []*coord.Channel{arcade, film, docs}

	// Before: trust as it always was — each agent's list, by name.
	plugins.SetTrustLookup(nil)
	type key struct{ agent, project, plugin string }
	before := map[key]bool{}
	for id, ws := range agents {
		for _, c := range owned {
			for _, p := range plugins.Load(ws, c.Workspace).Plugins {
				if p.NeedsTrust() && !p.Untrusted {
					before[key{id, c.ID, p.Name}] = true
				}
			}
		}
	}
	if !before[key{"bomclaw", "ch_arcade", "game-studio"}] || before[key{"bomclaw2", "ch_arcade", "game-studio"}] {
		t.Fatalf("fixture is not the 17/12 situation: %v", before)
	}

	InstallPluginTrust(db)
	t.Cleanup(func() { plugins.SetTrustLookup(nil) })

	for k := range before {
		c, _ := db.GetChannel(k.project)
		if !trustedIn(t, agents[k.agent], c.Workspace, k.plugin) {
			t.Errorf("%s lost its trust in %s/%s", k.agent, k.project, k.plugin)
		}
	}
	for id, ws := range agents {
		if !trustedIn(t, ws, arcade.Workspace, "game-studio") || !trustedIn(t, ws, film.Workspace, "film-studio") {
			t.Errorf("%s: the project's trust did not reach it", id)
		}
		if trustedIn(t, ws, film.Workspace, "remotion-video") {
			t.Errorf("%s: a plugin nobody trusted became trusted", id)
		}
		if trustedIn(t, ws, guestProj.Workspace, "film-studio") {
			t.Errorf("%s: a customer's plugin was trusted because a host agent trusted its name", id)
		}
	}
	rows, _ := db.AllProjectPluginTrust()
	got := map[string]string{}
	for _, r := range rows {
		got[r.ChannelID+"/"+r.Plugin] = r.TrustedBy
	}
	want := map[string]string{
		"ch_arcade/game-studio": "migrated:bomclaw",
		"ch_phim/film-studio":   "migrated:bomclaw,bomclaw2",
	}
	if len(got) != len(want) {
		t.Fatalf("rows = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s trusted_by = %q, want %q", k, got[k], v)
		}
	}

	// Once per database: a project that withdraws a migrated trust keeps it
	// withdrawn when the next gateway starts.
	if _, err := db.UntrustProjectPlugin("ch_arcade", "game-studio"); err != nil {
		t.Fatal(err)
	}
	if added, err := MigratePluginTrust(db); err != nil || len(added) != 0 {
		t.Fatalf("second run: %v %v", added, err)
	}
	if trustedIn(t, agents["bomclaw"], arcade.Workspace, "game-studio") {
		t.Error("the migration ran again and undid the project's untrust")
	}
}

// One plugin anywhere that cannot be fingerprinted does not keep the
// migration open: if it did, the next CLI call or gateway start would re-add
// every row that is missing — including the one the owner just untrusted.
func TestMigrationWithAnUnreadablePluginDoesNotUndoUntrust(t *testing.T) {
	db := testCoordDB(t)
	plugins.SetTrustLookup(PluginTrustLookup(db))
	t.Cleanup(func() { plugins.SetTrustLookup(nil) })

	arcade := project(t, db, "arcade")
	codePlugin(t, arcade.Workspace, "game-studio", true)
	other := project(t, db, "other")
	dir := codePlugin(t, other.Workspace, "broken-fp", true)
	bad := filepath.Join(dir, "bin", "secret")
	writeTestFile(t, bad, "x", 0o755)
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(bad, 0o644) })
	if f, err := os.Open(bad); err == nil {
		f.Close()
		t.Skip("running as a user who reads mode-000 files")
	}
	ws := registerAgent(t, db, "bomclaw", "game-studio", "broken-fp")

	if _, err := MigratePluginTrust(db); err == nil {
		t.Fatal("the unreadable plugin was not reported")
	}
	if done, _ := db.MetaDone(pluginTrustMigratedKey); !done {
		t.Fatal("migration not marked done after reporting the plugin it could not read")
	}
	if !trustedIn(t, ws, arcade.Workspace, "game-studio") {
		t.Fatal("migration did not keep game-studio trusted")
	}
	if trustedIn(t, ws, other.Workspace, "broken-fp") {
		t.Fatal("a plugin that could not be fingerprinted is trusted")
	}

	if _, gone, err := UntrustPluginForProject(db, "ch_arcade", "game-studio", coord.OwnerUserID); err != nil || !gone {
		t.Fatalf("untrust: gone=%v err=%v", gone, err)
	}
	for i := 0; i < 2; i++ { // the next CLI call, the next gateway start
		InstallPluginTrust(db)
		if trustedIn(t, ws, arcade.Workspace, "game-studio") {
			t.Fatal("the owner's untrust was undone by the migration running again")
		}
	}
}

// A decision made before the migration ever ran on this database runs it
// first, so the migration cannot come after and overrule it.
func TestUntrustBeforeMigrationRunsItFirst(t *testing.T) {
	db := testCoordDB(t)
	plugins.SetTrustLookup(PluginTrustLookup(db))
	t.Cleanup(func() { plugins.SetTrustLookup(nil) })

	arcade := project(t, db, "arcade")
	codePlugin(t, arcade.Workspace, "game-studio", true)
	ws := registerAgent(t, db, "bomclaw", "game-studio")

	if _, _, err := UntrustPluginForProject(db, "ch_arcade", "game-studio", coord.OwnerUserID); err != nil {
		t.Fatal(err)
	}
	if done, _ := db.MetaDone(pluginTrustMigratedKey); !done {
		t.Fatal("untrust did not run the migration first")
	}
	InstallPluginTrust(db)
	if trustedIn(t, ws, arcade.Workspace, "game-studio") {
		t.Fatal("a migration after the untrust overruled it")
	}
}
