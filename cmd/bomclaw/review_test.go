package main

import (
	"os/exec"
	"testing"
)

// A bare PR number takes its repo from the folder's git origin — on the host
// for a host command, in the sandbox for a sandboxed one (runRemote).
func TestGitOriginRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	if got := gitOriginRepo(t.TempDir()); got != "" {
		t.Errorf("a folder that is not a repo: %q", got)
	}
	for _, c := range []struct{ origin, want string }{
		{"git@github.com:acme/app.git", "acme/app"},
		{"https://github.com/acme/app", "acme/app"},
		{"https://gitlab.com/acme/app.git", ""},
	} {
		dir := t.TempDir()
		for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", c.origin}} {
			if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
		if got := gitOriginRepo(dir); got != c.want {
			t.Errorf("origin %s: %q, want %q", c.origin, got, c.want)
		}
	}
}

func TestIsBarePR(t *testing.T) {
	for in, want := range map[string]bool{"12": true, "#12": true, " 7 ": true, "": false, "#": false,
		"o/n#12": false, "https://github.com/o/n/pull/1": false, "12a": false} {
		if got := isBarePR(in); got != want {
			t.Errorf("isBarePR(%q) = %v, want %v", in, got, want)
		}
	}
}
