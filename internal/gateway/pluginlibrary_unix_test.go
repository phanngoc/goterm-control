//go:build !windows

package gateway

import (
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/skills"
)

// Review #393 round 2, I2: an agent's SKILL.md or plugin.yaml that is a pipe
// or a device must not hang the page (the dashboard process answers it) —
// it is simply not what ships.
func TestBundledChangesAnswersWithSpecialFiles(t *testing.T) {
	for _, file := range []string{skills.File, skills.ManifestFile} {
		for _, kind := range []string{"fifo", "device", "link"} {
			t.Run(file+"/"+kind, func(t *testing.T) {
				ws := t.TempDir()
				if _, err := skills.EnsureDefaults(ws); err != nil {
					t.Fatal(err)
				}
				dir := filepath.Join(ws, "plugins", "preview")
				p := filepath.Join(dir, file)
				orig, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "fifo":
					if err := syscall.Mkfifo(p, 0o644); err != nil {
						t.Skipf("mkfifo: %v", err)
					}
				case "device":
					if err := os.Symlink("/dev/zero", p); err != nil {
						t.Fatal(err)
					}
				case "link":
					// The same bytes, from outside the plugin: not read.
					out := filepath.Join(t.TempDir(), file)
					if err := os.WriteFile(out, orig, 0o644); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(out, p); err != nil {
						t.Fatal(err)
					}
				}
				done := make(chan []string, 1)
				go func() { done <- bundledChanges(dir, "preview") }()
				select {
				case got := <-done:
					if !reflect.DeepEqual(got, []string{file}) {
						t.Errorf("changes = %v, want [%s]", got, file)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("bundledChanges hangs")
				}
			})
		}
	}
}
