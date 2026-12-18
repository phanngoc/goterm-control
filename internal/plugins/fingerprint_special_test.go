//go:build !windows

package plugins

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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
