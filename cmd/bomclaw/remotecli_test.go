package main

import (
	"bytes"
	"errors"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/egress"
)

// TestMain lets this test binary stand in for bomclaw: the remote CLI runs
// the binary twice — once as the sandboxed client, once as the child the
// gateway starts for it — and both must be the real command code.
func TestMain(m *testing.M) {
	if os.Getenv(scopeEnv) != "" || os.Getenv("BOMCLAW_TEST_CLI") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type remoteFixture struct {
	t *testing.T
	// wrap, when set, runs the client under it (sandbox-exec and a profile).
	wrap             []string
	dir, dbPath      string
	db               *coord.DB
	ops              string // the proxy's /ops base, as a sandbox sees it
	token            string
	shop, hr, rival  *coord.Channel
	ownTask, rivTask *coord.Task
	rivArtifact      string
}

// newRemoteFixture builds two customers. The agent "bomclaw" sits in both
// (as an agent serving several customers does); the turn is Acme's, in the
// shop room.
func newRemoteFixture(t *testing.T) *remoteFixture {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "shared"), 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "shared", "coord.db")
	// Artifact bytes go where the gateway is configured to put them, which
	// is never the default here: a child that dropped the setting would
	// write elsewhere and the reads below would come back empty.
	t.Setenv("BOMCLAW_ARTIFACTS_DIR", filepath.Join(dir, "configured-artifacts"))
	db, err := coord.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	coord.CustomerProjectsRoot = func(ws string) string { return filepath.Join(dir, ws, "projects") }
	t.Cleanup(func() { coord.CustomerProjectsRoot = nil })

	an, _ := db.CreateAccount(coord.NewAccount{Username: "an", PasswordHash: "x"})
	bo, _ := db.CreateAccount(coord.NewAccount{Username: "bo", PasswordHash: "x"})
	acme, err := db.CreateWorkspace("Acme", "", an.ID)
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.CreateWorkspace("Other", "", bo.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, ws := range []string{acme.ID, other.ID} {
		if err := db.AddWorkspaceMember(ws, coord.MemberAgent, "bomclaw", "member"); err != nil {
			t.Fatal(err)
		}
	}
	agent := coord.Member{Kind: coord.MemberAgent, ID: "bomclaw"}
	f := &remoteFixture{t: t, dir: dir, dbPath: dbPath, db: db}
	if f.shop, err = db.CreateProjectIn(acme.ID, "shop", "", an.ID, dir, []coord.Member{{Kind: coord.MemberUser, ID: an.ID}, agent}); err != nil {
		t.Fatal(err)
	}
	if f.hr, err = db.CreateProjectIn(acme.ID, "hr", "", an.ID, dir, []coord.Member{{Kind: coord.MemberUser, ID: an.ID}, agent}); err != nil {
		t.Fatal(err)
	}
	if f.rival, err = db.CreateProjectIn(other.ID, "rival", "", bo.ID, dir, []coord.Member{{Kind: coord.MemberUser, ID: bo.ID}, agent}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.PostMessage(coord.NewChannelMessage{ChannelID: f.rival.ID, AuthorKind: coord.MemberUser, AuthorID: bo.ID, Body: "rival secret plan"}); err != nil {
		t.Fatal(err)
	}
	// The rival's task is assigned elsewhere so that claiming below takes Acme's.
	if f.rivTask, err = db.CreateTask(coord.NewTask{CreatedBy: "bo", AssignedTo: "nobody", Title: "rival work", ChannelID: f.rival.ID}); err != nil {
		t.Fatal(err)
	}
	a, err := db.PutArtifact(coord.NewArtifact{TaskID: f.rivTask.ID, Kind: coord.ArtifactFile, Title: "rival file", Content: []byte("rival bytes"), CreatedBy: "nobody"})
	if err != nil {
		t.Fatal(err)
	}
	f.rivArtifact = a.ID

	p := egress.New()
	p.Routes = map[string]egress.Route{"/ops/": opsRoute(dbPath)}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	f.ops = srv.URL + "/ops"
	f.token = p.Register(egress.Policy{Workspace: acme.ID, Scope: egress.Scope{Workspace: acme.ID, Channel: f.shop.ID, Agent: "bomclaw", Requester: an.ID}})
	return f
}

// run is `bomclaw args…` typed inside the sandboxed turn. The client's own
// database path points nowhere: it must not need one.
func (f *remoteFixture) run(stdin string, args ...string) (stdout, stderr string, code int) {
	f.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		f.t.Fatal(err)
	}
	argv := append(append(append([]string(nil), f.wrap...), exe), args...)
	c := exec.Command(argv[0], argv[1:]...)
	c.Dir = f.dir
	c.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(f.dir, "home"), "BOMCLAW_TEST_CLI=1",
		"BOMCLAW_SANDBOX=1", "BOMCLAW_COORD_DB=" + f.dbPath,
		"BOMCLAW_AGENT_ID=bomclaw", opsURLEnv + "=" + f.ops, turnTokEnv + "=" + f.token,
	}
	c.Stdin = strings.NewReader(stdin)
	var o, e bytes.Buffer
	c.Stdout, c.Stderr = &o, &e
	err = c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		f.t.Fatal(err)
	}
	return o.String(), e.String(), code
}

func (f *remoteFixture) mustRun(stdin string, args ...string) string {
	f.t.Helper()
	out, errOut, code := f.run(stdin, args...)
	if code != 0 {
		f.t.Fatalf("bomclaw %s: exit %d\n%s%s", strings.Join(args, " "), code, out, errOut)
	}
	return out
}

func (f *remoteFixture) mustFail(want string, args ...string) {
	f.t.Helper()
	out, errOut, code := f.run("", args...)
	if code == 0 || !strings.Contains(errOut, want) {
		f.t.Fatalf("bomclaw %s: want a refusal containing %q, got exit %d\nstdout: %s\nstderr: %s",
			strings.Join(args, " "), want, code, out, errOut)
	}
}

func TestRemoteRoomsStayInTheWorkspace(t *testing.T) {
	f := newRemoteFixture(t)

	id := strings.TrimSpace(f.mustRun("", "ch", "post", f.shop.ID, "xong", "bước", "1"))
	m, err := f.db.GetMessage(id)
	if err != nil || m.AuthorID != "bomclaw" || m.ChannelID != f.shop.ID || m.Body != "xong bước 1" {
		t.Fatalf("posted %+v (%v)", m, err)
	}
	if out := f.mustRun("", "ch", "read", "shop"); !strings.Contains(out, "xong bước 1") {
		t.Fatalf("read by name: %s", out)
	}
	if out := f.mustRun("", "ch", "list"); !strings.Contains(out, f.shop.ID) || !strings.Contains(out, f.hr.ID) || strings.Contains(out, f.rival.ID) {
		t.Fatalf("list shows another workspace's rooms, or misses its own:\n%s", out)
	}

	f.mustFail("not reachable from this turn", "ch", "read", f.rival.ID)
	f.mustFail("not reachable from this turn", "ch", "post", f.rival.ID, "hello")
	f.mustFail("not reachable from this turn", "ch", "read", f.shop.ID, "--thread", firstMessage(t, f.db, f.rival.ID))
	// A thread of another room of the same workspace is not this room's.
	hrMsg := strings.TrimSpace(f.mustRun("", "ch", "post", f.hr.ID, "nội bộ"))
	f.mustFail("is not in "+f.shop.ID, "ch", "post", f.shop.ID, "--thread", hrMsg, "hi")
	msgs, _ := f.db.ChannelMessages(f.rival.ID, 10, zeroTime)
	if len(msgs) != 1 {
		t.Fatalf("the rival room has %d messages, want its own 1", len(msgs))
	}

	// A DM between two people of the same workspace is not the agent's.
	dm, err := f.db.CreateChannelIn(f.shop.WorkspaceID, "an-bo", coord.ChannelDM, "", "an",
		[]coord.Member{{Kind: coord.MemberUser, ID: "an"}, {Kind: coord.MemberUser, ID: "chi"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.db.PostMessage(coord.NewChannelMessage{ChannelID: dm.ID, AuthorKind: coord.MemberUser, AuthorID: "an", Body: "chuyện riêng"}); err != nil {
		t.Fatal(err)
	}
	f.mustFail("not reachable from this turn", "ch", "read", dm.ID)
	f.mustFail("not reachable from this turn", "ch", "post", dm.ID, "hi")
	f.mustFail("not reachable from this turn", "task", "new", "--title", "x", "--channel", dm.ID)

	// Identity and the database come from the token, never from a flag.
	f.mustFail("--agent is not available", "ch", "post", f.shop.ID, "--agent", "someone", "hi")
	f.mustFail("--db is not available", "ch", "read", f.shop.ID, "--db", f.dbPath)
	f.mustFail("--all is not available", "ch", "list", "--all")

	// A mention from another workspace is not shown.
	if _, _, err := f.db.PostMessage(coord.NewChannelMessage{ChannelID: f.rival.ID, AuthorKind: coord.MemberUser, AuthorID: "bo", Body: "@bomclaw rival ask"}); err != nil {
		t.Fatal(err)
	}
	if out := f.mustRun("", "ch", "mentions"); strings.Contains(out, "rival ask") {
		t.Fatalf("mentions crossed workspaces:\n%s", out)
	}
}

func TestRemoteTasksStayInTheWorkspace(t *testing.T) {
	f := newRemoteFixture(t)

	tid := strings.TrimSpace(f.mustRun("", "task", "new", "--title", "làm trang chủ"))
	task, err := f.db.GetTask(tid)
	if err != nil || task.ChannelID != f.shop.ID || task.CreatedBy != "bomclaw" {
		t.Fatalf("task %+v (%v): want it in the turn's room, by the turn's agent", task, err)
	}
	f.mustFail("not reachable from this turn", "task", "new", "--title", "x", "--channel", f.rival.ID)
	f.mustFail("not reachable from this turn", "task", "new", "--title", "x", "--to", "stranger")
	f.mustFail("--context is not available", "task", "new", "--title", "x", "--context", f.rivTask.ContextID)

	if out := f.mustRun("", "task", "list"); !strings.Contains(out, tid) || strings.Contains(out, f.rivTask.ID) {
		t.Fatalf("task list crossed workspaces:\n%s", out)
	}
	if out := f.mustRun("", "task", "show", "--id", tid); !strings.Contains(out, "làm trang chủ") {
		t.Fatalf("show: %s", out)
	}
	for _, sub := range [][]string{
		{"task", "show", "--id", f.rivTask.ID},
		{"task", "progress", "--id", f.rivTask.ID, "--note", "x"},
		{"task", "done", "--id", f.rivTask.ID},
		{"task", "fail", "--id", f.rivTask.ID},
	} {
		f.mustFail("not reachable from this turn", sub...)
	}
	if rt, _ := f.db.GetTask(f.rivTask.ID); rt.State != f.rivTask.State || rt.Checkpoint != "" {
		t.Fatalf("the rival task changed: %+v", rt)
	}

	// The agent's own work runs the whole way.
	claimed, err := f.db.ClaimTask("bomclaw")
	if err != nil || claimed.ID != tid {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	f.mustRun("", "task", "progress", "--id", tid, "--note", "đã xong header")
	f.mustRun("", "task", "done", "--id", tid, "--result", "trang chủ chạy")
	if done, _ := f.db.GetTask(tid); done.State != coord.TaskCompleted || done.Checkpoint == "" {
		t.Fatalf("own task: %+v", done)
	}
}

func TestRemoteArtifactsStayInTheWorkspace(t *testing.T) {
	f := newRemoteFixture(t)
	tid := strings.TrimSpace(f.mustRun("", "task", "new", "--title", "patch"))

	// --file is read by the client, from the sandbox's own folder.
	src := filepath.Join(f.dir, "fix.diff")
	if err := os.WriteFile(src, []byte("--- a\n+++ b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	aid := strings.TrimSpace(f.mustRun("", "artifact", "put", "--task", tid, "--title", "the fix", "--kind", "patch", "--file", src))
	if got, err := f.db.ReadArtifact(aid); string(got) != "--- a\n+++ b\n" {
		t.Fatalf("stored %q (%v)", got, err)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "configured-artifacts")); err != nil {
		t.Fatalf("the child did not write under the configured artifacts dir: %v", err)
	}
	if a, _ := f.db.GetArtifact(aid); filepath.Base(a.Path) != "fix.diff" {
		t.Fatalf("stored as %q, want the file's own name", a.Path)
	}
	piped := strings.TrimSpace(f.mustRun("ghi chú", "artifact", "put", "--task", tid, "--title", "note"))
	if out := f.mustRun("", "artifact", "get", piped); out != "ghi chú" {
		t.Fatalf("get: %q", out)
	}
	// --out is written by the client.
	dst := filepath.Join(f.dir, "out.diff")
	f.mustRun("", "artifact", "get", aid, "--out", dst)
	if got, _ := os.ReadFile(dst); string(got) != "--- a\n+++ b\n" {
		t.Fatalf("--out wrote %q", got)
	}
	if out := f.mustRun("", "artifact", "list", "--task", tid); !strings.Contains(out, aid) {
		t.Fatalf("list: %s", out)
	}

	f.mustFail("not reachable from this turn", "artifact", "get", f.rivArtifact)
	f.mustFail("not reachable from this turn", "artifact", "list", "--task", f.rivTask.ID)
	f.mustFail("not reachable from this turn", "artifact", "put", "--task", f.rivTask.ID, "--title", "x", "--kind", "link", "--url", "https://x")
	f.mustFail("--context is not available", "artifact", "list", "--context", f.rivTask.ContextID)
}

func TestRemoteRefusesWhatIsNotServed(t *testing.T) {
	f := newRemoteFixture(t)
	// A coordination command outside the first wave: named, with what works.
	f.mustFail("not available inside this workspace's sandbox", "ch", "new", "x")
	f.mustFail("bomclaw ch list|mentions|post|read", "task", "claim")
	// Any other command that needs the database says so, instead of a
	// "mkdir … file exists" from the denied folder.
	f.mustFail("a sandboxed turn cannot open", "note", "list")
}

// TestRemoteUnderRealSandbox runs the client the way a customer's turn
// runs on macOS: under sandbox-exec, the shared database's folder denied,
// no network but the proxy's port. The gateway's child runs outside, as it
// does in production.
func TestRemoteUnderRealSandbox(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("sandbox-exec is macOS's")
	}
	se, err := exec.LookPath("sandbox-exec")
	if err != nil {
		t.Skip("no sandbox-exec")
	}
	f := newRemoteFixture(t)
	shared, err := filepath.EvalSymlinks(filepath.Dir(f.dbPath))
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(f.ops)
	if err != nil {
		t.Fatal(err)
	}
	profile := "(version 1)(allow default)(deny network-outbound)" +
		`(allow network-outbound (remote ip "localhost:` + u.Port() + `"))` +
		`(deny file-read* file-write* (subpath "` + shared + `"))`
	f.wrap = []string{se, "-p", profile}

	// The fence holds: nothing here can open the database directly.
	f.mustFail("a sandboxed turn cannot open", "note", "list")
	if _, err := os.Stat(f.dbPath); err != nil {
		t.Fatal(err)
	}

	id := strings.TrimSpace(f.mustRun("", "ch", "post", f.shop.ID, "từ trong sandbox"))
	if m, err := f.db.GetMessage(id); err != nil || m.Body != "từ trong sandbox" {
		t.Fatalf("posted %+v (%v)", m, err)
	}
	if out := f.mustRun("", "ch", "read", f.shop.ID); !strings.Contains(out, "từ trong sandbox") {
		t.Fatalf("read: %s", out)
	}
	f.mustFail("not reachable from this turn", "ch", "read", f.rival.ID)
}

func TestForbiddenFlag(t *testing.T) {
	for args, want := range map[string]string{
		"ch post ch_x hi":                 "",
		"ch post ch_x --db /x hi":         "db",
		"ch post ch_x -db=/x hi":          "db",
		"ch post ch_x --agent=x hi":       "agent",
		"artifact put --file /etc/passwd": "file",
		"ch post ch_x -- --db":            "",
		"task new --title -":              "",
	} {
		if got := forbiddenFlag(strings.Fields(args)); got != want {
			t.Errorf("%q: %q, want %q", args, got, want)
		}
	}
}

func TestTakeFlag(t *testing.T) {
	for _, c := range []struct {
		in   []string
		val  string
		rest []string
	}{
		{[]string{"--task", "t", "--file", "a.txt", "--title", "x"}, "a.txt", []string{"--task", "t", "--title", "x"}},
		{[]string{"-file=a.txt", "x"}, "a.txt", []string{"x"}},
		{[]string{"--filename", "a"}, "", []string{"--filename", "a"}},
		{[]string{"x", "--", "--file", "a"}, "", []string{"x", "--", "--file", "a"}},
	} {
		v, rest := takeFlag(c.in, "file")
		if v != c.val || !reflect.DeepEqual(rest, c.rest) {
			t.Errorf("%v: %q %v, want %q %v", c.in, v, rest, c.val, c.rest)
		}
	}
}

var zeroTime time.Time

func firstMessage(t *testing.T, db *coord.DB, channelID string) string {
	t.Helper()
	msgs, err := db.ChannelMessages(channelID, 50, zeroTime)
	if err != nil || len(msgs) == 0 {
		t.Fatalf("no message in %s: %v", channelID, err)
	}
	return msgs[len(msgs)-1].ID
}
