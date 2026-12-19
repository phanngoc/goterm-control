package main

import (
	"os/exec"
	"testing"
)

// A bare PR number takes its repo from the folder's git origin — on the host
// for a host command, in the sandbox for a sandboxed one (runRemote).
func TestGitOrigin(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	if repo, present := gitOrigin(t.TempDir()); repo != "" || present {
		t.Errorf("a folder that is not a repo: %q %v", repo, present)
	}
	for _, c := range []struct {
		origin, want string
		present      bool
	}{
		{"git@github.com:acme/app.git", "acme/app", true},
		{"https://github.com/acme/app", "acme/app", true},
		{"https://x-access-token:secret@github.com/acme/app.git", "acme/app", true},
		{"https://gitlab.com/acme/app.git", "", true}, // an origin, not GitHub: the caller refuses
	} {
		dir := t.TempDir()
		for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", c.origin}} {
			if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
		if repo, present := gitOrigin(dir); repo != c.want || present != c.present {
			t.Errorf("origin %s: %q %v, want %q %v", c.origin, repo, present, c.want, c.present)
		}
	}
	// A repo with no origin is no origin.
	dir := t.TempDir()
	exec.Command("git", "-C", dir, "init", "-q").Run()
	if repo, present := gitOrigin(dir); repo != "" || present {
		t.Errorf("no origin: %q %v", repo, present)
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
