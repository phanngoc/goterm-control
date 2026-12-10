package coord

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func hostedWS(t *testing.T, db *DB, slug string) (*WorkspaceInfo, string) {
	t.Helper()
	acc, err := db.CreateAccount(NewAccount{Username: "u" + slug, Email: slug + "@x.test", DisplayName: slug, PasswordHash: "x"})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := db.CreateWorkspace("WS "+slug, slug, acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	return ws, acc.ID
}

func TestWorkspaceIsMadeWithItsOwnAgent(t *testing.T) {
	db := testDB(t)
	ws, _ := hostedWS(t, db, "acme")
	agents, err := db.HostedAgents(ws.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 1 || !agents[0].IsDefault || agents[0].Core != DefaultCore || agents[0].Handle != "claude" {
		t.Fatalf("agents = %+v", agents)
	}
	a := agents[0]
	if a.ID != "claude-acme" {
		t.Errorf("id = %s", a.ID)
	}
	if role, _ := db.WorkspaceRole(ws.ID, MemberAgent, a.ID); role == "" {
		t.Error("default agent is not a member of its workspace")
	}
	gen, err := db.generalOf(ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := db.IsChannelMember(gen, MemberAgent, a.ID); !ok {
		t.Error("default agent is not in #general")
	}
	// The machine's agents list (gateways) never shows it.
	all, _ := db.ListAgents()
	for _, g := range all {
		if g.ID == a.ID {
			t.Error("ListAgents lists a hosted agent")
		}
	}
	// It is free: a Free plan (0 bots) still has it.
	u, _ := db.WorkspaceUsage(ws.ID)
	if u.Bots != 0 {
		t.Errorf("default agent counted: %d", u.Bots)
	}
}

func TestHostedAgentPlanCapAndPause(t *testing.T) {
	db := testDB(t)
	ws, owner := hostedWS(t, db, "beta")
	_, err := db.CreateHostedAgent(ws.ID, HostedAgentInput{Name: "Dev"}, owner, false)
	var pl *PlanLimitError
	if !errors.As(err, &pl) || pl.Limit != "bots" {
		t.Fatalf("free plan made a second agent: %v", err)
	}
	if err := db.SetWorkspacePlan(ws.ID, PlanTeam, time.Now().Add(720*time.Hour), "", "test"); err != nil {
		t.Fatal(err)
	}
	var made []*HostedAgent
	for _, n := range []string{"Dev", "Trợ lý QA", "Ops"} {
		a, err := db.CreateHostedAgent(ws.ID, HostedAgentInput{Name: n, SystemPrompt: "secret " + n}, owner, false)
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		made = append(made, a)
	}
	if made[1].Handle != "tro-ly-qa" {
		t.Errorf("handle = %s", made[1].Handle)
	}
	if _, err := db.CreateHostedAgent(ws.ID, HostedAgentInput{Name: "Four"}, owner, false); !errors.As(err, &pl) {
		t.Fatalf("team plan made a fourth counted agent: %v", err)
	}
	if _, err := db.CreateHostedAgent(ws.ID, HostedAgentInput{Name: "dev"}, owner, false); err == nil {
		t.Fatal("same name made twice")
	}
	// Lowered plan: the newest are paused, none deleted.
	if err := db.SetWorkspacePlan(ws.ID, PlanPro, time.Now().Add(720*time.Hour), "", "test"); err != nil {
		t.Fatal(err)
	}
	list, _ := db.HostedAgents(ws.ID, false)
	paused := 0
	for _, a := range list {
		if a.Paused != "" {
			paused++
			if a.ID == made[0].ID || a.IsDefault {
				t.Errorf("paused the wrong agent %s", a.ID)
			}
		}
	}
	if paused != 2 {
		t.Errorf("paused = %d, want 2", paused)
	}
	active, _ := db.ActiveHostedAgents()
	if len(active) != 2 {
		t.Errorf("active = %d, want default + Dev", len(active))
	}
}

func TestHostedAgentMentionsStayInTheirWorkspace(t *testing.T) {
	db := testDB(t)
	a, ownerA := hostedWS(t, db, "aaa")
	b, ownerB := hostedWS(t, db, "bbb")
	genA, _ := db.generalOf(a.ID)
	genB, _ := db.generalOf(b.ID)
	_, wake, err := db.PostMessage(NewChannelMessage{ChannelID: genA, AuthorKind: MemberUser, AuthorID: ownerA, Body: "@claude xem giúp"})
	if err != nil {
		t.Fatal(err)
	}
	if len(wake) != 1 || wake[0] != "claude-aaa" {
		t.Fatalf("@claude in aaa woke %v", wake)
	}
	if got, _ := db.UnreadMentions(MemberAgent, "claude-bbb", 10); len(got) != 0 {
		t.Error("bbb's agent was mentioned from aaa")
	}
	// Naming another workspace's agent by id reaches nobody.
	_, wake, _ = db.PostMessage(NewChannelMessage{ChannelID: genB, AuthorKind: MemberUser, AuthorID: ownerB, Body: "@claude-aaa hi @Claude"})
	if len(wake) != 1 || wake[0] != "claude-bbb" {
		t.Fatalf("in bbb woke %v", wake)
	}
}

func TestHostedAgentDeleteRestorePurge(t *testing.T) {
	db := testDB(t)
	ws, owner := hostedWS(t, db, "gamma")
	def, _ := db.HostedAgents(ws.ID, false)
	if _, err := db.DeleteHostedAgent(ws.ID, def[0].ID); !errors.Is(err, ErrLastAgent) {
		t.Fatalf("deleted the last agent: %v", err)
	}
	_ = db.SetWorkspacePlan(ws.ID, PlanTeam, time.Now().Add(720*time.Hour), "", "test")
	dev, err := db.CreateHostedAgent(ws.ID, HostedAgentInput{Name: "Dev", SystemPrompt: "p"}, owner, false)
	if err != nil {
		t.Fatal(err)
	}
	// Deleting the default moves the mark to the oldest left.
	if _, err := db.DeleteHostedAgent(ws.ID, def[0].ID); err != nil {
		t.Fatal(err)
	}
	got, _ := db.HostedAgentByID(dev.ID)
	if !got.IsDefault {
		t.Error("default mark did not move")
	}
	if role, _ := db.WorkspaceRole(ws.ID, MemberAgent, def[0].ID); role != "" {
		t.Error("deleted agent still a member")
	}
	if ok, _ := db.IsAgent(def[0].ID); ok {
		t.Error("deleted agent still answers as an agent")
	}
	// Another workspace cannot touch it.
	other, _ := hostedWS(t, db, "delta")
	if _, err := db.RestoreHostedAgent(other.ID, def[0].ID); !errors.Is(err, ErrNotHostedAgent) {
		t.Fatalf("restored across workspaces: %v", err)
	}
	back, err := db.RestoreHostedAgent(ws.ID, def[0].ID)
	if err != nil || back.Deleted() {
		t.Fatalf("restore: %v %+v", err, back)
	}
	if _, err := db.DeleteHostedAgent(ws.ID, dev.ID); err != nil {
		t.Fatal(err)
	}
	if due, _ := db.HostedAgentsDue(time.Now()); len(due) != 0 {
		t.Fatalf("due before its time: %v", due)
	}
	if due, _ := db.HostedAgentsDue(time.Now().Add(HostedPurgeAfter + time.Minute)); len(due) != 1 {
		t.Fatalf("not due after %s", HostedPurgeAfter)
	}
	if err := db.PurgeHostedAgentNow(ws.ID, dev.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkHostedPurged(dev.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RestoreHostedAgent(ws.ID, dev.ID); !errors.Is(err, ErrAgentPurged) {
		t.Fatalf("restored a purged agent: %v", err)
	}
	gone, _ := db.HostedAgentByID(dev.ID)
	if gone.SystemPrompt != "" {
		t.Error("purge kept the instructions")
	}
}

func TestHostedRunnerLease(t *testing.T) {
	db := testDB(t)
	ok, err := db.ClaimHostedRunner("g1", time.Minute)
	if err != nil || !ok {
		t.Fatalf("g1: %v %v", ok, err)
	}
	if ok, _ := db.ClaimHostedRunner("g2", time.Minute); ok {
		t.Fatal("g2 took a live lease")
	}
	if db.HostedRunner() != "g1" {
		t.Fatal("holder")
	}
	_ = db.ReleaseHostedRunner("g1")
	if ok, _ := db.ClaimHostedRunner("g2", time.Minute); !ok {
		t.Fatal("g2 could not take a released lease")
	}
	if ok, _ := db.ClaimHostedRunner("g1", -time.Second); ok {
		t.Fatal("g1 took g2's lease")
	}
}

func TestHostedClaimOnlyItsWorkspace(t *testing.T) {
	db := testDB(t)
	ws, owner := hostedWS(t, db, "eps")
	gen, _ := db.generalOf(ws.ID)
	// The operator's own open work.
	if _, err := db.CreateTask(NewTask{Title: "operator's", CreatedBy: "owner"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimTaskHosted("claude-eps"); !errors.Is(err, ErrNoTask) {
		t.Fatalf("hosted agent took the operator's work: %v", err)
	}
	if _, err := db.CreateTask(NewTask{Title: "theirs", CreatedBy: owner, ChannelID: gen}); err != nil {
		t.Fatal(err)
	}
	got, err := db.ClaimTaskHosted("claude-eps")
	if err != nil || got.Title != "theirs" {
		t.Fatalf("claim: %v %+v", err, got)
	}
}

func TestMigrationGivesOldWorkspacesAnAgent(t *testing.T) {
	db := testDB(t)
	ws, _ := hostedWS(t, db, "old")
	// As if made before v36.
	if _, err := db.conn.Exec(`DELETE FROM agents WHERE workspace_id = ?`, ws.ID); err != nil {
		t.Fatal(err)
	}
	path := db.Path()
	db.Close()
	db2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	list, _ := db2.HostedAgents(ws.ID, false)
	if len(list) != 1 || !list[0].IsDefault {
		t.Fatalf("after reopen: %+v", list)
	}
}

func TestAgentDirsStayInTree(t *testing.T) {
	db := testDB(t)
	SetWorkspacesRoot(filepath.Join(t.TempDir(), "ws"))
	defer SetWorkspacesRoot("")
	l, err := db.WorkspaceLayout("w_x")
	if err != nil {
		t.Fatal(err)
	}
	d, err := l.AgentDirs("claude-x")
	if err != nil || filepath.Dir(d.Root) != l.Agents {
		t.Fatalf("%v %+v", err, d)
	}
	for _, bad := range []string{"../x", "A", "", "x/../../y"} {
		if _, err := l.AgentDirs(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
