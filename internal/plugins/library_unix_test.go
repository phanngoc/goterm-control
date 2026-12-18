//go:build !windows

package plugins

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Review #396 C1: a plugin.yaml that is a link to a special file — a FIFO
// here, standing in for /dev/zero, which would eat memory instead of hang —
// does not hold an unattended install (and its lock) forever. (bomclaw3's
// probe P3.)
func TestLibraryInstallDoesNotReadALinkedSpecialFile(t *testing.T) {
	repo := t.TempDir()
	git(t, repo, "init", "-q", "-b", "main")
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skip(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "kits", "evil"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fifo, filepath.Join(repo, "kits", "evil", File)); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "x")
	git(t, repo, "tag", "v1")
	lib := t.TempDir()
	done := make(chan LibraryResult, 1)
	go func() {
		done <- InstallToLibrary(lib, ProjectPlugin{Name: "evil", Source: "file://" + repo + "#kits/evil", Ref: "v1"}, LibraryOptions{})
	}()
	select {
	case r := <-done:
		if r.Outcome != LibraryFailed {
			t.Fatalf("installed: %+v", r)
		}
		if _, err := os.Stat(filepath.Join(lib, ".evil@v1.lock")); !os.IsNotExist(err) {
			t.Errorf("the lock outlived the install: %v", err)
		}
	case <-time.After(10 * time.Second):
		if f, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil {
			f.Close() // let the reader go, so the test process can exit
		}
		t.Fatal("the install is still reading kits/evil/" + File + " -> FIFO after 10s")
	}
}
