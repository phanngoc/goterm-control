package bop

import (
	"errors"
	"testing"
)

var admin = Actor{Workspace: "ws1", Kind: "user", ID: "boss", Role: "admin"}
var bot = Actor{Workspace: "ws1", Kind: "agent", ID: "bomclaw", Role: "member"}

func supportDesk(t *testing.T) *Store {
	s := open(t)
	mustObject(t, s, ObjectSpec{Slug: "ticket", TitleAttr: "subject", Attributes: []Attribute{
		{Slug: "subject", Type: TypeText, Required: true},
		{Slug: "assignee", Type: TypeUser},
		{Slug: "resolution", Type: TypeLongText},
		{Slug: "resolved_on", Type: TypeDate},
	}})
	mustObject(t, s, ObjectSpec{Slug: "survey", Attributes: []Attribute{
		{Slug: "ticket", Type: TypeRecord, Config: AttrConfig{Target: "ticket"}},
	}})
	_, err := s.DefineWorkflow(sys, Workflow{
		Slug: "support", Object: "ticket",
		States: []State{
			{Key: "open", Category: CategoryTodo},
			{Key: "in_progress", Category: CategoryInProgress},
			{Key: "resolved", Category: CategoryDone, OnEnter: []Action{{Type: "set", Attribute: "resolved_on", Value: "$today"}}},
			{Key: "closed", Category: CategoryDone},
		},
		Transitions: []Transition{
			{Key: "start", From: []string{"open"}, To: "in_progress",
				Actions: []Action{{Type: "set", Attribute: "assignee", Value: "$actor"}}},
			{Key: "resolve", From: []string{"in_progress"}, To: "resolved", Fields: []string{"resolution"},
				Guards:  Guards{Required: []string{"resolution"}},
				Actions: []Action{{Type: "create", Object: "survey", Values: map[string]any{"ticket": "$record"}}}},
			{Key: "reopen", From: []string{"resolved", "closed"}, To: "open",
				Actions: []Action{{Type: "clear", Attribute: "resolved_on"}}},
			{Key: "close", To: "closed", Guards: Guards{Roles: []string{"admin", "owner"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestWorkflowLifecycle(t *testing.T) {
	s := supportDesk(t)
	tk := rec(t, s, "ticket", map[string]any{"subject": "Login broken"})
	if tk.Data["status"] != "open" {
		t.Fatalf("initial status = %v", tk.Data["status"])
	}
	r, err := s.Transition(member, TransitionRequest{Record: tk.ID, Transition: "start"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Data["status"] != "in_progress" || r.Data["assignee"] != "u1" {
		t.Fatalf("after start: %v", r.Data)
	}
	// Guard: resolution required.
	if _, err := s.Transition(member, TransitionRequest{Record: tk.ID, Transition: "resolve"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("resolve without resolution: %v", err)
	}
	r, err = s.Transition(bot, TransitionRequest{Record: tk.ID, Transition: "resolve",
		Input: map[string]any{"resolution": "Reset the cache"}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Data["status"] != "resolved" || r.Data["resolved_on"] == nil {
		t.Fatalf("after resolve: %v", r.Data)
	}
	// The create action made a survey linked to the ticket.
	bl, _ := s.Backlinks(member, tk.ID)
	if len(bl) != 1 || bl[0].Object != "survey" {
		t.Fatalf("survey not created: %+v", bl)
	}
	ev, _ := s.Events(member, tk.ID, 1)
	if ev[0].Kind != "transition" || ev[0].Actor != "agent:bomclaw" {
		t.Fatalf("last event %+v", ev[0])
	}
	r, _ = s.Transition(member, TransitionRequest{Record: tk.ID, Transition: "reopen"})
	if r.Data["status"] != "open" || r.Data["resolved_on"] != nil {
		t.Fatalf("after reopen: %v", r.Data)
	}
}

func TestStatusOnlyThroughTransitions(t *testing.T) {
	s := supportDesk(t)
	tk := rec(t, s, "ticket", map[string]any{"subject": "x"})
	if _, err := s.UpdateRecord(member, tk.ID, map[string]any{"status": "closed"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("direct status write: %v", err)
	}
	// Echoing the unchanged status in a patch is harmless (forms send it back).
	if _, err := s.UpdateRecord(member, tk.ID, map[string]any{"status": "open", "subject": "y"}); err != nil {
		t.Fatalf("unchanged status in patch: %v", err)
	}
	if _, err := s.CreateRecord(member, "ticket", map[string]any{"subject": "z", "status": "resolved"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("create in non-initial state: %v", err)
	}
	if _, err := s.Transition(member, TransitionRequest{Record: tk.ID, Transition: "reopen"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("reopen from open: %v", err)
	}
	if _, err := s.Transition(member, TransitionRequest{Record: tk.ID, Transition: "start",
		Input: map[string]any{"resolution": "sneaky"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("field not on the transition screen: %v", err)
	}
}

func TestRoleGuardsAndAvailable(t *testing.T) {
	s := supportDesk(t)
	tk := rec(t, s, "ticket", map[string]any{"subject": "x"})
	if _, err := s.Transition(member, TransitionRequest{Record: tk.ID, Transition: "close"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member closing: %v", err)
	}
	av, _ := s.AvailableTransitions(member, tk.ID)
	if len(av) != 1 || av[0].Key != "start" {
		t.Fatalf("member can: %+v", av)
	}
	av, _ = s.AvailableTransitions(admin, tk.ID)
	if len(av) != 2 {
		t.Fatalf("admin can: %+v", av)
	}
	if _, err := s.Transition(admin, TransitionRequest{Record: tk.ID, Transition: "close"}); err != nil {
		t.Fatal(err)
	}
	// Global transition never offered onto the state it is already in.
	av, _ = s.AvailableTransitions(admin, tk.ID)
	for _, x := range av {
		if x.Key == "close" {
			t.Fatal("close offered from closed")
		}
	}
}

func TestWorkflowRedefinition(t *testing.T) {
	s := supportDesk(t)
	tk := rec(t, s, "ticket", map[string]any{"subject": "x"})
	s.Transition(member, TransitionRequest{Record: tk.ID, Transition: "start"})
	w, _ := s.Workflow(member, "support")
	w.States = w.States[:1] // drop in_progress, where tk is
	w.Transitions = nil
	if _, err := s.DefineWorkflow(sys, *w); !errors.Is(err, ErrConflict) {
		t.Fatalf("stranding a record: %v", err)
	}
	if err := s.DeleteAttribute(sys, "ticket", "status"); !errors.Is(err, ErrConflict) {
		t.Fatalf("deleting workflow-owned attribute: %v", err)
	}
	if err := s.DeleteWorkflow(sys, "support"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateRecord(member, tk.ID, map[string]any{"status": "closed"}); err != nil {
		t.Fatalf("status free after workflow deleted: %v", err)
	}
}

func TestBadWorkflowsRejected(t *testing.T) {
	s := supportDesk(t)
	bad := []Workflow{
		{Slug: "w1", Object: "survey", States: nil},
		{Slug: "w2", Object: "survey", States: []State{{Key: "a"}}, Transitions: []Transition{{Key: "go", To: "b"}}},
		{Slug: "w3", Object: "survey", States: []State{{Key: "a", Category: "weird"}}},
		{Slug: "w4", Object: "survey", States: []State{{Key: "a"}}, Transitions: []Transition{{Key: "go", To: "a",
			Actions: []Action{{Type: "set", Attribute: "nope"}}}}},
		{Slug: "w5", Object: "ticket", Attribute: "subject", States: []State{{Key: "a"}}},
	}
	for _, w := range bad {
		if _, err := s.DefineWorkflow(sys, w); err == nil {
			t.Errorf("%s accepted", w.Slug)
		}
	}
	if _, err := s.DefineWorkflow(member, Workflow{Slug: "w6", Object: "survey", States: []State{{Key: "a"}}}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member defined workflow: %v", err)
	}
}

func TestTransitionHook(t *testing.T) {
	s := supportDesk(t)
	s.RegisterHooks("ticket", &Hooks{Transition: func(a Actor, r map[string]any, from, to string) error {
		if to == "in_progress" && a.Kind == "agent" {
			return errors.New("agents do not pick up tickets")
		}
		return nil
	}})
	tk := rec(t, s, "ticket", map[string]any{"subject": "x"})
	if _, err := s.Transition(bot, TransitionRequest{Record: tk.ID, Transition: "start"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("hook: %v", err)
	}
	r, _ := s.GetRecord(member, tk.ID)
	if r.Data["status"] != "open" || r.Data["assignee"] != nil {
		t.Fatalf("refused transition left changes: %v", r.Data)
	}
}
