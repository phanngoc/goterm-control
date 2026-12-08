package coord

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// customerFixture is one customer workspace with a project channel and a
// plain room, under a configured workspaces root.
type customerFixture struct {
	db            *DB
	root          string
	ws            string
	project, room *Channel
}

func newCustomerFixture(t *testing.T) customerFixture {
	t.Helper()
	db := testDB(t)
	root := filepath.Join(t.TempDir(), "ws")
	db.SetRunsDir(filepath.Join(t.TempDir(), "shared-runs"))
	SetWorkspacesRoot(root)
	t.Cleanup(func() { SetWorkspacesRoot("") })

	an, err := db.CreateAccount(NewAccount{Username: "an", PasswordHash: "x"})
	if err != nil {
		t.Fatal(err)
	}
	w, err := db.CreateWorkspace("Acme", "", an.ID)
	if err != nil {
		t.Fatal(err)
	}
	project, err := db.CreateProjectIn(w.ID, "web", "", an.ID, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	room, err := db.CreateChannelIn(w.ID, "general", ChannelPublic, "", an.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	return customerFixture{db: db, root: root, ws: w.ID, project: project, room: room}
}

func TestCustomerLayoutIsOneTree(t *testing.T) {
	f := newCustomerFixture(t)
	l, err := f.db.WorkspaceLayout(f.ws)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(f.root, f.ws)
	if l.Root != base || !l.Isolated() {
		t.Fatalf("layout root %q", l.Root)
	}
	for _, d := range []string{l.Projects, l.Rooms, l.Runs, l.Artifacts, l.Uploads, l.Home, l.Tmp} {
		if filepath.Dir(d) != base {
			t.Errorf("%s is not a folder of %s", d, base)
		}
	}
	// A project of the workspace is a folder of its tree.
	if want := filepath.Join(l.Projects, "web"); f.project.Workspace != want {
		t.Fatalf("project folder %q, want %q", f.project.Workspace, want)
	}
	// The operator's keeps the folders it always had.
	def, _ := f.db.WorkspaceLayout(DefaultWorkspaceID)
	if def.Isolated() || def.Rooms != "" || def.Runs != f.db.RunsDir() {
		t.Fatalf("default layout changed: %+v", def)
	}
	if _, err := f.db.WorkspaceLayout("../etc"); err == nil {
		t.Fatal("a workspace id that climbs out was accepted")
	}
	if l.Contains(filepath.Join(f.root, "w_other", "x")) || !l.Contains(filepath.Join(base, "runs", "c")) {
		t.Fatal("Contains is wrong")
	}
}

func TestCustomerTasksWorkInsideTheirTree(t *testing.T) {
	f := newCustomerFixture(t)
	l, _ := f.db.WorkspaceLayout(f.ws)

	// A root task in a room that is no project: the room's own folder.
	inRoom, err := f.db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "cnn", ChannelID: f.room.ID})
	if err != nil {
		t.Fatal(err)
	}
	dir, shared, err := f.db.EnsureTaskWorkspace(inRoom)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(l.Rooms, f.room.ID); dir != want || shared {
		t.Fatalf("room task works in %q (shared %v), want %q", dir, shared, want)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		t.Fatalf("room folder not made: %v", err)
	}

	// Its child: the tree's scratch, inside the same workspace — not the
	// shared runs root every other workspace uses.
	child, err := f.db.CreateSubTask(inRoom.ID, "bomclaw", NewTask{Title: "verify", Body: "Check the CNN sample runs and its README explains how to run it.", Acceptance: "the sample runs"})
	if err != nil {
		t.Fatal(err)
	}
	dir, shared, err = f.db.EnsureTaskWorkspace(child)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(l.Runs, inRoom.ContextID); dir != want || !shared {
		t.Fatalf("child works in %q (shared %v), want %q", dir, shared, want)
	}
	if strings.HasPrefix(dir, f.db.RunsDir()) {
		t.Fatal("a customer's scratch is in the shared runs root")
	}

	// A root task in a project: the project's folder.
	inProject, _ := f.db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "site", ChannelID: f.project.ID})
	if dir, _ := f.db.TaskWorkspace(inProject); dir != f.project.Workspace {
		t.Fatalf("project task works in %q", dir)
	}

	// The operator's tasks are where they always were.
	own, _ := f.db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "mine"})
	if dir, shared := f.db.TaskWorkspace(own); dir != filepath.Join(f.db.RunsDir(), own.ContextID) || !shared {
		t.Fatalf("operator task works in %q", dir)
	}
}

func TestCustomerArtifactsLiveInTheirTree(t *testing.T) {
	f := newCustomerFixture(t)
	l, _ := f.db.WorkspaceLayout(f.ws)
	task, _ := f.db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "report", ChannelID: f.room.ID})
	a, err := f.db.PutArtifact(NewArtifact{TaskID: task.ID, Title: "report.md", Kind: ArtifactDocument,
		Content: []byte("# ok"), CreatedBy: "bomclaw"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Workspace != f.ws {
		t.Fatalf("artifact filed under %q", a.Workspace)
	}
	full, err := f.db.ArtifactFile(a)
	if err != nil || !strings.HasPrefix(full, l.Artifacts+string(filepath.Separator)) {
		t.Fatalf("artifact at %q (%v), want under %s", full, err, l.Artifacts)
	}
	got, err := f.db.GetArtifact(a.ID)
	if err != nil || got.Workspace != f.ws {
		t.Fatalf("read back %+v %v", got, err)
	}
	if b, err := f.db.ReadArtifact(a.ID); err != nil || string(b) != "# ok" {
		t.Fatalf("bytes %q %v", b, err)
	}
	// Nothing of it in the shared root.
	if entries, _ := os.ReadDir(f.db.ArtifactsDir()); len(entries) != 0 {
		t.Fatalf("shared artifacts root has %d entries", len(entries))
	}

	// The purge finds the file where it is.
	if _, err := f.db.conn.Exec(`UPDATE tasks SET state = ?, updated_at = ? WHERE id = ?`,
		TaskCompleted, ts(time.Now().Add(-48*time.Hour)), task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.conn.Exec(`UPDATE artifacts SET kind = ? WHERE id = ?`, ArtifactFile, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, files, err := f.db.PurgeArtifacts(time.Now().Add(-time.Hour)); err != nil || files != 1 {
		t.Fatalf("purge: files %d err %v", files, err)
	}
	if _, err := os.Stat(full); !os.IsNotExist(err) {
		t.Fatalf("purged artifact still on disk: %v", err)
	}
}

func TestRoomDirOfTheOperatorIsEmpty(t *testing.T) {
	db := testDB(t)
	SetWorkspacesRoot(t.TempDir())
	t.Cleanup(func() { SetWorkspacesRoot("") })
	c, err := db.CreateChannel("", "general", ChannelPublic, "", "owner", nil)
	if err != nil {
		t.Fatal(err)
	}
	if d, err := db.RoomDir(c); err != nil || d != "" {
		t.Fatalf("operator room folder %q %v", d, err)
	}
}

// What a customer wrote before its tree existed — a run folder and an
// artifact in the shared roots — is found, and --fix brings it in.
func TestAuditBringsLegacyFilesIn(t *testing.T) {
	f := newCustomerFixture(t)
	l, _ := f.db.WorkspaceLayout(f.ws)
	task, _ := f.db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "cnn", ChannelID: f.room.ID})

	// The old layout: scratch in the shared runs root, an artifact in the
	// shared artifacts root with no workspace on its row.
	old := filepath.Join(f.db.RunsDir(), task.ContextID, "ml-learning")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "README.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	rel := filepath.Join(task.ContextID, task.ID, "r.md")
	if err := os.MkdirAll(filepath.Join(f.db.ArtifactsDir(), filepath.Dir(rel)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.db.ArtifactsDir(), rel), []byte("# r"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.conn.Exec(`INSERT INTO artifacts (id, context_id, task_id, kind, title, path, created_by, created_at)
		VALUES ('a_old', ?, ?, 'document', 'r', ?, 'bomclaw', ?)`, task.ContextID, task.ID, rel, ts(time.Now())); err != nil {
		t.Fatal(err)
	}

	found, err := f.db.AuditWorkspaceFolders(false)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, x := range found {
		kinds[x.Kind] = true
	}
	if !kinds["runs"] || !kinds["artifact"] {
		t.Fatalf("audit found %+v", found)
	}

	if _, err := f.db.AuditWorkspaceFolders(true); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(l.Runs, task.ContextID, "ml-learning", "README.md")); err != nil || string(b) != "hi" {
		t.Fatalf("run folder not copied: %q %v", b, err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal("the old run folder was removed; only a person removes it")
	}
	if b, err := f.db.ReadArtifact("a_old"); err != nil || string(b) != "# r" {
		t.Fatalf("moved artifact unreadable: %q %v", b, err)
	}
	if a, _ := f.db.GetArtifact("a_old"); a.Workspace != f.ws {
		t.Fatalf("artifact row not repointed: %q", a.Workspace)
	}
	again, _ := f.db.AuditWorkspaceFolders(false)
	for _, x := range again {
		if x.Kind == "artifact" {
			t.Fatalf("artifact still outside after --fix: %+v", x)
		}
	}
}

// An agent that cannot run sandboxed leaves a customer's open work to a peer
// that can, and still takes the operator's and what was named for it.
func TestClaimTaskOwnSkipsCustomerWork(t *testing.T) {
	f := newCustomerFixture(t)
	if err := f.db.AddWorkspaceMember(f.ws, MemberAgent, "bomclaw3", "member"); err != nil {
		t.Fatal(err)
	}
	open, _ := f.db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "customer open", ChannelID: f.room.ID})
	if _, err := f.db.ClaimTaskOwn("bomclaw3"); err != ErrNoTask {
		t.Fatalf("took a customer's open task: %v", err)
	}
	mine, _ := f.db.CreateTask(NewTask{CreatedBy: "bomclaw", Title: "operator"})
	if got, err := f.db.ClaimTaskOwn("bomclaw3"); err != nil || got.ID != mine.ID {
		t.Fatalf("operator task: %v %v", got, err)
	}
	named, _ := f.db.CreateTask(NewTask{CreatedBy: "bomclaw", AssignedTo: "bomclaw3", Title: "named", ChannelID: f.room.ID})
	if got, err := f.db.ClaimTaskOwn("bomclaw3"); err != nil || got.ID != named.ID {
		t.Fatalf("named task: %v %v", got, err)
	}
	// A sandboxed agent still takes the open one.
	if got, err := f.db.ClaimTask("bomclaw3"); err != nil || got.ID != open.ID {
		t.Fatalf("ClaimTask: %v %v", got, err)
	}
}

// A process no gateway started finds the root the gateway recorded.
func TestWorkspacesRootFromTheDatabase(t *testing.T) {
	db := testDB(t)
	root := t.TempDir()
	if err := db.RecordWorkspacesRoot(root); err != nil {
		t.Fatal(err)
	}
	prev := workspacesRoot.Swap(nil) // as in a fresh process
	t.Cleanup(func() { workspacesRoot.Store(prev) })
	t.Setenv(WorkspacesRootEnv, "")
	l, err := db.WorkspaceLayout("w_acme")
	if err != nil || l.Root != filepath.Join(root, "w_acme") {
		t.Fatalf("layout %+v %v", l, err)
	}
}
