package coord

import (
	"path/filepath"
	"testing"
)

// setHome points the home at dir on every OS (Windows reads USERPROFILE).
func setHome(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
}

// The database moves to another machine as it is: a project under the home,
// a customer's project under the workspaces root and a repo checkout are
// stored portably, and read back under the new machine's home and root.
func TestStoredPathsMoveWithTheDatabase(t *testing.T) {
	mac := t.TempDir()
	macHome, macRoot := filepath.Join(mac, "Users", "ngocp"), filepath.Join(mac, "Users", "ngocp", "bomclaw-ws")
	setHome(t, macHome)
	db := testDB(t)
	SetWorkspacesRoot(macRoot)
	t.Cleanup(func() { SetWorkspacesRoot("") })

	op, err := db.CreateProject("trading", "", "owner", filepath.Join(macHome, "goterm-projects"), nil)
	if err != nil {
		t.Fatal(err)
	}
	an, _ := db.CreateAccount(NewAccount{Username: "an", PasswordHash: "x"})
	w, _ := db.CreateWorkspace("Acme", "", an.ID)
	cust, err := db.CreateProjectIn(w.ID, "web", "", an.ID, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddRepo(op.ID, "acme/trading", filepath.Join(macHome, "goterm-workspace", "trading"), "main", "", "owner", true); err != nil {
		t.Fatal(err)
	}

	var raw string
	_ = db.conn.QueryRow(`SELECT workspace FROM channels WHERE id = ?`, op.ID).Scan(&raw)
	if raw != "~/goterm-projects/trading" {
		t.Fatalf("operator project stored as %q", raw)
	}
	_ = db.conn.QueryRow(`SELECT workspace FROM channels WHERE id = ?`, cust.ID).Scan(&raw)
	if raw != "@ws/"+w.ID+"/projects/web" {
		t.Fatalf("customer project stored as %q", raw)
	}

	// The VPS: another home, another root, the same rows.
	vps := t.TempDir()
	setHome(t, filepath.Join(vps, "home", "bomclaw"))
	SetWorkspacesRoot(filepath.Join(vps, "srv", "ws"))
	c, _ := db.GetChannel(op.ID)
	if want := filepath.Join(vps, "home", "bomclaw", "goterm-projects", "trading"); c.Workspace != want {
		t.Fatalf("operator project on the VPS: %q, want %q", c.Workspace, want)
	}
	c, _ = db.GetChannel(cust.ID)
	if want := filepath.Join(vps, "srv", "ws", w.ID, "projects", "web"); c.Workspace != want {
		t.Fatalf("customer project on the VPS: %q, want %q", c.Workspace, want)
	}
	repos, _ := db.ListRepos(op.ID)
	if len(repos) != 1 || repos[0].Path != filepath.Join(vps, "home", "bomclaw", "goterm-workspace", "trading") {
		t.Fatalf("repo checkout on the VPS: %+v", repos)
	}
}

// Rows written as absolute paths before v33 are rewritten once.
func TestMigratePortablePaths(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	db := testDB(t)
	SetWorkspacesRoot(filepath.Join(home, "bomclaw-ws"))
	t.Cleanup(func() { SetWorkspacesRoot("") })
	c, _ := db.CreateChannel("", "old", ChannelPublic, "", "owner", nil)
	abs := filepath.Join(home, "goterm-projects", "old")
	other := filepath.Join(t.TempDir(), "elsewhere", "x")
	if _, err := db.conn.Exec(`UPDATE channels SET workspace = ? WHERE id = ?`, abs, c.ID); err != nil {
		t.Fatal(err)
	}
	c2, _ := db.CreateChannel("", "other", ChannelPublic, "", "owner", nil)
	_, _ = db.conn.Exec(`UPDATE channels SET workspace = ? WHERE id = ?`, other, c2.ID)
	for i := 0; i < 2; i++ { // idempotent
		if err := db.migratePortablePaths(); err != nil {
			t.Fatal(err)
		}
	}
	var raw string
	_ = db.conn.QueryRow(`SELECT workspace FROM channels WHERE id = ?`, c.ID).Scan(&raw)
	if raw != "~/goterm-projects/old" {
		t.Fatalf("stored %q", raw)
	}
	if got, _ := db.GetChannel(c.ID); got.Workspace != abs {
		t.Fatalf("read back %q", got.Workspace)
	}
	if got, _ := db.GetChannel(c2.ID); got.Workspace != other {
		t.Fatalf("a path outside both roots changed: %q", got.Workspace)
	}
}
