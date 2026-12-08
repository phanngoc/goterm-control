package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/safefs"
)

// What a publish is built from. It used to be the project folder as it stood:
// whatever an agent was halfway through editing went to PROD with it, and no
// commit named what was live. Now the default is a clean checkout of one
// commit, kept in a git worktree beside the coordination database — the
// working folder is not touched, so a deploy can run while someone edits —
// and reused between deploys so installed dependencies survive.

// Source modes.
const (
	SourceCommit  = "commit"
	SourceWorkdir = "workdir"
)

// Source is the folder a deploy reads and what it holds.
type Source struct {
	// Dir stands in for the project folder.
	Dir  string
	Mode string
	// Commit is the full hash built (HEAD's, for a workdir build).
	Commit, Short, Branch, Subject string
	// Dirty counts uncommitted files: carried by a workdir build, left
	// behind by a commit build.
	Dirty int
	// Note says, in words for the log and the room, anything the person
	// should know about what was and was not included.
	Note string
}

// SourceOptions say what to build.
type SourceOptions struct {
	// Commit to build; "" is HEAD.
	Commit string
	// Workdir builds the project folder as it is.
	Workdir bool
	// CacheDir holds this project's checkout (one per slot).
	CacheDir string
	// Static is the built folder, relative to the project, and HasBuild
	// whether a build command produces it. A project that publishes a folder
	// git does not hold, with nothing to build it, cannot come from a commit.
	Static   string
	HasBuild bool
	// Outputs are paths, relative to the project, that are expected to be
	// outside git: the built folder, the database file.
	Outputs []string
	// Fetch is run before resolving Commit when the commit is not here yet
	// (a push GitHub told us about): arguments to `git fetch`.
	Fetch []string
}

func git(ctx context.Context, dir string, out io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Stdout, cmd.Stderr = out, out
	return cmd.Run()
}

// PrepareSource readies the folder a deploy of projectDir is built from.
func PrepareSource(ctx context.Context, projectDir string, o SourceOptions, log io.Writer) (*Source, error) {
	step := func(format string, a ...any) { fmt.Fprintf(log, "▸ "+format+"\n", a...) }
	head := Git(ctx, projectDir)
	if head == nil {
		if o.Commit != "" {
			return nil, fmt.Errorf("%s is not a git checkout, so there is no commit %s to build", projectDir, o.Commit)
		}
		step("source: %s as it is (not a git checkout, so no commit names this version)", projectDir)
		return &Source{Dir: projectDir, Mode: SourceWorkdir}, nil
	}
	src := &Source{Dir: projectDir, Mode: SourceWorkdir, Commit: head.Commit, Short: head.Short,
		Branch: head.Branch, Subject: head.Subject, Dirty: head.Dirty}
	if o.Workdir && o.Commit == "" {
		if head.Dirty > 0 {
			src.Note = fmt.Sprintf("kèm %d file chưa commit", head.Dirty)
		}
		step("source: the project folder as it is — %s%s", head.Short, map[bool]string{true: fmt.Sprintf(" + %d uncommitted file(s)", head.Dirty)}[head.Dirty > 0])
		return src, nil
	}

	top, err := gitOut(ctx, projectDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("git: %w", err)
	}
	// A project may be a folder inside a bigger repository.
	realProj, _ := filepath.EvalSymlinks(projectDir)
	realTop, _ := filepath.EvalSymlinks(top)
	rel, err := filepath.Rel(realTop, realProj)
	if err != nil || strings.HasPrefix(rel, "..") {
		rel = "."
	}

	if len(o.Fetch) > 0 {
		step("git fetch %s", strings.Join(o.Fetch, " "))
		fctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		err := git(fctx, projectDir, log, append([]string{"fetch", "--quiet"}, o.Fetch...)...)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("git fetch failed: %w", err)
		}
	}
	want := o.Commit
	if want == "" {
		want = head.Commit
	}
	full, err := gitOut(ctx, projectDir, "rev-parse", "--verify", want+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("commit %s is not in %s", want, projectDir)
	}
	// A project whose bomclaw.json was never committed cannot be built from
	// a commit: the checkout would not say how to publish. Publishing the
	// folder, loudly, is better than refusing a project that worked yesterday.
	manifest := filepath.ToSlash(filepath.Join(rel, Manifest))
	if _, err := gitOut(ctx, projectDir, "cat-file", "-e", full+":"+manifest); err != nil {
		if o.Commit != "" {
			return nil, fmt.Errorf("commit %s has no %s — it cannot be published on its own", shortCommit(full), Manifest)
		}
		src.Note = Manifest + " chưa được commit nên publish từ thư mục làm việc"
		if head.Dirty > 0 {
			src.Note += fmt.Sprintf(" (kèm %d file chưa commit)", head.Dirty)
		}
		step("source: the project folder as it is — %s is not committed, so a clean checkout would not know how to publish. Commit it to publish from commits.", Manifest)
		return src, nil
	}

	// A commit is only publishable on its own when the checkout holds what
	// the publish needs. Two projects on the machine this was written for did
	// not: one serves a folder that was never committed, the other builds its
	// site from video clips git ignores. A clean checkout of either publishes
	// a broken site that looks like a success — so when HEAD was asked for
	// implicitly, such a project is published from its folder, and told why.
	if o.Commit == "" {
		if why := needsWorkdir(ctx, projectDir, rel, full, o); why != "" {
			src.Note = why + " nên publish từ thư mục làm việc"
			if head.Dirty > 0 {
				src.Note += fmt.Sprintf(" (kèm %d file chưa commit)", head.Dirty)
			}
			step("source: the project folder as it is — %s. A clean checkout of %s would publish a broken site. Commit what the publish needs, or set \"source\": \"workdir\" to say this is intended.", why, head.Short)
			return src, nil
		}
	} else if why := needsWorkdir(ctx, projectDir, rel, full, o); why != "" {
		step("warning: %s — this commit is built from a clean checkout regardless, and may be missing them", why)
	}

	if o.CacheDir == "" {
		return nil, fmt.Errorf("no build folder configured")
	}
	if err := os.MkdirAll(filepath.Dir(o.CacheDir), 0o755); err != nil {
		return nil, err
	}
	_ = git(ctx, projectDir, io.Discard, "worktree", "prune")
	if _, err := os.Stat(filepath.Join(o.CacheDir, ".git")); err != nil {
		_ = os.RemoveAll(o.CacheDir)
		if err := git(ctx, projectDir, log, "worktree", "add", "--force", "--detach", o.CacheDir, full); err != nil {
			return nil, fmt.Errorf("git worktree add failed: %w", err)
		}
	} else {
		if err := git(ctx, o.CacheDir, log, "checkout", "--quiet", "--force", "--detach", full); err != nil {
			return nil, fmt.Errorf("git checkout %s failed: %w", shortCommit(full), err)
		}
		// Files a previous build left that this commit does not know. Not
		// -x: ignored folders (node_modules, caches) are the point of
		// keeping the checkout.
		_ = git(ctx, o.CacheDir, io.Discard, "clean", "-fd", "--quiet")
	}

	line, _ := gitOut(ctx, o.CacheDir, "log", "-1", "--format=%h%x00%s")
	short, subject, _ := strings.Cut(line, "\x00")
	src.Dir, src.Mode = filepath.Join(o.CacheDir, rel), SourceCommit
	src.Commit, src.Short, src.Subject = full, short, subject
	if o.Commit != "" && full != head.Commit {
		src.Branch = ""
		src.Dirty = 0
	}
	step("source: commit %s %s (clean checkout)", short, subject)
	if o.Commit == "" && head.Dirty > 0 {
		src.Note = fmt.Sprintf("%d file chưa commit KHÔNG lên PROD", head.Dirty)
		step("note: %d uncommitted file(s) in the project folder are NOT in this publish. Commit them, or publish with \"include uncommitted\".", head.Dirty)
	}
	copyLocalEnv(projectDir, src.Dir, step)
	return src, nil
}

// copyLocalEnv carries a project's untracked .env files into the checkout.
// They are ignored by git on purpose and a build that reads them would
// otherwise succeed with half its configuration missing.
//
// A customer's project folder is written by its sandboxed agent, and this runs
// outside the sandbox: a .env that is a link to the operator's own .env, or a
// project folder swapped for a link to ~/.bomclaw, would carry the gateway's
// secrets into the build and from there into what gets published
// (docs/design/byo-agents.md, H3). So the folder must resolve inside its
// workspace, a link is never copied, and each file is read through an
// os.Root at the folder.
func copyLocalEnv(from, to string, step func(string, ...any)) {
	if err := safefs.Confined(coord.WorkspacesRoot(), from); err != nil {
		step("source: .env files NOT copied: %v", err)
		return
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return
	}
	var copied []string
	for _, e := range entries {
		n := e.Name()
		if !e.Type().IsRegular() || !(n == ".env" || strings.HasPrefix(n, ".env.")) || n == ".env.example" || n == ".env.sample" {
			if e.Type()&os.ModeSymlink != 0 && (n == ".env" || strings.HasPrefix(n, ".env.")) {
				step("source: %s is a link, not copied", n)
			}
			continue
		}
		b, err := safefs.ReadFile(from, n)
		if err != nil {
			continue
		}
		if os.WriteFile(filepath.Join(to, n), b, 0o600) == nil {
			copied = append(copied, n)
		}
	}
	if len(copied) > 0 {
		step("source: copied %s from the project folder (not in git)", strings.Join(copied, ", "))
	}
}

// installers are how a clean checkout gets its dependencies, by lockfile.
var installers = []struct{ lock, cmd string }{
	{"pnpm-lock.yaml", "pnpm install --frozen-lockfile"},
	{"bun.lockb", "bun install --frozen-lockfile"},
	{"bun.lock", "bun install --frozen-lockfile"},
	{"yarn.lock", "yarn install --frozen-lockfile"},
	{"package-lock.json", "npm ci"},
}

// InstallCommand is what Install runs for a build folder: the spec's own
// command, else the one its lockfile implies. "" when there is nothing to do.
func InstallCommand(r Resolved) (cmd, lockfile string) {
	if r.Install == "none" {
		return "", ""
	}
	for _, in := range installers {
		p := filepath.Join(r.WorkDir, in.lock)
		if _, err := os.Stat(p); err == nil {
			if r.Install != "" {
				return r.Install, p
			}
			return in.cmd, p
		}
	}
	return r.Install, ""
}

// Install gives a clean checkout its dependencies before the build. Skipped
// when the lockfile has not changed since the last install here — that is
// what keeping the checkout between deploys buys.
func Install(ctx context.Context, r Resolved, run Runner, log io.Writer) error {
	if r.Build == "" {
		return nil
	}
	cmd, lock := InstallCommand(r)
	if cmd == "" {
		return nil
	}
	if iso := IsolationFrom(ctx); iso != nil && iso.Build != nil {
		run = iso.Build // a customer's install runs in its sandbox
	}
	if run == nil {
		run = ExecRunner
	}
	stamp := filepath.Join(r.WorkDir, ".bomclaw-installed")
	sum := ""
	if lock != "" {
		if b, err := os.ReadFile(lock); err == nil {
			h := sha256.Sum256(append(b, []byte(cmd)...))
			sum = hex.EncodeToString(h[:])
		}
	}
	if old, err := os.ReadFile(stamp); err == nil && sum != "" && string(old) == sum {
		fmt.Fprintf(log, "▸ install: dependencies unchanged since the last deploy, skipped\n")
		return nil
	}
	fmt.Fprintf(log, "▸ install: %s\n", cmd)
	// A login shell: under launchd this process has almost no PATH, and
	// node lives wherever the person's profile says.
	if err := run(ctx, r.WorkDir, nil, log, loginShell(), "-lc", cmd); err != nil {
		return fmt.Errorf("install failed: %w", err)
	}
	if sum != "" {
		_ = os.WriteFile(stamp, []byte(sum), 0o644)
	}
	return nil
}

func loginShell() string {
	if sh := os.Getenv("SHELL"); sh != "" {
		return sh
	}
	return "/bin/sh"
}

// RemoveSource drops a slot's checkout (a preview that was closed).
func RemoveSource(ctx context.Context, projectDir, cacheDir string) {
	if cacheDir == "" {
		return
	}
	_ = git(ctx, projectDir, io.Discard, "worktree", "remove", "--force", cacheDir)
	_ = os.RemoveAll(cacheDir)
	_ = git(ctx, projectDir, io.Discard, "worktree", "prune")
}

// HasCommit reports whether dir's repository already holds a commit.
func HasCommit(ctx context.Context, dir, commit string) bool {
	_, err := gitOut(ctx, dir, "cat-file", "-e", commit+"^{commit}")
	return err == nil
}

// RemoteRepo is the GitHub "owner/name" a checkout's origin points at, or "".
func RemoteRepo(ctx context.Context, dir string) string {
	u, err := gitOut(ctx, dir, "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	u = strings.TrimSuffix(strings.TrimSpace(u), ".git")
	for _, p := range []string{"git@github.com:", "ssh://git@github.com/", "https://github.com/", "http://github.com/"} {
		if strings.HasPrefix(u, p) {
			return strings.Trim(strings.TrimPrefix(u, p), "/")
		}
	}
	return ""
}

// expectedIgnored are names a clean checkout is supposed to lack: installed
// dependencies, build output, caches, local settings.
var expectedIgnored = map[string]bool{
	"node_modules": true, "dist": true, "build": true, "out": true, ".next": true, ".nuxt": true, ".output": true,
	".svelte-kit": true, ".astro": true, ".vercel": true, ".wrangler": true, ".turbo": true, ".cache": true,
	".parcel-cache": true, "coverage": true, "__pycache__": true, ".pytest_cache": true, ".mypy_cache": true,
	".ruff_cache": true, ".venv": true, "venv": true, ".DS_Store": true, ".idea": true, ".vscode": true,
	"tmp": true, ".tmp": true, "logs": true, ".claude": true, ".bomclaw-installed": true, "target": true,
	".gradle": true, ".terraform": true, "Thumbs.db": true,
}

func expectedPath(p string, outputs []string) bool {
	p = strings.Trim(filepath.ToSlash(p), "/")
	for _, o := range outputs {
		o = strings.Trim(filepath.ToSlash(o), "/")
		if o != "" && (p == o || strings.HasPrefix(p, o+"/") || strings.HasPrefix(o, p+"/")) {
			return true
		}
	}
	for _, part := range strings.Split(p, "/") {
		if expectedIgnored[part] || strings.HasPrefix(part, ".env") {
			return true
		}
	}
	for _, suffix := range []string{".log", ".pyc", ".tsbuildinfo", ".swp", ".sqlite-wal", ".sqlite-shm", ".db-wal", ".db-shm"} {
		if strings.HasSuffix(p, suffix) {
			return true
		}
	}
	return false
}

// needsWorkdir says, in words for the room, why a commit of this project
// cannot be published on its own — or "" when it can.
func needsWorkdir(ctx context.Context, projectDir, rel, commit string, o SourceOptions) string {
	// A served folder git does not hold, and nothing that builds it.
	if o.Static != "" && !o.HasBuild {
		in := filepath.ToSlash(filepath.Join(rel, o.Static))
		tracked, _ := gitOut(ctx, projectDir, "ls-tree", "-r", "--name-only", commit, "--", ":/"+in)
		if strings.TrimSpace(tracked) == "" {
			n := 0
			_ = walkFiles(filepath.Join(projectDir, o.Static), func(os.FileInfo) { n++ })
			if n > 0 {
				return fmt.Sprintf("thư mục %s chưa nằm trong git và không có lệnh build", o.Static)
			}
		}
	}
	// Ignored files that are not the usual dependencies, output and caches:
	// inputs a build reads that a checkout would not have.
	out, err := gitOut(ctx, projectDir, "status", "--porcelain", "--ignored", "--", ".")
	if err != nil {
		return ""
	}
	prefix := ""
	if rel != "." {
		prefix = filepath.ToSlash(rel) + "/"
	}
	var missing []string
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "!! ") {
			continue
		}
		p := strings.Trim(strings.TrimPrefix(line, "!! "), "\"")
		p = strings.TrimPrefix(p, prefix)
		if expectedPath(p, append(o.Outputs, o.Static)) {
			continue
		}
		missing = append(missing, p)
	}
	if len(missing) == 0 {
		return ""
	}
	show := missing
	if len(show) > 3 {
		show = show[:3]
	}
	more := ""
	if len(missing) > len(show) {
		more = fmt.Sprintf(" và %d mục khác", len(missing)-len(show))
	}
	return fmt.Sprintf("dự án có file ngoài git mà bản build có thể cần (%s%s)", strings.Join(show, ", "), more)
}
