package infra

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAStoppedAppIsNotACrashloopWhateverItsCount(t *testing.T) {
	cases := []struct {
		status   string
		restarts int
		unstable int
		want     bool
	}{
		{"stopped", 565883, 0, false}, // okx-bot, stopped by the owner on 2026-11-06
		{"online", 565883, 0, false},
		{"errored", 565883, 0, true},
		{"waiting restart", 60, 0, true},
		{"launching", 1, 3, true},
		{"errored", 3, 0, false},
	}
	for _, c := range cases {
		if got := crashloop(c.status, c.restarts, c.unstable); got != c.want {
			t.Errorf("crashloop(%q, %d, %d) = %v", c.status, c.restarts, c.unstable, got)
		}
	}
}

func procargs(argc int, exe string, argv, env []string) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, uint32(argc))
	b = append(b, exe...)
	b = append(b, 0, 0, 0, 0)
	for _, s := range append(argv, env...) {
		b = append(append(b, s...), 0)
	}
	return append(b, 0, 0)
}

func TestProcArgsKeepsArgumentsWholeAndSplitsTheEnvironment(t *testing.T) {
	raw := procargs(3, "/n/bin/node", []string{"node", "server.js", "--title=a b"}, []string{"PORT=8731", "API_KEY=x=y"})
	exe, argv, env, err := parseProcArgs(raw)
	if err != nil {
		t.Fatal(err)
	}
	if exe != "/n/bin/node" || len(argv) != 3 || argv[2] != "--title=a b" {
		t.Errorf("exe %q argv %q", exe, argv)
	}
	if env["PORT"] != "8731" || env["API_KEY"] != "x=y" {
		t.Errorf("env %v", env)
	}
	if _, _, _, err := parseProcArgs(procargs(5, "/x", []string{"a"}, nil)); err == nil {
		t.Error("a short argv must be an error, not a truncated command")
	}
}

func TestTheProfileConfinesWritesAndHidesSecrets(t *testing.T) {
	unixHostOnly(t)
	in := &Infra{Home: "/Users/u"}
	p := in.Profile("/Users/u/projects/shop")
	for _, want := range []string{
		`(deny file-write* (subpath "/Users/u"))`,
		`(subpath "/Users/u/projects/shop")`,
		`(subpath "/Users/u/.ssh")`,
		`(subpath "/Users/u/.goterm-shared/data")`,
		`(subpath "/Users/u/.pm2")`,
	} {
		if !strings.Contains(p, want) {
			t.Errorf("profile lacks %s:\n%s", want, p)
		}
	}
	// The deny for secrets comes after the allow for the project, so a
	// project cannot be used to reach into them (SBPL: last match wins).
	if strings.Index(p, "credentials") < strings.Index(p, `"/Users/u/projects/shop"`) {
		t.Error("secret denies must follow the project allow")
	}
	// A project inside a denied folder keeps its own folder.
	if q := in.Profile("/Users/u/.goterm/w"); strings.Contains(q, `(subpath "/Users/u/.goterm")`+"\n") {
		t.Errorf("project folder denied to itself:\n%s", q)
	}
}

func TestASpecStartsCleanAndSandboxed(t *testing.T) {
	unixHostOnly(t)
	home := t.TempDir()
	proj := filepath.Join(home, "shop")
	os.MkdirAll(filepath.Join(proj, "node_modules", ".bin"), 0o755)
	vite := filepath.Join(proj, "node_modules", ".bin", "vite")
	os.WriteFile(vite, []byte("#!/bin/sh\n"), 0o755)
	in := &Infra{Home: home}

	sp, err := in.spec(App{Name: "shop-web", Project: "shop", Cwd: proj, Command: []string{"vite", "--port", "5173"}, Env: map[string]string{"PORT": "5173"}})
	if err != nil {
		t.Fatal(err)
	}
	if sp.Project != "shop" || sp.Port != 5173 || sp.MaxMemory != 1<<30 {
		t.Fatalf("spec: %+v", sp)
	}
	for k, want := range map[string]string{"HOST": "127.0.0.1", "PORT": "5173", "HOME": home} {
		if sp.Env[k] != want {
			t.Errorf("env %s = %q, want %q", k, sp.Env[k], want)
		}
	}
	joined := strings.Join(sp.Argv, " ")
	if runtime.GOOS == "darwin" {
		if !sp.Sandboxed || !strings.HasPrefix(joined, sandboxExec+" -f ") || !strings.HasSuffix(joined, vite+" --port 5173") {
			t.Errorf("argv: %s", joined)
		}
		if b, err := os.ReadFile(filepath.Join(in.runtimeDir(), "profiles", "shop-web.sb")); err != nil || !strings.Contains(string(b), proj) {
			t.Errorf("profile: %v %s", err, b)
		}
	}
	// The profile keeps apps out of the supervisor's specs: they hold
	// every app's environment.
	p := in.Profile(proj)
	if !strings.Contains(p, `(subpath "`+filepath.Join(in.runtimeDir(), "apps")+`")`) {
		t.Errorf("the specs are readable from the sandbox:\n%s", p)
	}
	// Its own log files must stay reachable: node fstat()s stdout at start.
	if strings.Contains(p, `(subpath "`+in.runtimeDir()+`")`) {
		t.Errorf("the whole runtime folder is denied, logs included:\n%s", p)
	}

	raw, _ := in.spec(App{Name: "raw", Project: "shop", Cwd: proj, Command: []string{vite}, NoSandbox: true})
	if raw.Sandboxed || strings.Contains(strings.Join(raw.Argv, " "), sandboxExec) {
		t.Errorf("no-sandbox spec is sandboxed: %v", raw.Argv)
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{"1G": 1 << 30, "512M": 512 << 20, "300K": 300 << 10, "1.5G": 3 << 29, "100": 100} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v", in, got, err)
		}
	}
	if _, err := parseSize("lots"); err == nil {
		t.Error("accepted nonsense")
	}
}

func TestRunRefusesWhatTheSandboxCannotContain(t *testing.T) {
	unixHostOnly(t)
	in := &Infra{Home: t.TempDir()}
	cases := map[string]App{
		"bad name":     {Name: "Web App", Cwd: in.Home + "/x", Command: []string{"node"}},
		"relative cwd": {Name: "web", Cwd: "x", Command: []string{"node"}},
		"home as cwd":  {Name: "web", Cwd: in.Home, Command: []string{"node"}},
		"no command":   {Name: "web", Cwd: in.Home},
	}
	for name, a := range cases {
		if _, err := in.RunApp(t.Context(), a); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAJobWhoseProgramIsGoneIsBrokenAndOnlyThatCanBeRemoved(t *testing.T) {
	unixHostOnly(t)
	in, f := newFake(t)
	in.statFile = func(p string) (os.FileInfo, error) {
		if p == "/bin/job" {
			return nil, os.ErrNotExist
		}
		return os.Stat("/")
	}
	s := in.Snapshot(t.Context())
	var job, gw Service
	for _, sv := range s.Services {
		switch sv.Label {
		case "com.ngocp.job":
			job = sv
		case "com.bomclaw.gateway":
			gw = sv
		}
	}
	if job.Missing != "program /bin/job" || gw.Missing != "" {
		t.Fatalf("missing: job %q gw %q", job.Missing, gw.Missing)
	}
	if _, err := in.Do(t.Context(), Action{Kind: KindLaunchd, Target: "com.bomclaw.gateway", Verb: "remove"}); err == nil {
		t.Error("removed a bomclaw agent")
	}
	plist := filepath.Join(in.agentsDir(), "com.ngocp.job.plist")
	r, err := in.Do(t.Context(), Action{Kind: KindLaunchd, Target: "com.ngocp.job", Verb: "remove"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(plist); !os.IsNotExist(err) {
		t.Error("plist still in LaunchAgents")
	}
	if _, err := os.Stat(filepath.Join(in.Home, ".goterm-shared", "pm2", "backup", "launchd", "com.ngocp.job.plist")); err != nil {
		t.Errorf("not backed up: %v (%s)", err, r.Ran)
	}
	if !strings.Contains(strings.Join(f.ran, "\n"), "launchctl bootout gui/") {
		t.Errorf("not unloaded: %v", f.ran)
	}
}

func TestAGlobalCLIsDaemonIsAToolNotAStray(t *testing.T) {
	if !isToolPath("/Users/u/.nvm/versions/node/v24.13.0/lib/node_modules/agent-browser/bin/agent-browser-darwin-arm64") {
		t.Error("agent-browser daemon not a tool")
	}
	if isToolPath("/Users/u/projects/shop/node_modules/.bin/vite") || isToolPath("/n/bin/node") {
		t.Error("a project's server taken for a tool")
	}
}

func TestAGrantOpensOneFileAfterTheDenies(t *testing.T) {
	unixHostOnly(t)
	in := &Infra{Home: "/Users/u"}
	p := in.Profile("/Users/u/p", []string{"/Users/u/.bomclaw/.env"}, []string{"/Users/u/.goterm-shared/data/coord.db"})
	deny := strings.Index(p, `(subpath "/Users/u/.bomclaw")`)
	read := strings.Index(p, "(allow file-read*\n  (subpath \"/Users/u/.bomclaw/.env\")")
	write := strings.Index(p, "(allow file-read* file-write*\n  (subpath \"/Users/u/.goterm-shared/data/coord.db\")")
	if deny < 0 || read < deny || write < deny {
		t.Errorf("grants must follow the denies:\n%s", p)
	}
	if _, err := (&Infra{Home: "/Users/u"}).RunApp(t.Context(),
		App{Name: "x", Cwd: "/tmp", Command: []string{"true"}, AllowRead: []string{"/Users/u"}}); err == nil {
		t.Error("a grant of all of home was accepted")
	}
}
