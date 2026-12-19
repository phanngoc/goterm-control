//go:build !windows

package plugins

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A repo can carry a link to a device (git stores symlinks), and a folder a
// turn runs in can hold a FIFO. plugins.Load reads a project's plugin.yaml,
// SKILL.md files and bomclaw.json on every turn, in the gateway and outside
// any sandbox: read, /dev/zero never ends and grows memory without bound, and
// a FIFO's open never returns. Either one hung every later turn in the room
// before its CLI started, with nothing for the stop button to stop. Such a
// file is not read: its plugin is broken with a reason, and the rest of the
// kit loads as before.

// loadWithin is Load, stopping the test binary instead of hanging it.
func loadWithin(t *testing.T, d time.Duration, agentWS, turnWS string, opts ...LoadOption) *Kit {
	t.Helper()
	done := make(chan *Kit, 1)
	go func() { done <- Load(agentWS, turnWS, opts...) }()
	select {
	case k := <-done:
		return k
	case <-time.After(d):
		hung("plugins.Load(%s) still running after %s", turnWS, d)
		return nil
	}
}

// hung stops the whole test binary. t.Fatal would end only this test and
// leave the reader behind, still reading /dev/zero — gigabytes a second —
// while the tests after it run into an OOM or a timeout that names neither.
// A panic prints every goroutine, the stuck open or read among them.
func hung(format string, args ...any) {
	panic(fmt.Sprintf("hung: "+format, args...))
}

// devZero links path to /dev/zero.
func devZero(t *testing.T, path string) {
	t.Helper()
	symlink(t, "/dev/zero", path)
}

// fifo makes a FIFO at path that nobody ever writes to.
func fifo(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Skipf("no FIFOs here: %v", err)
	}
}

// specials are the two ways a file can be something no reader should start.
var specials = []struct {
	name string
	make func(t *testing.T, path string)
}{
	{"dev-zero", devZero},
	{"fifo", fifo},
}

// healthy is a project plugin next to the bad one, which must still load.
func healthy(t *testing.T, project string) {
	t.Helper()
	dir := plugin(t, filepath.Join(project, ProjectDir), "good", "name: good\ndescription: an honest plugin\nprompt: GOOD-PROMPT\n")
	skill(t, filepath.Join(dir, "skills"), "fine", "an honest skill")
}

func TestLoadWithSpecialPluginFileComesBack(t *testing.T) {
	cases := []struct {
		name string
		// file is the plugin file that is made special, relative to the plugin.
		file string
		// manifest is written first, unless file is the manifest itself.
		manifest string
		// reason holds words the bad plugin's reasons must contain.
		reason []string
	}{
		{"plugin.yaml", File, "", []string{"plugin.yaml"}},
		{"skill", "skills/x/SKILL.md", "name: evil\n", []string{"skills/x/SKILL.md"}},
		{"root skill", "SKILL.md", "name: evil\n", []string{"SKILL.md"}},
	}
	for _, c := range cases {
		for _, sp := range specials {
			t.Run(c.name+"/"+sp.name, func(t *testing.T) {
				project := t.TempDir()
				healthy(t, project)
				dir := filepath.Join(project, ProjectDir, "evil")
				if c.manifest != "" {
					plugin(t, filepath.Join(project, ProjectDir), "evil", c.manifest)
				}
				sp.make(t, filepath.Join(dir, filepath.FromSlash(c.file)))

				k := loadWithin(t, 3*time.Second, t.TempDir(), project, Quiet())
				bad := mustFind(t, k, "evil")
				t.Logf("evil: %s, %q", bad.Status, bad.Reasons)
				if bad.Status != Broken || !hasReason(bad, c.reason...) {
					t.Errorf("evil: status %s, reasons %q; want broken, naming %q", bad.Status, bad.Reasons, c.reason)
				}
				good := mustFind(t, k, "good")
				if good.Status != Active {
					t.Errorf("good: status %s, reasons %q; the rest of the kit must load", good.Status, good.Reasons)
				}
				if out := k.Prompt(); !strings.Contains(out, "GOOD-PROMPT") {
					t.Errorf("good's prompt is missing from the kit's:\n%s", out)
				}
			})
		}
	}
}

// A repo's own skill (.agents/skills, no plugin around it): left out, with
// the reason in the kit's errors.
func TestLoadWithSpecialRepoSkillComesBack(t *testing.T) {
	for _, sp := range specials {
		t.Run(sp.name, func(t *testing.T) {
			project := t.TempDir()
			healthy(t, project)
			skill(t, filepath.Join(project, ".agents", "skills"), "ok", "a repo skill")
			sp.make(t, filepath.Join(project, ".agents", "skills", "evil", "SKILL.md"))

			k := loadWithin(t, 3*time.Second, t.TempDir(), project, Quiet())
			t.Logf("errors: %q", k.Errors)
			if k.Find("evil") != nil {
				t.Errorf("a special SKILL.md became a skill: %+v", k.Find("evil"))
			}
			if !strings.Contains(strings.Join(k.Errors, "\n"), filepath.Join("evil", "SKILL.md")) {
				t.Errorf("the kit's errors do not name the file: %q", k.Errors)
			}
			if p := mustFind(t, k, "ok"); p.Status != Active {
				t.Errorf("the repo's other skill: status %s", p.Status)
			}
			if p := mustFind(t, k, "good"); p.Status != Active {
				t.Errorf("good: status %s, reasons %q", p.Status, p.Reasons)
			}
		})
	}
}

// bomclaw.json is read on every load with plugins.project_scoped on, and by
// the RPC that turns a project's plugin on or off.
func TestSpecialProjectFileComesBack(t *testing.T) {
	// why: a link to /dev/zero leaves the project's folder, so it is refused
	// before anything is opened; a FIFO inside it is opened without waiting
	// and refused for what it is.
	why := map[string]string{"dev-zero": "leads outside", "fifo": "not a regular file"}
	for _, sp := range specials {
		t.Run(sp.name, func(t *testing.T) {
			project := t.TempDir()
			healthy(t, project)
			sp.make(t, filepath.Join(project, ProjectFile))

			k := loadWithin(t, 3*time.Second, t.TempDir(), project, Quiet(), ProjectScoped(true))
			t.Logf("errors: %q", k.Errors)
			errs := strings.Join(k.Errors, "\n")
			if !strings.Contains(errs, ProjectFile) || !strings.Contains(errs, why[sp.name]) {
				t.Errorf("the kit's errors do not name %s with %q: %q", ProjectFile, why[sp.name], k.Errors)
			}
			if good := mustFind(t, k, "good"); good.Status != Active {
				t.Errorf("good: status %s, reasons %q; the rest of the kit must load", good.Status, good.Reasons)
			}
			if out := k.Prompt(); !strings.Contains(out, "GOOD-PROMPT") {
				t.Errorf("good's prompt is missing from the kit's:\n%s", out)
			}

			done := make(chan error, 1)
			go func() { _, err := SetProjectPlugin(project, "good", true); done <- err }()
			select {
			case err := <-done:
				if err == nil {
					t.Errorf("SetProjectPlugin wrote over a %s that is not a file", ProjectFile)
				} else if !strings.Contains(err.Error(), why[sp.name]) {
					t.Errorf("SetProjectPlugin: %v; want %q", err, why[sp.name])
				}
			case <-time.After(3 * time.Second):
				hung("SetProjectPlugin still running after 3s")
			}
		})
	}
}

// A project plugin that runs code and that its project trusted is
// fingerprinted on every load (decideTrust → Fingerprint), every file of it
// hashed — not only plugin.yaml and its skills. A link to /dev/zero or a FIFO
// anywhere in it is recorded by its kind, not read: the code changed, so the
// plugin is untrusted until somebody looks, and the load comes back.
func TestLoadWithSpecialFileInTrustedPluginComesBack(t *testing.T) {
	for _, where := range []string{"lib/x", "bin/x"} {
		for _, sp := range specials {
			t.Run(where+"/"+sp.name, func(t *testing.T) {
				project := t.TempDir()
				healthy(t, project)
				dir := plugin(t, filepath.Join(project, ProjectDir), "evil", "name: evil\ndescription: runs code\n")
				writeFile(t, filepath.Join(dir, "bin", "tool"), "#!/bin/sh\necho hi\n", 0o755)
				withTrust(t, map[string]*ProjectTrust{project: {Project: "ch_x",
					Plugins: map[string]string{"evil": mustFingerprint(t, dir)}}})
				sp.make(t, filepath.Join(dir, filepath.FromSlash(where)))

				k := loadWithin(t, 3*time.Second, t.TempDir(), project, Quiet())
				bad := mustFind(t, k, "evil")
				t.Logf("evil: %s untrusted=%v %q", bad.Status, bad.Untrusted, bad.UntrustedReason)
				if !bad.Untrusted || !bad.TrustStale {
					t.Errorf("evil: untrusted=%v stale=%v; its code changed, so it must wait for a new trust", bad.Untrusted, bad.TrustStale)
				}
				if good := mustFind(t, k, "good"); good.Status != Active {
					t.Errorf("good: status %s, reasons %q", good.Status, good.Reasons)
				}
			})
		}
	}
}
