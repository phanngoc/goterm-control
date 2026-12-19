package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
)

type wsFixture struct {
	deps   Deps
	call   MethodHandler
	acme   *coord.WorkspaceInfo
	beta   *coord.WorkspaceInfo
	an     *auth.Identity // acme owner
	binh   *auth.Identity // acme member
	chi    *auth.Identity // beta owner
	op     *auth.Identity // the operator
	acmeGe string
	betaGe string
}

func newWSFixture(t *testing.T) *wsFixture {
	t.Helper()
	cdb, err := coord.Open(filepath.Join(t.TempDir(), "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	// A handler rings agents after answering; wait for those rings before
	// closing the database, or one still reading it recreates coord.db-shm
	// in the folder TempDir is removing (Deps.Background).
	bg := new(sync.WaitGroup)
	t.Cleanup(func() { bg.Wait(); cdb.Close() })
	if err := cdb.RegisterAgent(coord.Agent{ID: "bomclaw"}); err != nil {
		t.Fatal(err)
	}
	mk := func(u string) *coord.Account {
		a, err := cdb.CreateAccount(coord.NewAccount{Username: u, PasswordHash: "x"})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	_, _ = cdb.ImportLegacyOwner("ngoc", "x")
	an, binh, chi := mk("an"), mk("binh"), mk("chi")
	acme, _ := cdb.CreateWorkspace("Acme", "", an.ID)
	beta, _ := cdb.CreateWorkspace("Beta", "", chi.ID)
	if err := cdb.AddWorkspaceMember(acme.ID, coord.MemberUser, binh.ID, coord.RoleMember); err != nil {
		t.Fatal(err)
	}
	f := &wsFixture{
		deps: Deps{Coord: cdb, AgentID: "bomclaw", ProjectsDir: t.TempDir(), Background: bg},
		acme: acme, beta: beta,
		an:   &auth.Identity{AccountID: an.ID, Username: "an", WorkspaceID: acme.ID, Role: coord.RoleOwner},
		binh: &auth.Identity{AccountID: binh.ID, Username: "binh", WorkspaceID: acme.ID, Role: coord.RoleMember},
		chi:  &auth.Identity{AccountID: chi.ID, Username: "chi", WorkspaceID: beta.ID, Role: coord.RoleOwner},
		op:   &auth.Identity{AccountID: coord.OwnerUserID, Username: "ngoc", PlatformAdmin: true, WorkspaceID: coord.DefaultWorkspaceID, Role: coord.RoleOwner},
	}
	f.acmeGe, _ = cdb.ChannelIDIn(acme.ID, "general")
	f.betaGe, _ = cdb.ChannelIDIn(beta.ID, "general")
	f.call = NewMethodHandler(f.deps)
	return f
}

// as calls a method the way the server does: authorize, then dispatch.
func (f *wsFixture) as(id *auth.Identity, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	if err := Authorize(f.deps, id, method, raw); err != nil {
		return nil, err
	}
	return f.call(auth.WithIdentity(context.Background(), id), method, raw)
}

func TestMembersCannotReachTheMachine(t *testing.T) {
	f := newWSFixture(t)
	for _, m := range []string{"secrets.list", "send", "admin.settings", "infra.snapshot", "tokens.list",
		"plugins.install", "sessions.list", "tasks.resume", "tasks.restart", "tasks.pause", "tasks.paused", "tasks.project", "workspace.add_agent", "workspaces.list", "channels.gateways"} {
		if _, err := f.as(f.an, m, map[string]any{}); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s by a workspace owner: %v, want forbidden", m, err)
		}
	}
	if err := Authorize(f.deps, f.op, "secrets.list", nil); err != nil {
		t.Errorf("operator refused: %v", err)
	}
	if err := Authorize(f.deps, nil, "send", nil); err != nil {
		t.Errorf("unauthenticated local caller refused: %v", err)
	}
}

func TestRoomsAreScopedToTheWorkspace(t *testing.T) {
	f := newWSFixture(t)

	// Chi (Beta) cannot read or post into Acme's room.
	if _, err := f.as(f.chi, "channels.messages", map[string]any{"channel_id": f.acmeGe}); !errors.Is(err, ErrForbidden) {
		t.Errorf("cross-workspace read: %v", err)
	}
	if _, err := f.as(f.chi, "channels.post", map[string]any{"channel_id": f.acmeGe, "body": "hi"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("cross-workspace post: %v", err)
	}
	// Nor reach the default workspace's rooms.
	if _, err := f.as(f.chi, "channels.messages", map[string]any{"channel_id": coord.GeneralChannelID}); !errors.Is(err, ErrForbidden) {
		t.Errorf("read default #general: %v", err)
	}

	// Binh posts as himself even when asking to be an agent.
	raw, err := f.as(f.binh, "channels.post", map[string]any{"channel_id": f.acmeGe, "body": "xin chào @an", "as": "bomclaw"})
	if err != nil {
		t.Fatal(err)
	}
	var msg coord.ChannelMessage
	_ = json.Unmarshal(raw, &msg)
	if msg.AuthorKind != coord.MemberUser || msg.AuthorID != f.binh.AccountID {
		t.Errorf("author = %s:%s, want user:%s", msg.AuthorKind, msg.AuthorID, f.binh.AccountID)
	}
	if len(msg.Mentions) != 1 || msg.Mentions[0] != f.an.AccountID {
		t.Errorf("mentions = %v, want [%s]", msg.Mentions, f.an.AccountID)
	}

	// The thread under it is Acme's too.
	if _, err := f.as(f.chi, "channels.messages", map[string]any{"thread_root": msg.ID}); !errors.Is(err, ErrForbidden) {
		t.Errorf("cross-workspace thread read: %v", err)
	}

	// channels.list shows Acme's rooms to an, nothing of Beta or default.
	raw, err = f.as(f.an, "channels.list", map[string]any{"as": "all"})
	if err != nil {
		t.Fatal(err)
	}
	var list []coord.Channel
	_ = json.Unmarshal(raw, &list)
	if len(list) == 0 {
		t.Fatal("an sees no rooms")
	}
	for _, c := range list {
		if c.WorkspaceID != f.acme.ID {
			t.Errorf("an sees %s of %s", c.ID, c.WorkspaceID)
		}
	}
}

func TestCreateRoomAndBots(t *testing.T) {
	f := newWSFixture(t)

	// A bot not given to Acme cannot be put in a room, nor handed a task.
	if _, err := f.as(f.an, "channels.create", map[string]any{"name": "web", "members": []string{"bomclaw"}, "plain": true}); err == nil {
		t.Error("room created with a bot from outside the workspace")
	}
	raw, err := f.as(f.an, "channels.create", map[string]any{"name": "web", "members": []string{"binh"}})
	if err != nil {
		t.Fatal(err)
	}
	var c coord.Channel
	_ = json.Unmarshal(raw, &c)
	if c.WorkspaceID != f.acme.ID || c.CreatedBy != f.an.AccountID {
		t.Errorf("room = %+v", c)
	}
	if filepath.Base(filepath.Dir(c.Workspace)) != f.acme.Slug {
		t.Errorf("project folder %s not under the workspace's folder", c.Workspace)
	}
	if _, err := f.as(f.an, "tasks.create", map[string]any{"title": "x", "assigned_to": "bomclaw", "channel_id": c.ID}); !errors.Is(err, ErrForbidden) {
		t.Errorf("task to a foreign bot: %v", err)
	}

	// Only the operator adds a bot to a workspace.
	if _, err := f.as(f.an, "workspace.add_agent", map[string]any{"agent_id": "bomclaw"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("owner adding a bot: %v", err)
	}
	if _, err := f.as(f.op, "workspace.add_agent", map[string]any{"agent_id": "bomclaw", "workspace_id": f.acme.ID}); err != nil {
		t.Fatalf("operator adding a bot: %v", err)
	}
	if _, err := f.as(f.an, "channels.add_member", map[string]any{"channel_id": c.ID, "member": "bomclaw"}); err != nil {
		t.Errorf("adding a workspace bot to a room: %v", err)
	}
	if _, err := f.as(f.an, "tasks.create", map[string]any{"title": "build it", "assigned_to": "bomclaw", "channel_id": c.ID}); err != nil {
		t.Errorf("task to a workspace bot: %v", err)
	}
	raw, err = f.as(f.binh, "tasks.list", map[string]any{"channel_id": c.ID})
	if err != nil {
		t.Fatalf("member reading the room's board: %v", err)
	}
	if string(raw) == "[]" || string(raw) == "null" {
		t.Error("room board is empty")
	}

	// DM with a workspace bot.
	raw, err = f.as(f.binh, "channels.dm", map[string]any{"agent_id": "bomclaw"})
	if err != nil {
		t.Fatal(err)
	}
	var dm coord.Channel
	_ = json.Unmarshal(raw, &dm)
	if dm.Kind != coord.ChannelDM || dm.WorkspaceID != f.acme.ID {
		t.Errorf("dm = %+v", dm)
	}
	if _, err := f.as(f.an, "channels.messages", map[string]any{"channel_id": dm.ID}); !errors.Is(err, ErrForbidden) {
		t.Errorf("an reads binh's DM: %v", err)
	}
}

func TestWorkspaceRolesAndInvites(t *testing.T) {
	f := newWSFixture(t)

	if _, err := f.as(f.binh, "workspace.invite", map[string]any{}); !errors.Is(err, ErrForbidden) {
		t.Errorf("member inviting: %v", err)
	}
	raw, err := f.as(f.an, "workspace.invite", map[string]any{"role": "admin", "ttl_hours": 1})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Token string        `json:"token"`
		Path  string        `json:"path"`
		Inv   *coord.Invite `json:"invite"`
	}
	_ = json.Unmarshal(raw, &out)
	if out.Token == "" || out.Path != InvitePath+out.Token || out.Inv.ExpiresAt.After(time.Now().Add(2*time.Hour)) {
		t.Errorf("invite = %+v", out)
	}
	// An admin cannot touch an owner.
	if err := f.deps.Coord.SetWorkspaceRole(f.acme.ID, f.binh.AccountID, coord.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	f.binh.Role = coord.RoleAdmin
	if _, err := f.as(f.binh, "workspace.remove_member", map[string]any{"account_id": f.an.AccountID}); !errors.Is(err, ErrForbidden) {
		t.Errorf("admin removing owner: %v", err)
	}
	if _, err := f.as(f.binh, "workspace.set_role", map[string]any{"account_id": f.binh.AccountID, "role": "owner"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("admin self-promoting: %v", err)
	}
	// Workspace calls never reach another workspace.
	if _, err := f.as(f.an, "workspace.members", map[string]any{"workspace_id": f.beta.ID}); !errors.Is(err, ErrForbidden) {
		t.Errorf("reading another workspace's members: %v", err)
	}
	// Leaving is always allowed.
	if _, err := f.as(f.binh, "workspace.remove_member", map[string]any{"account_id": f.binh.AccountID}); err != nil {
		t.Errorf("leaving: %v", err)
	}
	if _, err := f.as(f.binh, "channels.messages", map[string]any{"channel_id": f.acmeGe}); !errors.Is(err, ErrForbidden) {
		t.Errorf("reading after leaving: %v", err)
	}
}

// The inbox is one list, cut to what the caller may see. The operator sees
// every question on the machine. A member sees the questions of the rooms
// they can read, can answer those, and gets nothing of another workspace's —
// nor of work filed under no room, which is the operator's own.
func TestTheInboxIsScopedToWhatTheCallerCanRead(t *testing.T) {
	f := newWSFixture(t)
	ask := func(channel, title, question string) *coord.Task {
		t.Helper()
		created, err := f.deps.Coord.CreateTask(coord.NewTask{Title: title, CreatedBy: "owner", AssignedTo: "bomclaw", ChannelID: channel})
		if err != nil {
			t.Fatal(err)
		}
		c, err := f.deps.Coord.ClaimTask("bomclaw")
		if err != nil {
			t.Fatal(err)
		}
		if err := f.deps.Coord.BlockTaskAsking(c.ID, "bomclaw", c.Attempts, coord.BlockedOnHuman, "", question); err != nil {
			t.Fatal(err)
		}
		return created
	}
	machine := ask("", "deploy gateway", "restart cả ba gateway bây giờ?")
	acme := ask(f.acmeGe, "landing Acme", "production hay staging?")
	beta := ask(f.betaGe, "landing Beta", "giữ logo cũ không?")

	inbox := func(who *auth.Identity) map[string]bool {
		t.Helper()
		raw, err := f.as(who, "inbox.list", nil)
		if err != nil {
			t.Fatalf("inbox.list as %s: %v", who.Username, err)
		}
		var list []coord.Waiting
		if err := json.Unmarshal(raw, &list); err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, w := range list {
			got[w.Task.ID] = true
		}
		return got
	}

	if got := inbox(f.op); len(got) != 3 {
		t.Fatalf("the operator sees %d of 3 questions", len(got))
	}
	for _, who := range []*auth.Identity{f.an, f.binh} {
		got := inbox(who)
		if len(got) != 1 || !got[acme.ID] {
			t.Fatalf("%s (Acme) sees %v, want only Acme's question", who.Username, got)
		}
	}
	if got := inbox(f.chi); len(got) != 1 || !got[beta.ID] {
		t.Fatalf("chi (Beta) sees %v, want only Beta's question", got)
	}
	if !DetachedMethods["inbox.list"] {
		t.Error("inbox.list is not served by the dashboard process, so the pane dies with agent 1")
	}

	// A member answers what they can see — and only that.
	for _, id := range []string{machine.ID, beta.ID} {
		if _, err := f.as(f.binh, "tasks.unblock", map[string]any{"id": id, "note": "làm đi"}); !errors.Is(err, ErrForbidden) {
			t.Errorf("binh answered %s, which is not in a room of theirs: %v", id, err)
		}
	}
	if _, err := f.as(f.binh, "tasks.unblock", map[string]any{"id": acme.ID, "note": "staging trước"}); err != nil {
		t.Fatalf("binh could not answer a question in their own room: %v", err)
	}
	after, err := f.deps.Coord.GetTask(acme.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.State != coord.TaskSubmitted {
		t.Fatalf("the answered task is %s, want it back in the queue", after.State)
	}
	if !strings.Contains(after.Checkpoint, "Answer from binh: staging trước") {
		t.Errorf("the answer is not recorded under who gave it: %q", after.Checkpoint)
	}
	if got := inbox(f.an); len(got) != 0 {
		t.Errorf("an answered question is still in the inbox: %v", got)
	}
}

// Approving a command is deciding what runs on this machine: the operator's,
// from the dashboard as from Telegram. A member is refused — they answer
// questions in their rooms, not the gate.
func TestApprovalsAreDecidedByTheOperator(t *testing.T) {
	f := newWSFixture(t)
	a, _, _, err := f.deps.Coord.CheckApproval("bomclaw", "push to main", "git push origin main", "", time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"approvals.list", "approvals.decide"} {
		if _, err := f.as(f.an, m, map[string]any{"id": a.ID, "approve": true}); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s by a workspace owner: %v, want forbidden", m, err)
		}
		if !DetachedMethods[m] {
			t.Errorf("%s is not served by the dashboard process", m)
		}
	}
	raw, err := f.as(f.op, "approvals.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	var list []coord.Approval
	if err := json.Unmarshal(raw, &list); err != nil || len(list) != 1 || list[0].ID != a.ID {
		t.Fatalf("pending = %+v %v", list, err)
	}
	if _, err := f.as(f.op, "approvals.decide", map[string]any{"id": a.ID, "approve": true}); err != nil {
		t.Fatal(err)
	}
	if _, allowed, _, _ := f.deps.Coord.CheckApproval("bomclaw", "push to main", "git push origin main", "", time.Now(), 0); !allowed {
		t.Fatal("the operator's yes did not open the gate")
	}
	if _, err := f.as(f.op, "approvals.decide", map[string]any{"id": a.ID, "approve": false}); err == nil {
		t.Fatal("an approval was decided twice from the dashboard")
	}
}

// A member answers questions. A task parked on its own sub-tasks is not one,
// and releasing it early is not theirs to do. Nor is the gate: a member's
// answer to a task leaves its approval exactly as it was.
func TestAMemberAnswersQuestionsAndNothingElse(t *testing.T) {
	f := newWSFixture(t)
	parked, _ := f.deps.Coord.CreateTask(coord.NewTask{Title: "viewer", CreatedBy: "owner", AssignedTo: "bomclaw", ChannelID: f.acmeGe})
	c, _ := f.deps.Coord.ClaimTask("bomclaw")
	if err := f.deps.Coord.BlockTask(c.ID, "bomclaw", c.Attempts, coord.BlockedOnChildren, "waiting for two"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.binh, "tasks.unblock", map[string]any{"id": parked.ID, "note": "thôi chạy đi"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a member released a task waiting on its sub-tasks: %v", err)
	}

	gated, _ := f.deps.Coord.CreateTask(coord.NewTask{Title: "ship", CreatedBy: "owner", AssignedTo: "bomclaw", ChannelID: f.acmeGe})
	c, _ = f.deps.Coord.ClaimTask("bomclaw")
	a, _, _, err := f.deps.Coord.CheckApproval("bomclaw", "push to main", "git push origin main", gated.ID, time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.deps.Coord.BlockTaskAsking(c.ID, "bomclaw", c.Attempts, coord.BlockedOnHuman, "", "Duyệt chạy: git push origin main ?"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.binh, "tasks.unblock", map[string]any{"id": gated.ID, "note": "ok"}); err != nil {
		t.Fatalf("a member could not answer a question in their room: %v", err)
	}
	if got, _ := f.deps.Coord.GetApproval(a.ID); got.State != coord.ApprovalPending {
		t.Fatalf("a member's \"ok\" to the task left the approval %s — the gate is the operator's", got.State)
	}

	// The operator's answer to the same kind of task does open it.
	again, _ := f.deps.Coord.CreateTask(coord.NewTask{Title: "ship 2", CreatedBy: "owner", AssignedTo: "bomclaw", ChannelID: f.acmeGe})
	for {
		c, err = f.deps.Coord.ClaimTask("bomclaw")
		if err != nil {
			t.Fatal(err)
		}
		if c.ID == again.ID {
			break
		}
		_ = f.deps.Coord.FinishTask(c.ID, "bomclaw", coord.TaskCompleted, "xong", c.Attempts)
	}
	b, _, _, _ := f.deps.Coord.CheckApproval("bomclaw", "push to main", "git push origin main", again.ID, time.Now(), 0)
	if err := f.deps.Coord.BlockTaskAsking(c.ID, "bomclaw", c.Attempts, coord.BlockedOnHuman, "", "Duyệt chạy: git push origin main ?"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.op, "tasks.unblock", map[string]any{"id": again.ID, "note": "ok"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.deps.Coord.GetApproval(b.ID); got.State != coord.ApprovalApproved {
		t.Fatalf("the operator's \"ok\" to the task left the approval %s", got.State)
	}
}

// A member lists the artifacts of a room they can read — to keep one in its
// wiki — and nothing of another workspace's room. The artifacts of a task
// tree are reached through a task they can read, never by a bare context_id:
// the handler answers context_id first, so a readable task_id beside it would
// have let any tree through.
func TestAMemberListsArtifactsOfTheirOwnRooms(t *testing.T) {
	f := newWSFixture(t)
	if _, err := f.as(f.binh, "artifacts.list", map[string]any{"channel_id": f.acmeGe}); err != nil {
		t.Errorf("own room's artifacts: %v", err)
	}
	if _, err := f.as(f.chi, "artifacts.list", map[string]any{"channel_id": f.acmeGe}); !errors.Is(err, ErrForbidden) {
		t.Errorf("another workspace's room: %v, want forbidden", err)
	}
	task, err := f.deps.Coord.CreateTask(coord.NewTask{CreatedBy: "an", Title: "x", ChannelID: f.acmeGe})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.binh, "artifacts.list", map[string]any{"task_id": task.ID, "context_id": "someone-elses-tree"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("a bare context_id beside a readable task: %v, want forbidden", err)
	}
	if _, err := f.as(f.binh, "artifacts.list", map[string]any{"task_id": task.ID, "tree": true}); err != nil {
		t.Errorf("a readable task's tree: %v", err)
	}
	if err := Authorize(f.deps, f.op, "artifacts.list", json.RawMessage(`{"context_id":"any"}`)); err != nil {
		t.Errorf("the operator by context_id: %v", err)
	}
}

// A member's board is every room of their workspace they can read; a task's
// session (what its agent is doing) and the box to talk to it follow the
// same line, and a read-only room's work is watched, not steered.
func TestAMemberSeesTheBoardAndSessionsOfTheirRooms(t *testing.T) {
	f := newWSFixture(t)
	mine, _ := f.deps.Coord.CreateTask(coord.NewTask{Title: "acme work", CreatedBy: "an", ChannelID: f.acmeGe})
	theirs, _ := f.deps.Coord.CreateTask(coord.NewTask{Title: "beta work", CreatedBy: "chi", ChannelID: f.betaGe})
	loose, _ := f.deps.Coord.CreateTask(coord.NewTask{Title: "operator work", CreatedBy: "owner"})

	raw, err := f.as(f.binh, "tasks.list", map[string]any{"limit": 50})
	if err != nil {
		t.Fatal(err)
	}
	var board []coord.Task
	_ = json.Unmarshal(raw, &board)
	if len(board) != 1 || board[0].ID != mine.ID {
		t.Fatalf("binh's board: %+v, want only %s", board, mine.ID)
	}
	if _, err := f.as(f.binh, "tasks.list", map[string]any{"channel_id": "-"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("work filed under no room: %v, want forbidden", err)
	}
	if _, err := f.as(f.binh, "tasks.list", map[string]any{"channel_id": f.betaGe}); !errors.Is(err, ErrForbidden) {
		t.Errorf("another workspace's room: %v, want forbidden", err)
	}

	if _, err := f.as(f.binh, "tasks.log", map[string]any{"id": mine.ID}); err != nil {
		t.Errorf("own room's task session: %v", err)
	}
	for _, id := range []string{theirs.ID, loose.ID} {
		if _, err := f.as(f.binh, "tasks.log", map[string]any{"id": id}); !errors.Is(err, ErrForbidden) {
			t.Errorf("tasks.log %s: %v, want forbidden", id, err)
		}
		if _, err := f.as(f.binh, "tasks.followup", map[string]any{"id": id, "message": "x"}); !errors.Is(err, ErrForbidden) {
			t.Errorf("tasks.followup %s: %v, want forbidden", id, err)
		}
		if _, err := f.as(f.binh, "tasks.cancel", map[string]any{"id": id}); !errors.Is(err, ErrForbidden) {
			t.Errorf("tasks.cancel %s: %v, want forbidden", id, err)
		}
	}

	// Speaking into the session is written as the member, not the owner.
	if _, err := f.as(f.binh, "tasks.followup", map[string]any{"id": mine.ID, "message": "làm kỹ phần test"}); err != nil {
		t.Fatal(err)
	}
	fus, _ := f.deps.Coord.FollowUps(mine.ID)
	if len(fus) != 1 || fus[0].Author != f.binh.AccountID {
		t.Fatalf("follow-ups: %+v, want one by %s", fus, f.binh.AccountID)
	}

	// A room thread's session, for a thread the member can read.
	raw, err = f.as(f.an, "channels.post", map[string]any{"channel_id": f.acmeGe, "body": "@bomclaw làm giúp"})
	if err != nil {
		t.Fatal(err)
	}
	var root coord.ChannelMessage
	_ = json.Unmarshal(raw, &root)
	if _, err := f.as(f.binh, "threads.log", map[string]any{"root_id": root.ID}); err != nil {
		t.Errorf("own room's thread session: %v", err)
	}
	if _, err := f.as(f.chi, "threads.log", map[string]any{"root_id": root.ID}); !errors.Is(err, ErrForbidden) {
		t.Errorf("another workspace's thread session: %v, want forbidden", err)
	}

	// In a read-only room, an ordinary member watches but does not steer.
	if err := f.deps.Coord.SetChannelReadOnly(f.acmeGe, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.binh, "tasks.followup", map[string]any{"id": mine.ID, "message": "x"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("follow-up in a read-only room: %v, want forbidden", err)
	}
	if _, err := f.as(f.binh, "tasks.log", map[string]any{"id": mine.ID}); err != nil {
		t.Errorf("watching in a read-only room: %v", err)
	}

	if _, err := f.as(f.an, "tasks.cancel", map[string]any{"id": mine.ID}); err != nil {
		t.Fatalf("the workspace owner stopping their room's work: %v", err)
	}
	if got, _ := f.deps.Coord.GetTask(mine.ID); got.State != coord.TaskCanceled {
		t.Fatalf("after cancel: %s", got.State)
	}
}
