package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/connectors"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
	"github.com/ngocp/goterm-control/internal/redact"
	"github.com/ngocp/goterm-control/internal/secrets"
)

// From DEV to PROD.
//
// A project that declares environments.development gets a second deployment in
// the ledger, slot "dev": the newest commit of its branch, built and served on
// this machine (devhost.go). PROD then takes only a commit DEV passed. Asked
// for one it has not, the publish deploys it to DEV first and stops there if
// that fails; the person asks once. When the build reads the same things in
// both places PROD gets the very files DEV served, otherwise the same commit
// is built again and the log says so.

// EnvDevelopment is DEV as a screen or an agent sees it.
type EnvDevelopment struct {
	Branch     string `json:"branch,omitempty"` // the one it follows; "" is the default branch
	Auto       bool   `json:"auto"`             // new commits deploy by themselves
	Deployed   bool   `json:"deployed"`
	URL        string `json:"url,omitempty"`
	Commit     string `json:"commit,omitempty"`
	Subject    string `json:"subject,omitempty"`
	DeployedAt string `json:"deployed_at,omitempty"`
	Kind       string `json:"kind,omitempty"`
	State      string `json:"state,omitempty"` // running, stopped (starts on demand), or "" from a process that cannot tell
	Health     string `json:"health,omitempty"`
	// Ahead is how many commits DEV has that PROD does not run; -1 unknown.
	Ahead int `json:"ahead"`
	// Last is the newest DEV deployment, which may have failed or be running.
	Last *DeployJobView `json:"last,omitempty"`
}

// devURL is DEV's public address (behind the login), or its path when the
// dashboard's own address is not known.
func (m *EnvManager) devURL(channelID string) string {
	return connectors.Origin(secrets.PathBeside(m.coord.Path())) + DevBasePath(channelID)
}

func (m *EnvManager) development(ctx context.Context, c *coord.Channel, spec *deploy.Spec) *EnvDevelopment {
	if spec.Development == nil || m.coord == nil {
		return nil
	}
	e := &EnvDevelopment{Branch: spec.Development.Branch(), Auto: !spec.Development.Manual, Ahead: -1}
	slot := coord.DevSlot
	if list, err := m.coord.ListDeployments(coord.DeploymentFilter{ChannelID: c.ID, Slot: &slot, Limit: 1}); err == nil && len(list) > 0 {
		e.Last = m.view(&list[0])
	}
	if live, _ := m.coord.LastGoodDeployment(c.ID, slot, ""); live != nil {
		e.Deployed, e.URL, e.Commit, e.Subject, e.DeployedAt, e.Health = true, live.URL, live.Commit, live.Subject, live.Finished, live.Health
	}
	if m.Dev != nil {
		e.State = m.Dev.State(c.ID)
	}
	if rel := m.devOnDisk().Live(c.ID); rel != nil {
		e.Kind = rel.Kind
	}
	return e
}

// devOnDisk reads releases from any process; only the dashboard's own host
// runs them.
func (m *EnvManager) devOnDisk() *DevHost {
	if m.Dev != nil {
		return m.Dev
	}
	return NewDevHost(m.DataDir)
}

// DevLogs is what a project's DEV app printed since it started, credentials
// masked.
func (m *EnvManager) DevLogs(channelID string) (string, error) {
	c, _, err := m.resolve(channelID)
	if err != nil {
		return "", err
	}
	if !operatorRoom(c) {
		return "", fmt.Errorf("%s has no DEV", channelID)
	}
	rel := m.devOnDisk().Live(channelID)
	switch {
	case rel == nil:
		return "", fmt.Errorf("%s has nothing on DEV yet", channelID)
	case rel.Kind == deploy.DevStatic:
		return "", fmt.Errorf("DEV of %s is a folder of built files: no program runs, so there is no log", channelID)
	}
	b, err := os.ReadFile(filepath.Join(rel.folder, devLogFile))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return redact.Text(string(b)), err
}

func (m *EnvManager) enqueueDev(c *coord.Channel, spec *deploy.Spec, req ShipRequest) (*coord.Deployment, error) {
	if spec.Development == nil {
		return nil, fmt.Errorf("%s has no DEV: add \"environments\": {\"development\": {}} to %s", c.ID, deploy.Manifest)
	}
	if req.Kind != "" && req.Kind != coord.DeployKindDeploy {
		return nil, fmt.Errorf("DEV only takes deployments: deploy the commit you want it at")
	}
	if req.DryRun || req.AllowDirty {
		return nil, fmt.Errorf("DEV is deployed from a commit, for real; the Preview shows uncommitted work")
	}
	if m.Dev == nil && !m.coord.ShipWorkerAlive(8*time.Second) {
		return nil, errNoDashboard
	}
	if req.Trigger == "" {
		req.Trigger = triggerOf(req.By)
	}
	if req.By.ID == "" {
		req.By = coord.Member{Kind: coord.MemberUser, ID: coord.OwnerUserID}
	}
	if req.Commit == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		tip, branch, err := deploy.BranchTip(ctx, c.Workspace, spec.Development.Branch())
		if err != nil {
			return nil, err
		}
		req.Commit, req.Branch = tip, branch
	}
	d, err := m.coord.EnqueueDeployment(coord.Deployment{ChannelID: c.ID, Slot: coord.DevSlot, Trigger: req.Trigger,
		ActorKind: req.By.Kind, ActorID: req.By.ID, Commit: req.Commit, Branch: req.Branch, WithDB: req.WithDB,
		Repo: req.Repo, Priority: req.Priority})
	if err != nil {
		return nil, err
	}
	m.queued(d)
	return d, nil
}

var errNoDashboard = errors.New("DEV chạy trong tiến trình dashboard, mà dashboard đang không chạy")

// runDev deploys one commit to DEV.
func (m *EnvManager) runDev(ctx context.Context, c *coord.Channel, spec *deploy.Spec, d *coord.Deployment, run *shipRun) (out shipOutcome) {
	logw := run.log
	step := func(format string, a ...any) { fmt.Fprintf(logw, "▸ "+format+"\n", a...) }
	dev := spec.Development
	if dev == nil {
		return failed(fmt.Errorf("%s no longer declares a DEV", c.ID))
	}
	if m.Dev == nil {
		return failed(errNoDashboard)
	}
	step("deploy %s → DEV on this machine (asked by %s via %s)", c.ID, firstNonEmptyStr(d.ActorID, "someone"), d.Trigger)

	// A live process keeps running from its checkout until the new one has
	// passed, so the two take turns with two folders.
	cache := m.buildDir(c.ID, "dev-a")
	if live := m.Dev.Live(c.ID); live != nil && live.Source == cache {
		cache = m.buildDir(c.ID, "dev-b")
	}
	src, err := deploy.PrepareSource(ctx, c.Workspace, deploy.SourceOptions{
		Commit: d.Commit, CacheDir: cache, HasBuild: spec.Build != "", Static: filepath.Join(spec.Cwd, spec.Static),
		Outputs: dbOutputs(spec), Fetch: m.fetchArgs(ctx, c.Workspace, d),
	}, logw)
	if err != nil {
		return failed(err)
	}
	// The commit says how it is built; the project folder's file says what
	// DEV is, so DEV can be declared before the commit that first uses it.
	built, err := deploy.Read(src.Dir)
	if err != nil {
		return failed(err)
	}
	if built == nil {
		return failed(fmt.Errorf("commit %s has no \"deploy\" in %s", src.Short, deploy.Manifest))
	}
	r := built.Resolve(src.Dir, c.ID)
	if r.Database != nil {
		r.DBFile = filepath.Join(c.Workspace, built.Database.File)
	}
	r.Domain, r.Spec.Domain, r.Preview = "", "", true
	if err := m.Vars.Apply(&r, c.ID, deploy.ScopeDev); err != nil {
		return failed(err)
	}
	_ = m.coord.SetDeploymentManifest(d.ID, m.Vars.ManifestJSON(c.ID, deploy.ScopeDev))
	_ = m.coord.SetDeploymentProgress(d.ID, coord.DeploymentProgress{Commit: src.Commit, Branch: firstNonEmptyStr(src.Branch, d.Branch),
		Subject: src.Subject, Source: src.Mode, Provider: deploy.HostTarget, Name: r.Name})
	ctx = m.devConnections(ctx, c)

	print := deploy.BuildPrint(ctx, r)
	if err := deploy.Install(ctx, r, nil, logw); err != nil {
		return failed(err)
	}
	vars, err := deploy.Build(ctx, r, nil, logw)
	if err != nil {
		return failed(err)
	}

	folder, err := m.Dev.NewFolder(c.ID, d.ID)
	if err != nil {
		return failed(err)
	}
	rel := &DevRelease{ID: d.ID, ChannelID: c.ID, Commit: src.Commit, Subject: src.Subject, Branch: d.Branch,
		Kind: deploy.DevKind(dev, r), Created: time.Now().UTC(), Print: print, SPA: r.SPA, folder: folder}
	if err := m.fillRelease(ctx, rel, r, dev, vars, d.WithDB, cache, logw); err != nil {
		_ = os.RemoveAll(folder)
		return failed(err)
	}

	cand, err := m.Dev.Try(rel)
	if err != nil {
		_ = os.RemoveAll(folder)
		return failed(err)
	}
	fail := func(err error, health string) shipOutcome {
		if l := strings.TrimSpace(cand.Logs()); l != "" {
			fmt.Fprintf(logw, "--- the app's own output\n%s\n---\n", redact.Text(lastLines(l, 40)))
		}
		cand.Drop()
		step("DEV stays on the version it had")
		o := failed(err)
		o.Health = health
		return o
	}
	if err := cand.Listening(ctx, 2*time.Minute); err != nil {
		return fail(err, "")
	}
	health := dev.Health
	if health == nil {
		health = firstHealth(spec.Health, built.Health)
	}
	res, err := deploy.WaitHealthy(ctx, cand.URL, health, logw)
	if err != nil {
		return fail(err, res)
	}
	if ctx.Err() != nil {
		return fail(ctx.Err(), res)
	}
	if err := cand.Promote(); err != nil {
		return fail(err, res)
	}
	out.Status, out.Health, out.URL = coord.DeploySucceeded, res, m.devURL(c.ID)
	step("live: %s", out.URL)
	return out
}

func firstHealth(hs ...*deploy.Health) *deploy.Health {
	for _, h := range hs {
		if h != nil {
			return h
		}
	}
	return nil
}

func dbOutputs(spec *deploy.Spec) []string {
	if spec.Database == nil {
		return nil
	}
	out := []string{spec.Database.File}
	if dir := filepath.Dir(spec.Database.File); dir != "." {
		out = append(out, dir)
	}
	return out
}

// fillRelease puts in the release's folder what serving it takes.
func (m *EnvManager) fillRelease(ctx context.Context, rel *DevRelease, r deploy.Resolved, dev *deploy.DevSpec,
	vars []connectors.Var, reseed bool, cache string, logw *shipLog) error {
	step := func(format string, a ...any) { fmt.Fprintf(logw, "▸ "+format+"\n", a...) }
	state := m.Dev.StateDir(rel.ChannelID)
	if rel.Kind != deploy.DevStatic {
		if err := os.MkdirAll(state, 0o700); err != nil {
			return err
		}
	}
	switch rel.Kind {
	case deploy.DevStatic:
		if err := deploy.CopyDir(r.StaticDir, rel.files()); err != nil {
			return err
		}
		digest, n, err := deploy.DigestDir(rel.files())
		if err != nil {
			return err
		}
		rel.Digest, rel.Files = digest, n
		step("files: %d, digest %s", n, digest[:12])

	case deploy.DevWorker:
		cfg := filepath.Join(rel.folder, "wrangler.json")
		b, _ := json.MarshalIndent(deploy.DevWranglerConfig(r), "", "  ")
		if err := os.WriteFile(cfg, b, 0o600); err != nil {
			return err
		}
		if r.Database != nil {
			if err := seedWorkerDB(ctx, r, cfg, state, reseed, logw); err != nil {
				return err
			}
		}
		rel.Source, rel.Dir, rel.Strip = cache, rel.folder, true
		rel.Command = append(append([]string{}, deploy.Wrangler...), "dev", "--config", cfg, "--local", "--ip", "127.0.0.1",
			"--port", "$PORT", "--inspector-port", "0", "--persist-to", state, "--show-interactive-dev-session=false")
		if err := writeDevVars(rel.folder, vars); err != nil {
			return err
		}

	case deploy.DevRun:
		if r.Database != nil {
			if err := seedAppDB(ctx, r, state, reseed, step); err != nil {
				return err
			}
		}
		sh := os.Getenv("SHELL")
		if sh == "" {
			sh = "/bin/sh"
		}
		rel.Source, rel.Dir, rel.Strip = cache, r.WorkDir, dev.Base != "keep"
		rel.Command = []string{sh, "-lc", dev.Run}
		rel.env = append(connectors.ServerEnv(vars), r.BuildVars...)
	}
	return nil
}

// writeDevVars is the Worker's secrets as wrangler dev reads them, beside its
// configuration.
func writeDevVars(folder string, vars []connectors.Var) error {
	if len(vars) == 0 {
		return nil
	}
	last := map[string]string{}
	for _, v := range vars {
		last[v.Name] = v.Value
	}
	names := make([]string, 0, len(last))
	for n := range last {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		q, _ := json.Marshal(last[n])
		fmt.Fprintf(&b, "%s=%s\n", n, q)
	}
	return os.WriteFile(filepath.Join(folder, ".dev.vars"), []byte(b.String()), 0o600)
}

// seedWorkerDB fills DEV's own D1 from the project's local database, once (or
// again, when asked). It is a file on this machine: PROD's D1 is not involved.
func seedWorkerDB(ctx context.Context, r deploy.Resolved, cfg, state string, again bool, logw *shipLog) error {
	step := func(format string, a ...any) { fmt.Fprintf(logw, "▸ "+format+"\n", a...) }
	mark := filepath.Join(state, "seeded")
	if _, err := os.Stat(mark); err == nil && !again {
		step("database: DEV's own, kept from the last deployment")
		return nil
	}
	if _, err := os.Stat(r.DBFile); err != nil {
		step("database: %s is not there, DEV starts with an empty one", r.DBFile)
		return nil
	}
	dump, err := deploy.DumpForD1(r.DBFile)
	if err != nil {
		return err
	}
	sql := filepath.Join(filepath.Dir(cfg), "seed.sql")
	if err := os.WriteFile(sql, dump, 0o600); err != nil {
		return err
	}
	defer os.Remove(sql)
	step("database: DEV's own, filled from %s (%d KB of SQL)", r.DBFile, len(dump)/1024)
	args := append(append([]string{}, deploy.Wrangler[1:]...), "d1", "execute", r.DBName, "--local", "--persist-to", state,
		"--config", cfg, "--file", sql, "--yes")
	if err := deploy.ExecRunner(ctx, filepath.Dir(cfg), nil, logw, deploy.Wrangler[0], args...); err != nil {
		return fmt.Errorf("DEV's database could not be filled: %w", err)
	}
	return os.WriteFile(mark, nil, 0o600)
}

// seedAppDB gives a server its own SQLite file where it looks for one: the
// checkout's path leads to a copy kept beside the releases.
func seedAppDB(ctx context.Context, r deploy.Resolved, state string, again bool, step func(string, ...any)) error {
	kept := filepath.Join(state, "app.sqlite")
	if _, err := os.Stat(kept); err != nil || again {
		if _, err := os.Stat(r.DBFile); err == nil {
			tmp := kept + ".new"
			_ = os.Remove(tmp)
			if err := deploy.CopySQLite(ctx, r.DBFile, tmp); err != nil {
				return fmt.Errorf("DEV's database could not be filled: %w", err)
			}
			for _, s := range []string{"-wal", "-shm"} {
				_ = os.Remove(kept + s)
			}
			if err := os.Rename(tmp, kept); err != nil {
				return err
			}
			step("database: DEV's own, copied from %s", r.DBFile)
		} else {
			step("database: %s is not there, DEV starts with an empty one", r.DBFile)
		}
	} else {
		step("database: DEV's own, kept from the last deployment")
	}
	at := filepath.Join(r.ProjectDir, r.Database.File)
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		return err
	}
	for _, s := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(at + s)
	}
	return os.Symlink(kept, at)
}

// devConnections gives a DEV build the project's preview connections, never
// PROD's.
func (m *EnvManager) devConnections(ctx context.Context, c *coord.Channel) context.Context {
	if m.preview == nil || m.preview.ConnectionEnv == nil {
		return ctx
	}
	vars, _ := m.preview.ConnectionEnv(c.ID, true)
	if len(vars) == 0 {
		return ctx
	}
	return deploy.WithConnections(ctx, &deploy.Connections{Vars: vars})
}

// DevEnv is the environment of a server that is started again after the
// dashboard was: the values as they are now.
func (m *EnvManager) DevEnv(rel *DevRelease) ([]string, error) {
	if rel.Kind != deploy.DevRun {
		return []string{}, nil // a Worker reads .dev.vars
	}
	env := []string{}
	if m.preview != nil && m.preview.ConnectionEnv != nil {
		vars, _ := m.preview.ConnectionEnv(rel.ChannelID, true)
		env = connectors.ServerEnv(vars)
	}
	return append(env, m.Vars.DevEnv(rel.ChannelID)...), nil
}

// throughDev pins a publish to a commit DEV passed, deploying it there first
// when DEV has not seen it. Nil without an error: DEV was skipped as asked.
func (m *EnvManager) throughDev(ctx context.Context, c *coord.Channel, spec *deploy.Spec, d *coord.Deployment, step func(string, ...any)) (*DevRelease, error) {
	if d.AllowDirty {
		step("DEV: skipped, the folder as it is was asked for")
		return nil, nil
	}
	if d.Commit == "" {
		tip, branch, err := deploy.BranchTip(ctx, c.Workspace, spec.Development.Branch())
		if err != nil {
			return nil, err
		}
		d.Commit, d.Branch = tip, branch
	} else if full, err := deploy.FullCommit(ctx, c.Workspace, d.Commit); err == nil {
		d.Commit = full
	}
	if d.SkipDev {
		step("DEV: skipped for %s, as asked", shortSHA(d.Commit))
		return nil, nil
	}
	pass, err := m.coord.DevRelease(c.ID, d.Commit)
	if err != nil {
		return nil, err
	}
	if pass == nil && d.DryRun {
		step("DEV: %s has not been there; a real publish deploys it to DEV first", shortSHA(d.Commit))
		return nil, nil
	}
	if pass == nil {
		if m.Dev == nil {
			return nil, errNoDashboard
		}
		step("DEV: %s has not been there, deploying it to DEV first", shortSHA(d.Commit))
		if pass, err = m.devNow(ctx, d); err != nil {
			return nil, err
		}
	}
	step("DEV: %s passed as %s%s", shortSHA(d.Commit), pass.ID, map[bool]string{true: " (health " + pass.Health + ")"}[pass.Health != ""])
	if !d.DryRun {
		_ = m.coord.SetDeploymentRelease(d.ID, pass.ID)
	}
	return m.devOnDisk().Release(c.ID, pass.ID), nil
}

// devNow deploys a publish's commit to DEV inside the publish, and waits.
func (m *EnvManager) devNow(ctx context.Context, d *coord.Deployment) (*coord.Deployment, error) {
	row, err := m.coord.EnqueueDeployment(coord.Deployment{ChannelID: d.ChannelID, Slot: coord.DevSlot, Trigger: "publish",
		ActorKind: d.ActorKind, ActorID: d.ActorID, Commit: d.Commit, Branch: d.Branch, Repo: d.Repo, Priority: 5})
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _, _ = m.Cancel(row.ID) })
	defer stop()
	for {
		// Run here: waiting for a free worker while holding one would let
		// three publishes block each other. The loop only ever waits for a
		// DEV deployment of this project that is already running.
		if ok, err := m.coord.ClaimDeployment(row.ID, m.worker); err != nil {
			return nil, err
		} else if ok {
			m.execute(ctx, row.ID)
		}
		row, err = m.coord.GetDeployment(row.ID)
		if err != nil {
			return nil, err
		}
		if row.Done() {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if row.Status != coord.DeploySucceeded {
		return nil, fmt.Errorf("%s không qua được DEV nên không lên PROD (%s): %s", shortSHA(row.Commit), row.ID, row.Error)
	}
	return row, nil
}

// takeRelease has a publish send the files DEV served instead of building
// again, when they are what this build would make.
func (m *EnvManager) takeRelease(ctx context.Context, r *deploy.Resolved, rel *DevRelease, step func(string, ...any)) {
	again := func(why string) { step("release: built again from the same commit — %s", why) }
	switch {
	case rel.Kind != deploy.DevStatic || r.MainPath != "" || r.StaticDir == "":
		again("only a site of built files is carried over as it is")
	case rel.Print != deploy.BuildPrint(ctx, *r):
		again("PROD's build variables differ from DEV's")
	default:
		digest, n, err := deploy.DigestDir(rel.files())
		if err != nil || digest != rel.Digest {
			again("DEV's files are not what they were when it passed")
			return
		}
		r.Build, r.Spec.Build = "", ""
		r.StaticDir = rel.files()
		step("release: the %d files DEV served, digest %s; nothing is built again", n, digest[:12])
	}
}

// announceDev says when a commit that deployed itself did not make it. The
// rest is quiet: DEV moves with every commit.
func (m *EnvManager) announceDev(d *coord.Deployment) {
	if d.Status != coord.DeployFailed || d.Trigger != "auto" && d.Trigger != "webhook" {
		return
	}
	m.say(d.ChannelID, coord.Member{Kind: d.ActorKind, ID: d.ActorID},
		"✗ DEV không nhận commit `"+shortSHA(d.Commit)+"`: "+truncateLine(d.Error, 300)+" — DEV giữ bản cũ, PROD không đổi.")
}

// pushToDev is a GitHub push to a project with a DEV. PROD never follows a
// push then: it takes what DEV passed, when somebody asks.
func (m *EnvManager) pushToDev(c *coord.Channel, spec *deploy.Spec, ref, commit, defaultBranch, repo string, deleted bool, by coord.Member) string {
	branch := firstNonEmptyStr(spec.Development.Branch(), defaultBranch)
	switch {
	case spec.Development.Manual:
		return "DEV is deployed by hand"
	case deleted || commit == "" || ref != "refs/heads/"+branch:
		return "not a push to " + branch
	}
	_ = m.coord.CancelQueued(c.ID, coord.DevSlot, "một commit mới hơn đã tới")
	d, err := m.Enqueue(ShipRequest{ChannelID: c.ID, Slot: coord.DevSlot, Trigger: "webhook", By: by, Commit: commit, Branch: branch, Repo: repo})
	if err != nil {
		return err.Error()
	}
	return fmt.Sprintf("queued %s: %s to DEV", d.ID, shortSHA(commit))
}

// followBranches deploys to DEV every branch tip it has not seen: commits made
// or merged on this machine reach no webhook. A commit that failed is not
// tried again by itself.
func (m *EnvManager) followBranches(ctx context.Context) {
	if m.Dev == nil {
		return
	}
	chans, err := m.coord.ListChannels("", "")
	if err != nil {
		return
	}
	for i := range chans {
		c := &chans[i]
		if c.Workspace == "" || !c.ArchivedAt.IsZero() || !operatorRoom(c) || ctx.Err() != nil {
			continue
		}
		spec, err := deploy.Read(c.Workspace)
		if err != nil || spec == nil || spec.Development == nil || spec.Development.Manual {
			continue
		}
		gctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		m.followBranch(gctx, c, spec)
		cancel()
	}
}

func (m *EnvManager) followBranch(ctx context.Context, c *coord.Channel, spec *deploy.Spec) {
	tip, branch, err := deploy.BranchTip(ctx, c.Workspace, spec.Development.Branch())
	if err != nil {
		return
	}
	slot := coord.DevSlot
	last, err := m.coord.ListDeployments(coord.DeploymentFilter{ChannelID: c.ID, Slot: &slot, Limit: 20})
	if err != nil {
		return
	}
	for _, d := range last {
		if !d.Done() || d.Commit == tip {
			return // on its way, or already judged
		}
	}
	// The push GitHub told us of can be ahead of the branch as it is here.
	if live, _ := m.coord.LastGoodDeployment(c.ID, slot, ""); live != nil && live.Commit != tip &&
		deploy.IsAncestor(ctx, c.Workspace, tip, live.Commit) {
		return
	}
	if _, err := m.Enqueue(ShipRequest{ChannelID: c.ID, Slot: slot, Trigger: "auto",
		By: coord.Member{Kind: coord.MemberAgent, ID: "bomclaw"}, Commit: tip, Branch: branch}); err != nil {
		log.Printf("dev: %s: %v", c.ID, err)
	}
}
