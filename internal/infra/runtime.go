package infra

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/supervisor"
)

// KindApp names an app of the runtime supervisor.
const KindApp = "app"

// AppStatus is one supervised app, as the snapshot shows it.
type AppStatus struct {
	Name      string            `json:"name"`
	Project   string            `json:"project"`
	Status    string            `json:"status"` // running | stopped | backoff | errored | starting | unsupervised
	PID       int               `json:"pid,omitempty"`
	Mem       int64             `json:"mem"`
	CPU       float64           `json:"cpu"`
	StartedAt int64             `json:"started_at,omitempty"` // unix ms
	Restarts  int               `json:"restarts"`
	LastExit  string            `json:"last_exit,omitempty"`
	Cwd       string            `json:"cwd"`
	Command   []string          `json:"command"`
	Env       map[string]string `json:"env,omitempty"` // secret-looking values masked
	Port      int               `json:"port,omitempty"`
	Ports     []int             `json:"ports,omitempty"`
	Healthy   *bool             `json:"healthy,omitempty"`
	MaxMemory int64             `json:"max_memory,omitempty"`
	OutLog    string            `json:"out_log,omitempty"`
	ErrLog    string            `json:"err_log,omitempty"`
	Sandboxed bool              `json:"sandboxed"`
	Adopted   bool              `json:"adopted,omitempty"`
	Crashloop bool              `json:"crashloop,omitempty"`
	ProjectOf string            `json:"project_of,omitempty"` // the room whose folder holds Cwd
}

// runtimeDir is the supervisor's folder for this Infra's home.
func (in *Infra) runtimeDir() string {
	if in.RuntimeDir != "" {
		return in.RuntimeDir
	}
	if d := os.Getenv("BOMCLAW_RUNTIME_DIR"); d != "" {
		return d
	}
	return filepath.Join(in.Home, ".goterm-shared", "runtime")
}

func (in *Infra) rt() supervisor.Client { return supervisor.Client{Dir: in.runtimeDir()} }

// apps lists the supervisor's apps. When the supervisor is down, the
// definitions are still listed (status "unsupervised") with the error.
func (in *Infra) apps() ([]AppStatus, error) {
	sts, err := in.rt().List()
	out := make([]AppStatus, 0, len(sts))
	for _, st := range sts {
		a := AppStatus{Name: st.Name, Project: st.Project, Status: st.State, PID: st.PID, Mem: st.RSS, CPU: st.CPU,
			Restarts: st.Restarts, LastExit: st.LastExit, Cwd: st.Cwd, Command: st.Argv, Env: st.Env, Port: st.Port,
			Healthy: st.Healthy, MaxMemory: st.MaxMemory, OutLog: st.OutLog, ErrLog: st.ErrLog,
			Sandboxed: st.Sandboxed, Adopted: st.Adopted, Crashloop: st.State == "errored"}
		if !st.StartedAt.IsZero() && st.PID > 0 {
			a.StartedAt = st.StartedAt.UnixMilli()
		}
		if a.Port > 0 {
			a.Ports = []int{a.Port}
		}
		out = append(out, a)
	}
	return out, err
}

// spec turns a run request into the supervisor's spec, writing the app's
// sandbox profile beside it.
func (in *Infra) spec(a App) (supervisor.Spec, error) {
	bin, err := resolveBin(a.Cwd, a.Command[0])
	if err != nil {
		return supervisor.Spec{}, err
	}
	a.Command = append([]string{bin}, a.Command[1:]...)
	env := in.baseEnv(bin)
	for k, v := range a.Env {
		env[k] = v
	}
	maxMem, err := parseSize(firstNonEmpty(a.MaxMemory, "1G"))
	if err != nil {
		return supervisor.Spec{}, err
	}
	port, _ := strconv.Atoi(env["PORT"])
	meta, _ := json.Marshal(a)
	sp := supervisor.Spec{Name: a.Name, Project: a.Project, Cwd: a.Cwd, Argv: a.Command, Env: env,
		Port: port, MaxMemory: maxMem, Meta: meta}
	if !a.NoSandbox && runtime.GOOS == "darwin" {
		dir := filepath.Join(in.runtimeDir(), "profiles")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return supervisor.Spec{}, err
		}
		sb := filepath.Join(dir, a.Name+".sb")
		if err := os.WriteFile(sb, []byte(in.Profile(a.Cwd, a.AllowRead, a.AllowWrite)), 0o600); err != nil {
			return supervisor.Spec{}, err
		}
		sp.Argv = append([]string{sandboxExec, "-f", sb}, a.Command...)
		sp.Sandboxed = true
	}
	return sp, nil
}

// parseSize reads pm2's memory syntax: 512M, 1G, 300K, or bytes.
func parseSize(s string) (int64, error) {
	s = strings.TrimSpace(strings.ToUpper(s))
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "G"):
		mult, s = 1<<30, strings.TrimSuffix(s, "G")
	case strings.HasSuffix(s, "M"):
		mult, s = 1<<20, strings.TrimSuffix(s, "M")
	case strings.HasSuffix(s, "K"):
		mult, s = 1<<10, strings.TrimSuffix(s, "K")
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("memory %q: use e.g. 512M or 1G", s)
	}
	return int64(n * float64(mult)), nil
}

// RunApp writes the app's spec; the supervisor (re)starts it.
func (in *Infra) RunApp(ctx context.Context, a App) (Result, error) {
	if !appName.MatchString(a.Name) {
		return Result{}, fmt.Errorf("app name %q: lowercase letters, digits, . _ - (max 63)", a.Name)
	}
	if a.Project == "" {
		a.Project = a.Name
	}
	if !appName.MatchString(a.Project) {
		return Result{}, fmt.Errorf("project %q: lowercase letters, digits, . _ - (max 63)", a.Project)
	}
	if len(a.Command) == 0 {
		return Result{}, fmt.Errorf("no command")
	}
	if !filepath.IsAbs(a.Cwd) {
		return Result{}, fmt.Errorf("cwd %q must be absolute", a.Cwd)
	}
	if st, err := os.Stat(a.Cwd); err != nil || !st.IsDir() {
		return Result{}, fmt.Errorf("cwd %s: not a folder", a.Cwd)
	}
	for _, p := range append(append([]string{}, a.AllowRead...), a.AllowWrite...) {
		if !filepath.IsAbs(p) || filepath.Clean(p) == in.Home || filepath.Clean(p) == "/" {
			return Result{}, fmt.Errorf("grant %q: an absolute path narrower than home", p)
		}
	}
	if a.Cwd == in.Home || a.Cwd == "/" {
		return Result{}, fmt.Errorf("cwd %s: a project needs its own folder, the sandbox would allow writing all of it", a.Cwd)
	}
	sp, err := in.spec(a)
	if err != nil {
		return Result{}, err
	}
	if err := supervisor.WriteSpec(in.runtimeDir(), sp); err != nil {
		return Result{}, err
	}
	c := in.rt()
	// A restart, not only a kick: re-running an app with the same spec is
	// how an owner asks for a fresh process.
	err = c.Restart(sp.Name)
	how := "sandboxed"
	if !sp.Sandboxed {
		how = "unsandboxed"
	}
	r := Result{OK: true, Ran: fmt.Sprintf("runtime run %s (%s)", sp.Name, how)}
	if errors.Is(err, supervisor.ErrNotRunning) {
		r.Output = "saved; the runtime supervisor is not running, it starts the app when it starts (bomclaw runtime install)"
	} else if err != nil {
		return Result{}, err
	} else {
		r.Output = in.waitStarted(ctx, sp.Name)
	}
	return r, nil
}

// waitStarted says how the first seconds went: a server that dies at once
// should be reported by the command that started it, not found later.
func (in *Infra) waitStarted(ctx context.Context, name string) string {
	deadline := time.Now().Add(3 * time.Second)
	last := ""
	for time.Now().Before(deadline) && ctx.Err() == nil {
		sts, _ := in.rt().List()
		for _, st := range sts {
			if st.Name == name {
				last = st.State
				if st.State == "running" && time.Since(st.StartedAt) > 1500*time.Millisecond {
					return fmt.Sprintf("running, pid %d", st.PID)
				}
				if st.State == "errored" || st.State == "backoff" {
					return st.State + ": " + st.LastExit
				}
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return last
}

// appAction runs a verb on a supervised app.
func (in *Infra) appAction(a Action) (Result, error) {
	c := in.rt()
	var err error
	switch a.Verb {
	case "restart":
		err = c.Restart(a.Target)
	case "start":
		err = c.Start(a.Target)
	case "stop":
		err = c.Stop(a.Target)
	case "delete":
		err = c.Remove(a.Target)
		if err == nil {
			_ = os.Remove(filepath.Join(in.runtimeDir(), "profiles", a.Target+".sb"))
		}
	}
	if err != nil {
		return Result{}, fmt.Errorf("%s %s: %w", a.Verb, a.Target, err)
	}
	return Result{OK: true, Ran: "runtime " + a.Verb + " " + a.Target}, nil
}

// MigratePM2 moves every pm2 app into the supervisor: an entry `infra run`
// wrote keeps its request (same sandbox, grants, env); any other pm2 app is
// taken as pm2 ran it (script, args, cwd, its namespace) with a clean
// environment plus the variables that say where it serves. Each pm2 app is
// deleted from pm2 once its spec is written, so the port is free for the
// supervisor's start. An app pm2 had stopped stays stopped.
func (in *Infra) MigratePM2(ctx context.Context, dryRun bool) ([]string, error) {
	bin := in.pm2()
	if bin == "" {
		return nil, fmt.Errorf("pm2 not found: nothing to migrate")
	}
	apps, err := in.pm2List(ctx, bin)
	if err != nil {
		return nil, err
	}
	// The requests `infra run` recorded.
	recorded := map[string]App{}
	files, _ := filepath.Glob(filepath.Join(in.ManagedDir(), "*.json"))
	for _, f := range files {
		eco, err := readEcosystem(f)
		if err != nil {
			continue
		}
		for _, e := range eco.Apps {
			if e.Bomclaw.Name != "" {
				recorded[e.Name] = e.Bomclaw
			}
		}
	}
	raw, _ := in.Run(ctx, bin, "jlist")
	envs := jlistEnv(raw)
	var report []string
	sort.Slice(apps, func(i, j int) bool { return apps[i].Name < apps[j].Name })
	for _, p := range apps {
		a, ok := recorded[p.Name]
		how := "recorded request"
		if !ok {
			how = "pm2 definition"
			a = App{Name: slug(p.Name), Project: slug(firstNonEmpty(p.Namespace, p.Name)), Cwd: p.Cwd, Env: map[string]string{}}
			if a.Project == "default" {
				a.Project = slug(filepath.Base(p.Cwd))
			}
			argv := envs[p.Name].args
			if p.Interpreter != "" && p.Interpreter != "none" {
				a.Command = append([]string{p.Interpreter, p.Script}, argv...)
			} else {
				a.Command = append([]string{p.Script}, argv...)
			}
			for _, k := range carriedEnv {
				if v, ok := envs[p.Name].env[k]; ok {
					a.Env[k] = v
				}
			}
		}
		line := fmt.Sprintf("%s (%s, %s): %s", p.Name, p.Status, how, strings.Join(a.Command, " "))
		if dryRun {
			report = append(report, "would move "+line)
			continue
		}
		if st, err := os.Stat(a.Cwd); err != nil || !st.IsDir() {
			report = append(report, "skipped "+p.Name+": folder "+a.Cwd+" is gone")
			continue
		}
		sp, err := in.spec(a)
		if err != nil {
			report = append(report, "skipped "+p.Name+": "+err.Error())
			continue
		}
		sp.Stopped = p.Status == "stopped"
		if _, err := in.Run(ctx, bin, "delete", p.Name); err != nil {
			report = append(report, "skipped "+p.Name+": pm2 delete: "+err.Error())
			continue
		}
		if err := supervisor.WriteSpec(in.runtimeDir(), sp); err != nil {
			report = append(report, "FAILED "+p.Name+" (deleted from pm2, not written): "+err.Error())
			continue
		}
		report = append(report, "moved "+line)
	}
	if !dryRun {
		_, _ = in.Run(ctx, bin, "save", "--force")
		in.rt().Kick()
	}
	return report, nil
}

type pm2Def struct {
	args []string
	env  map[string]string
}

// jlistEnv reads each pm2 app's args and environment from jlist. The env is
// used only for the carried variables (PORT, HOST, …), never kept whole.
func jlistEnv(raw []byte) map[string]pm2Def {
	if i := strings.IndexByte(string(raw), '['); i > 0 {
		raw = raw[i:]
	}
	var list []struct {
		Name string `json:"name"`
		Env  struct {
			Args json.RawMessage `json:"args"`
			Env  map[string]any  `json:"env"`
		} `json:"pm2_env"`
	}
	_ = json.Unmarshal(raw, &list)
	out := map[string]pm2Def{}
	for _, l := range list {
		d := pm2Def{env: map[string]string{}}
		var args []string
		if json.Unmarshal(l.Env.Args, &args) != nil {
			var one string
			if json.Unmarshal(l.Env.Args, &one) == nil && one != "" {
				args = strings.Fields(one)
			}
		}
		d.args = args
		for k, v := range l.Env.Env {
			if s, ok := v.(string); ok {
				d.env[k] = s
			}
		}
		out[l.Name] = d
	}
	return out
}

// RefreshApps rebuilds every app's spec and sandbox profile from the request
// it was made from: what a change to the profile rules needs, since each
// app's .sb is written once, at run. A running app keeps its process (its
// argv did not change; it gets the new profile at its next start); one the
// supervisor parked as errored is started again.
func (in *Infra) RefreshApps(ctx context.Context) ([]string, error) {
	specs, errs := supervisor.ListSpecs(in.runtimeDir())
	var report []string
	for _, err := range errs {
		report = append(report, "unreadable: "+err.Error())
	}
	sts, _ := in.rt().List()
	state := map[string]string{}
	for _, st := range sts {
		state[st.Name] = st.State
	}
	for _, old := range specs {
		var a App
		if len(old.Meta) == 0 || json.Unmarshal(old.Meta, &a) != nil || a.Name == "" {
			report = append(report, "kept "+old.Name+": no recorded request")
			continue
		}
		sp, err := in.spec(a)
		if err != nil {
			report = append(report, "kept "+old.Name+": "+err.Error())
			continue
		}
		sp.Stopped = old.Stopped
		if err := supervisor.WriteSpec(in.runtimeDir(), sp); err != nil {
			return report, err
		}
		line := "refreshed " + old.Name
		if state[old.Name] == "errored" {
			if err := in.rt().Start(old.Name); err == nil {
				line += " (was errored, started)"
			}
		}
		report = append(report, line)
	}
	in.rt().Kick()
	return report, nil
}
