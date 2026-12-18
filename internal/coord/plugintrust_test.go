package coord

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProjectPluginTrustRoundTrip(t *testing.T) {
	db := testDB(t)
	if err := db.TrustProjectPlugin(PluginTrust{ChannelID: "ch_a", Plugin: "game-studio"}); err == nil {
		t.Fatal("a trust without a fingerprint was accepted")
	}
	if err := db.TrustProjectPlugin(PluginTrust{ChannelID: "ch_a", Plugin: "game-studio", Fingerprint: "sha256:1", TrustedBy: "u_owner"}); err != nil {
		t.Fatal(err)
	}
	// A second yes replaces the first: the fingerprint is the newest.
	if err := db.TrustProjectPlugin(PluginTrust{ChannelID: "ch_a", Plugin: "game-studio", Fingerprint: "sha256:2", TrustedBy: "u_owner"}); err != nil {
		t.Fatal(err)
	}
	// AddProjectPluginTrust never overwrites a decision already made.
	added, err := db.AddProjectPluginTrust(PluginTrust{ChannelID: "ch_a", Plugin: "game-studio", Fingerprint: "sha256:old", TrustedBy: "migrated"})
	if err != nil || added {
		t.Fatalf("add over an existing row: added=%v err=%v", added, err)
	}
	if added, err := db.AddProjectPluginTrust(PluginTrust{ChannelID: "ch_b", Plugin: "game-studio", Fingerprint: "sha256:b"}); err != nil || !added {
		t.Fatalf("add a new row: added=%v err=%v", added, err)
	}
	list, err := db.ProjectPluginTrust("ch_a")
	if err != nil || len(list) != 1 || list[0].Fingerprint != "sha256:2" || list[0].TrustedAt.IsZero() {
		t.Fatalf("ch_a trust = %+v, %v", list, err)
	}
	all, _ := db.AllProjectPluginTrust()
	if len(all) != 2 {
		t.Fatalf("all = %+v", all)
	}
	if gone, err := db.UntrustProjectPlugin("ch_a", "game-studio"); err != nil || !gone {
		t.Fatalf("untrust: %v %v", gone, err)
	}
	if gone, _ := db.UntrustProjectPlugin("ch_a", "game-studio"); gone {
		t.Fatal("untrusting twice reported a removal")
	}
	if list, _ := db.ProjectPluginTrust("ch_a"); len(list) != 0 {
		t.Fatalf("after untrust: %+v", list)
	}
}

func TestProjectForDir(t *testing.T) {
	db := testDB(t)
	root := t.TempDir()
	arcade, err := db.CreateProject("arcade", "", "u_owner", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A project nested inside another: the deeper one owns its folder.
	inner := filepath.Join(arcade.Workspace, "platform")
	c2, err := db.CreateChannel("ch_platform", "platform", ChannelPublic, "", "u_owner", nil)
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(inner, 0o755)
	db.conn.Exec(`UPDATE channels SET workspace = ? WHERE id = ?`, StorePath(inner), c2.ID)
	gone, _ := db.CreateProject("gone", "", "u_owner", root, nil)
	if err := db.ArchiveChannel(gone.ID); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "arcade-link")
	if err := os.Symlink(arcade.Workspace, link); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ dir, want string }{
		{arcade.Workspace, "ch_arcade"},
		{filepath.Join(arcade.Workspace, "games", "tank"), "ch_arcade"},
		{inner, "ch_platform"},
		{filepath.Join(inner, "packages"), "ch_platform"},
		{link, "ch_arcade"},               // reached through a symlink
		{arcade.Workspace + "-other", ""}, // a prefix of the name is not inside
		{gone.Workspace, ""},              // archived rooms own nothing
		{root, ""},
		{"", ""},
	} {
		c, err := db.ProjectForDir(tc.dir)
		if err != nil {
			t.Fatalf("%s: %v", tc.dir, err)
		}
		got := ""
		if c != nil {
			got = c.ID
		}
		if got != tc.want {
			t.Errorf("ProjectForDir(%s) = %q, want %q", tc.dir, got, tc.want)
		}
	}
}

func TestMetaDone(t *testing.T) {
	db := testDB(t)
	if done, err := db.MetaDone("job_x"); err != nil || done {
		t.Fatalf("before: %v %v", done, err)
	}
	if err := db.MarkMetaDone("job_x"); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkMetaDone("job_x"); err != nil {
		t.Fatal(err)
	}
	if done, err := db.MetaDone("job_x"); err != nil || !done {
		t.Fatalf("after: %v %v", done, err)
	}
}

// macOS and Windows file systems ignore case, so a turn (or a shell) in
// ~/goterm-projects/ARCADE is in ch_arcade, not in no project at all.
func TestProjectForDirIgnoresCaseWhereTheFileSystemDoes(t *testing.T) {
	if !caseInsensitivePaths {
		t.Skip("case-sensitive paths here")
	}
	db := testDB(t)
	arcade, err := db.CreateProject("arcade", "", "u_owner", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	upper := filepath.Join(filepath.Dir(arcade.Workspace), "ARCADE", "games")
	c, err := db.ProjectForDir(upper)
	if err != nil || c == nil || c.ID != "ch_arcade" {
		t.Fatalf("ProjectForDir(%s) = %+v, %v", upper, c, err)
	}
	if c, _ := db.ProjectForDir(filepath.Join(filepath.Dir(arcade.Workspace), "ARCADEX")); c != nil {
		t.Fatalf("a longer name matched: %s", c.ID)
	}
}
