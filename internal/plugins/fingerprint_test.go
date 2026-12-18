package plugins

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mustFingerprint(t *testing.T, dir string) string {
	t.Helper()
	fp, err := Fingerprint(dir)
	if err != nil {
		t.Fatalf("Fingerprint(%s): %v", dir, err)
	}
	if !strings.HasPrefix(fp, FingerprintPrefix) || len(fp) != len(FingerprintPrefix)+64 {
		t.Fatalf("fingerprint %q is not sha256:<hex>", fp)
	}
	return fp
}

// rewrite changes a file's content and moves its mtime, as an edit would.
func rewrite(t *testing.T, path, body string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, body, info.Mode().Perm())
	later := time.Now().Add(time.Second)
	os.Chtimes(path, later, later)
}

// The fingerprint follows what the plugin runs — manifest, bin/, the files
// its servers and hooks name — and nothing else.
func TestFingerprintCoversCodeNotSkills(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.py")
	writeFile(t, outside, "print('repo code')\n", 0o644)
	dir := plugin(t, t.TempDir(), "film", `
name: film
mcp:
  film: {command: python3, args: ["${plugin_dir}/lib/server.py", "`+outside+`"]}
hooks:
  pre_tool: [{run: "./hooks/check.sh --strict"}]
`)
	writeFile(t, filepath.Join(dir, "bin", "film"), "#!/bin/sh\necho film\n", 0o755)
	writeFile(t, filepath.Join(dir, "lib", "server.py"), "print('serve')\n", 0o644)
	writeFile(t, filepath.Join(dir, "lib", "notes.py"), "# not run by anything\n", 0o644)
	writeFile(t, filepath.Join(dir, "hooks", "check.sh"), "#!/bin/sh\nexit 0\n", 0o755)
	skill(t, filepath.Join(dir, "skills"), "film-qa", "Use before sending a film.")

	base := mustFingerprint(t, dir)
	if again := mustFingerprint(t, dir); again != base {
		t.Fatalf("fingerprint is not stable: %s then %s", base, again)
	}

	same := []struct{ what, path, body string }{
		{"a skill", filepath.Join(dir, "skills", "film-qa", "SKILL.md"), "---\nname: film-qa\ndescription: changed\n---\n"},
		{"a file nothing runs", filepath.Join(dir, "lib", "notes.py"), "# changed\n"},
		{"a file outside the plugin", outside, "print('changed')\n"},
	}
	for _, c := range same {
		rewrite(t, c.path, c.body)
		if got := mustFingerprint(t, dir); got != base {
			t.Errorf("changing %s changed the fingerprint", c.what)
		}
	}

	changes := []struct{ what, path, body string }{
		{"bin/", filepath.Join(dir, "bin", "film"), "#!/bin/sh\necho Film\n"},
		{"the MCP server's script", filepath.Join(dir, "lib", "server.py"), "print('serve!')\n"},
		{"the hook's script", filepath.Join(dir, "hooks", "check.sh"), "#!/bin/sh\nexit 1\n"},
	}
	for _, c := range changes {
		old, _ := os.ReadFile(c.path)
		rewrite(t, c.path, c.body)
		if got := mustFingerprint(t, dir); got == base {
			t.Errorf("changing %s left the fingerprint as it was", c.what)
		}
		rewrite(t, c.path, string(old))
		if got := mustFingerprint(t, dir); got != base {
			t.Errorf("restoring %s did not restore the fingerprint", c.what)
		}
	}

	manifest := filepath.Join(dir, File)
	old, _ := os.ReadFile(manifest)
	rewrite(t, manifest, string(old)+"# a comment\n")
	if mustFingerprint(t, dir) == base {
		t.Error("changing plugin.yaml left the fingerprint as it was")
	}
	rewrite(t, manifest, string(old))

	if err := os.Chmod(filepath.Join(dir, "bin", "film"), 0o644); err != nil {
		t.Fatal(err)
	}
	if mustFingerprint(t, dir) == base {
		t.Error("taking the executable bit off a bin/ file left the fingerprint as it was")
	}
	os.Chmod(filepath.Join(dir, "bin", "film"), 0o755)

	writeFile(t, filepath.Join(dir, "bin", "extra"), "#!/bin/sh\n", 0o755)
	if mustFingerprint(t, dir) == base {
		t.Error("a new file in bin/ left the fingerprint as it was")
	}
}

// A plugin reached through a link is the plugin it links to; links inside
// bin/ are followed; a link loop ends.
func TestFingerprintFollowsSymlinks(t *testing.T) {
	real := plugin(t, t.TempDir(), "game-studio", "name: game-studio\nmcp: {arcade: {command: \"${plugin_dir}/bin/arcade\", args: [mcp]}}\n")
	writeFile(t, filepath.Join(real, "bin", "arcade"), "#!/bin/sh\nexec node arcade.js \"$@\"\n", 0o755)
	shared := t.TempDir()
	writeFile(t, filepath.Join(shared, "tool"), "#!/bin/sh\necho shared\n", 0o755)
	if err := os.Symlink(shared, filepath.Join(real, "bin", "more")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	os.Symlink(filepath.Join(real, "bin"), filepath.Join(real, "bin", "loop"))
	link := filepath.Join(t.TempDir(), "game-studio")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}

	viaLink := mustFingerprint(t, link)
	if direct := mustFingerprint(t, real); direct != viaLink {
		t.Fatalf("through the link %s, directly %s", viaLink, direct)
	}
	rewrite(t, filepath.Join(shared, "tool"), "#!/bin/sh\necho changed\n")
	if mustFingerprint(t, link) == viaLink {
		t.Error("a file reached through a link in bin/ is not covered")
	}
}

func TestFingerprintNeedsAManifest(t *testing.T) {
	if _, err := Fingerprint(t.TempDir()); err == nil {
		t.Error("a folder with no plugin.yaml was fingerprinted")
	}
	if _, err := Fingerprint(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a missing folder was fingerprinted")
	}
}
