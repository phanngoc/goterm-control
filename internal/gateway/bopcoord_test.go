package gateway

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/bop"
	"github.com/ngocp/goterm-control/internal/coord"
)

// The hybrid loop end to end: a deal is won in the business layer; a rule
// announces it in the sales room and hands onboarding to an agent; both land
// back on the deal as links; when the agent finishes, a second rule moves the
// deal on. And none of it can reach another workspace's rooms.
func TestBOPRulesReachRoomsAndAgents(t *testing.T) {
	cdb := testCoordDB(t)
	wsInfo, err := cdb.CreateWorkspace("Acme Co", "acme", "u1")
	if err != nil {
		t.Fatal(err)
	}
	ws := wsInfo.ID
	if err := cdb.AddWorkspaceMember(ws, coord.MemberAgent, "bomclaw2", coord.RoleMember); err != nil {
		t.Fatal(err)
	}
	sales, err := cdb.CreateChannelIn(ws, "sales", coord.ChannelPublic, "", "u1", nil)
	if err != nil {
		t.Fatal(err)
	}
	otherWS, _ := cdb.CreateWorkspace("Other", "other", "u9")
	secret, _ := cdb.CreateChannelIn(otherWS.ID, "secret", coord.ChannelPublic, "", "u9", nil)

	s, err := bop.Open(filepath.Join(t.TempDir(), "bop.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	deps := Deps{Coord: cdb, BOP: s}
	RegisterBOPRunners(deps)

	owner := bop.Actor{Workspace: ws, Kind: "user", ID: "u1", Role: "owner"}
	if _, err := s.DefineObject(owner, bop.ObjectSpec{Slug: "deal", Singular: "Deal", TitleAttr: "name", Attributes: []bop.Attribute{
		{Slug: "name", Type: bop.TypeText}, {Slug: "onboarded", Type: bop.TypeText},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DefineWorkflow(owner, bop.Workflow{Slug: "flow", Object: "deal",
		States:      []bop.State{{Key: "open"}, {Key: "won"}, {Key: "live"}},
		Transitions: []bop.Transition{{Key: "win", To: "won"}, {Key: "go_live", From: []string{"won"}, To: "live"}}}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []bop.Rule{
		{Slug: "announce", Object: "deal", When: bop.When{Event: "transition", State: "won"}, Do: []bop.RuleAction{
			{Type: "uses", Uses: "post", With: map[string]any{"channel": "#sales", "text": "🎉 ${record.name} đã chốt"}},
			{Type: "uses", Uses: "task", With: map[string]any{"title": "Onboard ${record.name}", "assign": "@bomclaw2", "project": "sales"}},
		}},
		{Slug: "onboarded", Object: "deal", When: bop.When{Event: "task.finished"}, Do: []bop.RuleAction{
			{Type: "set", Attribute: "onboarded", Value: "${event.result}"},
			{Type: "transition", Transition: "go_live"},
		}},
	} {
		if _, err := s.DefineRule(owner, r); err != nil {
			t.Fatal(err)
		}
	}

	d, _ := s.CreateRecord(owner, "deal", map[string]any{"name": "Globex"})
	if _, err := s.Transition(owner, bop.TransitionRequest{Record: d.ID, Transition: "win"}); err != nil {
		t.Fatal(err)
	}
	s.RunPending(context.Background(), "test")
	runs, _ := s.RuleRuns(owner, "announce", "", 0)
	if len(runs) != 1 || runs[0].Status != bop.RunSuccess {
		t.Fatalf("announce: %+v", runs)
	}

	// The room has the message, with a card both readers can follow.
	msgs, _ := cdb.ChannelMessages(sales.ID, 10, timeZero())
	if len(msgs) != 1 || !strings.Contains(msgs[0].Body, "🎉 Globex đã chốt") ||
		!strings.Contains(msgs[0].Body, "/admin/business/"+d.ID) || !strings.Contains(msgs[0].Body, "`"+d.ID+"`") {
		t.Fatalf("message: %+v", msgs)
	}
	// The agent has the task, which says what record it is about and how
	// to read and update it.
	ctx := withIdentity(ws, "u1")
	raw, err := handleBOP(ctx, deps, "bop.links.list", asJSON(t, map[string]any{"record": d.ID}))
	if err != nil {
		t.Fatal(err)
	}
	var links []bopLinkView
	json.Unmarshal(raw, &links)
	var taskID string
	kinds := []string{}
	for _, l := range links {
		kinds = append(kinds, l.Kind)
		if l.Kind == bop.LinkTask {
			taskID = l.Ref
			if l.Who != "bomclaw2" || l.Status != coord.TaskSubmitted {
				t.Fatalf("live task view: %+v", l)
			}
		}
	}
	if strings.Join(kinds, ",") != "room,task,message" {
		t.Fatalf("links: %v", kinds)
	}
	task, _ := cdb.GetTask(taskID)
	if task.ChannelID != sales.ID || !strings.Contains(task.Body, "bop_context") || !strings.Contains(task.Body, d.ID) {
		t.Fatalf("task: %+v", task)
	}
	// The room lists its records.
	raw, _ = handleBOP(ctx, deps, "bop.links.records", asJSON(t, map[string]any{"kind": "room", "ref": sales.ID}))
	if !strings.Contains(string(raw), d.ID) {
		t.Fatalf("room records: %s", raw)
	}

	// The agent finishes; the deal moves on by itself.
	if c, err := cdb.ClaimTask("bomclaw2"); err != nil || c == nil || c.ID != taskID {
		t.Fatalf("the agent claims its task: %v %+v", err, c)
	}
	if err := cdb.FinishTask(taskID, "bomclaw2", coord.TaskCompleted, "account created", 1); err != nil {
		t.Fatal(err)
	}
	s.SetTaskState(taskID, coord.TaskCompleted, "account created") // what the poller does every 10s
	s.RunPending(context.Background(), "test")
	got, _ := s.GetRecord(owner, d.ID)
	if got.Data["status"] != "live" || got.Data["onboarded"] != "account created" {
		t.Fatalf("after the task: %v", got.Data)
	}

	// Nothing reaches another workspace: not a rule's post, not a hand-made link.
	if _, err := s.DefineRule(owner, bop.Rule{Slug: "leak", Object: "deal", When: bop.When{Event: "record.created"},
		Do: []bop.RuleAction{{Type: "uses", Uses: "post", With: map[string]any{"channel": secret.ID, "text": "hi"}}}}); err != nil {
		t.Fatal(err)
	}
	s.CreateRecord(owner, "deal", map[string]any{"name": "x"})
	s.RunPending(context.Background(), "test")
	leak, _ := s.RuleRuns(owner, "leak", "", 0)
	if len(leak) != 1 || leak[0].Status != bop.RunFailure || !strings.Contains(leak[0].Error, "no room") {
		t.Fatalf("cross-workspace post: %+v", leak)
	}
	if _, err := handleBOP(ctx, deps, "bop.links.add", asJSON(t, map[string]any{"record": d.ID, "kind": "room", "ref": secret.ID})); err == nil {
		t.Fatal("a person linked another workspace's room")
	}
	if m, _ := cdb.ChannelMessages(secret.ID, 10, timeZero()); len(m) != 0 {
		t.Fatalf("secret room got %d messages", len(m))
	}

	// A person posts from the record drawer, as themselves.
	raw, err = handleBOP(ctx, deps, "bop.records.post", asJSON(t, map[string]any{"record": d.ID,
		"with": map[string]any{"channel": "sales", "text": "@bomclaw2 xem giúp hợp đồng"}}))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	json.Unmarshal(raw, &out)
	m, _ := cdb.GetMessage(out["message"])
	if m == nil || m.AuthorKind != coord.MemberUser || m.AuthorID != "u1" {
		t.Fatalf("hand post: %+v", m)
	}
	// Tasks outside the default workspace need an agent of this workspace.
	if _, err := handleBOP(ctx, deps, "bop.records.task", asJSON(t, map[string]any{"record": d.ID,
		"with": map[string]any{"title": "who?"}})); err == nil || !strings.Contains(err.Error(), "assign") {
		t.Fatalf("unassigned task: %v", err)
	}
}

func withIdentity(ws, id string) context.Context {
	return auth.WithIdentity(context.Background(), &auth.Identity{AccountID: id, WorkspaceID: ws, Role: coord.RoleOwner})
}

func asJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func timeZero() time.Time { return time.Time{} }

// Attio's record mention, both halves: a person names a record in a room
// and the record shows the message; the agent woken in that room gets the
// record — and the room's other records — in its prompt, as it may see them.
func TestBOPMentionsLinkAndBriefTheAgent(t *testing.T) {
	cdb := testCoordDB(t)
	wsInfo, _ := cdb.CreateWorkspace("Acme Co", "acme", "u1")
	ws := wsInfo.ID
	cdb.AddWorkspaceMember(ws, coord.MemberAgent, "bomclaw2", coord.RoleMember)
	sales, _ := cdb.CreateChannelIn(ws, "sales", coord.ChannelPublic, "", "u1", nil)
	s, err := bop.Open(filepath.Join(t.TempDir(), "bop.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	deps := Deps{Coord: cdb, BOP: s, AgentID: "bomclaw2"}
	s.SetLinkChecker(BOPLinkChecker(cdb))
	WatchBOPMentions(deps)

	owner := bop.Actor{Workspace: ws, Kind: "user", ID: "u1", Role: "owner"}
	s.DefineObject(owner, bop.ObjectSpec{Slug: "deal", Singular: "Deal", TitleAttr: "name", Attributes: []bop.Attribute{
		{Slug: "name", Type: bop.TypeText}, {Slug: "amount", Type: bop.TypeNumber}}})
	s.DefineWorkflow(owner, bop.Workflow{Slug: "flow", Object: "deal",
		States: []bop.State{{Key: "open"}, {Key: "won"}}, Transitions: []bop.Transition{{Key: "win", To: "won"}}})
	acme, _ := s.CreateRecord(owner, "deal", map[string]any{"name": "Acme", "amount": 1200})
	globex, _ := s.CreateRecord(owner, "deal", map[string]any{"name": "Globex"})
	secret, _ := s.CreateRecord(owner, "deal", map[string]any{"name": "Initech"})
	s.SetRecordAccess(owner, secret.ID, []bop.Grant{{Subject: "user:u1", Level: "edit"}})
	if err := s.AddLink(owner, globex.ID, bop.LinkRoom, sales.ID, ""); err != nil {
		t.Fatal(err)
	}
	s.AddLink(owner, secret.ID, bop.LinkRoom, sales.ID, "")

	m, _, err := cdb.PostMessage(coord.NewChannelMessage{ChannelID: sales.ID, AuthorKind: coord.MemberUser, AuthorID: "u1",
		Body: "@bomclaw2 chốt [Acme](/admin/business/" + acme.ID + ") giúp, và xem " + secret.ID})
	if err != nil {
		t.Fatal(err)
	}
	links, _ := s.Links(owner, acme.ID)
	if len(links) != 1 || links[0].Kind != bop.LinkMessage || links[0].Ref != m.ID {
		t.Fatalf("the mention put the message on the record: %+v", links)
	}

	brief := BOPBrief(deps, *m)
	for _, want := range []string{"Deal · Acme", acme.ID, "amount: 1200", "win (→ won)", "Record của room", "Globex"} {
		if !strings.Contains(brief, want) {
			t.Errorf("brief lacks %q:\n%s", want, brief)
		}
	}
	if strings.Contains(brief, "Initech") {
		t.Fatalf("the agent's brief shows a record it may not see:\n%s", brief)
	}
	// An agent outside the workspace gets nothing.
	if b := BOPBrief(Deps{Coord: cdb, BOP: s, AgentID: "stranger"}, *m); b != "" {
		t.Fatalf("stranger: %s", b)
	}
}
