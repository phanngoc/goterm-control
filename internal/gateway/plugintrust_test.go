package gateway

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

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

// staleNotices are the lines the plugin system wrote in a room.
func staleNotices(t *testing.T, db *coord.DB, room string) []coord.ChannelMessage {
	t.Helper()
	msgs, err := db.ChannelMessages(room, 500, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var out []coord.ChannelMessage
	for _, m := range msgs {
		if m.AuthorKind == coord.MemberAgent && m.AuthorID == PluginsAuthor {
			out = append(out, m)
		}
	}
	return out
}

// A trusted plugin whose code changes — a `git pull` in the vendored repo —
// goes back to untrusted with a reason, and the project's room is told once
// per new code: not on every turn, not once per agent or gateway, not while
// someone is trusting it again. Trusted again, it runs from the next turn.
func TestStaleTrustAnnouncedOnce(t *testing.T) {
	db := testCoordDB(t)
	InstallPluginTrust(db)
	t.Cleanup(func() { plugins.SetTrustLookup(nil); plugins.SetStaleTrustListener(nil) })
	arcade := project(t, db, "arcade")
	linkedGameStudio(t, arcade.Workspace)
	agents := []string{registerAgent(t, db, "bomclaw"), registerAgent(t, db, "bomclaw2"), registerAgent(t, db, "bomclaw3")}
	if _, err := TrustPluginForProject(db, "ch_arcade", "game-studio", coord.OwnerUserID, ""); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(arcade.Workspace, "platform", plugins.ProjectDir, "game-studio", "bin", "game-studio")
	pull := func(version string) { writeTestFile(t, bin, "#!/bin/sh\necho game-studio "+version+"\n", 0o755) }
	// Every agent's turns, several at once as three gateways would, and the
	// hub listing the room.
	turns := func() {
		var wg sync.WaitGroup
		for round := 0; round < 3; round++ {
			for _, ws := range agents {
				wg.Add(1)
				go func(ws string) { defer wg.Done(); plugins.Load(ws, arcade.Workspace) }(ws)
			}
		}
		wg.Wait()
		hubPlugins(agents[0], projectRooms(Deps{Coord: db}))
	}
	turns()
	if n := len(staleNotices(t, db, "ch_arcade")); n != 0 {
		t.Fatalf("%d notices while the code is the trusted code", n)
	}

	pull("v2")
	turns()
	notes := staleNotices(t, db, "ch_arcade")
	if len(notes) != 1 {
		t.Fatalf("after one change: %d notices, want 1", len(notes))
	}
	if body := notes[0].Body; !strings.Contains(body, "game-studio đổi code, cần trust lại: `bomclaw plugins trust game-studio --project ch_arcade`") ||
		!strings.Contains(body, "Code đổi từ lần trust ") || !strings.Contains(body, "(owner)") {
		t.Fatalf("notice = %q", body)
	}
	for _, ws := range agents {
		p := plugins.Load(ws, arcade.Workspace).Find("game-studio")
		if !p.Untrusted || !strings.HasPrefix(p.UntrustedReason, "code đổi từ lần trust ") || !strings.HasSuffix(p.UntrustedReason, "— cần trust lại") {
			t.Fatalf("untrusted=%v reason=%q", p.Untrusted, p.UntrustedReason)
		}
	}
	rows, _ := hubPlugins(agents[1], projectRooms(Deps{Coord: db}))
	for _, h := range rows {
		if h.Name == "game-studio" && h.Project != nil && (!h.Untrusted || h.UntrustedReason == "") {
			t.Errorf("hub row: untrusted=%v reason=%q", h.Untrusted, h.UntrustedReason)
		}
	}

	// The notice is a record: it mentions nobody, wakes nobody.
	var mentions int
	db.Conn().QueryRow(`SELECT COUNT(*) FROM channel_mentions WHERE message_id = ?`, notes[0].ID).Scan(&mentions)
	if mentions != 0 || strings.Contains(notes[0].Body, "@") {
		t.Fatalf("notice mentions %d members: %q", mentions, notes[0].Body)
	}

	// Another pull before anyone trusted it again: the room already knows.
	pull("v3")
	turns()
	if n := len(staleNotices(t, db, "ch_arcade")); n != 1 {
		t.Fatalf("after a second change: %d notices, want still 1", n)
	}

	// Trusting it again says nothing, and the next turn has it.
	if _, err := TrustPluginForProject(db, arcade.Workspace, "game-studio", coord.OwnerUserID, ""); err != nil {
		t.Fatal(err)
	}
	if n := len(staleNotices(t, db, "ch_arcade")); n != 1 {
		t.Fatalf("trusting again posted: %d notices", n)
	}
	for i, ws := range agents {
		k := plugins.Load(ws, arcade.Workspace)
		if p := k.Find("game-studio"); p.Untrusted || p.TrustedBy != plugins.TrustedByProject || p.UntrustedReason != "" {
			t.Fatalf("agent %d after trusting again: untrusted=%v by=%q reason=%q", i+1, p.Untrusted, p.TrustedBy, p.UntrustedReason)
		}
		if _, ok := k.Servers["game-studio"]; !ok {
			t.Fatalf("agent %d after trusting again: no MCP server", i+1)
		}
	}
	turns()
	if n := len(staleNotices(t, db, "ch_arcade")); n != 1 {
		t.Fatalf("turns on trusted code posted: %d notices", n)
	}

	// The next pull is news again — even back to code once announced.
	pull("v2")
	turns()
	if n := len(staleNotices(t, db, "ch_arcade")); n != 2 {
		t.Fatalf("after a change following the new trust: %d notices, want 2", n)
	}
}

// Two copies of a trusted project plugin that differ — two worktrees of the
// repo inside the project's folder — load in turn: the room hears once, not
// once per load (review of #386, I1).
func TestStaleTrustTwoCopiesAnnouncedOnce(t *testing.T) {
	db := testCoordDB(t)
	InstallPluginTrust(db)
	t.Cleanup(func() { plugins.SetTrustLookup(nil); plugins.SetStaleTrustListener(nil) })
	p := project(t, db, "arcade")
	codePlugin(t, p.Workspace, "gs", true)
	if _, err := TrustPluginForProject(db, "ch_arcade", "gs", coord.OwnerUserID, ""); err != nil {
		t.Fatal(err)
	}
	wtA, wtB := filepath.Join(p.Workspace, "wt-a"), filepath.Join(p.Workspace, "wt-b")
	codePlugin(t, wtA, "gs", true)
	codePlugin(t, wtB, "gs", true)
	writeTestFile(t, filepath.Join(wtA, plugins.ProjectDir, "gs", "bin", "gs"), "#!/bin/sh\necho A\n", 0o755)
	writeTestFile(t, filepath.Join(wtB, plugins.ProjectDir, "gs", "bin", "gs"), "#!/bin/sh\necho B\n", 0o755)
	ws := registerAgent(t, db, "bomclaw")
	for i := 0; i < 3; i++ {
		if a, b := plugins.Load(ws, wtA).Find("gs"), plugins.Load(ws, wtB).Find("gs"); !a.Untrusted || !b.Untrusted {
			t.Fatalf("stale copies ran: a=%v b=%v", !a.Untrusted, !b.Untrusted)
		}
	}
	if n := len(staleNotices(t, db, "ch_arcade")); n != 1 {
		t.Fatalf("6 loads over 2 stale copies: %d notices, want 1", n)
	}
}

// A plugin the agents installed and trust themselves still runs, though the
// project trusted another plugin of that name: nothing is off, so the room
// hears nothing (review of #386, I2).
func TestAgentTrustedNamesakeIsNotAnnounced(t *testing.T) {
	db := testCoordDB(t)
	InstallPluginTrust(db)
	t.Cleanup(func() { plugins.SetTrustLookup(nil); plugins.SetStaleTrustListener(nil) })
	p := project(t, db, "arcade")
	if err := db.TrustProjectPlugin(coord.PluginTrust{ChannelID: "ch_arcade", Plugin: "inst", Fingerprint: "sha256:other", TrustedBy: coord.OwnerUserID}); err != nil {
		t.Fatal(err)
	}
	install := func(ws, body string) {
		dir := filepath.Join(ws, plugins.Dir, "inst")
		writeTestFile(t, filepath.Join(dir, plugins.File), "name: inst\ndescription: x\n", 0o644)
		writeTestFile(t, filepath.Join(dir, plugins.SourceFile), "url: https://example.invalid/inst\n", 0o644)
		writeTestFile(t, filepath.Join(dir, "bin", "inst"), body, 0o755)
	}
	b2 := registerAgent(t, db, "bomclaw2", "inst")
	b3 := registerAgent(t, db, "bomclaw3", "inst")
	install(b2, "#!/bin/sh\necho v1\n")
	install(b3, "#!/bin/sh\necho v2\n")
	for i := 0; i < 3; i++ {
		for _, ws := range []string{b2, b3} {
			if pl := plugins.Load(ws, p.Workspace).Find("inst"); pl.Untrusted || pl.TrustedBy != plugins.TrustedByAgent || pl.TrustStale {
				t.Fatalf("untrusted=%v by=%q stale=%v", pl.Untrusted, pl.TrustedBy, pl.TrustStale)
			}
		}
	}
	if n := len(staleNotices(t, db, "ch_arcade")); n != 0 {
		t.Fatalf("%d notices about a plugin that still runs", n)
	}
}

// The person who trusted the plugin is named, not pinged: on a workspace
// whose owner has a username the notice still mentions nobody, and the reason
// reads their name (review of #386, M1).
func TestStaleTrustNoticeNamesWithoutMentioning(t *testing.T) {
	db := testCoordDB(t)
	if _, err := db.Conn().Exec(`UPDATE accounts SET username = 'ngoc' WHERE id = ?`, coord.OwnerUserID); err != nil {
		t.Fatal(err)
	}
	if a, err := db.AccountByID(coord.OwnerUserID); err != nil || a.Username != "ngoc" {
		if _, err := db.CreateAccount(coord.NewAccount{ID: coord.OwnerUserID, Username: "ngoc", PasswordHash: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	InstallPluginTrust(db)
	t.Cleanup(func() { plugins.SetTrustLookup(nil); plugins.SetStaleTrustListener(nil) })
	p := project(t, db, "arcade")
	codePlugin(t, p.Workspace, "gs", true)
	if _, err := TrustPluginForProject(db, "ch_arcade", "gs", coord.OwnerUserID, ""); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(p.Workspace, plugins.ProjectDir, "gs", "bin", "gs"), "#!/bin/sh\necho v2\n", 0o755)
	pl := plugins.Load(registerAgent(t, db, "bomclaw"), p.Workspace).Find("gs")
	if !strings.Contains(pl.UntrustedReason, "(ngoc)") {
		t.Fatalf("reason = %q", pl.UntrustedReason)
	}
	n := staleNotices(t, db, "ch_arcade")
	if len(n) != 1 {
		t.Fatalf("notices = %d", len(n))
	}
	var mentions int
	db.Conn().QueryRow(`SELECT COUNT(*) FROM channel_mentions WHERE message_id = ?`, n[0].ID).Scan(&mentions)
	if mentions != 0 || strings.Contains(n[0].Body, "@ngoc") {
		t.Fatalf("notice pings the truster: %d mention rows, body %q", mentions, n[0].Body)
	}
}
