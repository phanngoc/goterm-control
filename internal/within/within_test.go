package within

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
}

func TestReadFileStaysInside(t *testing.T) {
	base := t.TempDir()
	plug := filepath.Join(base, "real", "plug")
	write(t, filepath.Join(plug, "inside.md"), "inside")
	write(t, filepath.Join(base, "out", "secret.txt"), "SECRET")
	link(t, "inside.md", filepath.Join(plug, "rel_in.md"))
	link(t, "../inside.md", filepath.Join(plug, "sub", "up_in.md"))
	link(t, "../../out/secret.txt", filepath.Join(plug, "escape.md"))
	link(t, filepath.Join(base, "out", "secret.txt"), filepath.Join(plug, "abs_out.md"))
	link(t, filepath.Join(plug, "inside.md"), filepath.Join(plug, "abs_in.md"))
	link(t, "../../out", filepath.Join(plug, "outdir"))
	link(t, filepath.Join(base, "real", "plug"), filepath.Join(base, "linked"))

	for _, dir := range []string{plug, filepath.Join(base, "linked")} {
		for _, rel := range []string{"inside.md", "rel_in.md", "sub/up_in.md"} {
			data, size, err := ReadFile(dir, rel, 0)
			if err != nil || string(data) != "inside" || size != 6 {
				t.Errorf("%s %s: %q %d %v", dir, rel, data, size, err)
			}
		}
		// An absolute link is refused even when it points back inside: a
		// path that names the host is not the plugin's to name.
		for _, rel := range []string{"escape.md", "abs_out.md", "abs_in.md", "outdir/secret.txt", "../out/secret.txt", "/etc/passwd", ""} {
			data, _, err := ReadFile(dir, rel, 0)
			if !errors.Is(err, ErrOutside) || len(data) != 0 {
				t.Errorf("%s %q: %q %v, want ErrOutside", dir, rel, data, err)
			}
		}
		if _, _, err := ReadFile(dir, "missing.md", 0); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("missing: %v", err)
		}
		if _, _, err := ReadFile(dir, "sub", 0); !errors.Is(err, ErrNotFile) {
			t.Errorf("a folder: %v, want ErrNotFile", err)
		}
	}

	if data, size, err := ReadFile(plug, "inside.md", 3); err != nil || string(data) != "ins" || size != 6 {
		t.Errorf("bounded read: %q %d %v", data, size, err)
	}
}

func TestCheck(t *testing.T) {
	base := t.TempDir()
	proj := filepath.Join(base, "proj")
	write(t, filepath.Join(proj, "platform", "plug", "plugin.yaml"), "name: plug")
	write(t, filepath.Join(base, "other", "plugin.yaml"), "name: other")
	link(t, filepath.Join("..", "platform", "plug"), filepath.Join(proj, "plugins", "in"))
	link(t, filepath.Join(base, "other"), filepath.Join(proj, "plugins", "out"))

	if err := Check(proj, filepath.Join(proj, "plugins", "in")); err != nil {
		t.Errorf("a link into the project: %v", err)
	}
	if err := Check(proj, proj); err != nil {
		t.Errorf("the folder itself: %v", err)
	}
	if err := Check(proj, filepath.Join(proj, "plugins", "out")); !errors.Is(err, ErrOutside) {
		t.Errorf("a link out of the project: %v", err)
	}
	if err := Check(proj, filepath.Join(proj, "nope")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
}
