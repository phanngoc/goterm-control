package deploy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/ngocp/goterm-control/internal/connectors"
)

// DEV: a commit deployed on this machine, to accept before PROD gets it.
//
//	"environments": {
//	  "development": {"auto": {"branch": "main"}}
//	}
//
// It is not the Preview, which is a dev server over whatever is being edited:
// DEV is built from a clean checkout of one commit, the way PROD is, with its
// own variables and its own database, and stays as it was until the next
// deployment. Declaring it changes what PROD takes: only a commit that DEV
// passed (gateway/devship.go).

// DevSpec is bomclaw.json's environments.development.
type DevSpec struct {
	// Target is where it runs. "host" (this machine) is the only one.
	Target string `json:"target,omitempty"`
	// Run starts an app that has a server ($PORT, $HOST), for a project that
	// is neither a built folder nor a Worker script.
	Run string `json:"run,omitempty"`
	// Base is what path Run's server expects, as in "preview": "strip" (the
	// default) gives it "/", "keep" gives it $BASE_PATH.
	Base string `json:"base,omitempty"`
	// Auto names the branch whose new commits are deployed here. Default:
	// the repository's default branch.
	Auto *Auto `json:"auto,omitempty"`
	// Manual turns that off: DEV is deployed when asked.
	Manual bool `json:"manual,omitempty"`
	// Health is the check here. Default: deploy.health.
	Health *Health `json:"health,omitempty"`
}

// Branch is the branch DEV follows; "" is the repository's default.
func (d *DevSpec) Branch() string {
	if d == nil || d.Auto == nil {
		return ""
	}
	return d.Auto.Branch
}

func (d *DevSpec) validate(s *Spec) error {
	if d.Target != "" && d.Target != HostTarget {
		return fmt.Errorf("environments.development.target %q: DEV runs on this machine, \"host\"", d.Target)
	}
	if s == nil {
		return fmt.Errorf("environments.development needs \"deploy\", which says how the project is built")
	}
	if s.Target == HostTarget {
		return fmt.Errorf("environments.development: a project whose PROD is this machine's own processes has no DEV yet")
	}
	if s.Source == SourceWorkdir {
		return fmt.Errorf("environments.development: DEV and PROD are built from commits; remove \"source\": \"workdir\" from deploy (and commit what the build needs)")
	}
	if d.Base != "" && d.Base != "strip" && d.Base != "keep" {
		return fmt.Errorf("environments.development.base is \"strip\" or \"keep\", not %q", d.Base)
	}
	if h := d.Health; h != nil && h.Path != "" && !strings.HasPrefix(h.Path, "/") {
		return fmt.Errorf("environments.development.health.path %q must start with /", h.Path)
	}
	if d.Run == "" && s.Static == "" && s.Main == "" {
		return fmt.Errorf("environments.development needs \"run\", the command that starts the app on $PORT (deploy has neither \"static\" nor \"main\")")
	}
	return nil
}

func parseDev(raw []byte) (*DevSpec, error) {
	var mf struct {
		Environments struct {
			Development *DevSpec `json:"development"`
		} `json:"environments"`
	}
	if err := json.Unmarshal(raw, &mf); err != nil {
		return nil, err
	}
	return mf.Environments.Development, nil
}

// How a DEV release is served.
const (
	DevStatic = "static" // built files
	DevWorker = "worker" // the Worker script, under wrangler dev
	DevRun    = "run"    // environments.development.run
)

// DevKind is how DEV serves a commit built as r.
func DevKind(d *DevSpec, r Resolved) string {
	switch {
	case d.Run != "":
		return DevRun
	case r.MainPath != "":
		return DevWorker
	}
	return DevStatic
}

// BranchTip is the newest commit of a branch: the local branch or the one
// fetched from origin, whichever is ahead. "" names the default branch.
func BranchTip(ctx context.Context, dir, branch string) (commit, name string, err error) {
	if branch == "" {
		if ref, err := gitOut(ctx, dir, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
			branch = strings.TrimPrefix(ref, "origin/")
		}
	}
	names := []string{branch}
	if branch == "" {
		names = []string{"main", "master"}
	}
	for _, n := range names {
		local, lerr := gitOut(ctx, dir, "rev-parse", "--verify", "--quiet", "refs/heads/"+n)
		remote, rerr := gitOut(ctx, dir, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+n)
		switch {
		case lerr != nil && rerr != nil:
			continue
		case lerr != nil:
			return remote, n, nil
		case rerr == nil && IsAncestor(ctx, dir, local, remote):
			return remote, n, nil
		}
		return local, n, nil
	}
	if branch == "" {
		if g := Git(ctx, dir); g != nil {
			return g.Commit, g.Branch, nil
		}
		return "", "", fmt.Errorf("%s is not a git checkout with a commit: DEV is deployed from commits", dir)
	}
	return "", "", fmt.Errorf("no branch %q in %s", branch, dir)
}

// FullCommit is a commit's full hash, or an error when dir does not hold it.
func FullCommit(ctx context.Context, dir, commit string) (string, error) {
	full, err := gitOut(ctx, dir, "rev-parse", "--verify", "--quiet", commit+"^{commit}")
	if err != nil || strings.HasPrefix(commit, "-") {
		return "", fmt.Errorf("commit %s is not in %s", commit, dir)
	}
	return full, nil
}

// IsAncestor reports whether a is b or a commit b is built on.
func IsAncestor(ctx context.Context, dir, a, b string) bool {
	_, err := gitOut(ctx, dir, "merge-base", "--is-ancestor", a, b)
	return err == nil
}

// CommitsBetween counts what to has and from lacks; -1 when it cannot be told.
func CommitsBetween(ctx context.Context, dir, from, to string) int {
	if from == "" || to == "" {
		return -1
	}
	s, err := gitOut(ctx, dir, "rev-list", "--count", from+".."+to)
	if err != nil {
		return -1
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return -1
	}
	return n
}

// Build runs a project's build command and returns the connectors' values its
// app gets. DEV's half of what a provider does in Deploy.
func Build(ctx context.Context, r Resolved, run Runner, log io.Writer) ([]connectors.Var, error) {
	if run == nil {
		run = ExecRunner
	}
	step := func(format string, a ...any) { fmt.Fprintf(log, "▸ "+format+"\n", a...) }
	vars := projectConnectors(ctx, r, step)
	if r.Build != "" {
		step("build: %s", r.Build)
		if err := run(ctx, r.WorkDir, buildEnv(r, vars), log, "sh", "-c", r.Build); err != nil {
			return nil, fmt.Errorf("build failed: %w", err)
		}
	}
	if r.StaticDir != "" {
		n := 0
		_ = walkFiles(r.StaticDir, func(os.FileInfo) { n++ })
		if n == 0 {
			return nil, fmt.Errorf("%s is empty or missing after the build — nothing to serve", r.StaticDir)
		}
	}
	return vars, nil
}

// BuildPrint is a digest of what a build of r reads besides the commit: the
// build command, its variables, the untracked .env files. Two environments
// with the same print and the same commit build the same files.
func BuildPrint(ctx context.Context, r Resolved) string {
	vars := projectConnectors(ctx, r, func(string, ...any) {})
	env := buildEnv(r, vars)
	sort.Strings(env)
	h := sha256.New()
	fmt.Fprintf(h, "%q %q %q\n%q\n", r.Build, r.Install, r.Static, env)
	entries, _ := os.ReadDir(r.ProjectDir)
	for _, e := range entries {
		if e.Type().IsRegular() && (e.Name() == ".env" || strings.HasPrefix(e.Name(), ".env.")) {
			b, _ := os.ReadFile(filepath.Join(r.ProjectDir, e.Name()))
			fmt.Fprintf(h, "%q %q\n", e.Name(), b)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// DigestDir is one digest of a folder's files: their paths and contents.
func DigestDir(dir string) (string, int, error) {
	h, n := sha256.New(), 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		one := sha256.New()
		if _, err := io.Copy(one, f); err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		fmt.Fprintf(h, "%q %x\n", filepath.ToSlash(rel), one.Sum(nil))
		n++
		return nil
	})
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// CopyDir copies a folder's files. A link to a file becomes the file; a link
// to a folder is refused, since the copy would silently lack it.
func CopyDir(from, to string) error {
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		dst := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		info, err := os.Stat(p)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm()|0o200)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}

// DevWranglerConfig is the Worker's configuration under wrangler dev: PROD's,
// without its address and with a database that exists only here.
func DevWranglerConfig(r Resolved) map[string]any {
	r.Domain = ""
	return WranglerConfig(r, "dev")
}

// CopySQLite makes a consistent copy of a database that may be in use.
func CopySQLite(ctx context.Context, from, to string) error {
	db, err := sql.Open("sqlite", "file:"+from+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, `VACUUM INTO ?`, to)
	return err
}
