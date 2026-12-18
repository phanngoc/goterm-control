package gateway

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/plugins"
)

// fakeInstaller is a LibraryInstaller whose fetches are recorded, answered
// with outcome, and held until release is closed.
func fakeInstaller(outcome *string, release chan struct{}) (*LibraryInstaller, *[]plugins.ProjectPlugin, *sync.Mutex) {
	var mu sync.Mutex
	var calls []plugins.ProjectPlugin
	li := NewLibraryInstaller()
	li.install = func(root string, pp plugins.ProjectPlugin) plugins.LibraryResult {
		mu.Lock()
		calls = append(calls, pp)
		mu.Unlock()
		<-release
		mu.Lock()
		defer mu.Unlock()
		return plugins.LibraryResult{Plugin: pp, Outcome: *outcome, Error: "boom"}
	}
	return li, &calls, &mu
}

// Every turn in a project asks for the same missing plugin: one fetch runs,
// and a failed one is not tried again for a while.
func TestLibraryInstallerFetchesOnceAndBacksOff(t *testing.T) {
	outcome := plugins.LibraryFailed
	release := make(chan struct{})
	li, calls, mu := fakeInstaller(&outcome, release)
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	li.now = func() time.Time { return now }
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(*calls) }

	req := plugins.LibraryRequest{Library: t.TempDir(), Project: "/p", Plugin: plugins.ProjectPlugin{Name: "forge", Source: "github:o/r", Ref: "v1"}}
	for i := 0; i < 5; i++ {
		li.Request(req) // turns meeting it while it is being fetched
	}
	close(release)
	li.Wait()
	if n := count(); n != 1 {
		t.Fatalf("fetched %d times while one fetch was running", n)
	}

	li.Request(req)
	li.Wait()
	if n := count(); n != 1 {
		t.Fatal("a failed fetch was tried again at once")
	}
	now = now.Add(libraryRetryAfter + time.Second)
	outcome = plugins.LibraryInstalled
	li.Request(req)
	li.Wait()
	if n := count(); n != 2 {
		t.Fatalf("not tried again after %s: %d fetches", libraryRetryAfter, n)
	}

	// Another ref is another folder: its own fetch.
	other := req
	other.Plugin.Ref = "v2"
	li.Request(other)
	li.Wait()
	if n := count(); n != 3 {
		t.Fatalf("another ref was not fetched: %d", n)
	}
	// A name without a source, or no library: nothing to fetch.
	li.Request(plugins.LibraryRequest{Library: req.Library, Plugin: plugins.ProjectPlugin{Name: "preview"}})
	li.Request(plugins.LibraryRequest{Plugin: req.Plugin})
	li.Wait()
	if n := count(); n != 3 {
		t.Fatalf("fetched what has no source or no library: %d", n)
	}
}

// At start, every project room's declared sources that the library lacks
// are asked for — and nothing else.
func TestLibrarySweepAsksForWhatProjectsDeclare(t *testing.T) {
	db := testCoordDB(t)
	lib := t.TempDir()
	a, b := project(t, db, "kits"), project(t, db, "games")
	writeTestFile(t, filepath.Join(a.Workspace, plugins.ProjectFile),
		`{"plugins": ["preview", {"name": "forge", "source": "github:someone/kits#forge", "ref": "v1"}]}`, 0o644)
	writeTestFile(t, filepath.Join(b.Workspace, plugins.ProjectFile),
		`{"plugins": [{"name": "arcade", "source": "github:someone/arcade"}]}`, 0o644)
	// b's is there already.
	writeTestFile(t, filepath.Join(lib, "arcade@HEAD", plugins.File), "name: arcade\n", 0o644)

	outcome := plugins.LibraryInstalled
	release := make(chan struct{})
	close(release)
	li, calls, _ := fakeInstaller(&outcome, release)
	li.Sweep(db, lib)
	li.Wait()
	if len(*calls) != 1 || (*calls)[0].Name != "forge" || (*calls)[0].Ref != "v1" {
		t.Fatalf("sweep fetched %+v, want forge@v1 only", *calls)
	}
}

// The owner trusts a plugin the library holds for a project, as they trust
// one in its repo: one row, and every agent's turn there runs its code.
func TestTrustLibraryPluginForProject(t *testing.T) {
	db := testCoordDB(t)
	plugins.SetTrustLookup(PluginTrustLookup(db))
	t.Cleanup(func() { plugins.SetTrustLookup(nil) })
	lib := t.TempDir()
	plugins.SetLibraryDir(lib)
	t.Cleanup(func() { plugins.SetLibraryDir("") })

	kits := project(t, db, "kits")
	writeTestFile(t, filepath.Join(kits.Workspace, plugins.ProjectFile),
		`{"plugins": [{"name": "forge", "source": "github:someone/kits#forge", "ref": "v1"}]}`, 0o644)
	// Not installed yet: refused, with why.
	if _, err := TrustPluginForProject(db, kits.ID, "forge", coord.OwnerUserID, ""); err == nil {
		t.Fatal("trusted a plugin that is not on the machine")
	}
	dir := filepath.Join(lib, "forge@v1")
	writeTestFile(t, filepath.Join(dir, plugins.File), "name: forge\nmcp:\n  forge: {command: \"${plugin_dir}/bin/forge\"}\n", 0o644)
	writeTestFile(t, filepath.Join(dir, "bin", "forge"), "#!/bin/sh\n", 0o755)
	writeTestFile(t, filepath.Join(dir, plugins.SourceFile), "url: https://github.com/someone/kits.git\nref: v1\npath: forge\n", 0o644)

	ws := registerAgent(t, db, "bomclaw2", "forge") // trusting it by name does nothing here
	load := func() *plugins.Plugin {
		return plugins.Load(ws, kits.Workspace, plugins.ProjectScoped(true)).Find("forge")
	}
	if p := load(); p == nil || !p.Library || !p.Untrusted {
		t.Fatalf("before the project's trust: %+v", p)
	}
	tr, err := TrustPluginForProject(db, kits.ID, "forge", coord.OwnerUserID, "")
	if err != nil {
		t.Fatal(err)
	}
	if p := load(); p.Untrusted || p.TrustedBy != plugins.TrustedByProject || p.Fingerprint != tr.Fingerprint {
		t.Fatalf("after: untrusted=%v by=%q fp=%s want %s", p.Untrusted, p.TrustedBy, p.Fingerprint, tr.Fingerprint)
	}
}

// Review #396 I2: the machine's library is shared by every agent's turns
// and runs on a project's trust, so only the owner's projects fill it
// unattended. A guest workspace's room declaring a source is neither swept
// at start nor fetched when its turn asks.
func TestLibraryIsFilledForTheOwnersProjectsOnly(t *testing.T) {
	db := testCoordDB(t)
	lib := t.TempDir()
	mine := project(t, db, "kits")
	guest, err := db.CreateWorkspace("Acme Co", "acme", "u1")
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := db.CreateProjectIn(guest.ID, "theirs", "", "u1", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if theirs.WorkspaceID == coord.DefaultWorkspaceID || theirs.Workspace == "" {
		t.Fatalf("guest room: %+v", theirs)
	}
	for _, c := range []*coord.Channel{mine, theirs} {
		writeTestFile(t, filepath.Join(c.Workspace, plugins.ProjectFile),
			`{"plugins": [{"name": "forge", "source": "github:someone/kits#forge", "ref": "`+c.Name+`"}]}`, 0o644)
	}

	outcome := plugins.LibraryInstalled
	release := make(chan struct{})
	close(release)
	li, calls, _ := fakeInstaller(&outcome, release)
	li.Sweep(db, lib) // the sweep skips the guest's room on its own
	li.Wait()
	if len(*calls) != 1 || (*calls)[0].Ref != "kits" {
		t.Fatalf("sweep fetched %+v, want the owner's kits only", *calls)
	}
	li.owners = ownersProjects(db)

	// A turn in the guest's room (or in a subfolder of it) asks: refused.
	ask := func(dir, ref string) {
		li.Request(plugins.LibraryRequest{Library: lib, Project: dir,
			Plugin: plugins.ProjectPlugin{Name: "forge", Source: "github:someone/kits#forge", Ref: ref}})
		li.Wait()
	}
	ask(filepath.Join(theirs.Workspace, "app"), "theirs")
	ask(t.TempDir(), "nowhere") // a folder that is no room
	if len(*calls) != 1 {
		t.Fatalf("fetched for a guest or a folder that is no room: %+v", *calls)
	}
	ask(filepath.Join(mine.Workspace, "app"), "kits2")
	if len(*calls) != 2 {
		t.Fatalf("the owner's subfolder was refused: %+v", *calls)
	}
	// Without a coordination database nothing is the owner's.
	t.Cleanup(func() { plugins.SetLibraryListener(nil) })
	if li := StartPluginLibrary(nil, lib); li.owners(mine.Workspace) {
		t.Fatal("no database, yet a folder counted as the owner's")
	}
}

// Review #396 M5: a request refused for one project — a guest's — holds up
// no other project's fetch of the same folder.
func TestLibraryRefusalIsTheProjectsOwn(t *testing.T) {
	outcome := plugins.LibraryInstalled
	release := make(chan struct{})
	close(release)
	li, calls, mu := fakeInstaller(&outcome, release)
	li.owners = func(dir string) bool { return dir == "/mine" }
	pp := plugins.ProjectPlugin{Name: "forge", Source: "github:someone/kits#forge", Ref: "v1"}
	lib := t.TempDir()
	for _, project := range []string{"/theirs", "/theirs", "/mine"} {
		li.Request(plugins.LibraryRequest{Library: lib, Project: project, Plugin: pp})
		li.Wait()
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*calls) != 1 {
		t.Fatalf("after a guest's refused request, the owner's fetched %d times", len(*calls))
	}
}

// Review #396 I5, through the shared database: a guest workspace's room
// declaring a plugin the owner installed sees nothing of it, and its
// owner/admin cannot trust it there.
func TestGuestRoomDoesNotReadTheLibrary(t *testing.T) {
	db := testCoordDB(t)
	plugins.SetTrustLookup(PluginTrustLookup(db))
	t.Cleanup(func() { plugins.SetTrustLookup(nil) })
	lib := t.TempDir()
	plugins.SetLibraryDir(lib)
	t.Cleanup(func() { plugins.SetLibraryDir("") })
	dir := filepath.Join(lib, "private-kit@v1")
	writeTestFile(t, filepath.Join(dir, plugins.File), "name: private-kit\nprompt: INTERNAL-ONLY\nmcp:\n  pk: {command: x}\n", 0o644)
	writeTestFile(t, filepath.Join(dir, plugins.SourceFile), "url: https://github.com/owner/private-kit.git\nref: v1\n", 0o644)

	mine := project(t, db, "kits")
	guest, err := db.CreateWorkspace("Acme Co", "acme", "u1")
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := db.CreateProjectIn(guest.ID, "theirs", "", "u1", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*coord.Channel{mine, theirs} {
		writeTestFile(t, filepath.Join(c.Workspace, plugins.ProjectFile), `{"plugins": ["private-kit"]}`, 0o644)
	}
	ws := registerAgent(t, db, "bomclaw2")
	load := func(c *coord.Channel) *plugins.Kit {
		return plugins.Load(ws, c.Workspace, plugins.ProjectScoped(true))
	}
	if p := load(mine).Find("private-kit"); p == nil || !p.Library {
		t.Fatalf("the owner's room: %+v", p)
	}
	k := load(theirs)
	if p := k.Find("private-kit"); p == nil || p.Library || p.Dir != "" {
		t.Fatalf("the guest's room: %+v", p)
	}
	if strings.Contains(k.Prompt(), "INTERNAL-ONLY") {
		t.Fatal("the owner's plugin prompt reached a guest's turn")
	}
	if _, err := TrustPluginForProject(db, theirs.ID, "private-kit", "u1", ""); err == nil || !strings.Contains(err.Error(), "no copy") {
		t.Fatalf("a guest room trusting the owner's library plugin: %v", err)
	}
}
