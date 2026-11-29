package bop

import (
	"context"
	"errors"
	"testing"
)

var (
	alice = Actor{Workspace: "ws1", Kind: "user", ID: "alice", Role: "member"}
	bob   = Actor{Workspace: "ws1", Kind: "user", ID: "bob", Role: "member"}
	boss  = Actor{Workspace: "ws1", Kind: "user", ID: "boss", Role: "admin"}
)

// hr: expense claims a member sees only when they filed them or approve them.
func hr(t *testing.T) *Store {
	s := open(t)
	mustObject(t, s, ObjectSpec{Slug: "team", TitleAttr: "name", Attributes: []Attribute{{Slug: "name", Type: TypeText}}})
	mustObject(t, s, ObjectSpec{Slug: "claim", TitleAttr: "title",
		Access: &Access{Read: PolicyOwn, Write: PolicyOwn, Delete: PolicyAdmins, OwnerAttrs: []string{"approver"}},
		Attributes: []Attribute{
			{Slug: "title", Type: TypeText}, {Slug: "amount", Type: TypeCurrency},
			{Slug: "approver", Type: TypeUser},
			{Slug: "team", Type: TypeRecord, Config: AttrConfig{Target: "team", Inverse: "claims"}},
		}})
	return s
}

func titlesOf(rs []Record) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Title)
	}
	return out
}

func TestOwnPolicy(t *testing.T) {
	s := hr(t)
	team, _ := s.CreateRecord(alice, "team", map[string]any{"name": "Ops"})
	a1, err := s.CreateRecord(alice, "claim", map[string]any{"title": "Taxi", "amount": 20, "team": team.ID})
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := s.CreateRecord(bob, "claim", map[string]any{"title": "Hotel", "amount": 300, "approver": "alice", "team": team.ID})
	b2, _ := s.CreateRecord(bob, "claim", map[string]any{"title": "Dinner", "amount": 80, "team": team.ID})

	// Alice: her own claim + the one naming her as approver.
	res, _ := s.Query(alice, Query{Object: "claim", Sort: []SortKey{{Attr: "title"}}})
	if got := titlesOf(res.Records); res.Total != 2 || got[0] != "Hotel" || got[1] != "Taxi" {
		t.Fatalf("alice sees %v (total %d)", got, res.Total)
	}
	if _, err := s.GetRecord(alice, b2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("alice read bob's dinner: %v", err)
	}
	if _, err := s.UpdateRecord(alice, b2.ID, map[string]any{"amount": 1}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("alice wrote bob's dinner: %v", err)
	}
	// As approver she may edit; nobody but admins delete.
	if _, err := s.UpdateRecord(alice, b1.ID, map[string]any{"amount": 250}); err != nil {
		t.Fatalf("approver edit: %v", err)
	}
	if err := s.DeleteRecord(bob, b2.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member deleted: %v", err)
	}
	// Every read path agrees: aggregate, search, backlinks, team context, events.
	agg, _ := s.Aggregate(alice, Query{Object: "claim"}, "", []Metric{{Op: "sum", Attr: "amount"}})
	if agg[0].Values["sum:amount"] != 270 {
		t.Fatalf("alice's sum: %+v", agg)
	}
	if hits, _ := s.Search(alice, "dinner", "", 0); len(hits) != 0 {
		t.Fatalf("search leaked: %+v", hits)
	}
	bl, _ := s.Backlinks(alice, team.ID)
	if len(bl) != 2 {
		t.Fatalf("backlinks of team for alice: %+v", bl)
	}
	ctx, _ := s.Context(alice, team.ID)
	if len(ctx.Related) != 1 || len(ctx.Related[0].Records) != 2 {
		t.Fatalf("team context for alice: %+v", ctx.Related)
	}
	if ev, _ := s.Events(alice, b2.ID, 0); len(ev) != 0 {
		t.Fatalf("events leaked: %+v", ev)
	}
	// A relation path cannot be used to probe hidden records.
	if r, _ := s.Query(alice, Query{Object: "team", Filter: &Filter{Attr: "claims.title", Op: "eq", Value: "Dinner"}}); r.Total != 0 {
		t.Fatalf("path probe matched: %+v", r)
	}
	// Linking to a record you cannot see is refused as if it did not exist.
	mustObject(t, s, ObjectSpec{Slug: "note_ref", Attributes: []Attribute{{Slug: "claim", Type: TypeRecord, Config: AttrConfig{Target: "claim"}}}})
	if _, err := s.CreateRecord(alice, "note_ref", map[string]any{"claim": b2.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("link to hidden: %v", err)
	}
	// Admins see everything.
	if res, _ := s.Query(boss, Query{Object: "claim"}); res.Total != 3 {
		t.Fatalf("admin sees %d", res.Total)
	}
	_ = a1
}

func TestRestrictionsOverridePolicy(t *testing.T) {
	s := hr(t)
	team, _ := s.CreateRecord(alice, "team", map[string]any{"name": "Secret project"})
	// team is open to all — until restricted.
	if _, err := s.GetRecord(bob, team.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetRecordAccess(bob, team.ID, []Grant{{Subject: "user:bob", Level: "edit"}}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-creator restricted: %v", err)
	}
	if _, err := s.SetRecordAccess(alice, team.ID, []Grant{{Subject: "user:carol", Level: "view"}}); err != nil {
		t.Fatal(err)
	}
	carol := Actor{Workspace: "ws1", Kind: "user", ID: "carol", Role: "member"}
	if _, err := s.GetRecord(bob, team.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob still sees restricted team: %v", err)
	}
	if _, err := s.GetRecord(carol, team.ID); err != nil {
		t.Fatalf("carol (view) cannot see: %v", err)
	}
	if _, err := s.UpdateRecord(carol, team.ID, map[string]any{"name": "x"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("view grant edited: %v", err)
	}
	if _, err := s.UpdateRecord(alice, team.ID, map[string]any{"name": "Secret project 2"}); err != nil {
		t.Fatalf("creator lost edit: %v", err)
	}
	// Role grants work; lifting restrictions returns to the policy.
	s.SetRecordAccess(alice, team.ID, []Grant{{Subject: "role:member", Level: "edit"}})
	if _, err := s.UpdateRecord(bob, team.ID, map[string]any{"name": "Open again"}); err != nil {
		t.Fatalf("role grant: %v", err)
	}
	s.SetRecordAccess(boss, team.ID, nil)
	if g, _ := s.RecordAccess(bob, team.ID); len(g) != 0 {
		t.Fatalf("grants after lift: %v", g)
	}
	if _, err := s.SetRecordAccess(alice, team.ID, []Grant{{Subject: "root", Level: "edit"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad subject: %v", err)
	}
}

func TestNotesFollowRecordsAndPageRestrictions(t *testing.T) {
	s := hr(t)
	b2, _ := s.CreateRecord(bob, "claim", map[string]any{"title": "Dinner"})
	n, err := s.CreateNote(bob, NoteInput{Record: b2.ID, Title: "Receipt", Body: "lost it"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Note(alice, n.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("note on hidden record: %v", err)
	}
	if _, err := s.CreateNote(alice, NoteInput{Record: b2.ID, Title: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("note on hidden record created: %v", err)
	}
	if hits, _ := s.Search(alice, "receipt", "", 0); len(hits) != 0 {
		t.Fatalf("note search leaked: %+v", hits)
	}
	// Confluence: a restricted page and its children.
	root, _ := s.CreateNote(alice, NoteInput{Title: "Salaries"})
	s.SetNoteAccess(alice, root.ID, []Grant{{Subject: "user:bob", Level: "view"}})
	child, err := s.CreateNote(alice, NoteInput{Title: "2027 bands", Parent: root.ID})
	if err != nil {
		t.Fatal(err)
	}
	carol := Actor{Workspace: "ws1", Kind: "user", ID: "carol", Role: "member"}
	if _, err := s.Note(carol, child.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("child did not inherit restriction: %v", err)
	}
	if pages, _ := s.Notes(carol, "", ""); len(pages) != 0 {
		t.Fatalf("carol lists restricted pages: %+v", pages)
	}
	if _, err := s.Note(bob, child.ID); err != nil {
		t.Fatalf("bob (view) lost the child: %v", err)
	}
	if _, err := s.UpdateNote(bob, child.ID, NoteInput{Body: "edit"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("view grant edited a page: %v", err)
	}
}

func TestPolicyValidationAndRuns(t *testing.T) {
	s := hr(t)
	bad := []Access{{Read: "friends"}, {Create: PolicyOwn}, {OwnerAttrs: []string{"title"}}}
	for _, ac := range bad {
		ac := ac
		if _, err := s.DefineObject(sys, ObjectSpec{Slug: "claim", Access: &ac}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v accepted: %v", ac, err)
		}
	}
	mustObject(t, s, ObjectSpec{Slug: "memo", Access: &Access{Create: PolicyAdmins}, Attributes: []Attribute{{Slug: "t", Type: TypeText}}})
	if _, err := s.CreateRecord(alice, "memo", nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member created admins-only: %v", err)
	}
	// Runs follow their record.
	s.DefineWorkflow(sys, Workflow{Slug: "cf", Object: "claim", States: []State{{Key: "new"}, {Key: "paid"}},
		Transitions: []Transition{{Key: "pay", To: "paid"}}})
	s.DefinePipeline(sys, Pipeline{Slug: "notify", Object: "claim", On: []Trigger{{Transition: "pay"}},
		Jobs: map[string]Job{"x": {Uses: "fake_deploy", With: map[string]any{"project": "p"}}}})
	b, _ := s.CreateRecord(bob, "claim", map[string]any{"title": "Dinner"})
	if av, _ := s.AvailableTransitions(boss, b.ID); len(av) != 1 {
		t.Fatalf("admin transitions: %+v", av)
	}
	s.Transition(bob, TransitionRequest{Record: b.ID, Transition: "pay"})
	s.RunPending(context.Background(), "t")
	if runs, _ := s.Runs(alice, "", 0); len(runs) != 0 {
		t.Fatalf("alice sees bob's runs: %+v", runs)
	}
	if runs, _ := s.Runs(bob, "", 0); len(runs) != 1 {
		t.Fatalf("bob's runs: %+v", runs)
	}
}
