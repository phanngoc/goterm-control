//go:build !windows

package coord

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A repo decides what its AGENTS.md is and the gateway reads it on every
// turn: whatever is not a plain file of a sane size is no brief, and never
// one that hangs the turn.
func TestProjectBriefReadsAPlainFileOnly(t *testing.T) {
	for name, make := range map[string]func(path string) error{
		"a device":           func(p string) error { return os.Symlink("/dev/zero", p) },
		"a pipe":             func(p string) error { return syscall.Mkfifo(p, 0o600) },
		"a link outside":     func(p string) error { return os.Symlink("/etc/hosts", p) },
		"far too big a file": func(p string) error { return os.WriteFile(p, []byte(strings.Repeat("x", maxBriefBytes+1)), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			db := testDB(t)
			c, err := db.CreateProject("brief-test", "", "human", t.TempDir(), nil)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(c.Workspace, AgentsFile)
			os.Remove(path)
			if err := make(path); err != nil {
				t.Fatal(err)
			}
			got := readAsync(func() string { return db.ProjectBrief(c.ID) })
			select {
			case s := <-got:
				if s != "" {
					t.Errorf("read %d bytes of it", len(s))
				}
			case <-time.After(3 * time.Second):
				t.Fatal("still reading after 3s")
			}
		})
	}
}

func readAsync(f func() string) <-chan string {
	ch := make(chan string, 1)
	go func() { ch <- f() }()
	return ch
}
