package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
	"github.com/ngocp/goterm-control/internal/projectvars"
)

const devManifest = `{"deploy":{"static":"dist"%s},"environments":{"development":{%s}}}`

// devProject is a git project with a DEV, and the host that serves it.
func devProject(t *testing.T, deployMore, dev string) (*EnvManager, *coord.Channel, *shipProvider, *httptest.Server) {
	t.Helper()
	old := deploy.HealthInterval
	deploy.HealthInterval = 20 * time.Millisecond
	t.Cleanup(func() { deploy.HealthInterval = old })
	m, c, p := shipProject(t, nil)
	setManifest(t, c, fmt.Sprintf(devManifest, deployMore, dev))
	commit(t, c.Workspace, "first")
	m.DataDir = t.TempDir()
	m.Dev = NewDevHost(m.DataDir)
	m.Dev.Env = m.DevEnv
	t.Cleanup(m.Dev.StopAll)
	mux := http.NewServeMux()
	mux.HandleFunc(DevPrefix, m.Dev.Handler(nil))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "the dashboard") })
	srv := httptest.NewServer(DevLinks(mux))
	t.Cleanup(srv.Close)
	return m, c, p, srv
}

func devGet(t *testing.T, url, referer string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// "Deploy production" with a commit DEV has not seen: DEV first, then PROD
// gets the files DEV served, and the ledger ties the two.
func TestProductionGoesThroughDev(t *testing.T) {
	m, c, p, srv := devProject(t, `,"build":"echo x >> count; cp page dist/index.html"`, "")
	_ = os.WriteFile(filepath.Join(c.Workspace, "page"), []byte("from the build"), 0o644)
	want := commit(t, c.Workspace, "second")

	d := ship(t, m, ShipRequest{ChannelID: c.ID})
	if d.Status != coord.DeploySucceeded || d.Commit != want || d.ReleaseID == "" {
		t.Fatalf("%+v\n%s", d, m.LogOf(d.ID))
	}
	dev, err := m.coord.GetDeployment(d.ReleaseID)
	if err != nil || dev.Slot != coord.DevSlot || dev.Commit != want || dev.Status != coord.DeploySucceeded {
		t.Fatalf("release %+v %v", dev, err)
	}
	if got := p.serving(deploy.DefaultName(c.ID)); got != "from the build" {
		t.Errorf("PROD serves %q", got)
	}
	if log := m.LogOf(d.ID); !strings.Contains(log, "the 1 files DEV served") || strings.Contains(log, "▸ build:") {
		t.Errorf("PROD was built again:\n%s", log)
	}
	if code, body := devGet(t, srv.URL+DevBasePath(c.ID), ""); code != 200 || body != "from the build" {
		t.Errorf("DEV answers %d %q", code, body)
	}
	// The same commit again does not go to DEV twice.
	ship(t, m, ShipRequest{ChannelID: c.ID})
	slot := coord.DevSlot
	if list, _ := m.coord.ListDeployments(coord.DeploymentFilter{ChannelID: c.ID, Slot: &slot}); len(list) != 1 {
		t.Errorf("%d DEV deployments", len(list))
	}
	st := m.Status(context.Background(), c.ID).Development
	if st == nil || !st.Deployed || st.Commit != want || st.State != "running" || !st.Auto {
		t.Errorf("status %+v", st)
	}
}

// A commit DEV refuses does not reach PROD, and both keep what they had.
func TestWhatDevRefusesStaysOffProduction(t *testing.T) {
	m, c, p, srv := devProject(t, `,"health":{"contains":"good","timeout":1}`, "")
	commit(t, c.Workspace, "good one")
	if d := ship(t, m, ShipRequest{ChannelID: c.ID, Slot: coord.DevSlot}); d.Status != coord.DeploySucceeded {
		t.Fatalf("%s\n%s", d.Error, m.LogOf(d.ID))
	}
	bad := commit(t, c.Workspace, "broken")
	d := ship(t, m, ShipRequest{ChannelID: c.ID})
	if d.Status != coord.DeployFailed || d.Commit != bad || !strings.Contains(d.Error, "DEV") {
		t.Fatalf("%+v", d)
	}
	if p.deploys != 0 {
		t.Errorf("PROD was deployed %d times", p.deploys)
	}
	if _, body := devGet(t, srv.URL+DevBasePath(c.ID), ""); body != "good one" {
		t.Errorf("DEV serves %q", body)
	}
	// A hotfix goes past DEV only when that is said, and it is written down.
	p.url = ""
	d = ship(t, m, ShipRequest{ChannelID: c.ID, SkipDev: true})
	if d.Status != coord.DeploySucceeded || !d.SkipDev || d.ReleaseID != "" || !strings.Contains(roomSaid(t, m, c.ID), "bỏ qua DEV") {
		t.Errorf("%+v %s\n%s", d, d.Error, roomSaid(t, m, c.ID))
	}
	if _, err := m.Enqueue(ShipRequest{ChannelID: c.ID, AllowDirty: true}); err == nil {
		t.Error("uncommitted files reached PROD without a word about DEV")
	}
}

// PROD's own build variables mean PROD's own build, and neither environment
// sees the other's values.
func TestDifferentBuildVariablesBuildAgain(t *testing.T) {
	m, c, p, srv := devProject(t, `,"build":"printf %s $API > dist/index.html"`, "")
	commit(t, c.Workspace, "x")
	for scope, v := range map[string]string{"dev": "dev-api", "prod": "prod-api"} {
		if err := m.Vars.Set(c.ID, projectvars.SetInput{Name: "API", Value: v, Scope: scope, Build: true}, projectvars.Actor{Kind: projectvars.ActorHuman, ID: "o"}); err != nil {
			t.Fatal(err)
		}
	}
	d := ship(t, m, ShipRequest{ChannelID: c.ID})
	if d.Status != coord.DeploySucceeded || !strings.Contains(m.LogOf(d.ID), "PROD's build variables differ") {
		t.Fatalf("%s\n%s", d.Error, m.LogOf(d.ID))
	}
	if got := strings.Join(p.seenEnv, " "); got != "API=prod-api" {
		t.Errorf("PROD was built with %q", got)
	}
	if _, body := devGet(t, srv.URL+DevBasePath(c.ID), ""); body != "dev-api" {
		t.Errorf("DEV serves %q", body)
	}
}

// New commits reach DEV by themselves, once each; PROD never moves.
func TestDevFollowsItsBranch(t *testing.T) {
	m, c, p, _ := devProject(t, "", "")
	slot := coord.DevSlot
	settle := func() []coord.Deployment {
		m.followBranches(context.Background())
		list, _ := m.coord.ListDeployments(coord.DeploymentFilter{ChannelID: c.ID, Slot: &slot})
		for _, d := range list {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			_, _ = m.Await(ctx, d.ID)
			cancel()
		}
		return list
	}
	settle()
	if n := len(settle()); n != 1 {
		t.Fatalf("%d deployments of one commit", n)
	}
	next := commit(t, c.Workspace, "next")
	list := settle()
	if len(list) != 2 || list[0].Commit != next || list[0].Trigger != "auto" {
		t.Fatalf("%+v", list)
	}
	if p.deploys != 0 {
		t.Error("PROD followed the branch")
	}
	// A branch that is not the followed one does not count.
	gitIn(t, c.Workspace, "checkout", "-q", "-b", "wip")
	commit(t, c.Workspace, "half done")
	if n := len(settle()); n != 2 {
		t.Errorf("another branch was deployed: %d", n)
	}
	push := `{"ref":"refs/heads/main","after":"` + next + `","repository":{"full_name":"o/r","default_branch":"main"}}`
	gitIn(t, c.Workspace, "remote", "add", "origin", "https://github.com/o/r.git")
	did, err := m.HandleGitHub(context.Background(), "push", []byte(push))
	if err != nil || !strings.Contains(strings.Join(did, " "), "to DEV") {
		t.Errorf("push: %v %v", did, err)
	}
}

// An app with a server: its own process, database and address; a version that
// does not start leaves the old one up; a restarted dashboard brings it back.
func TestDevRunsAServerWithItsOwnDatabase(t *testing.T) {
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		t.Skip("no python3")
	}
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("CLOUDFLARE_API_TOKEN", "prod-key")
	m, c, _, srv := devProject(t, `,"database":{"engine":"sqlite","file":"data/app.db"}`, `"run":"exec /usr/bin/python3 app.py","health":{"path":"/hi","timeout":5}`)
	app := func(body string) string {
		_ = os.WriteFile(filepath.Join(c.Workspace, "app.py"), []byte(body), 0o644)
		return commit(t, c.Workspace, "app")
	}
	const good = `
import http.server, os, sqlite3
db = sqlite3.connect("data/app.db", check_same_thread=False)
db.execute("create table if not exists hits(p)")
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        db.execute("insert into hits values(?)", (self.path,)); db.commit()
        n = db.execute("select count(*) from hits where p='/count'").fetchone()[0]
        self.send_response(200); self.end_headers()
        self.wfile.write(("%s %d %s" % (self.path, n, "CLOUDFLARE_API_TOKEN" in os.environ)).encode())
print("ready", flush=True)
http.server.HTTPServer((os.environ["HOST"], int(os.environ["PORT"])), H).serve_forever()
`
	_ = os.MkdirAll(filepath.Join(c.Workspace, "data"), 0o755)
	_ = os.WriteFile(filepath.Join(c.Workspace, ".gitignore"), []byte("data/\n"), 0o644)
	app(good)
	if d := ship(t, m, ShipRequest{ChannelID: c.ID, Slot: coord.DevSlot}); d.Status != coord.DeploySucceeded {
		t.Fatalf("%s\n%s", d.Error, m.LogOf(d.ID))
	}
	base := srv.URL + DevBasePath(c.ID)
	if _, body := devGet(t, base+"count", ""); body != "/count 1 False" {
		t.Fatalf("DEV answers %q", body)
	}
	if e, _ := os.ReadDir(filepath.Join(c.Workspace, "data")); len(e) != 0 {
		t.Error("DEV wrote into the project folder")
	}
	app(`raise SystemExit("no config")`)
	d := ship(t, m, ShipRequest{ChannelID: c.ID, Slot: coord.DevSlot})
	if d.Status != coord.DeployFailed || !strings.Contains(m.LogOf(d.ID), "no config") {
		t.Fatalf("%+v\n%s", d, m.LogOf(d.ID))
	}
	if _, body := devGet(t, base+"count", ""); body != "/count 2 False" {
		t.Errorf("after a failed version DEV answers %q", body)
	}
	app(good + "\n# two\n")
	if d := ship(t, m, ShipRequest{ChannelID: c.ID, Slot: coord.DevSlot}); d.Status != coord.DeploySucceeded {
		t.Fatalf("%s\n%s", d.Error, m.LogOf(d.ID))
	}
	if _, body := devGet(t, base+"count", ""); body != "/count 3 False" {
		t.Errorf("a new version lost DEV's data: %q", body)
	}

	// The dashboard restarts: nothing runs until somebody asks.
	m.Dev.StopAll()
	m.Dev = NewDevHost(m.DataDir)
	m.Dev.Env = m.DevEnv
	defer m.Dev.StopAll()
	if s := m.Dev.State(c.ID); s != "stopped" {
		t.Errorf("state %q", s)
	}
	h := m.Dev.Handler(nil)
	for i := 0; ; i++ {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodGet, DevBasePath(c.ID)+"count", nil))
		if w.Code == 200 {
			if w.Body.String() != "/count 4 False" {
				t.Errorf("after a restart: %q", w.Body)
			}
			break
		}
		if i > 100 {
			t.Fatalf("DEV did not come back: %d %s", w.Code, w.Body)
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(2200 * time.Millisecond) // the log is written every two seconds
	if logs, err := m.DevLogs(c.ID); err != nil || !strings.Contains(logs, "ready") {
		t.Errorf("logs %q %v", logs, err)
	}
}

// What a page asks for by an absolute path is DEV's, not the dashboard's; and
// only for pages of DEV.
func TestAbsoluteLinksStayInDev(t *testing.T) {
	m, c, _, srv := devProject(t, "", "")
	_ = os.MkdirAll(filepath.Join(c.Workspace, "dist", "assets"), 0o755)
	_ = os.WriteFile(filepath.Join(c.Workspace, "dist", "assets", "a.js"), []byte("app code"), 0o644)
	_ = os.WriteFile(filepath.Join(c.Workspace, "dist", "about.html"), []byte("about"), 0o644)
	_ = os.Symlink("/etc/hosts", filepath.Join(c.Workspace, "hosts"))
	commit(t, c.Workspace, "page")
	ship(t, m, ShipRequest{ChannelID: c.ID, Slot: coord.DevSlot})
	base := srv.URL + DevBasePath(c.ID)
	for _, tc := range []struct{ url, ref, want string }{
		{srv.URL + "/assets/a.js", base, "app code"},
		{srv.URL + "/assets/a.js", "", "the dashboard"},
		{srv.URL + "/assets/a.js", srv.URL + "/app/", "the dashboard"},
		{srv.URL + "/assets/a.js", "https://elsewhere.example" + DevBasePath(c.ID), "the dashboard"},
		{base + "about", "", "about"},
	} {
		if _, body := devGet(t, tc.url, tc.ref); body != tc.want {
			t.Errorf("%s from %q: %q", tc.url, tc.ref, body)
		}
	}
	for _, bad := range []string{"assets/", "nope", "..%2f..%2frelease.json", "%2e%2e/release.json"} {
		if code, body := devGet(t, base+bad, ""); code == 200 && body != "the dashboard" {
			t.Errorf("%s: %d %q", bad, code, body)
		}
	}
}

// DEV is the operator's: a customer's project file cannot start one here.
func TestACustomerHasNoDev(t *testing.T) {
	m, c, _, _ := devProject(t, "", "")
	ws, err := m.coord.CreateWorkspace("Khach", "khach", "u_khach")
	if err != nil {
		t.Fatal(err)
	}
	cust, err := m.coord.CreateProjectIn(ws.ID, "khach-web", "", "u_khach", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(c.Workspace, deploy.Manifest))
	setManifest(t, cust, string(b))
	if _, err := m.Enqueue(ShipRequest{ChannelID: cust.ID, Slot: coord.DevSlot}); err == nil {
		t.Error("a customer's DEV was queued")
	}
}

// A session that left is told once, however the deployment ended.
func TestADeploymentCallsItsSessionBack(t *testing.T) {
	m, c, _, _ := devProject(t, "", "")
	ask, _, err := m.coord.PostMessage(coord.NewChannelMessage{ChannelID: c.ID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID, Body: "deploy production"})
	if err != nil {
		t.Fatal(err)
	}
	d := ship(t, m, ShipRequest{ChannelID: c.ID})
	if err := m.coord.WaitForDeployment(coord.DeploymentWait{DeploymentID: d.ID, Agent: "bomclaw2", MentionID: ask.ID}); err != nil {
		t.Fatal(err)
	}
	m.answerWaits()
	m.answerWaits()
	msgs, err := m.coord.ThreadMessages(ask.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, x := range msgs {
		if strings.Contains(x.Body, d.ID) && strings.Contains(x.Body, "@bomclaw2") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("told %d times: %+v", n, msgs)
	}
}
