package deploy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDevIsDeclaredBesideDeploy(t *testing.T) {
	for raw, want := range map[string]string{
		`{"deploy":{"static":"dist"},"environments":{"development":{"auto":{"branch":"main"}}}}`: "",
		`{"deploy":{"static":"dist"}}`:                                                                             "none",
		`{"environments":{"development":{}}}`:                                                                      "needs \"deploy\"",
		`{"deploy":{"static":"dist","source":"workdir"},"environments":{"development":{}}}`:                        "from commits",
		`{"deploy":{"target":"host","recipe":"bomclaw"},"environments":{"development":{}}}`:                        "no DEV yet",
		`{"deploy":{"static":"dist"},"environments":{"development":{"target":"fly"}}}`:                             "\"host\"",
		`{"deploy":{"target":"fly","dockerfile":"Dockerfile"},"environments":{"development":{}}}`:                  "\"run\"",
		`{"deploy":{"target":"fly","dockerfile":"Dockerfile"},"environments":{"development":{"run":"npm start"}}}`: "",
		`{"deploy":{"static":"dist"},"environments":{"development":{"health":{"path":"x"}}}}`:                      "must start with /",
	} {
		s, err := Parse([]byte(raw))
		switch {
		case want == "none":
			if err != nil || s.Development != nil {
				t.Errorf("%s: %+v %v", raw, s, err)
			}
		case want == "":
			if err != nil || s.Development == nil {
				t.Errorf("%s: %+v %v", raw, s, err)
			}
		case err == nil || !strings.Contains(err.Error(), want):
			t.Errorf("%s: %v, want %q", raw, err, want)
		}
	}
}

// Writing "deploy" keeps "environments".
func TestWriteKeepsDevelopment(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, Manifest), []byte(`{"deploy":{"static":"dist"},"environments":{"development":{"manual":true}}}`), 0o644)
	s, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Static = "out"
	if err := Write(dir, s); err != nil {
		t.Fatal(err)
	}
	if s, err = Read(dir); err != nil || s.Static != "out" || s.Development == nil || !s.Development.Manual {
		t.Errorf("%+v %v", s, err)
	}
}

func TestBranchTipIsWhicheverIsAhead(t *testing.T) {
	ctx := context.Background()
	up, down := t.TempDir(), filepath.Join(t.TempDir(), "clone")
	git := func(dir string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(up, "init", "-q", "-b", "trunk")
	git(up, "commit", "-q", "--allow-empty", "-m", "one")
	git(up, "clone", "-q", up, down)
	git(up, "commit", "-q", "--allow-empty", "-m", "two")
	git(down, "fetch", "-q")
	tip, branch, err := BranchTip(ctx, down, "")
	if err != nil || branch != "trunk" || tip != git(up, "rev-parse", "HEAD") {
		t.Errorf("fetched: %s %s %v", tip, branch, err)
	}
	git(down, "commit", "-q", "--allow-empty", "-m", "mine")
	if tip, _, _ = BranchTip(ctx, down, "trunk"); tip != git(down, "rev-parse", "HEAD") {
		t.Errorf("a local commit that was not pushed is the newest here, got %s", tip)
	}
	if _, _, err := BranchTip(ctx, down, "nope"); err == nil {
		t.Error("an unknown branch has a tip")
	}
	if _, _, err := BranchTip(ctx, t.TempDir(), ""); err == nil {
		t.Error("a folder that is no checkout has a tip")
	}
}
