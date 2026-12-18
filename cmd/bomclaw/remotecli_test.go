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
	an               string // the person whose message the turn answers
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
	coord.SetWorkspacesRoot(dir)
	t.Cleanup(func() { coord.SetWorkspacesRoot("") })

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
	f := &remoteFixture{t: t, dir: dir, dbPath: dbPath, db: db, an: an.ID}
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

	// A ticket in the backlog: planned and started from inside the turn, and
	// only the turn's own.
	f.mustFail("not reachable from this turn", "task", "start", "--id", f.rivTask.ID)
	f.mustFail("not reachable from this turn", "task", "plan", "--id", f.rivTask.ID)
	bid := strings.TrimSpace(f.mustRun("", "task", "new", "--title", "trang giỏ hàng", "--level", "task",
		"--backlog", "--acceptance", "1. giỏ hàng chạy"))
	f.mustFail("cannot start yet", "task", "start", "--id", bid)
	// The OS words it differently ("no such file", "cannot find the file"):
	// what matters is that the client refuses before sending anything.
	f.mustFail("task plan: open missing.md", "task", "plan", "--id", bid, "--file", "missing.md")
	f.mustRun("# Plan\n- làm giỏ hàng", "task", "plan", "--id", bid)
	// --file is read on the sandbox's side and travels as stdin.
	if err := os.WriteFile(filepath.Join(f.dir, "plan.md"), []byte("# Plan v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := f.mustRun("", "task", "plan", "--id", bid, "--file", "plan.md"); !strings.Contains(out, "plan v2") {
		t.Fatalf("second plan from a sandbox file: %s", out)
	}
	f.mustRun("", "task", "start", "--id", bid)
	// The gate's advice for a missing bar works from inside the turn too —
	// for its own tickets only.
	f.mustFail("not reachable from this turn", "task", "accept", "--id", f.rivTask.ID, "--acceptance", "1. x")
	nid := strings.TrimSpace(f.mustRun("", "task", "new", "--title", "trang thanh toán", "--level", "task", "--backlog"))
	f.mustRun("", "task", "accept", "--id", nid, "--acceptance", "1. thanh toán chạy")
	if nt, _ := f.db.GetTask(nid); nt.Acceptance != "1. thanh toán chạy" {
		t.Fatalf("accept from the sandbox: %q", nt.Acceptance)
	}
	if bt, _ := f.db.GetTask(bid); bt.State != coord.TaskSubmitted || bt.Level != coord.LevelTask || bt.ChannelID != f.shop.ID {
		t.Fatalf("backlog ticket after start: %+v", bt)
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
	// A customer's artifact lands in its own workspace's tree, never in the
	// shared root the operator's artifacts use (coord/layout.go).
	if a, _ := f.db.GetArtifact(aid); a.Workspace != f.shop.WorkspaceID {
		t.Fatalf("artifact filed under workspace %q, want %q", a.Workspace, f.shop.WorkspaceID)
	}
	if _, err := os.Stat(filepath.Join(f.dir, f.shop.WorkspaceID, "artifacts")); err != nil {
		t.Fatalf("the child did not write under the workspace's artifacts folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "configured-artifacts")); err == nil {
		t.Fatalf("a customer's artifact went to the shared artifacts root")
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
	// What a person decides, or what reaches outside the workspace: named,
	// with what works.
	f.mustFail("not available inside this workspace's sandbox", "task", "cancel", "--id", f.rivTask.ID)
	f.mustFail("not available inside this workspace's sandbox", "ch", "bind", f.shop.ID)
	f.mustFail("bomclaw msg; bomclaw schedule", "note", "render")
	// Any other command that needs the database says so, instead of a
	// "mkdir … file exists" from the denied folder.
	f.mustFail("a sandboxed turn cannot open", "agents")
}

func TestRemoteTaskTreesStayInTheWorkspace(t *testing.T) {
	f := newRemoteFixture(t)
	// Unassigned and first in line: a claim that looked at the whole
	// machine's queue would take it.
	rivOpen, err := f.db.CreateTask(coord.NewTask{CreatedBy: "bo", Title: "rival open work", ChannelID: f.rival.ID, Priority: 9})
	if err != nil {
		t.Fatal(err)
	}
	tid := strings.TrimSpace(f.mustRun("", "task", "new", "--title", "kho hàng"))
	out := f.mustRun("", "task", "claim")
	if !strings.HasPrefix(out, tid+"\n") {
		t.Fatalf("claimed:\n%s\nwant %s, never the other workspace's", out, tid)
	}
	if rt, _ := f.db.GetTask(rivOpen.ID); rt.State != coord.TaskSubmitted {
		t.Fatalf("the rival's open task was claimed: %+v", rt)
	}
	f.mustFail("no claimable task", "task", "claim")

	body := "Đếm tồn kho trong thư mục data/ và ghi ra stock.csv, mỗi dòng một mã hàng với số lượng."
	child := strings.TrimSpace(f.mustRun("", "task", "sub", "--parent", tid, "--title", "đếm kho", "--body", body, "--acceptance", "1. stock.csv có"))
	if c, err := f.db.GetTask(child); err != nil || c.ChannelID != f.shop.ID || c.ParentID != tid {
		t.Fatalf("child %+v (%v)", c, err)
	}
	f.mustFail("not reachable from this turn", "task", "sub", "--parent", f.rivTask.ID, "--title", "x", "--body", body, "--acceptance", "1")
	f.mustFail("not reachable from this turn", "task", "sub", "--parent", tid, "--title", "x", "--body", body, "--acceptance", "1", "--to", "stranger")
	f.mustFail("not reachable from this turn", "task", "sub", "--parent", tid, "--title", "x", "--body", body, "--acceptance", "1", "--input", f.rivArtifact)

	f.mustRun("", "task", "close", "--id", child, "--reason", "làm gộp vào việc cha")
	f.mustRun("", "task", "block", "--id", tid, "--on", "human", "--ask", "kho nào?")
	if b, _ := f.db.GetTask(tid); b.State != coord.TaskBlocked {
		t.Fatalf("own task: %+v", b)
	}
	f.mustFail("not reachable from this turn", "task", "block", "--id", f.rivTask.ID, "--on", "human", "--ask", "?")
	f.mustFail("not reachable from this turn", "task", "close", "--id", f.rivTask.ID, "--reason", "x")
	if rt, _ := f.db.GetTask(f.rivTask.ID); rt.State != f.rivTask.State {
		t.Fatalf("the rival task changed: %+v", rt)
	}
}

func TestRemoteNewRoomsStayInTheWorkspace(t *testing.T) {
	f := newRemoteFixture(t)
	ws := f.shop.WorkspaceID
	// Free allows three rooms, and the fixture has made them.
	if err := f.db.SetWorkspacePlan(ws, coord.PlanTeam, time.Now().Add(time.Hour), "test", "test"); err != nil {
		t.Fatal(err)
	}

	id := strings.TrimSpace(strings.SplitN(f.mustRun("", "ch", "new", "kho", "--purpose", "quản lý kho"), "\n", 2)[0])
	c, err := f.db.GetChannel(id)
	if err != nil || c.WorkspaceID != ws {
		t.Fatalf("new room %+v (%v): want it in the turn's workspace", c, err)
	}
	if want := filepath.Join(f.dir, ws, "projects"); !strings.HasPrefix(c.Workspace, want) {
		t.Fatalf("project folder %s: want it under the workspace's sandbox folder %s", c.Workspace, want)
	}
	if in, _ := f.db.IsChannelMember(id, coord.MemberUser, f.an); !in {
		t.Fatal("the person the turn answers is not in the room it made")
	}
	if in, _ := f.db.IsChannelMember(id, coord.MemberUser, coord.OwnerUserID); in {
		t.Fatal("the operator was put in a customer's room")
	}
	f.mustFail("already exists", "ch", "new", "hr")
	f.mustFail("not reachable from this turn", "ch", "new", "x", "--members", "stranger")
	f.mustFail("--projects-dir is not available", "ch", "new", "y", "--projects-dir", "/tmp")

	// An open room of the workspace can be joined; another workspace's, or
	// a DM, cannot.
	sales, err := f.db.CreateChannelIn(ws, "sales", coord.ChannelPublic, "", f.an, []coord.Member{{Kind: coord.MemberUser, ID: f.an}})
	if err != nil {
		t.Fatal(err)
	}
	f.mustRun("", "ch", "join", "sales")
	if in, _ := f.db.IsChannelMember(sales.ID, coord.MemberAgent, "bomclaw"); !in {
		t.Fatal("join did not add the agent")
	}
	dm, err := f.db.CreateChannelIn(ws, "an-chi", coord.ChannelDM, "", f.an, []coord.Member{{Kind: coord.MemberUser, ID: f.an}})
	if err != nil {
		t.Fatal(err)
	}
	f.mustFail("not reachable from this turn", "ch", "join", dm.ID)
	f.mustFail("not reachable from this turn", "ch", "join", f.rival.ID)
	f.mustFail("not reachable from this turn", "ch", "join", "sales", "--who", "stranger")

	if out := f.mustRun("", "ch", "repo", "list", f.shop.ID); !strings.Contains(out, "links no repo yet") {
		t.Fatalf("repo list: %s", out)
	}
	f.mustFail("not reachable from this turn", "ch", "repo", "list", f.rival.ID)
	f.mustFail("ch repo add is not available", "ch", "repo", "add", f.shop.ID, "acme/shop")
}

func TestRemoteNotesStayInTheWorkspace(t *testing.T) {
	f := newRemoteFixture(t)
	ws := f.shop.WorkspaceID
	op, err := f.db.AddNote(coord.NewNote{Author: "bomclaw", Title: "operator fact about the vault"})
	if err != nil {
		t.Fatal(err)
	}
	riv, err := f.db.AddNote(coord.NewNote{Author: "bomclaw", Scope: coord.WorkspaceNoteScope(f.rival.WorkspaceID), Title: "rival fact about pricing"})
	if err != nil {
		t.Fatal(err)
	}

	id := strings.TrimSpace(f.mustRun("", "note", "add", "--title", "acme fact about pricing", "--kind", "decision"))
	if n, err := f.db.GetNote(id); err != nil || n.Scope != coord.WorkspaceNoteScope(ws) {
		t.Fatalf("note %+v (%v)", n, err)
	}
	priv := strings.TrimSpace(f.mustRun("", "note", "add", "--title", "acme private fact", "--private"))
	if n, _ := f.db.GetNote(priv); n.Scope != coord.WorkspacePrivateNoteScope(ws, "bomclaw") {
		t.Fatalf("private note scope %q", n.Scope)
	}
	out := f.mustRun("", "note", "list")
	if !strings.Contains(out, "acme fact") || !strings.Contains(out, "acme private") || strings.Contains(out, "operator") || strings.Contains(out, "rival") {
		t.Fatalf("note list:\n%s", out)
	}
	if out := f.mustRun("", "note", "search", "fact"); !strings.Contains(out, "acme fact") || strings.Contains(out, "operator") || strings.Contains(out, "rival") {
		t.Fatalf("note search:\n%s", out)
	}
	f.mustFail("not reachable from this turn", "note", "add", "--title", "x", "--supersedes", op.ID)
	f.mustFail("not reachable from this turn", "note", "add", "--title", "x", "--supersedes", riv.ID)
	f.mustRun("", "note", "add", "--title", "acme fact, corrected", "--supersedes", id)

	// The operator's view does not show a workspace's notes.
	mine, _ := f.db.ListNotes(coord.NoteFilter{Scope: "bomclaw", Limit: 100})
	for _, n := range mine {
		if strings.Contains(n.Title, "acme") {
			t.Fatalf("the operator's notes show %q", n.Title)
		}
	}
}

func TestRemoteMessagesStayInTheWorkspace(t *testing.T) {
	f := newRemoteFixture(t)
	if err := f.db.AddWorkspaceMember(f.shop.WorkspaceID, coord.MemberAgent, "bomclaw2", "member"); err != nil {
		t.Fatal(err)
	}
	id := strings.TrimSpace(f.mustRun("", "msg", "--to", "bomclaw2", "kiểm", "giúp", "kho"))
	m, err := f.db.GetMessage(id)
	if err != nil || m.ChannelID != f.shop.ID || !strings.Contains(m.Body, "@bomclaw2") || !strings.Contains(m.Body, "kiểm giúp kho") {
		t.Fatalf("message %+v (%v): want it in the turn's room, naming the recipient", m, err)
	}
	inbox, _ := f.db.Inbox("bomclaw2", true, 10)
	if len(inbox) != 1 || inbox[0].ID != id {
		t.Fatalf("bomclaw2's inbox: %+v", inbox)
	}
	tid := strings.TrimSpace(f.mustRun("", "task", "new", "--title", "x", "--channel", f.hr.ID))
	if m2, _ := f.db.GetMessage(strings.TrimSpace(f.mustRun("", "msg", "--to", "bomclaw2", "--task", tid, "về", "task"))); m2.ChannelID != f.hr.ID {
		t.Fatalf("a message about a task goes to the task's room, got %s", m2.ChannelID)
	}
	f.mustFail("not reachable from this turn", "msg", "--to", "stranger", "hi")
	f.mustFail("not reachable from this turn", "msg", "--to", "bomclaw2", "--task", f.rivTask.ID, "hi")
}

func TestRemoteSchedulesStayInTheWorkspace(t *testing.T) {
	f := newRemoteFixture(t)
	next := time.Now().Add(time.Hour)
	if _, err := f.db.CreateSchedule(coord.NewSchedule{Name: "rival-report", CreatedBy: "bo", Kind: coord.ScheduleEvery, Spec: "1h", TZ: "UTC",
		PayloadKind: coord.PayloadAgent, Payload: coord.AgentPayload{Title: "rival"}, NextRunAt: next, ChannelID: f.rival.ID}); err != nil {
		t.Fatal(err)
	}
	// A shell command the operator set on the customer's own room is still
	// the host's: out of the turn's reach.
	if _, err := f.db.CreateSchedule(coord.NewSchedule{Name: "op-backup", CreatedBy: "ops", Kind: coord.ScheduleEvery, Spec: "1h", TZ: "UTC",
		PayloadKind: coord.PayloadCommand, Payload: coord.CommandPayload{Cmd: "true"}, NextRunAt: next, ChannelID: f.shop.ID}); err != nil {
		t.Fatal(err)
	}

	f.mustRun("", "schedule", "add", "--name", "acme-report", "--every", "1h", "--agent-task", "báo cáo kho")
	s, err := f.db.FindSchedule("acme-report")
	if err != nil || s.ChannelID != f.shop.ID || s.PayloadKind != coord.PayloadAgent || s.CreatedBy != "bomclaw" {
		t.Fatalf("schedule %+v (%v)", s, err)
	}
	if !strings.Contains(string(s.Payload), `"quiet":true`) {
		t.Fatalf("a turn's schedule must not deliver to the operator's chat: %s", s.Payload)
	}
	out := f.mustRun("", "schedule", "list")
	if !strings.Contains(out, "acme-report") || strings.Contains(out, "rival-report") || strings.Contains(out, "op-backup") {
		t.Fatalf("schedule list:\n%s", out)
	}
	f.mustFail("--command is not available", "schedule", "add", "--name", "x", "--every", "1h", "--command", "id")
	f.mustFail("--owner is not available", "schedule", "add", "--name", "x", "--every", "1h", "--agent-task", "x", "--owner", "bomclaw3")
	f.mustFail("not reachable from this turn", "schedule", "add", "--name", "x", "--every", "1h", "--agent-task", "x", "--channel", f.rival.ID)
	f.mustFail("not reachable from this turn", "schedule", "add", "--name", "x", "--every", "1h", "--agent-task", "x", "--to", "stranger")
	for _, sub := range []string{"show", "enable", "disable", "remove", "run-now"} {
		f.mustFail("not reachable from this turn", "schedule", sub, "rival-report")
		f.mustFail("not reachable from this turn", "schedule", sub, "op-backup")
	}
	f.mustRun("", "schedule", "disable", "acme-report")
	f.mustRun("", "schedule", "remove", "acme-report")
	if _, err := f.db.FindSchedule("op-backup"); err != nil {
		t.Fatal("the operator's schedule was touched")
	}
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
	f.mustFail("a sandboxed turn cannot open", "agents")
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
		"ch post ch_x hi":                       "",
		"ch post ch_x --db /x hi":               "db",
		"ch post ch_x -db=/x hi":                "db",
		"ch post ch_x --agent=x hi":             "agent",
		"artifact put --file /etc/passwd":       "file",
		"ch post ch_x -- --db":                  "",
		"task new --title -":                    "",
		"ch list --all":                         "all",
		"note list --all":                       "",
		"schedule add --command id":             "command",
		"schedule add --agent-task x --cwd /":   "cwd",
		"ch new x --projects-dir /tmp":          "projects-dir",
		"msg --to bomclaw2 --agent bomclaw2 hi": "agent",
	} {
		fields := strings.Fields(args)
		if got := forbiddenFlag(fields[0], fields[1:]); got != want {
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

// Dependencies across workspaces: a turn sees that its ticket waits, and on
// what state, but not the id or title of a ticket in another workspace — and
// it cannot lift a wait the host put on it for one (review of #387, I2).
func TestRemoteDepsStayInTheWorkspace(t *testing.T) {
	f := newRemoteFixture(t)
	mk := func(n coord.NewTask) *coord.Task {
		t.Helper()
		n.CreatedBy, n.AssignedTo = "host", "nobody"
		task, err := f.db.CreateTask(n)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	// G is the turn's; H, in the rival's room, waits for G. G2 is the
	// turn's too, and the host made it wait for the rival's own ticket.
	g := mk(coord.NewTask{Title: "acme ticket", ChannelID: f.shop.ID})
	h := mk(coord.NewTask{Title: "INTERNAL: renegotiate", ChannelID: f.rival.ID, After: []string{g.ID}})
	g2 := mk(coord.NewTask{Title: "acme after rival", ChannelID: f.shop.ID, After: []string{f.rivTask.ID}})

	for _, id := range []string{g.ID, g2.ID} {
		out := f.mustRun("", "task", "show", "--id", id)
		for _, leak := range []string{h.ID, "INTERNAL", f.rivTask.ID, "rival work"} {
			if strings.Contains(out, leak) {
				t.Errorf("show %s leaks %q:\n%s", id, leak, out)
			}
		}
		if !strings.Contains(out, "ngoài workspace này") {
			t.Errorf("show %s should still say there is a dependency:\n%s", id, out)
		}
	}
	f.mustFail("not reachable from this turn", "task", "after", "--id", g2.ID, "--drop", f.rivTask.ID)
	f.mustFail("not reachable from this turn", "task", "after", "--id", g.ID, "--on", f.rivTask.ID)
	if deps, _ := f.db.TaskDeps(g2.ID); len(deps) != 1 || deps[0].NeedsID != f.rivTask.ID {
		t.Fatalf("the host's dependency changed: %+v", deps)
	}
	// Outside a turn, the host sees both ends in full.
	if out, _, _ := runCLI(t, f.dbPath, "task", "show", "--id", g2.ID); !strings.Contains(out, "sau: "+f.rivTask.ID+" (submitted) rival work") {
		t.Errorf("host show of G2:\n%s", out)
	}
}
