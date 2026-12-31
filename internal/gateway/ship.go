package gateway

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
)

// The ship engine. Every way a project reaches the outside — the Publish
// button, an agent's publish tool, `bomclaw env deploy`, a pipeline's deploy
// job, a GitHub push, a rollback — puts one row in the deployments ledger
// (coord/deployments.go) and waits. One process at a time runs the rows of a
// project, whichever process that is: the dashboard serves the queue while it
// is up, and a CLI or an agent's tool runs its own row when it is not. The
// lock is the database's, so "a deploy is already running" is true across
// processes — it used to be a flag in each one's memory.
//
// What running a row means: build from a clean checkout of one commit
// (deploy/source.go), publish through the project's provider, wait for the
// live URL to answer (deploy/health.go), and go back to the last good version
// when it does not.

// EnvManager is the ship engine and the two environments it reports on.
type EnvManager struct {
	coord   *coord.DB
	preview *PreviewManager
	// Provider picks where PROD lives from bomclaw.json's deploy.target.
	// Built per call so credentials added later are seen; tests replace it.
	Provider func(target string) (deploy.Provider, error)
	// Vars is the projects' own per-environment variables.
	Vars *deploy.EnvStore
	// DataDir holds build checkouts and database backups.
	DataDir string
	// OnFinish is told of every deployment that ends (a PR gets its
	// preview's address this way). Called from the deploy's goroutine.
	OnFinish []func(d *coord.Deployment, logTail string)
	// Isolate, when set, marks a customer workspace's publish: its install
	// and build run in the workspace's sandbox and the result is hosted the
	// way deploy.Isolation says. It returns ctx unchanged for the operator's
	// own projects.
	Isolate func(ctx context.Context, c *coord.Channel) (context.Context, error)
	// Dev serves the projects' DEV. Set in the dashboard process only: DEV's
	// processes live as long as what proxies them.
	Dev *DevHost

	worker   string
	isWorker atomic.Bool
	wake     chan struct{}

	mu      sync.Mutex
	running map[string]*shipRun
}

type shipRun struct {
	log    *shipLog
	cancel context.CancelFunc
	result *deploy.Result
}

// shipLog is a deployment's output while it runs.
type shipLog struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	dirty bool
}

func (l *shipLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dirty = true
	return l.buf.Write(p)
}

func (l *shipLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// take returns the log if it changed since the last take.
func (l *shipLog) take() (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.dirty {
		return "", false
	}
	l.dirty = false
	return l.buf.String(), true
}

func NewEnvManager(cdb *coord.DB, previews *PreviewManager) *EnvManager {
	m := &EnvManager{
		coord: cdb, preview: previews,
		Provider: deploy.For,
		worker:   fmt.Sprintf("pid-%d", os.Getpid()),
		wake:     make(chan struct{}, 1),
		running:  map[string]*shipRun{},
	}
	if cdb != nil {
		m.DataDir = filepath.Dir(cdb.Path())
		m.Vars = deploy.EnvStoreBeside(cdb.Path())
	}
	return m
}

// ShipRequest is one thing asked of the engine.
type ShipRequest struct {
	ChannelID string
	// Slot is "" for PROD, "dev" for DEV, "pr-12" for a pull request's preview.
	Slot string
	// Kind is deploy (default), rollback or destroy.
	Kind string
	// Trigger is what asked: button, agent, cli, pipeline, webhook, auto.
	Trigger string
	By      coord.Member
	// Commit to publish; "" is HEAD when the deploy starts.
	Commit, Branch string
	WithDB, DryRun bool
	// AllowDirty publishes the project folder as it is, uncommitted files
	// included, instead of a clean checkout.
	AllowDirty bool
	// SkipDev publishes a commit DEV has not passed. Only when the person
	// asked for that.
	SkipDev bool
	// TargetID is the deployment a rollback returns to; "" is the one
	// before what is live.
	TargetID string
	PR       int
	Repo     string
	Priority int
	// TaskID and Thread are the work an agent's request belongs to, so an
	// approval it needs is filed against it (BOMCLAW_TASK_ID,
	// BOMCLAW_MENTION_ID).
	TaskID, Thread string
}

func triggerOf(by coord.Member) string {
	if by.Kind == coord.MemberUser {
		return "button"
	}
	return "agent"
}

// Enqueue checks a request and puts it in the queue.
func (m *EnvManager) Enqueue(req ShipRequest) (*coord.Deployment, error) {
	if m.coord == nil {
		return nil, fmt.Errorf("no coordination database")
	}
	c, spec, err := m.resolve(req.ChannelID)
	if err != nil {
		return nil, err
	}
	if spec == nil {
		return nil, fmt.Errorf("%s declares no PROD environment — add \"deploy\" to %s (bomclaw env init)", req.ChannelID, deploy.Manifest)
	}
	if req.Slot == coord.DevSlot {
		return m.enqueueDev(c, spec, req)
	}
	prov, err := m.Provider(spec.Target)
	if err != nil {
		return nil, err
	}
	if mp, ok := prov.(deploy.Manual); ok {
		return nil, fmt.Errorf("PROD này không publish từ đây: %s", mp.HowTo(spec.Resolve(c.Workspace, c.ID)))
	}
	if ok, hint := prov.Connected(); !req.DryRun && !ok {
		return nil, fmt.Errorf("%s", hint)
	}
	if req.Kind == "" {
		req.Kind = coord.DeployKindDeploy
	}
	if req.Trigger == "" {
		req.Trigger = triggerOf(req.By)
	}
	if req.By.ID == "" {
		req.By = coord.Member{Kind: coord.MemberUser, ID: coord.OwnerUserID}
	}
	if spec.Development != nil && req.Slot == "" && req.AllowDirty && !req.SkipDev {
		return nil, fmt.Errorf("dự án này lên PROD từ commit đã qua DEV; publish cả file chưa commit thì phải nói rõ là bỏ qua DEV (skip_dev)")
	}
	if err := m.prodGate(c, req); err != nil {
		return nil, err
	}
	switch req.Kind {
	case coord.DeployKindDeploy:
		if req.Slot != "" {
			if _, ok := prov.(deploy.Destroyer); !ok {
				return nil, fmt.Errorf("%s cannot host previews yet: a preview has to be removable, and bomclaw cannot remove what it publishes there", prov.Title())
			}
		}
	case coord.DeployKindRollback:
		target, err := m.rollbackTarget(c.ID, req.Slot, req.TargetID)
		if err != nil {
			return nil, err
		}
		req.TargetID, req.Commit = target.ID, target.Commit
	case coord.DeployKindDestroy:
		if req.Slot == "" {
			return nil, fmt.Errorf("PROD is not removed from here — only previews are")
		}
		if _, ok := prov.(deploy.Destroyer); !ok {
			return nil, fmt.Errorf("%s previews cannot be removed by bomclaw", prov.Title())
		}
	default:
		return nil, fmt.Errorf("unknown deployment kind %q", req.Kind)
	}
	d, err := m.coord.EnqueueDeployment(coord.Deployment{
		ChannelID: c.ID, Slot: req.Slot, Kind: req.Kind, Trigger: req.Trigger, Priority: req.Priority,
		ActorKind: req.By.Kind, ActorID: req.By.ID, Commit: req.Commit, Branch: req.Branch,
		WithDB: req.WithDB, DryRun: req.DryRun, AllowDirty: req.AllowDirty,
		TargetID: req.TargetID, PR: req.PR, Repo: req.Repo, SkipDev: req.SkipDev,
	})
	if err != nil {
		return nil, err
	}
	m.queued(d)
	return d, nil
}

// queued wakes whoever serves the queue, and serves the row here when nobody
// does.
func (m *EnvManager) queued(d *coord.Deployment) {
	select {
	case m.wake <- struct{}{}:
	default:
	}
	// Someone has to run it. Here, if no dashboard is serving the queue.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
		defer cancel()
		_, _ = m.Await(ctx, d.ID)
	}()
}

// rollbackTarget is the deployment a rollback returns to: the named one, or
// the last good one before what is live now.
func (m *EnvManager) rollbackTarget(channelID, slot, id string) (*coord.Deployment, error) {
	if id != "" {
		t, err := m.coord.GetDeployment(id)
		if err != nil {
			return nil, err
		}
		if t.ChannelID != channelID || t.Slot != slot {
			return nil, fmt.Errorf("%s is not a deployment of this project", id)
		}
		if t.Status != coord.DeploySucceeded || t.DryRun || t.Kind == coord.DeployKindDestroy {
			return nil, fmt.Errorf("%s did not put a version live, so there is nothing in it to return to", id)
		}
		if t.VersionID == "" && t.Commit == "" {
			return nil, fmt.Errorf("%s recorded neither a provider version nor a commit — it cannot be restored", id)
		}
		return t, nil
	}
	live, err := m.coord.LastGoodDeployment(channelID, slot, "")
	if err != nil {
		return nil, err
	}
	if live == nil {
		return nil, fmt.Errorf("nothing was published through bomclaw yet, so there is no earlier version to return to")
	}
	// What is live may itself be a rollback: "the version before" is then
	// the one before the deployment it returned to, not the one it undid —
	// asking twice goes two versions back, it does not flip between two.
	origin := live
	for origin.Kind == coord.DeployKindRollback && origin.TargetID != "" {
		t, err := m.coord.GetDeployment(origin.TargetID)
		if err != nil {
			break
		}
		origin = t
	}
	prev, err := m.coord.LastGoodDeployment(channelID, slot, origin.ID)
	if err != nil {
		return nil, err
	}
	for prev != nil && (prev.Kind == coord.DeployKindRollback || sameVersion(prev, origin)) {
		prev, err = m.coord.LastGoodDeployment(channelID, slot, prev.ID)
		if err != nil {
			return nil, err
		}
	}
	if prev == nil {
		return nil, fmt.Errorf("the live version is the oldest one bomclaw published — there is no earlier one to return to")
	}
	return prev, nil
}

func sameVersion(a, b *coord.Deployment) bool {
	if a.VersionID != "" && b.VersionID != "" {
		return a.VersionID == b.VersionID
	}
	return a.Commit != "" && a.Commit == b.Commit && a.Source == b.Source
}

// Await blocks until a deployment ends, or ctx does. A process that does not
// serve the queue runs the deployment itself when nobody else is serving it:
// `bomclaw env deploy` works with the dashboard down.
func (m *EnvManager) Await(ctx context.Context, id string) (*coord.Deployment, error) {
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		d, err := m.coord.GetDeployment(id)
		if err != nil {
			return nil, err
		}
		if d.Done() {
			return d, nil
		}
		if d.Status == coord.DeployQueued && !m.isWorker.Load() && !m.coord.ShipWorkerAlive(8*time.Second) {
			if ok, err := m.coord.ClaimDeployment(id, m.worker); err == nil && ok {
				m.execute(context.Background(), id)
				continue
			}
		}
		select {
		case <-ctx.Done():
			return d, ctx.Err()
		case <-tick.C:
		}
	}
}

// Work serves the queue until ctx ends. One process should: the dashboard.
func (m *EnvManager) Work(ctx context.Context) {
	if m.coord == nil {
		return
	}
	m.isWorker.Store(true)
	_ = m.coord.ShipWorkerBeat(m.worker)
	sem := make(chan struct{}, 3)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var lastMonitor, lastHousekeeping time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-m.wake:
		}
		_ = m.coord.ShipWorkerBeat(m.worker)
		m.answerWaits()
		if n, err := m.coord.ReapDeployments(90 * time.Second); err == nil && n > 0 {
			log.Printf("ship: %d deployment(s) had lost their process; marked failed", n)
		}
		for {
			select {
			case sem <- struct{}{}:
			default:
				goto housekeeping
			}
			d, err := m.coord.NextDeployment(m.worker)
			if err != nil || d == nil {
				<-sem
				if err != nil {
					log.Printf("ship: queue: %v", err)
				}
				break
			}
			go func(id string) {
				defer func() { <-sem }()
				m.execute(ctx, id)
			}(d.ID)
		}
	housekeeping:
		if time.Since(lastMonitor) >= monitorEvery {
			lastMonitor = time.Now()
			go m.monitor(ctx)
			go m.followBranches(ctx)
		}
		if time.Since(lastHousekeeping) >= time.Hour {
			lastHousekeeping = time.Now()
			go func() {
				m.scheduledBackups(ctx)
				if err := m.coord.PruneDeployments(200, 40); err != nil {
					log.Printf("ship: prune: %v", err)
				}
			}()
		}
	}
}

func (m *EnvManager) buildDir(channelID, slot string) string {
	if slot == "" {
		slot = "prod"
	}
	return filepath.Join(m.DataDir, "builds", deploy.DefaultName(channelID), slot)
}

func (m *EnvManager) backupDir(channelID string) string {
	return filepath.Join(m.DataDir, "backups", deploy.DefaultName(channelID))
}

// execute runs a deployment this process has claimed, to its end.
func (m *EnvManager) execute(parent context.Context, id string) {
	d, err := m.coord.GetDeployment(id)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 25*time.Minute)
	defer cancel()
	run := &shipRun{log: &shipLog{}, cancel: cancel}
	m.mu.Lock()
	m.running[id] = run
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.running, id)
		m.mu.Unlock()
	}()

	// The heartbeat: keeps the row alive, stores the log as it grows, and
	// hears a cancel.
	beatDone := make(chan struct{})
	var cancelled atomic.Bool
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-beatDone:
				return
			case <-t.C:
			}
			var stop bool
			if text, changed := run.log.take(); changed {
				stop, _ = m.coord.BeatDeployment(id, text)
			} else {
				stop, _ = m.coord.TouchDeployment(id)
			}
			if stop && !cancelled.Load() {
				cancelled.Store(true)
				fmt.Fprintf(run.log, "✗ cancelled\n")
				cancel()
			}
		}
	}()

	out := m.run(ctx, d, run)
	close(beatDone)
	if now, err := m.coord.GetDeployment(id); err == nil && now.Cancel {
		cancelled.Store(true)
	}
	if cancelled.Load() {
		out.Status, out.Error = coord.DeployCancelled, "cancelled"
	}
	switch out.Status {
	case coord.DeploySucceeded:
		fmt.Fprintf(run.log, "✓ done\n")
	case coord.DeployFailed:
		fmt.Fprintf(run.log, "✗ %s\n", out.Error)
	}
	out.Log = run.log.String()
	if err := m.coord.FinishDeployment(id, out.DeploymentResult); err != nil {
		log.Printf("ship: finish %s: %v", id, err)
	}
	final, err := m.coord.GetDeployment(id)
	if err != nil {
		return
	}
	m.announce(final, out)
	for _, fn := range m.OnFinish {
		fn(final, lastLines(out.Log, 15))
	}
	// The health gate's verdict: go back to the last good version.
	if out.rollbackTo != "" {
		if _, err := m.Enqueue(ShipRequest{ChannelID: final.ChannelID, Slot: final.Slot, Kind: coord.DeployKindRollback,
			Trigger: "auto", By: coord.Member{Kind: final.ActorKind, ID: final.ActorID},
			TargetID: out.rollbackTo, Priority: 10}); err != nil {
			log.Printf("ship: automatic rollback of %s: %v", final.ChannelID, err)
		}
	}
}

type shipOutcome struct {
	coord.DeploymentResult
	result *deploy.Result
	// rollbackTo is the deployment to return to, when the health gate failed
	// a publish and the project wants that undone.
	rollbackTo string
	// note is what the announcement adds: what was and was not included.
	note string
	spec *deploy.Spec
}

func failed(err error) shipOutcome {
	return shipOutcome{DeploymentResult: coord.DeploymentResult{Status: coord.DeployFailed, Error: err.Error()}}
}

// run does the work of one deployment and says how it ended.
func (m *EnvManager) run(ctx context.Context, d *coord.Deployment, run *shipRun) (out shipOutcome) {
	logw := run.log
	step := func(format string, a ...any) { fmt.Fprintf(logw, "▸ "+format+"\n", a...) }
	c, spec, err := m.resolve(d.ChannelID)
	if err != nil {
		return failed(err)
	}
	if spec == nil {
		return failed(fmt.Errorf("%s no longer declares a PROD environment", d.ChannelID))
	}
	if d.Slot == coord.DevSlot {
		out = m.runDev(ctx, c, spec, d, run)
		out.spec = spec
		return out
	}
	prov, err := m.Provider(spec.Target)
	if err != nil {
		return failed(err)
	}
	what := map[string]string{coord.DeployKindDeploy: "publish", coord.DeployKindRollback: "rollback", coord.DeployKindDestroy: "remove preview"}[d.Kind]
	where := "PROD"
	if d.Slot != "" {
		where = "preview " + d.Slot
	}
	step("%s %s → %s on %s (asked by %s via %s)", what, c.ID, where, prov.Title(), firstNonEmptyStr(d.ActorID, "someone"), d.Trigger)
	defer func() { out.spec = spec }()

	live := spec.Resolve(c.Workspace, c.ID).ForSlot(d.Slot)
	progress := coord.DeploymentProgress{Commit: d.Commit, Branch: d.Branch, Provider: prov.Name(), Name: live.Name}
	save := func() { _ = m.coord.SetDeploymentProgress(d.ID, progress) }
	save()

	switch d.Kind {
	case coord.DeployKindDestroy:
		if err := prov.(deploy.Destroyer).Destroy(ctx, live, logw); err != nil {
			return failed(err)
		}
		deploy.RemoveSource(ctx, c.Workspace, m.buildDir(c.ID, d.Slot))
		return shipOutcome{DeploymentResult: coord.DeploymentResult{Status: coord.DeploySucceeded}}

	case coord.DeployKindRollback:
		target, err := m.coord.GetDeployment(d.TargetID)
		if err != nil {
			return failed(err)
		}
		progress.Commit, progress.Branch, progress.Subject = target.Commit, target.Branch, target.Subject
		// A version switch brings back the variables that version went out
		// with (Workers and Fly keep them per release) — say which secrets
		// have changed since, so nobody is surprised by an old key.
		m.noteVarDrift(c.ID, d.Slot, target.ID, step)
		if rb, ok := prov.(deploy.Rollbacker); ok && target.VersionID != "" {
			// The provider still has that version: switch, build nothing.
			progress.Source = "version"
			save()
			res, err := rb.Rollback(ctx, live, target.VersionID, deploy.RollbackMessage(shortSHA(target.Commit)), logw)
			if err != nil {
				return failed(err)
			}
			out.result = res
			out.URL, out.VersionID = firstNonEmptyStr(res.URL, target.URL), target.VersionID
			out.Health, err = m.healthGate(ctx, spec, d, out.URL, logw)
			if err != nil {
				out.Status, out.Error = coord.DeployFailed, err.Error()
				return out
			}
			out.Status = coord.DeploySucceeded
			return out
		}
		if target.Commit == "" || target.Source == deploy.SourceWorkdir && target.Dirty > 0 {
			return failed(fmt.Errorf("%s cannot switch versions and %s was published from uncommitted files, so it cannot be rebuilt", prov.Title(), target.ID))
		}
		step("%s cannot switch back to a version it kept, so commit %s is rebuilt and published again", prov.Title(), shortSHA(target.Commit))
		d.Commit = target.Commit
	}

	// A project with a DEV publishes what DEV passed.
	var release *DevRelease
	if d.Kind == coord.DeployKindDeploy && d.Slot == "" && spec.Development != nil {
		var rerr error
		release, rerr = m.throughDev(ctx, c, spec, d, step)
		progress.Commit, progress.Branch = d.Commit, d.Branch
		save()
		if rerr != nil {
			return failed(rerr)
		}
	}

	// Build from the commit, unless the project or the request says the
	// folder as it is.
	// What a clean checkout is expected to lack: the database (data, taken
	// from the project folder) and its folder of journals.
	outputs := []string{}
	if spec.Database != nil {
		outputs = append(outputs, spec.Database.File)
		if dir := filepath.Dir(spec.Database.File); dir != "." {
			outputs = append(outputs, dir)
		}
	}
	static := ""
	if spec.Static != "" {
		static = filepath.Join(spec.Cwd, spec.Static)
	}
	src, err := deploy.PrepareSource(ctx, c.Workspace, deploy.SourceOptions{
		Static:   static,
		HasBuild: spec.Build != "",
		Outputs:  outputs,
		Commit:   d.Commit,
		Workdir:  d.Commit == "" && (d.AllowDirty || spec.Source == deploy.SourceWorkdir),
		CacheDir: m.buildDir(c.ID, d.Slot),
		Fetch:    m.fetchArgs(ctx, c.Workspace, d),
	}, logw)
	if err != nil {
		return failed(err)
	}
	out.note = src.Note
	if d.SkipDev && spec.Development != nil && d.Kind == coord.DeployKindDeploy {
		out.note = strings.TrimPrefix(out.note+"; bỏ qua DEV theo yêu cầu", "; ")
	}
	built := spec
	if src.Mode == deploy.SourceCommit {
		// The commit's own bomclaw.json says how that commit is published.
		if built, err = deploy.Read(src.Dir); err != nil {
			return failed(err)
		}
		if built == nil {
			return failed(fmt.Errorf("commit %s declares no PROD environment in %s", src.Short, deploy.Manifest))
		}
		spec = built
	}
	r := built.Resolve(src.Dir, c.ID)
	// The database is data, not source: it is the file in the project
	// folder, whichever commit is being published.
	if r.Database != nil {
		r.DBFile = filepath.Join(c.Workspace, built.Database.File)
	}
	r = r.ForSlot(d.Slot)
	scope := deploy.ScopeProd
	if d.Slot != "" {
		scope = deploy.ScopePreview
	}
	if err := m.Vars.Apply(&r, c.ID, scope); err != nil {
		return failed(err)
	}
	// Which variables this deployment goes out with: names and digests, so
	// a later screen can say what changed since and a rollback can say
	// which secrets it brings back.
	if !d.DryRun {
		_ = m.coord.SetDeploymentManifest(d.ID, m.Vars.ManifestJSON(c.ID, scope))
	}
	progress = coord.DeploymentProgress{Commit: src.Commit, Branch: src.Branch, Subject: src.Subject,
		Source: src.Mode, Dirty: src.Dirty, Provider: prov.Name(), Name: r.Name}
	save()

	if m.Isolate != nil {
		ictx, err := m.Isolate(ctx, c)
		if err != nil {
			return failed(err)
		}
		if deploy.IsolationFrom(ictx) != nil && prov.Name() != "cloudflare" {
			return failed(fmt.Errorf("BomClaw hosts customer projects on Cloudflare; target %q is not available for this workspace", prov.Name()))
		}
		ctx = ictx
	}
	if release != nil {
		m.takeRelease(ctx, &r, release, step)
	}
	if src.Mode == deploy.SourceCommit && !d.DryRun {
		if err := deploy.Install(ctx, r, nil, logw); err != nil {
			return failed(err)
		}
	}
	// Uploading the database replaces PROD's. Keep what is there first; if
	// that cannot be done, PROD's data is not touched.
	if d.WithDB && !d.DryRun && r.Database != nil {
		if built.Database.Backup == "off" {
			step("backup: off for this project (database.backup) — PROD's database is replaced without a copy")
		} else if b, ok := prov.(deploy.Backuper); ok {
			file, err := b.Backup(ctx, r, m.backupDir(c.ID), logw)
			if err != nil {
				return failed(fmt.Errorf("PROD's database was not replaced because it could not be backed up first: %w (if this database cannot be exported, \"database\": {\"backup\": \"off\"} in %s publishes without a copy)", err, deploy.Manifest))
			}
			if file == "" {
				step("backup: PROD has no database yet, nothing to keep")
			} else {
				deploy.PruneBackups(m.backupDir(c.ID), 14)
			}
		}
	}

	res, err := prov.Deploy(ctx, r, deploy.Options{WithDB: d.WithDB, DryRun: d.DryRun}, logw)
	out.result = res
	run.result = res
	if d.DryRun && res != nil && strings.HasSuffix(res.ConfigPath, "/wrangler.json") {
		// A rehearsal's generated config is for reading in the log, not for
		// keeping: one temp folder per dry run otherwise piles up.
		_ = os.RemoveAll(strings.TrimSuffix(res.ConfigPath, "/wrangler.json"))
	}
	if err != nil {
		return shipOutcome{DeploymentResult: coord.DeploymentResult{Status: coord.DeployFailed, Error: err.Error()}, result: res, note: out.note}
	}
	out.Status = coord.DeploySucceeded
	if d.DryRun || res == nil {
		return out
	}
	out.URL = res.URL
	// Which version that was, in the provider's words: what a later
	// rollback asks it to serve again.
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	if st := prov.Status(sctx, r); st.Version != nil {
		out.VersionID = st.Version.ID
		if out.URL == "" {
			out.URL = st.URL
		}
	}
	cancel()

	out.Health, err = m.healthGate(ctx, spec, d, out.URL, logw)
	if err != nil {
		out.Status, out.Error = coord.DeployFailed, err.Error()
		if d.Kind == coord.DeployKindDeploy && d.Slot == "" && spec.Health.AutoRollback() {
			if good, _ := m.coord.LastGoodDeployment(c.ID, d.Slot, d.ID); good != nil && (good.VersionID != "" || good.Commit != "") {
				out.rollbackTo = good.ID
				step("health: returning PROD to the last good version (%s, %s)", good.ID, firstNonEmptyStr(shortSHA(good.Commit), good.VersionID))
			} else {
				step("health: there is no earlier version published through bomclaw to return to — PROD stays on this one")
			}
		}
	}
	return out
}

func (m *EnvManager) healthGate(ctx context.Context, spec *deploy.Spec, d *coord.Deployment, url string, logw *shipLog) (string, error) {
	if spec.Health == nil || d.DryRun {
		return "", nil
	}
	if url == "" {
		fmt.Fprintf(logw, "▸ health: skipped — the provider gave no address to check\n")
		return "skipped · no URL", nil
	}
	return deploy.WaitHealthy(ctx, url, spec.Health, logw)
}

// fetchArgs is what to fetch when the commit to publish is not in the
// project folder yet: a push or a pull request GitHub told us about.
func (m *EnvManager) fetchArgs(ctx context.Context, dir string, d *coord.Deployment) []string {
	if d.Commit == "" {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if deploy.HasCommit(cctx, dir, d.Commit) {
		return nil
	}
	if d.PR > 0 {
		return []string{"origin", fmt.Sprintf("pull/%d/head", d.PR)}
	}
	if d.Branch != "" {
		return []string{"origin", d.Branch}
	}
	return []string{"origin"}
}

// announce says how a deployment ended in the project's room, by whoever
// started it, so the team learns a new version is live (or that it failed)
// where they talk about the project. Rehearsals and previews stay quiet:
// a preview's address goes to its pull request.
func (m *EnvManager) announce(d *coord.Deployment, out shipOutcome) {
	if m.coord != nil && d.Slot == coord.DevSlot {
		m.announceDev(d)
		return
	}
	if m.coord == nil || d.DryRun || d.Slot != "" || d.Status == coord.DeployCancelled {
		return
	}
	body, event := "", ""
	ver := shortSHA(d.Commit)
	if ver != "" {
		ver = " (`" + ver + "`)"
	}
	switch {
	case d.Kind == coord.DeployKindRollback && d.Status == coord.DeploySucceeded:
		event = "rollback"
		body = "↩️ Đã đưa PROD về bản trước" + ver
		if d.Trigger == "auto" {
			body = "↩️ Bản mới không qua health check nên PROD đã tự lùi về bản trước" + ver
		}
		if d.URL != "" {
			body += ": " + d.URL
		}
	case d.Kind == coord.DeployKindRollback:
		event = "failure"
		body = "✗ Rollback lỗi: " + truncateLine(d.Error, 300)
	case d.Status == coord.DeployFailed:
		event = "failure"
		body = "✗ Publish lỗi" + ver + ": " + truncateLine(d.Error, 300)
		if out.rollbackTo != "" {
			body += " — đang tự lùi PROD về bản trước."
		}
	case d.URL != "":
		event = "success"
		body = "🚀 Đã publish bản mới lên PROD" + ver + ": " + d.URL
		if out.result != nil && out.result.DBUploaded {
			body += " (kèm database)"
		}
	default:
		event = "success"
		body = "🚀 Đã publish bản mới lên PROD" + ver + "."
	}
	if out.note != "" && d.Status == coord.DeploySucceeded {
		body += "\n⚠️ " + out.note + "."
	}
	if out.spec != nil && !out.spec.Notifies(event) {
		return
	}
	m.say(d.ChannelID, coord.Member{Kind: d.ActorKind, ID: d.ActorID}, body)
}

func (m *EnvManager) say(channelID string, by coord.Member, body string) {
	kind := by.Kind
	if kind == "" {
		kind = coord.MemberAgent
	}
	if _, _, err := m.coord.PostMessage(coord.NewChannelMessage{
		ChannelID: channelID, AuthorKind: kind, AuthorID: by.ID, Body: body,
	}); err != nil {
		log.Printf("ship: say in %s: %v", channelID, err)
	}
}

// --- what the callers of old still use -----------------------------------------

// Deploy starts a deploy in the background; Status and Logs follow it.
func (m *EnvManager) Deploy(channelID string, opts deploy.Options) (*DeployJobView, error) {
	return m.DeployBy(channelID, opts, coord.Member{Kind: coord.MemberUser, ID: coord.OwnerUserID})
}

// DeployBy is Deploy on someone's behalf: the person at the Publish button,
// or the agent calling the publish tool.
func (m *EnvManager) DeployBy(channelID string, opts deploy.Options, by coord.Member) (*DeployJobView, error) {
	d, err := m.Enqueue(ShipRequest{ChannelID: channelID, By: by, WithDB: opts.WithDB, DryRun: opts.DryRun})
	if err != nil {
		return nil, err
	}
	return m.view(d), nil
}

// Wait blocks until the channel's newest PROD deployment ends, or ctx does.
func (m *EnvManager) Wait(ctx context.Context, channelID string) (*DeployJobView, error) {
	d := m.latest(channelID)
	if d == nil {
		return nil, fmt.Errorf("no deploy of %s has started", channelID)
	}
	d, err := m.Await(ctx, d.ID)
	return m.view(d), err
}

func (m *EnvManager) latest(channelID string) *coord.Deployment {
	if m.coord == nil {
		return nil
	}
	prod := ""
	list, err := m.coord.ListDeployments(coord.DeploymentFilter{ChannelID: channelID, Slot: &prod, Limit: 1})
	if err != nil || len(list) == 0 {
		return nil
	}
	return &list[0]
}

func (m *EnvManager) pending(channelID string) int {
	if m.coord == nil {
		return 0
	}
	return m.coord.PendingDeployments(channelID)
}

func (m *EnvManager) jobView(channelID string) *DeployJobView { return m.view(m.latest(channelID)) }

func (m *EnvManager) view(d *coord.Deployment) *DeployJobView {
	if d == nil {
		return nil
	}
	v := &DeployJobView{ID: d.ID, Status: d.Status, Kind: d.Kind, Commit: d.Commit, Source: d.Source,
		Running: !d.Done(), Started: firstNonEmptyStr(d.Started, d.Created), Finished: d.Finished,
		WithDB: d.WithDB, DryRun: d.DryRun}
	if d.Status == coord.DeployFailed || d.Status == coord.DeployCancelled {
		v.Error = firstNonEmptyStr(d.Error, d.Status)
	}
	m.mu.Lock()
	run := m.running[d.ID]
	m.mu.Unlock()
	switch {
	case run != nil && run.result != nil:
		v.Result = run.result
	case d.Done() && d.Status == coord.DeploySucceeded:
		v.Result = &deploy.Result{URL: d.URL, DryRun: d.DryRun, DBUploaded: d.WithDB && !d.DryRun}
	}
	return v
}

// Logs is the newest PROD deployment's output.
func (m *EnvManager) Logs(channelID string) string {
	d := m.latest(channelID)
	if d == nil {
		return ""
	}
	return m.LogOf(d.ID)
}

// LogOf is one deployment's output: live when it runs here, else what the
// ledger holds (which a running one elsewhere refreshes every second).
func (m *EnvManager) LogOf(id string) string {
	m.mu.Lock()
	run := m.running[id]
	m.mu.Unlock()
	if run != nil {
		return run.log.String()
	}
	s, _ := m.coord.DeploymentLog(id)
	return s
}

// Cancel stops a deployment: at once if it is waiting, at its next step if
// it runs.
func (m *EnvManager) Cancel(id string) (*coord.Deployment, error) {
	d, err := m.coord.CancelDeployment(id)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	run := m.running[id]
	m.mu.Unlock()
	if run != nil {
		run.cancel()
	}
	return d, nil
}

func shortSHA(c string) string {
	if len(c) > 7 {
		return c[:7]
	}
	return c
}

func firstNonEmptyStr(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
