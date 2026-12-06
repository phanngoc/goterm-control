package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
	"github.com/ngocp/goterm-control/internal/projectvars"
)

// shipProvider is a provider that keeps versions, like Cloudflare: every
// deploy is a new version serving what the build folder held, and a rollback
// switches back to one.
type shipProvider struct {
	mu       sync.Mutex
	versions map[string]string // version id → index.html it serves
	live     map[string]string // worker name → version id
	n        int
	deploys  int32
	rollback int32
	gone     []string
	url      string
	block    chan struct{} // closed to let a deploy finish
	inFlight int32
	maxSeen  int32
	seenEnv  []string
	backups  int32
	backupOK bool
}

func newShipProvider() *shipProvider {
	return &shipProvider{versions: map[string]string{}, live: map[string]string{}, backupOK: true}
}

func (p *shipProvider) Name() string                { return "cloudflare" }
func (p *shipProvider) Title() string               { return "Cloudflare" }
func (p *shipProvider) Validate(*deploy.Spec) error { return nil }
func (p *shipProvider) Connected() (bool, string)   { return true, "" }
func (p *shipProvider) Status(_ context.Context, r deploy.Resolved) deploy.ProdStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	return deploy.ProdStatus{Version: &deploy.ProdVersion{ID: p.live[r.Name]}, URL: p.url}
}
func (p *shipProvider) Deploy(ctx context.Context, r deploy.Resolved, opt deploy.Options, log io.Writer) (*deploy.Result, error) {
	n := atomic.AddInt32(&p.inFlight, 1)
	defer atomic.AddInt32(&p.inFlight, -1)
	for {
		old := atomic.LoadInt32(&p.maxSeen)
		if n <= old || atomic.CompareAndSwapInt32(&p.maxSeen, old, n) {
			break
		}
	}
	if p.block != nil {
		select {
		case <-p.block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	atomic.AddInt32(&p.deploys, 1)
	body, _ := os.ReadFile(filepath.Join(r.StaticDir, "index.html"))
	fmt.Fprintf(log, "▸ uploading %s from %s\n", r.Name, r.StaticDir)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seenEnv = append(append([]string{}, r.BuildVars...), varNames(r)...)
	if opt.DryRun {
		return &deploy.Result{DryRun: true}, nil
	}
	p.n++
	id := fmt.Sprintf("v%d", p.n)
	p.versions[id] = string(body)
	p.live[r.Name] = id
	return &deploy.Result{URL: p.url, DBUploaded: opt.WithDB}, nil
}

func varNames(r deploy.Resolved) []string {
	var out []string
	for _, v := range r.Vars {
		out = append(out, "runtime:"+v.Name+"="+v.Value)
	}
	return out
}

func (p *shipProvider) Rollback(_ context.Context, r deploy.Resolved, version, _ string, log io.Writer) (*deploy.Result, error) {
	atomic.AddInt32(&p.rollback, 1)
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.versions[version]; !ok {
		return nil, fmt.Errorf("no version %s", version)
	}
	p.live[r.Name] = version
	return &deploy.Result{URL: p.url}, nil
}

func (p *shipProvider) Destroy(_ context.Context, r deploy.Resolved, _ io.Writer) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !r.Preview {
		return fmt.Errorf("not a preview")
	}
	delete(p.live, r.Name)
	p.gone = append(p.gone, r.Name)
	return nil
}

func (p *shipProvider) Backup(_ context.Context, _ deploy.Resolved, dir string, _ io.Writer) (string, error) {
	atomic.AddInt32(&p.backups, 1)
	if !p.backupOK {
		return "", fmt.Errorf("export refused")
	}
	_ = os.MkdirAll(dir, 0o700)
	f := filepath.Join(dir, time.Now().UTC().Format("20060102-150405.000")+".sql")
	return f, os.WriteFile(f, []byte("CREATE TABLE t(x);"), 0o600)
}
func (p *shipProvider) Restore(context.Context, deploy.Resolved, string, io.Writer) error { return nil }

func (p *shipProvider) serving(name string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.versions[p.live[name]]
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// shipProject is a project that is a git checkout with bomclaw.json committed
// — the case the engine builds from a commit.
func shipProject(t *testing.T, spec *deploy.Spec) (*EnvManager, *coord.Channel, *shipProvider) {
	t.Helper()
	m, c := envProject(t)
	p := newShipProvider()
	p.url = "https://phim.example"
	m.Provider = func(string) (deploy.Provider, error) { return p, nil }
	if spec == nil {
		spec = &deploy.Spec{Target: "cloudflare", Static: "dist"}
	}
	if err := deploy.Write(c.Workspace, spec); err != nil {
		t.Fatal(err)
	}
	gitIn(t, c.Workspace, "init", "-q", "-b", "main")
	commit(t, c.Workspace, "one")
	return m, c, p
}

func commit(t *testing.T, dir, page string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "dist", "index.html"), []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", page)
	return gitIn(t, dir, "rev-parse", "HEAD")
}

func ship(t *testing.T, m *EnvManager, req ShipRequest) *coord.Deployment {
	t.Helper()
	d, err := m.Enqueue(req)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	d, err = m.Await(ctx, d.ID)
	if err != nil {
		t.Fatalf("await %s: %v\n%s", d.ID, err, m.LogOf(d.ID))
	}
	return d
}

func roomSaid(t *testing.T, m *EnvManager, channelID string) string {
	t.Helper()
	msgs, err := m.coord.ChannelMessages(channelID, 50, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, msg := range msgs {
		b.WriteString(msg.Body + "\n")
	}
	return b.String()
}

// What reaches PROD is the last commit, not whatever is half-edited in the
// folder — and the ledger says which commit that was.
func TestAPublishCarriesTheCommitNotTheUncommittedEdit(t *testing.T) {
	m, c, p := shipProject(t, nil)
	head := gitIn(t, c.Workspace, "rev-parse", "HEAD")
	_ = os.WriteFile(filepath.Join(c.Workspace, "dist", "index.html"), []byte("half-finished"), 0o644)

	d := ship(t, m, ShipRequest{ChannelID: c.ID})
	if d.Status != coord.DeploySucceeded || d.Commit != head || d.Source != deploy.SourceCommit {
		t.Fatalf("deployment = %+v\n%s", d, m.LogOf(d.ID))
	}
	if got := p.serving("phim"); got != "one" {
		t.Errorf("PROD serves %q, want the committed page", got)
	}
	if d.VersionID == "" || d.URL != p.url {
		t.Errorf("version %q url %q", d.VersionID, d.URL)
	}
	if said := roomSaid(t, m, c.ID); !strings.Contains(said, "KHÔNG lên PROD") {
		t.Errorf("the room was not told the edit stayed behind: %q", said)
	}
	// Asked for, the folder goes as it is, and the ledger says so.
	d = ship(t, m, ShipRequest{ChannelID: c.ID, AllowDirty: true})
	if d.Source != deploy.SourceWorkdir || d.Dirty == 0 || p.serving("phim") != "half-finished" {
		t.Errorf("dirty deploy = %+v, serving %q", d, p.serving("phim"))
	}
}

// A project that never committed its bomclaw.json keeps publishing from its
// folder, as it did before — and is told why.
func TestAProjectWithoutACommittedManifestPublishesItsFolder(t *testing.T) {
	m, c := envProject(t)
	p := newShipProvider()
	m.Provider = func(string) (deploy.Provider, error) { return p, nil }
	gitIn(t, c.Workspace, "init", "-q", "-b", "main")
	gitIn(t, c.Workspace, "add", "-A")
	gitIn(t, c.Workspace, "commit", "-q", "-m", "site")
	_ = deploy.Write(c.Workspace, &deploy.Spec{Target: "cloudflare", Static: "dist"})

	d := ship(t, m, ShipRequest{ChannelID: c.ID})
	if d.Status != coord.DeploySucceeded || d.Source != deploy.SourceWorkdir {
		t.Fatalf("deployment = %+v\n%s", d, m.LogOf(d.ID))
	}
	if !strings.Contains(m.LogOf(d.ID), "is not committed") {
		t.Errorf("log does not explain:\n%s", m.LogOf(d.ID))
	}
}

// Two processes asking at once is the bug this replaces: the lock is the
// ledger's, so two engines over one database never publish a project together.
func TestTwoProcessesNeverPublishOneProjectAtOnce(t *testing.T) {
	m, c, p := shipProject(t, nil)
	other := NewEnvManager(m.coord, nil)
	other.Provider = m.Provider
	p.block = make(chan struct{})

	a, err := m.Enqueue(ShipRequest{ChannelID: c.ID, Trigger: "button"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := other.Enqueue(ShipRequest{ChannelID: c.ID, Trigger: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for atomic.LoadInt32(&p.inFlight) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(700 * time.Millisecond) // both awaiters have had turns at the queue
	if n := atomic.LoadInt32(&p.inFlight); n != 1 {
		t.Fatalf("%d deploys in flight, want exactly 1", n)
	}
	close(p.block)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, id := range []string{a.ID, b.ID} {
		d, err := m.Await(ctx, id)
		if err != nil || d.Status != coord.DeploySucceeded {
			t.Fatalf("%s = %+v, %v", id, d, err)
		}
	}
	if max := atomic.LoadInt32(&p.maxSeen); max != 1 {
		t.Errorf("up to %d deploys ran together", max)
	}
	if atomic.LoadInt32(&p.deploys) != 2 {
		t.Errorf("deploys = %d, want both to have run, one after the other", p.deploys)
	}
}

// A version that does not answer is not a release: it is failed, and PROD
// goes back to the last one that did.
func TestAVersionThatFailsItsHealthCheckIsRolledBack(t *testing.T) {
	var healthy atomic.Bool
	healthy.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !healthy.Load() {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, "ok")
	}))
	defer srv.Close()
	old := deploy.HealthInterval
	deploy.HealthInterval = 20 * time.Millisecond
	defer func() { deploy.HealthInterval = old }()

	m, c, p := shipProject(t, &deploy.Spec{Target: "cloudflare", Static: "dist",
		Health: &deploy.Health{Path: "/healthz", Timeout: 1}})
	p.url = srv.URL

	good := ship(t, m, ShipRequest{ChannelID: c.ID})
	if good.Status != coord.DeploySucceeded || !strings.HasPrefix(good.Health, "ok") {
		t.Fatalf("first deploy = %+v\n%s", good, m.LogOf(good.ID))
	}

	commit(t, c.Workspace, "two-broken")
	healthy.Store(false)
	bad := ship(t, m, ShipRequest{ChannelID: c.ID})
	if bad.Status != coord.DeployFailed || !strings.Contains(bad.Error, "health check failed") {
		t.Fatalf("broken deploy = %+v\n%s", bad, m.LogOf(bad.ID))
	}
	healthy.Store(true) // the old version answers again once it is back

	// The rollback is queued by the engine; wait for it.
	var rb *coord.Deployment
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := m.coord.ListDeployments(coord.DeploymentFilter{ChannelID: c.ID, Limit: 1})
		if len(list) == 1 && list[0].Kind == coord.DeployKindRollback && list[0].Done() {
			rb = &list[0]
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if rb == nil || rb.Status != coord.DeploySucceeded || rb.Trigger != "auto" || rb.TargetID != good.ID {
		t.Fatalf("rollback = %+v", rb)
	}
	if got := p.serving("phim"); got != "one" {
		t.Errorf("PROD serves %q after the rollback, want the last good version", got)
	}
	if atomic.LoadInt32(&p.rollback) != 1 || atomic.LoadInt32(&p.deploys) != 2 {
		t.Errorf("rollback switched versions %d time(s) and rebuilt %d — want a switch, no rebuild", p.rollback, p.deploys-2)
	}
	said := roomSaid(t, m, c.ID)
	if !strings.Contains(said, "health check") || !strings.Contains(said, "tự lùi") {
		t.Errorf("the room heard %q", said)
	}
}

// Asked by a person: back to the version before the live one; asked again,
// the one before that is not the same version twice.
func TestRollbackReturnsToTheVersionBefore(t *testing.T) {
	m, c, p := shipProject(t, nil)
	first := ship(t, m, ShipRequest{ChannelID: c.ID})
	commit(t, c.Workspace, "two")
	ship(t, m, ShipRequest{ChannelID: c.ID})
	if p.serving("phim") != "two" {
		t.Fatalf("serving %q", p.serving("phim"))
	}
	if _, err := m.Enqueue(ShipRequest{ChannelID: c.ID, Kind: coord.DeployKindRollback, TargetID: "dep_nope"}); err == nil {
		t.Error("a rollback to an unknown deployment was accepted")
	}
	rb := ship(t, m, ShipRequest{ChannelID: c.ID, Kind: coord.DeployKindRollback})
	if rb.Status != coord.DeploySucceeded || rb.TargetID != first.ID || p.serving("phim") != "one" {
		t.Fatalf("rollback = %+v, serving %q\n%s", rb, p.serving("phim"), m.LogOf(rb.ID))
	}
	// Nothing older than the first version exists to go back to.
	if _, err := m.Enqueue(ShipRequest{ChannelID: c.ID, Kind: coord.DeployKindRollback}); err == nil {
		t.Error("rolled back past the first version")
	}
}

// A provider that keeps no versions is rolled back by rebuilding the commit.
type noVersions struct{ *shipProvider }

func (noVersions) Rollback() {} // shadows the promoted method: not a deploy.Rollbacker

func TestRollbackRebuildsTheCommitWhereTheProviderKeepsNoVersions(t *testing.T) {
	m, c, p := shipProject(t, nil)
	m.Provider = func(string) (deploy.Provider, error) { return noVersions{p}, nil }
	ship(t, m, ShipRequest{ChannelID: c.ID})
	commit(t, c.Workspace, "two")
	ship(t, m, ShipRequest{ChannelID: c.ID})
	rb := ship(t, m, ShipRequest{ChannelID: c.ID, Kind: coord.DeployKindRollback})
	if rb.Status != coord.DeploySucceeded || p.serving("phim") != "one" || atomic.LoadInt32(&p.deploys) != 3 {
		t.Fatalf("rollback = %+v, serving %q, deploys %d\n%s", rb, p.serving("phim"), p.deploys, m.LogOf(rb.ID))
	}
}

// PROD's data is never replaced without a copy of it kept first.
func TestTheDatabaseIsBackedUpBeforeItIsReplaced(t *testing.T) {
	m, c, p := shipProject(t, &deploy.Spec{Target: "cloudflare", Static: "dist",
		Database: &deploy.Database{Engine: "sqlite", File: "data/app.db"}})
	p.backupOK = false
	d := ship(t, m, ShipRequest{ChannelID: c.ID, WithDB: true})
	if d.Status != coord.DeployFailed || !strings.Contains(d.Error, "backed up first") || atomic.LoadInt32(&p.deploys) != 0 {
		t.Fatalf("deploy without a backup = %+v (deploys %d)", d, p.deploys)
	}
	if !strings.Contains(d.Error, `"backup": "off"`) {
		t.Errorf("the refusal does not say how to publish a database that cannot be exported: %s", d.Error)
	}
	p.backupOK = true
	d = ship(t, m, ShipRequest{ChannelID: c.ID, WithDB: true})
	if d.Status != coord.DeploySucceeded || len(deploy.Backups(m.backupDir(c.ID))) != 1 {
		t.Fatalf("deploy = %+v, backups %v", d, deploy.Backups(m.backupDir(c.ID)))
	}
	// A plain publish touches no data, so it takes no copy.
	before := atomic.LoadInt32(&p.backups)
	ship(t, m, ShipRequest{ChannelID: c.ID})
	if atomic.LoadInt32(&p.backups) != before {
		t.Error("a publish without the database took a backup")
	}
}

// Each environment gets its own values; PROD's never reach a preview.
func TestVariablesAreScopedToTheirEnvironment(t *testing.T) {
	m, c, p := shipProject(t, nil)
	me := projectvars.Actor{Kind: projectvars.ActorHuman, ID: "owner"}
	for _, v := range []projectvars.SetInput{
		{Name: "API_URL", Value: "https://api.example", Scope: deploy.ScopeAll, Runtime: true},
		{Name: "API_URL", Value: "https://api.prod", Scope: deploy.ScopeProd, Runtime: true},
		{Name: "VITE_FLAG", Value: "on", Scope: deploy.ScopeProd, Build: true},
		{Name: "DEV_ONLY", Value: "1", Scope: deploy.ScopeDev, Runtime: true},
	} {
		if err := m.Vars.Set(c.ID, v, me); err != nil {
			t.Fatal(err)
		}
	}
	ship(t, m, ShipRequest{ChannelID: c.ID})
	got := strings.Join(p.seenEnv, " ")
	if !strings.Contains(got, "runtime:API_URL=https://api.prod") || !strings.Contains(got, "VITE_FLAG=on") ||
		strings.Contains(got, "DEV_ONLY") || strings.Contains(got, "api.example") {
		t.Errorf("PROD was given %q", got)
	}
	ship(t, m, ShipRequest{ChannelID: c.ID, Slot: "pr-7", PR: 7})
	got = strings.Join(p.seenEnv, " ")
	if !strings.Contains(got, "runtime:API_URL=https://api.example") || strings.Contains(got, "api.prod") || strings.Contains(got, "VITE_FLAG") {
		t.Errorf("the preview was given %q", got)
	}
	if dev := strings.Join(m.Vars.DevEnv(c.ID), " "); !strings.Contains(dev, "DEV_ONLY=1") || strings.Contains(dev, "api.prod") {
		t.Errorf("DEV was given %q", dev)
	}
}

func signed(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// GitHub can start a publish only with the machine's secret, only for a
// project that asked, and only for its branch.
func TestAPushPublishesOnlyWhenTheProjectAskedAndTheRequestIsSigned(t *testing.T) {
	m, c, p := shipProject(t, nil)
	gitIn(t, c.Workspace, "remote", "add", "origin", "https://github.com/acme/phim.git")
	head := gitIn(t, c.Workspace, "rev-parse", "HEAD")
	push := func(ref string) []byte {
		b, _ := json.Marshal(map[string]any{"ref": ref, "after": head,
			"repository": map[string]any{"full_name": "acme/phim", "default_branch": "main"}})
		return b
	}
	post := func(body []byte, sig string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, GitHubHookPath, strings.NewReader(string(body)))
		req.Header.Set("X-GitHub-Event", "push")
		req.Header.Set("X-Hub-Signature-256", sig)
		w := httptest.NewRecorder()
		m.GitHubHook()(w, req)
		return w.Code, w.Body.String()
	}
	body := push("refs/heads/main")
	if code, _ := post(body, "sha256=00"); code != http.StatusUnauthorized {
		t.Fatalf("an unsigned push was answered %d", code)
	}
	if code, _ := post(body, signed("not-the-secret", body)); code != http.StatusUnauthorized {
		t.Fatalf("a push signed with another secret was answered %d", code)
	}
	// Signed, but the project never asked for publish-on-push.
	code, out := post(body, signed(m.HookSecret(), body))
	if code != http.StatusOK || !strings.Contains(out, "auto-deploy is off") || atomic.LoadInt32(&p.deploys) != 0 {
		t.Fatalf("push to a project without auto: %d %s (deploys %d)", code, out, p.deploys)
	}
	_ = deploy.Write(c.Workspace, &deploy.Spec{Target: "cloudflare", Static: "dist", Auto: &deploy.Auto{}})
	head = commit(t, c.Workspace, "auto")
	other := push("refs/heads/feature")
	if _, out := post(other, signed(m.HookSecret(), other)); !strings.Contains(out, "not a push to main") {
		t.Errorf("push to another branch: %s", out)
	}
	body = push("refs/heads/main")
	if code, out := post(body, signed(m.HookSecret(), body)); code != http.StatusOK || !strings.Contains(out, "queued dep_") {
		t.Fatalf("push: %d %s", code, out)
	}
	list, _ := m.coord.ListDeployments(coord.DeploymentFilter{ChannelID: c.ID, Limit: 1})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	d, err := m.Await(ctx, list[0].ID)
	if err != nil || d.Status != coord.DeploySucceeded || d.Trigger != "webhook" || d.Commit != head || p.serving("phim") != "auto" {
		t.Fatalf("deployment = %+v, %v, serving %q\n%s", d, err, p.serving("phim"), m.LogOf(d.ID))
	}
}

// A pull request gets its own copy under its own name, its address goes on
// the pull request, and closing it removes the copy. A fork's is never built.
func TestAPullRequestGetsAPreviewThatIsRemovedWhenItCloses(t *testing.T) {
	m, c, p := shipProject(t, &deploy.Spec{Target: "cloudflare", Static: "dist", Previews: true, Domain: "phim.bomclaw.org"})
	gitIn(t, c.Workspace, "remote", "add", "origin", "git@github.com:acme/phim.git")
	gitIn(t, c.Workspace, "checkout", "-q", "-b", "feature")
	sha := commit(t, c.Workspace, "from-the-pr")
	gitIn(t, c.Workspace, "checkout", "-q", "main")

	var mu sync.Mutex
	var comments []string
	oldAPI := GitHubAPI
	GitHubAPI = func(_ context.Context, method, path string, in, out any) error {
		mu.Lock()
		defer mu.Unlock()
		if method == http.MethodGet {
			return json.Unmarshal([]byte("[]"), out)
		}
		comments = append(comments, method+" "+path+" "+in.(map[string]string)["body"])
		return nil
	}
	defer func() { GitHubAPI = oldAPI }()
	m.OnFinish = append(m.OnFinish, m.CommentPreview)

	event := func(action, headRepo string) []byte {
		b, _ := json.Marshal(map[string]any{"action": action, "number": 12,
			"repository":   map[string]any{"full_name": "acme/phim", "default_branch": "main"},
			"pull_request": map[string]any{"head": map[string]any{"sha": sha, "ref": "feature", "repo": map[string]any{"full_name": headRepo}}}})
		return b
	}
	did, err := m.HandleGitHub(context.Background(), "pull_request", event("opened", "mallory/phim"))
	if err != nil || !strings.Contains(strings.Join(did, " "), "fork is not built") {
		t.Fatalf("fork: %v %v", did, err)
	}
	if _, err := m.HandleGitHub(context.Background(), "pull_request", event("opened", "acme/phim")); err != nil {
		t.Fatal(err)
	}
	slot := "pr-12"
	wait := func(kind string) *coord.Deployment {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		list, _ := m.coord.ListDeployments(coord.DeploymentFilter{ChannelID: c.ID, Slot: &slot, Limit: 1})
		if len(list) == 0 || list[0].Kind != kind {
			t.Fatalf("no %s for %s: %+v", kind, slot, list)
		}
		d, err := m.Await(ctx, list[0].ID)
		if err != nil || d.Status != coord.DeploySucceeded {
			t.Fatalf("%s = %+v, %v\n%s", kind, d, err, m.LogOf(d.ID))
		}
		return d
	}
	d := wait(coord.DeployKindDeploy)
	if d.Name != "phim-pr-12" || d.Commit != sha || p.serving("phim-pr-12") != "from-the-pr" {
		t.Fatalf("preview = %+v, serving %q", d, p.serving("phim-pr-12"))
	}
	if p.serving("phim") != "" {
		t.Error("the preview was published over PROD")
	}
	if said := roomSaid(t, m, c.ID); strings.Contains(said, "publish") {
		t.Errorf("a preview was announced as a release: %q", said)
	}
	if _, err := m.HandleGitHub(context.Background(), "pull_request", event("closed", "acme/phim")); err != nil {
		t.Fatal(err)
	}
	wait(coord.DeployKindDestroy)
	if len(p.gone) != 1 || p.gone[0] != "phim-pr-12" {
		t.Errorf("removed %v", p.gone)
	}
	mu.Lock()
	joined := strings.Join(comments, "\n")
	mu.Unlock()
	if !strings.Contains(joined, "repos/acme/phim/issues/12/comments") || !strings.Contains(joined, p.url) || !strings.Contains(joined, "Preview removed") {
		t.Errorf("the pull request was told %q", joined)
	}
}

// The room hears once when PROD stops answering, and once when it is back.
func TestTheMonitorSaysWhenProdGoesDownAndComesBack(t *testing.T) {
	var up atomic.Bool
	up.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			http.Error(w, "down", http.StatusBadGateway)
		}
	}))
	defer srv.Close()
	old := deploy.HealthInterval
	deploy.HealthInterval = 10 * time.Millisecond
	defer func() { deploy.HealthInterval = old }()
	m, c, p := shipProject(t, &deploy.Spec{Target: "cloudflare", Static: "dist", Health: &deploy.Health{Timeout: 1}})
	p.url = srv.URL
	ship(t, m, ShipRequest{ChannelID: c.ID})

	ctx := context.Background()
	m.monitor(ctx)
	if h := m.coord.GetDeployHealth(c.ID); h.Status != "up" {
		t.Fatalf("health = %+v", h)
	}
	up.Store(false)
	for i := 0; i < monitorFails+2; i++ {
		m.monitor(ctx)
	}
	if h := m.coord.GetDeployHealth(c.ID); h.Status != "down" || h.Fails < monitorFails {
		t.Fatalf("health = %+v", h)
	}
	up.Store(true)
	m.monitor(ctx)
	m.monitor(ctx)
	said := roomSaid(t, m, c.ID)
	if strings.Count(said, "🔴") != 1 || strings.Count(said, "🟢") != 1 {
		t.Errorf("the room heard %q", said)
	}
}

// A queued deployment can be withdrawn, and a deploy whose process died does
// not lock its project forever.
func TestCancelAndReap(t *testing.T) {
	m, c, p := shipProject(t, nil)
	p.block = make(chan struct{})
	first, err := m.Enqueue(ShipRequest{ChannelID: c.ID})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for atomic.LoadInt32(&p.inFlight) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	second, err := m.Enqueue(ShipRequest{ChannelID: c.ID})
	if err != nil {
		t.Fatal(err)
	}
	if d, err := m.Cancel(second.ID); err != nil || d.Status != coord.DeployCancelled {
		t.Fatalf("cancel queued = %+v, %v", d, err)
	}
	if _, err := m.Cancel(first.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d, err := m.Await(ctx, first.ID)
	if err != nil || d.Status != coord.DeployCancelled {
		t.Fatalf("cancel running = %+v, %v", d, err)
	}

	// A row left running by a process that is gone.
	dead, _ := m.coord.EnqueueDeployment(coord.Deployment{ChannelID: c.ID})
	if ok, _ := m.coord.ClaimDeployment(dead.ID, "pid-gone"); !ok {
		t.Fatal("could not claim")
	}
	if n, _ := m.coord.ReapDeployments(time.Hour); n != 0 {
		t.Error("reaped a deployment that just beat")
	}
	if n, _ := m.coord.ReapDeployments(-time.Second); n != 1 {
		t.Error("did not reap the dead deployment")
	}
	if d, _ := m.coord.GetDeployment(dead.ID); d.Status != coord.DeployFailed {
		t.Errorf("dead deployment = %+v", d)
	}
}
