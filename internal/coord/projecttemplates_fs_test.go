package coord

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A customer's sandboxed turn writes anywhere under its tree, projects/
// included, so a link can be in place before the room exists; making the
// project runs on the host. These are the review's probes for #391 (C1),
// kept as tests: nothing a customer links may take a project's files out of
// its tree.

func noRoom(t *testing.T, db *DB, ws, name string) {
	t.Helper()
	id, err := db.ChannelIDIn(ws, name)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := db.GetChannel(id); err == nil {
		t.Errorf("a refused project left room %s behind (workspace=%q)", c.ID, c.Workspace)
	}
}

// bomclaw.json linked to a host file: the template must not read it and
// leave its content as a file in the customer's folder.
func TestTemplateDoesNotFollowALinkedManifestInACustomerTree(t *testing.T) {
	f := newCustomerFixture(t)
	l, err := f.db.WorkspaceLayout(f.ws)
	if err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(secret, []byte(`{"access_token":"S3CRET-HOST-TOKEN"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(l.Projects, "leak")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(folder, ProjectManifest)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	_, err = f.db.CreateProjectWith(f.ws, "leak", "", "an", "", nil, ProjectOptions{Template: "webapp"})
	if err == nil {
		t.Fatal("a linked bomclaw.json was accepted")
	}
	if strings.Contains(err.Error(), f.root) || strings.Contains(err.Error(), secret) {
		t.Errorf("the error shows a host path: %v", err)
	}
	st, err := os.Lstat(filepath.Join(folder, ProjectManifest))
	if err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v %v", st, err)
	}
	if raw, _ := os.ReadFile(secret); string(raw) != `{"access_token":"S3CRET-HOST-TOKEN"}` {
		t.Fatalf("the host file was changed: %s", raw)
	}
	noRoom(t, f.db, f.ws, "leak")
}

// The project folder linked to another tenant's project: the template must
// not edit that tenant's bomclaw.json, nor seed a brief there.
func TestTemplateDoesNotWriteIntoAnotherTenantThroughALinkedFolder(t *testing.T) {
	f := newCustomerFixture(t)
	binh, err := f.db.CreateAccount(NewAccount{Username: "binh", PasswordHash: "x"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.db.CreateWorkspace("Other", "", binh.ID)
	if err != nil {
		t.Fatal(err)
	}
	victim, err := f.db.CreateProjectIn(other.ID, "site", "", binh.ID, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	vm := filepath.Join(victim.Workspace, ProjectManifest)
	const before = "{\n  \"preview\": {\"command\": \"npm run dev\"}\n}\n"
	if err := os.WriteFile(vm, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(victim.Workspace, AgentsFile)); err != nil {
		t.Fatal(err)
	}

	l, _ := f.db.WorkspaceLayout(f.ws)
	if err := os.Symlink(victim.Workspace, filepath.Join(l.Projects, "evil")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for _, tpl := range []string{"webapp", ""} {
		if _, err := f.db.CreateProjectWith(f.ws, "evil", "PURPOSE-FROM-ACME", "an", "", nil, ProjectOptions{Template: tpl}); err == nil {
			t.Errorf("template %q: a project folder linked out of the tree was accepted", tpl)
		}
		noRoom(t, f.db, f.ws, "evil")
	}
	if raw, _ := os.ReadFile(vm); string(raw) != before {
		t.Errorf("CROSS-TENANT WRITE: the other workspace's bomclaw.json is now\n%s", raw)
	}
	if _, err := os.Lstat(filepath.Join(victim.Workspace, AgentsFile)); err == nil {
		t.Error("CROSS-TENANT WRITE: a brief was seeded into the other workspace's project")
	}
}

// A brief linked to a file that does not exist yet: seeding must not create
// that file (with the purpose the customer chose as a line of it).
func TestABriefIsNotWrittenThroughADanglingLink(t *testing.T) {
	f := newCustomerFixture(t)
	l, _ := f.db.WorkspaceLayout(f.ws)
	outside := filepath.Join(t.TempDir(), "host-file-that-does-not-exist-yet")
	folder := filepath.Join(l.Projects, "brief")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(folder, AgentsFile)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, _ = f.db.CreateProjectIn(f.ws, "brief", "GUEST-CONTROLLED-LINE", "an", "", nil)
	if _, err := os.Lstat(outside); err == nil {
		t.Error("WRITE-THROUGH: a file outside the workspace tree was created by seeding the brief")
	}
}

// The operator's own projects folder may hold links (goterm-control is one):
// without a template a project there is made exactly as before.
func TestALinkedFolderInTheOperatorsTreeIsMadeAsBefore(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	dir := t.TempDir()
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(dir, "linked")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := db.CreateProject("linked", "", "bomclaw", dir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(target, AgentsFile)); err != nil {
		t.Fatalf("the brief was not seeded through the operator's link: %v", err)
	}
}

// A template never replaces a linked bomclaw.json, in any tree: renaming a
// file over the link would silently turn it into a copy.
func TestTemplateRefusesALinkedManifestInTheOperatorsTree(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	dir := t.TempDir()
	folder := filepath.Join(dir, "shop")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(t.TempDir(), "bomclaw.json")
	if err := os.WriteFile(shared, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, filepath.Join(folder, ProjectManifest)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := db.CreateProjectWith(DefaultWorkspaceID, "Shop", "", "bomclaw", dir, nil, ProjectOptions{Template: "webapp"}); err == nil {
		t.Fatal("a linked bomclaw.json was replaced")
	}
	noRoom(t, db, DefaultWorkspaceID, "Shop")
}

// Adding to a bomclaw.json keeps it as people wrote it: keys in their order,
// strings as written (a URL's & is not turned into &).
func TestTemplateKeepsTheManifestAsWritten(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	dir := t.TempDir()
	folder := filepath.Join(dir, "shop")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	old := "{\n  \"preview\": {\"command\": \"npm run dev\"},\n  \"deploy\": {\"url\": \"https://x/?a=1&b=2\"},\n" +
		"  \"plugins\": [{\"name\": \"vid\", \"source\": \"https://git.example/r.git?x=1&y=2\"}]\n}\n"
	if err := os.WriteFile(filepath.Join(folder, ProjectManifest), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateProjectWith(DefaultWorkspaceID, "Shop", "", "bomclaw", dir, nil, ProjectOptions{Template: "webapp"}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(folder, ProjectManifest))
	s := string(raw)
	if strings.Contains(s, "\\u"+"0026") {
		t.Errorf("& escaped:\n%s", s)
	}
	if strings.Index(s, `"preview"`) > strings.Index(s, `"deploy"`) || strings.Index(s, `"deploy"`) > strings.Index(s, `"plugins"`) {
		t.Errorf("key order changed:\n%s", s)
	}
	if !strings.Contains(s, `"preview", "publish", "connectors"`) && !strings.Contains(s, `"preview",`) {
		t.Errorf("plugins not added:\n%s", s)
	}
}

// The whole projects/ folder of a customer's tree linked to another tenant's
// projects: nothing is made there, with or without a template, and the error
// does not show where the host keeps either tree.
func TestALinkedProjectsFolderLeadsNowhere(t *testing.T) {
	f := newCustomerFixture(t)
	binh, err := f.db.CreateAccount(NewAccount{Username: "binh", PasswordHash: "x"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.db.CreateWorkspace("Other", "", binh.ID)
	if err != nil {
		t.Fatal(err)
	}
	victim, err := f.db.CreateProjectIn(other.ID, "site", "", binh.ID, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	l, _ := f.db.WorkspaceLayout(f.ws)
	if err := os.RemoveAll(l.Projects); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(victim.Workspace), l.Projects); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for _, tpl := range []string{"webapp", ""} {
		_, err := f.db.CreateProjectWith(f.ws, "site", "", "an", "", nil, ProjectOptions{Template: tpl})
		if err == nil {
			t.Fatalf("template %q: a project was made through a linked projects/", tpl)
		}
		if strings.Contains(err.Error(), f.root) {
			t.Errorf("template %q: the error shows a host path: %v", tpl, err)
		}
		noRoom(t, f.db, f.ws, "site")
	}
	if _, err := os.Lstat(filepath.Join(victim.Workspace, ProjectManifest)); err == nil {
		t.Error("CROSS-TENANT WRITE: the other workspace's project got a bomclaw.json")
	}
}

// A customer's tree where a folder the layout needs is a file: the error says
// so without the host's path.
func TestABrokenCustomerTreeShowsNoHostPath(t *testing.T) {
	f := newCustomerFixture(t)
	l, _ := f.db.WorkspaceLayout(f.ws)
	if err := os.RemoveAll(l.Tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.Tmp, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := f.db.CreateProjectWith(f.ws, "shop", "", "an", "", nil, ProjectOptions{Template: "webapp"})
	if err == nil {
		t.Fatal("a tree with a file for tmp/ was accepted")
	}
	if strings.Contains(err.Error(), f.root) {
		t.Errorf("the error shows a host path: %v", err)
	}
}

// bomclaw.json as a FIFO or a huge file: refused, and the host neither
// hangs reading it nor reads it whole.
func TestTemplateRefusesAManifestItCannotSafelyRead(t *testing.T) {
	f := newCustomerFixture(t)
	l, _ := f.db.WorkspaceLayout(f.ws)

	fifo := filepath.Join(l.Projects, "pipe")
	if err := os.MkdirAll(fifo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := mkfifo(filepath.Join(fifo, ProjectManifest)); err != nil {
		t.Skipf("no FIFO here: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.db.CreateProjectWith(f.ws, "pipe", "", "an", "", nil, ProjectOptions{Template: "webapp"})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a FIFO bomclaw.json was accepted")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("making a project hung on a FIFO bomclaw.json")
	}

	big := filepath.Join(l.Projects, "big")
	if err := os.MkdirAll(big, 0o755); err != nil {
		t.Fatal(err)
	}
	huge := "{\"x\": \"" + strings.Repeat("a", 2<<20) + "\"}"
	if err := os.WriteFile(filepath.Join(big, ProjectManifest), []byte(huge), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CreateProjectWith(f.ws, "big", "", "an", "", nil, ProjectOptions{Template: "webapp"}); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("a 2 MB bomclaw.json: %v, want too large", err)
	}
	noRoom(t, f.db, f.ws, "big")
}
