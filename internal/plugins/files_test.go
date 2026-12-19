package plugins

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/within"
)

func TestTreeAndReadStayInsideThePlugin(t *testing.T) {
	ws := t.TempDir()
	dir := plugin(t, filepath.Join(ws, Dir), "forge", "name: forge\n")
	writeFile(t, filepath.Join(dir, "bin", cmdFile("forge-pr")), "#!/bin/sh\necho pr\n", 0o755)
	writeFile(t, filepath.Join(dir, "skills", "review", "SKILL.md"), "# review\n", 0o644)
	writeFile(t, filepath.Join(dir, "logo.png"), "\x89PNG\x00\x00", 0o644)
	writeFile(t, filepath.Join(dir, ".git", "HEAD"), "ref", 0o644)
	secret := filepath.Join(ws, "plugins.yaml")
	writeFile(t, secret, "config: {forge: {token: s3cret}}", 0o600)
	linked := runtime.GOOS != "windows" && os.Symlink(secret, filepath.Join(dir, "leak")) == nil

	entries, truncated, err := Tree(dir)
	if err != nil || truncated {
		t.Fatalf("tree: %v %v", err, truncated)
	}
	var paths []string
	for _, e := range entries {
		paths = append(paths, e.Path)
	}
	got := strings.Join(paths, " ")
	want := "bin bin/" + cmdFile("forge-pr") + " skills skills/review skills/review/SKILL.md"
	if !strings.HasPrefix(got, want) || strings.Contains(got, ".git") {
		t.Fatalf("tree order = %q", got)
	}
	for _, e := range entries {
		if e.Path == "bin/"+cmdFile("forge-pr") && e.Mode != "x" {
			t.Error("the command is not marked executable")
		}
		if e.Path == "leak" && e.Link == "" {
			t.Error("a symlink was not reported as one")
		}
	}

	body, _, binary, err := ReadFile(dir, "skills/review/SKILL.md")
	if err != nil || binary || body != "# review\n" {
		t.Fatalf("read: %q %v %v", body, binary, err)
	}
	if _, _, binary, _ := ReadFile(dir, "logo.png"); !binary {
		t.Error("a binary file was not reported as binary")
	}
	for _, rel := range []string{"../plugins.yaml", "/etc/passwd", "", "bin"} {
		if _, _, _, err := ReadFile(dir, rel); err == nil {
			t.Errorf("read %q succeeded", rel)
		}
	}
	if linked {
		if _, _, _, err := ReadFile(dir, "leak"); err == nil {
			t.Error("a symlink to the agent's secrets was followed out of the plugin")
		}
	}
}

// A plugin folder swapped for a link out of the project: once pinned, TreeIn
// and ReadFileIn read the folder that was pinned; pinned after the swap, a
// project's plugin is refused, as Load refuses it.
func TestPinHoldsTheFolderItOpened(t *testing.T) {
	ws := t.TempDir()
	dir := plugin(t, filepath.Join(ws, ProjectDir), "forge", "name: forge\n")
	writeFile(t, filepath.Join(dir, "notes.md"), "pinned\n", 0o644)
	outside := plugin(t, t.TempDir(), "forge", "name: forge\n")
	writeFile(t, filepath.Join(outside, "notes.md"), "OUTSIDE\n", 0o644)
	writeFile(t, filepath.Join(outside, "stolen.txt"), "OUTSIDE\n", 0o644)
	if err := os.Symlink(outside, filepath.Join(t.TempDir(), "probe")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	p := Load(ws, "").Find("forge")
	if p == nil || p.Scope != ScopeProject || p.Outside {
		t.Fatalf("loaded %+v", p)
	}
	swap := func() {
		if err := os.Rename(dir, dir+".aside"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, dir); err != nil {
			t.Fatal(err)
		}
	}

	root, err := Pin(ws, p)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	swap()
	entries, _, err := TreeIn(root)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, e := range entries {
		paths = append(paths, e.Path)
	}
	if got := strings.Join(paths, " "); got != "notes.md plugin.yaml" {
		t.Errorf("tree after the swap = %q, want the pinned folder's", got)
	}
	if body, _, _, err := ReadFileIn(root, "notes.md"); err != nil || body != "pinned\n" {
		t.Errorf("read after the swap = %q %v, want the pinned file", body, err)
	}

	// Pinned again now, the folder leads out of the project.
	if r, err := Pin(ws, p); !errors.Is(err, within.ErrOutside) {
		if r != nil {
			r.Close()
		}
		t.Errorf("pinned a project plugin folder that links out: %v", err)
	}
	// A link that stays in the project is followed: a repo vendoring a plugin.
	os.Remove(dir)
	if err := os.Symlink("forge.aside", dir); err != nil {
		t.Fatal(err)
	}
	if r, err := Pin(ws, p); err != nil {
		t.Errorf("a plugin folder linked inside the project: %v", err)
	} else {
		body, _, _, err := ReadFileIn(r, "notes.md")
		r.Close()
		if err != nil || body != "pinned\n" {
			t.Errorf("read through a link inside the project = %q %v", body, err)
		}
	}
	if _, err := Pin(ws, &Plugin{Manifest: Manifest{Name: "pending"}, Scope: ScopeProject}); err == nil {
		t.Error("pinned a plugin with no folder")
	}
}
