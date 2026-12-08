package safefs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenStaysInBase(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "ws")
	outside := filepath.Join(dir, "secret")
	must(t, os.MkdirAll(filepath.Join(base, "in"), 0o700))
	must(t, os.WriteFile(outside, []byte("secret"), 0o600))
	must(t, os.WriteFile(filepath.Join(base, "in", "ok"), []byte("ok"), 0o600))
	must(t, os.Symlink(outside, filepath.Join(base, "in", "out")))
	must(t, os.Symlink("ok", filepath.Join(base, "in", "alias")))

	if b, err := ReadFile(base, "in/ok"); err != nil || string(b) != "ok" {
		t.Fatalf("plain file: %q %v", b, err)
	}
	if b, err := ReadFile(base, "in/alias"); err != nil || string(b) != "ok" {
		t.Fatalf("a link that stays inside: %q %v", b, err)
	}
	for _, rel := range []string{"in/out", "../secret", outside, "in/../../secret"} {
		if b, err := ReadFile(base, rel); err == nil {
			t.Errorf("%s read %q", rel, b)
		}
	}
	if _, _, err := Open(base, "in"); !errors.Is(err, ErrNotRegular) {
		t.Errorf("a directory: %v", err)
	}
}

func TestConfined(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	ops := filepath.Join(dir, "ops")
	must(t, os.MkdirAll(filepath.Join(root, "a", "projects", "real"), 0o700))
	must(t, os.MkdirAll(filepath.Join(root, "b", "projects"), 0o700))
	must(t, os.MkdirAll(ops, 0o700))
	must(t, os.Symlink(ops, filepath.Join(root, "a", "projects", "out")))
	must(t, os.Symlink(filepath.Join(root, "b", "projects"), filepath.Join(root, "a", "projects", "tob")))

	if err := Confined(root, filepath.Join(root, "a", "projects", "real")); err != nil {
		t.Errorf("real folder: %v", err)
	}
	if err := Confined(root, filepath.Join(root, "a", "projects", "out")); err == nil {
		t.Error("a link to the operator's folder passed")
	}
	if err := Confined(root, filepath.Join(root, "a", "projects", "tob")); err == nil {
		t.Error("a link into another workspace passed")
	}
	if err := Confined(root, ops); err != nil {
		t.Errorf("a folder outside the root is not this check's: %v", err)
	}
	if err := Confined("", filepath.Join(root, "a", "projects", "out")); err != nil {
		t.Errorf("no root: %v", err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
