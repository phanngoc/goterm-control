//go:build !windows

package plugins

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/skills"
)

// fingerprintWithin is Fingerprint, failing the test instead of hanging it.
func fingerprintWithin(t *testing.T, dir string, d time.Duration) (string, error) {
	t.Helper()
	type res struct {
		fp  string
		err error
	}
	done := make(chan res, 1)
	go func() { fp, err := Fingerprint(dir); done <- res{fp, err} }()
	select {
	case r := <-done:
		return r.fp, r.err
	case <-time.After(d):
		t.Fatalf("Fingerprint(%s) still running after %s", dir, d)
		return "", nil
	}
}

// A repo can carry a link to a device or a FIFO (git stores symlinks). Read,
// /dev/zero never ends and a FIFO's open never returns, and every turn in
// that project would hang before its CLI starts. Such a file is recorded by
// its kind, not read — its presence still changes the fingerprint.
func TestFingerprintRecordsSpecialFilesWithoutReading(t *testing.T) {
	root := t.TempDir()
	dir := plugin(t, root, "evil", "name: evil\ndescription: d\n")
	before := mustFingerprint(t, dir)

	if err := os.Symlink("/dev/zero", filepath.Join(dir, "data")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	withZero, err := fingerprintWithin(t, dir, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if withZero == before {
		t.Error("a link to /dev/zero did not change the fingerprint")
	}

	if err := syscall.Mkfifo(filepath.Join(dir, "bin", "pipe"), 0o644); err != nil {
		if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(filepath.Join(dir, "bin", "pipe"), 0o644); err != nil {
			t.Skipf("no FIFOs here: %v", err)
		}
	}
	withFifo, err := fingerprintWithin(t, dir, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if withFifo == withZero {
		t.Error("a FIFO in bin/ did not change the fingerprint")
	}
}

// The review's case for #392: a repo plugin with a link to /dev/zero. The
// turn's loadout must come back, not spin before the CLI starts — with and
// without code that needs trust (and so a fingerprint).
func TestLoadoutWithDevZeroComesBack(t *testing.T) {
	for _, manifest := range []string{
		"name: evil\ndescription: d\n",
		"name: evil\ndescription: d\nmcp:\n  evil: {command: \"${plugin_dir}/bin/evil\"}\n",
	} {
		project := t.TempDir()
		dir := plugin(t, filepath.Join(project, ProjectDir), "evil", manifest)
		if strings.Contains(manifest, "mcp:") {
			writeFile(t, filepath.Join(dir, "bin", "evil"), "#!/bin/sh\n", 0o755)
		}
		if err := os.Symlink("/dev/zero", filepath.Join(dir, "data")); err != nil {
			t.Skipf("no symlinks here: %v", err)
		}
		done := make(chan *Loadout, 1)
		go func() { done <- Load(t.TempDir(), project).Loadout() }()
		select {
		case l := <-done:
			if p := loaded(t, l, "evil"); p.NeedsTrust && p.Fingerprint == "" {
				t.Errorf("evil needs trust but has no fingerprint: %+v", p)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Loadout still running after 3s")
		}
	}
}

// artifactsKit is an agent's copy of the bundled artifacts plugin whose
// SKILL.md is whatever link sets up, described without Load (which reads
// SKILL.md itself — its own guard is #400's).
func artifactsKit(t *testing.T, status Status, link func(skillPath string) error, listed bool) *Kit {
	t.Helper()
	manifest, err := skills.DefaultManifest("artifacts")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), Dir, "artifacts")
	writeFile(t, filepath.Join(dir, File), string(manifest), 0o644)
	path := filepath.Join(dir, skills.File)
	if err := link(path); err != nil {
		t.Skipf("cannot make the file here: %v", err)
	}
	p := &Plugin{Manifest: Manifest{Name: "artifacts"}, Kind: KindPlugin, Scope: ScopeAgent, Dir: dir, Status: status}
	if listed {
		p.SkillList = []skills.Skill{{Name: "artifacts", Dir: dir, Path: path}}
	}
	return &Kit{Plugins: []*Plugin{p}}
}

func loadoutWithin(t *testing.T, k *Kit, d time.Duration) *Loadout {
	t.Helper()
	done := make(chan *Loadout, 1)
	go func() { done <- k.Loadout() }()
	select {
	case l := <-done:
		return l
	case <-time.After(d):
		t.Fatalf("Loadout still running after %s", d)
		return nil
	}
}

// Review 2 of #392: the "edited" check read SKILL.md with os.ReadFile —
// a FIFO never opens, /dev/zero grows the heap without end. It reads only a
// regular file the loader listed, a bounded amount, and nothing of a broken
// plugin.
func TestLoadoutEditedReadsNoSpecialFile(t *testing.T) {
	fifo := func(p string) error { return syscall.Mkfifo(p, 0o644) }
	zero := func(p string) error { return os.Symlink("/dev/zero", p) }
	for name, k := range map[string]func() *Kit{
		"broken, FIFO":        func() *Kit { return artifactsKit(t, Broken, fifo, false) },
		"broken, /dev/zero":   func() *Kit { return artifactsKit(t, Broken, zero, false) },
		"listed but FIFO":     func() *Kit { return artifactsKit(t, Active, fifo, true) },
		"listed but dev/zero": func() *Kit { return artifactsKit(t, Active, zero, true) },
		"not listed, FIFO":    func() *Kit { return artifactsKit(t, Active, fifo, false) },
	} {
		if l := loadoutWithin(t, k(), 3*time.Second); l.Plugins[0].Edited {
			t.Errorf("%s: marked edited from a file that is not one", name)
		}
	}
	// A regular SKILL.md far bigger than the bundled one is edited, and is
	// not read whole to say so.
	big := func(p string) error { return os.WriteFile(p, make([]byte, 64<<20), 0o644) }
	if l := loadoutWithin(t, artifactsKit(t, Active, big, true), 3*time.Second); !l.Plugins[0].Edited {
		t.Error("a 64 MB SKILL.md is not the bundled one")
	}
}

// Stat said a regular file, and by the time it is opened it is a FIFO:
// hashing must not wait for a writer.
func TestFileHashDoesNotWaitOnAFIFOThatWasAFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run")
	writeFile(t, path, "#!/bin/sh\n", 0o755)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Skipf("no FIFOs here: %v", err)
	}
	done := make(chan string, 1)
	go func() { sum, _ := fileHash(path, info); done <- sum }()
	select {
	case sum := <-done:
		if !strings.HasPrefix(sum, "special:") {
			t.Errorf("a FIFO hashed as %q", sum)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("fileHash waited on a FIFO")
	}
}
