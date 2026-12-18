package gateway

import (
	"path/filepath"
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
