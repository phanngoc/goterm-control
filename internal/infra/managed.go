package infra

// Managed apps: a project's long-running server, run by bomclaw's own runtime
// supervisor (internal/supervisor) inside a sandbox. pm2 did this until
// 2026-12-08; MigratePM2 moves what it still runs.
//
// Before managed apps, "put it in pm2" meant hand-writing a .cjs ecosystem
// file, and most servers never got there: on 2026-11-27 six were listening
// with nothing to restart or stop them. Run and Adopt make the managed way the
// short way: one command writes the spec and the sandbox profile, and the
// supervisor starts it.
//
// The sandbox (macOS sandbox-exec, the same mechanism as internal/fsguard):
//
//   - writes only inside the project folder, temp dirs and tool caches;
//   - cannot read credentials: ~/.ssh, ~/.aws, the agents' and the shared
//     secrets stores, the supervisor's specs (they hold every app's
//     environment) and pm2's old dump;
//   - starts with exactly the spec's environment: PATH, HOME, HOST, LANG,
//     USER, TMPDIR and what it is given. The supervisor adds nothing of its
//     own — pm2 merged in the environment of whoever ran `pm2 start`, and a
//     test app on 2026-11-27 saw the calling shell's session tokens.
//
// What it cannot do: confine listening to loopback. SBPL only knows "*" and
// "localhost" as hosts, and "localhost" also matches a wildcard bind (tested
// 2026-11-27). HOST=127.0.0.1 is passed instead, and a managed app that
// listens on all interfaces is flagged (Listener.Exposed).
//
// On Linux there is no sandbox-exec: an app runs with the clean environment
// and the supervisor's limits, unconfined, and says so (Sandboxed=false).

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// sandboxExec runs a command under an SBPL profile, then execs it in place:
// the pid the supervisor tracks is the program's own. envBin is how pm2
// entries emptied their environment; only read now, to recognise them.
const (
	sandboxExec = "/usr/bin/sandbox-exec"
	envBin      = "/usr/bin/env"
)

// App is one managed service.
type App struct {
	Name    string            `json:"name"`
	Project string            `json:"project"`
	Cwd     string            `json:"cwd"`
	Command []string          `json:"command"` // argv; [0] is resolved to an absolute path
	Env     map[string]string `json:"env,omitempty"`
	// MaxMemory restarts the app above this RSS (pm2 syntax, e.g. "1G").
	MaxMemory string `json:"max_memory,omitempty"`
	// AllowRead / AllowWrite open named paths the profile otherwise denies —
	// one file, not its folder: film-studio reads ~/.bomclaw/.env for its
	// Telegram token and writes the coord database through `bomclaw task new`.
	// Granted after the denies, so they win (SBPL: last match).
	AllowRead  []string `json:"allow_read,omitempty"`
	AllowWrite []string `json:"allow_write,omitempty"`
	// NoSandbox runs it unconfined. For a program the sandbox breaks; the
	// entry still lives with the others and is still restarted.
	NoSandbox bool `json:"no_sandbox,omitempty"`
}

// ManagedDir is where pm2 ecosystem files were generated, before the runtime
// supervisor. Read by MigratePM2 only.
func (in *Infra) ManagedDir() string {
	return filepath.Join(in.Home, ".goterm-shared", "pm2", "managed")
}

var appName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// slug turns a folder or project name into an app name.
func slug(s string) string {
	s = strings.ToLower(s)
	s = regexp.MustCompile(`[^a-z0-9._-]+`).ReplaceAllString(s, "-")
	s = strings.Trim(s, "-._")
	if len(s) > 63 {
		s = s[:63]
	}
	return s
}

// secretPaths are never readable from inside the sandbox.
func (in *Infra) secretPaths() []string {
	h := in.Home
	return []string{
		filepath.Join(h, ".ssh"), filepath.Join(h, ".aws"), filepath.Join(h, ".gnupg"),
		filepath.Join(h, ".kube"), filepath.Join(h, ".docker"), filepath.Join(h, ".netrc"),
		filepath.Join(h, ".config", "gh"), filepath.Join(h, ".config", "gcloud"),
		filepath.Join(h, "Library", "Keychains"),
		filepath.Join(h, ".bomclaw"), filepath.Join(h, ".bomclaw2"), filepath.Join(h, ".bomclaw3"),
		filepath.Join(h, ".goterm"), filepath.Join(h, ".goterm2"), filepath.Join(h, ".goterm3"),
		filepath.Join(h, ".goterm-shared", "data"),
		filepath.Join(h, ".pm2"),
		filepath.Join(h, ".goterm-shared", "pm2"),
		// The specs: every app's environment. Not the whole runtime folder:
		// an app's own stdout/stderr are files in runtime/logs, and node
		// fstat()s them at start and aborts when that is denied (2026-12-08).
		filepath.Join(in.runtimeDir(), "apps"),
	}
}

// writablePaths are the places outside the project a normal dev toolchain
// writes to: package caches. Temp dirs are outside home and stay writable.
func (in *Infra) writablePaths() []string {
	h := in.Home
	return []string{
		filepath.Join(h, ".npm"), filepath.Join(h, ".cache"), filepath.Join(h, "Library", "Caches"),
		filepath.Join(h, ".bun"), filepath.Join(h, ".pnpm-store"), filepath.Join(h, "Library", "pnpm"),
		filepath.Join(h, ".yarn"),
	}
}

// Profile is the SBPL for an app working in cwd, plus its grants.
func (in *Infra) Profile(cwd string, grants ...[]string) string {
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n")
	b.WriteString(";; writes: the project, temp, package caches\n")
	fmt.Fprintf(&b, "(deny file-write* (subpath %s))\n", sbQuote(in.Home))
	// No log folder: the supervisor opens an app's logs and hands it the
	// descriptors, so the app needs no access to where they live.
	allow := append([]string{cwd}, in.writablePaths()...)
	b.WriteString("(allow file-write*")
	for _, p := range allow {
		fmt.Fprintf(&b, "\n  (subpath %s)", sbQuote(p))
	}
	b.WriteString(")\n;; credentials: never readable\n(deny file-read* file-write*")
	for _, p := range in.secretPaths() {
		// A project that lives inside one of these (it should not) keeps
		// its own folder: denying it would only make the app fail.
		if cwd == p || strings.HasPrefix(cwd, p+string(filepath.Separator)) {
			continue
		}
		fmt.Fprintf(&b, "\n  (subpath %s)", sbQuote(p))
	}
	b.WriteString(")\n")
	ops := []string{"file-read*", "file-read* file-write*"}
	for i, paths := range grants {
		if i >= len(ops) || len(paths) == 0 {
			continue
		}
		fmt.Fprintf(&b, ";; granted to this app\n(allow %s", ops[i])
		for _, p := range paths {
			fmt.Fprintf(&b, "\n  (subpath %s)", sbQuote(p))
		}
		b.WriteString(")\n")
	}
	// A granted file is reached through its denied folders: let those be
	// stat'ed (not listed, not read). Go's MkdirAll on the coord folder
	// failed without it.
	parents := map[string]bool{}
	for _, paths := range grants {
		for _, p := range paths {
			for d := filepath.Dir(p); d != in.Home && d != "/" && d != "."; d = filepath.Dir(d) {
				parents[d] = true
			}
		}
	}
	if len(parents) > 0 {
		ds := make([]string, 0, len(parents))
		for d := range parents {
			ds = append(ds, d)
		}
		sort.Strings(ds)
		b.WriteString("(allow file-read-metadata")
		for _, d := range ds {
			fmt.Fprintf(&b, "\n  (literal %s)", sbQuote(d))
		}
		b.WriteString(")\n")
	}
	return b.String()
}

func sbQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// ecosystem is pm2's JSON ecosystem file: what `infra run` wrote before the
// runtime supervisor. Read only now, by MigratePM2.
type ecosystem struct {
	Apps []pm2Entry `json:"apps"`
}

type pm2Entry struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	// Bomclaw is the request the entry was made from.
	Bomclaw App `json:"bomclaw"`
}

func readEcosystem(path string) (ecosystem, error) {
	var eco ecosystem
	b, err := os.ReadFile(path)
	if err != nil {
		return eco, err
	}
	return eco, json.Unmarshal(b, &eco)
}

// baseEnv is what every managed app starts with, and all it starts with:
// the supervisor hands an app exactly its spec's environment.
func (in *Infra) baseEnv(bin string) map[string]string {
	path := strings.Join(uniq([]string{filepath.Dir(bin), "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}), ":")
	env := map[string]string{"PATH": path, "HOME": in.Home, "HOST": "127.0.0.1", "LANG": "en_US.UTF-8"}
	if u := os.Getenv("USER"); u != "" {
		env["USER"] = u
	}
	if t := os.Getenv("TMPDIR"); t != "" {
		env["TMPDIR"] = t
	}
	return env
}

func uniq(ss []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range ss {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// resolveBin makes argv[0] absolute: as given, against the project's
// node_modules/.bin, then PATH.
func resolveBin(cwd, name string) (string, error) {
	if filepath.IsAbs(name) {
		if st, err := os.Stat(name); err != nil || st.IsDir() {
			return "", fmt.Errorf("%s: not an executable file", name)
		}
		return name, nil
	}
	if strings.Contains(name, "/") {
		return resolveBin(cwd, filepath.Join(cwd, name))
	}
	if p := filepath.Join(cwd, "node_modules", ".bin", name); fileExists(p) {
		return p, nil
	}
	p, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s: not found on PATH", name)
	}
	return filepath.Abs(p)
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// carriedEnv are the variables an adopted server keeps from its old process:
// the ones that say where and how it serves. Everything else (API keys the
// starting shell happened to have) stays behind.
var carriedEnv = []string{"PORT", "HOST", "BASE_PATH", "NODE_ENV", "PYTHONPATH", "VIRTUAL_ENV"}

// Adopt takes a stray server (listening, managed by nothing) into pm2: same
// program, arguments and folder, now sandboxed. The stray is stopped first,
// since the new one needs its port.
func (in *Infra) Adopt(ctx context.Context, pid int, name, project string) (Result, error) {
	snap := in.Snapshot(ctx)
	var l *Listener
	for i := range snap.Listeners {
		if snap.Listeners[i].PID == pid {
			l = &snap.Listeners[i]
			break
		}
	}
	switch {
	case l == nil:
		return Result{}, fmt.Errorf("pid %d is not listening on any port", pid)
	case l.ManagedBy != "":
		return Result{}, fmt.Errorf("pid %d is already managed by %s", pid, l.ManagedBy)
	case l.System:
		return Result{}, fmt.Errorf("pid %d (%s) is part of macOS or an app", pid, l.Command)
	case l.Tool:
		return Result{}, fmt.Errorf("pid %d (%s) is a CLI tool's own daemon; the tool starts and stops it", pid, l.Command)
	case l.Cwd == "":
		return Result{}, fmt.Errorf("pid %d: cannot read its working folder", pid)
	}
	exe, argv, env, err := in.procArgs(pid)
	if err != nil {
		return Result{}, fmt.Errorf("pid %d: read its command line: %w", pid, err)
	}
	if len(argv) == 0 {
		return Result{}, fmt.Errorf("pid %d: empty command line", pid)
	}
	// The kernel's exec path, not argv[0]: "node" on a PATH pm2 will not
	// have becomes the exact binary that was running.
	if exe != "" {
		argv[0] = exe
	}
	a := App{Name: name, Project: firstNonEmpty(project, l.Project), Cwd: l.Cwd, Command: argv, Env: map[string]string{}}
	if a.Project == "" {
		a.Project = slug(filepath.Base(l.Cwd))
	}
	a.Project = slug(a.Project)
	if a.Name == "" {
		a.Name = a.Project
		if base := slug(filepath.Base(l.Cwd)); base != a.Project {
			a.Name = a.Project + "-" + base
		}
	}
	for _, k := range carriedEnv {
		if v, ok := env[k]; ok {
			a.Env[k] = v
		}
	}
	// Validate everything that does not need the port before stopping the
	// stray: a refusal here leaves it running as it was.
	if !appName.MatchString(a.Name) || !appName.MatchString(a.Project) {
		return Result{}, fmt.Errorf("app %q / project %q: lowercase letters, digits, . _ - (max 63)", a.Name, a.Project)
	}
	// A process keeps running in a folder deleted under it, and lsof still
	// names the old path: motor-3d's dev server served a deleted project for
	// three months. There is nothing to restart it from; stop it instead.
	if st, err := os.Stat(a.Cwd); err != nil || !st.IsDir() {
		return Result{}, fmt.Errorf("pid %d runs in %s, which no longer exists — nothing to run it from; stop it instead", pid, a.Cwd)
	}
	if _, err := resolveBin(a.Cwd, a.Command[0]); err != nil {
		return Result{}, err
	}
	if err := killTERM(pid); err != nil {
		return Result{}, fmt.Errorf("stop pid %d: %w", pid, err)
	}
	if !in.waitGone(pid, 8*time.Second) {
		_ = killKILL(pid)
		in.waitGone(pid, 2*time.Second)
	}
	r, err := in.RunApp(ctx, a)
	if err != nil {
		return Result{}, fmt.Errorf("stopped pid %d, then: %w — its command was: %s", pid, err, strings.Join(argv, " "))
	}
	r.Ran = fmt.Sprintf("kill %d (:%d) → %s", pid, l.Port, r.Ran)
	return r, nil
}

func (in *Infra) waitGone(pid int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if !alive(pid) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return !alive(pid)
}

// parseProcArgs reads the kern.procargs2 layout: argc (int32, host order),
// the exec path, NUL padding, argv, then the environment.
func parseProcArgs(b []byte) (exe string, argv []string, env map[string]string, err error) {
	if len(b) < 4 {
		return "", nil, nil, fmt.Errorf("short procargs")
	}
	argc := int(int32(uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24))
	rest := b[4:]
	i := indexNUL(rest)
	exe, rest = string(rest[:i]), rest[i:]
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	env = map[string]string{}
	for n := 0; len(rest) > 0; n++ {
		i := indexNUL(rest)
		s := string(rest[:i])
		if i < len(rest) {
			rest = rest[i+1:]
		} else {
			rest = nil
		}
		if n < argc {
			argv = append(argv, s)
			continue
		}
		if s == "" {
			break
		}
		if k, v, ok := strings.Cut(s, "="); ok {
			env[k] = v
		}
	}
	if len(argv) != argc {
		return "", nil, nil, fmt.Errorf("procargs: %d of %d arguments", len(argv), argc)
	}
	return exe, argv, env, nil
}

func indexNUL(b []byte) int {
	for i, c := range b {
		if c == 0 {
			return i
		}
	}
	return len(b)
}

// sandboxed says whether a pm2 app runs under sandbox-exec, directly or
// behind env -i.
func sandboxed(script string, args []string) bool {
	if script == sandboxExec {
		return true
	}
	if script != envBin {
		return false
	}
	for _, a := range args {
		if a == sandboxExec {
			return true
		}
	}
	return false
}
