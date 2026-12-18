package within

import (
	"errors"
	"fmt"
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
	link(t, "../../out/nothing-here", filepath.Join(plug, "dangling_out.md"))
	link(t, filepath.Join(base, "out", "nothing-here"), filepath.Join(plug, "dangling_abs.md"))

	for _, dir := range []string{plug, filepath.Join(base, "linked")} {
		for _, rel := range []string{"inside.md", "rel_in.md", "sub/up_in.md"} {
			data, size, err := ReadFile(dir, rel, 0)
			if err != nil || string(data) != "inside" || size != 6 {
				t.Errorf("%s %s: %q %d %v", dir, rel, data, size, err)
			}
		}
		// An absolute link is refused even when it points back inside: a
		// path that names the host is not the plugin's to name.
		for _, rel := range []string{"escape.md", "abs_out.md", "abs_in.md", "outdir/secret.txt", "../out/secret.txt", "/etc/passwd", "", "dangling_out.md", "dangling_abs.md"} {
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

func TestSubPinsAFolderInsideTheRoot(t *testing.T) {
	base := t.TempDir()
	proj := filepath.Join(base, "proj")
	write(t, filepath.Join(proj, "platform", "plug", "plugin.yaml"), "name: plug")
	write(t, filepath.Join(base, "other", "plugin.yaml"), "name: other")
	link(t, filepath.Join("..", "platform", "plug"), filepath.Join(proj, "plugins", "in"))
	link(t, filepath.Join(base, "other"), filepath.Join(proj, "plugins", "out"))
	link(t, filepath.Join("..", "..", "gone"), filepath.Join(proj, "plugins", "dangling"))

	root, err := os.OpenRoot(proj)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	in, err := Sub(root, filepath.Join("plugins", "in"))
	if err != nil {
		t.Fatalf("a link into the project: %v", err)
	}
	if data, _, err := ReadFileIn(in, "plugin.yaml", 0); err != nil || string(data) != "name: plug" {
		t.Errorf("read through the pinned folder: %q %v", data, err)
	}
	in.Close()
	for _, rel := range []string{"plugins/out", "plugins/dangling", "..", "/etc"} {
		if _, err := Sub(root, filepath.FromSlash(rel)); !errors.Is(err, ErrOutside) {
			t.Errorf("%s: %v, want ErrOutside", rel, err)
		}
	}
	if _, err := Sub(root, "nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}

	entries, err := List(root, "plugins")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
		if e.IsDir() {
			t.Errorf("%s: a link was listed as a folder", e.Name())
		}
	}
	if fmt.Sprint(names) != "[dangling in out]" {
		t.Errorf("list = %v", names)
	}
}
