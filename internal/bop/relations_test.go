package bop

import (
	"errors"
	"reflect"
	"testing"
)

// crm: company ←people / company→ person, plus a one-to-one "account
// manager" and a symmetric "related" link between companies.
func crm(t *testing.T) *Store {
	s := open(t)
	mustObject(t, s, ObjectSpec{Slug: "company", TitleAttr: "name", Attributes: []Attribute{
		{Slug: "name", Type: TypeText, Required: true},
	}})
	mustObject(t, s, ObjectSpec{Slug: "person", Plural: "People", TitleAttr: "name", Attributes: []Attribute{
		{Slug: "name", Type: TypeText, Required: true},
		{Slug: "company", Type: TypeRecord, Config: AttrConfig{Target: "company", Inverse: "people"}},
	}})
	if _, err := s.DefineAttribute(sys, "company", Attribute{Slug: "related", Type: TypeRecord, Multi: true,
		Config: AttrConfig{Target: "company", Inverse: "related"}}); err != nil {
		t.Fatal(err)
	}
	return s
}

func rec(t *testing.T, s *Store, object string, v map[string]any) *Record {
	t.Helper()
	r, err := s.CreateRecord(member, object, v)
	if err != nil {
		t.Fatalf("create %s: %v", object, err)
	}
	return r
}

func data(t *testing.T, s *Store, id, attr string) any {
	t.Helper()
	r, err := s.GetRecord(member, id)
	if err != nil {
		t.Fatal(err)
	}
	return r.Data[attr]
}

func TestInverseIsCreated(t *testing.T) {
	s := crm(t)
	o, _ := s.Object(member, "company")
	inv := o.Attr("people")
	if inv == nil || inv.Type != TypeRecord || !inv.Multi || inv.Config.Target != "person" || inv.Config.Inverse != "company" {
		t.Fatalf("inverse attribute: %+v", inv)
	}
}

func TestLinkMoveAndUnlink(t *testing.T) {
	s := crm(t)
	acme := rec(t, s, "company", map[string]any{"name": "Acme"})
	beta := rec(t, s, "company", map[string]any{"name": "Beta"})
	ann := rec(t, s, "person", map[string]any{"name": "Ann", "company": acme.ID})
	bob := rec(t, s, "person", map[string]any{"name": "Bob", "company": acme.ID})

	if got := data(t, s, acme.ID, "people"); !reflect.DeepEqual(got, []any{ann.ID, bob.ID}) {
		t.Fatalf("acme.people = %v", got)
	}
	// Move Ann to Beta: she leaves Acme's list and joins Beta's.
	if _, err := s.UpdateRecord(member, ann.ID, map[string]any{"company": beta.ID}); err != nil {
		t.Fatal(err)
	}
	if got := data(t, s, acme.ID, "people"); !reflect.DeepEqual(got, []any{bob.ID}) {
		t.Fatalf("after move acme.people = %v", got)
	}
	if got := data(t, s, beta.ID, "people"); !reflect.DeepEqual(got, []any{ann.ID}) {
		t.Fatalf("after move beta.people = %v", got)
	}
	// Writing the inverse side drives the forward side too.
	if _, err := s.UpdateRecord(member, beta.ID, map[string]any{"people": []any{ann.ID, bob.ID}}); err != nil {
		t.Fatal(err)
	}
	if got := data(t, s, bob.ID, "company"); got != beta.ID {
		t.Fatalf("bob.company = %v, want beta (single forward displaced)", got)
	}
	if got := data(t, s, acme.ID, "people"); got != nil {
		t.Fatalf("acme.people = %v, want empty after bob moved", got)
	}
	// Deleting a company unlinks its people.
	if err := s.DeleteRecord(member, beta.ID); err != nil {
		t.Fatal(err)
	}
	if got := data(t, s, ann.ID, "company"); got != nil {
		t.Fatalf("ann.company after delete = %v", got)
	}
	ev, _ := s.Events(member, ann.ID, 0)
	if ev[0].Kind != "relation.unlinked" {
		t.Fatalf("ann's latest event = %s", ev[0].Kind)
	}
}

func TestSymmetricRelation(t *testing.T) {
	s := crm(t)
	a := rec(t, s, "company", map[string]any{"name": "A"})
	b := rec(t, s, "company", map[string]any{"name": "B"})
	if _, err := s.UpdateRecord(member, a.ID, map[string]any{"related": []any{b.ID}}); err != nil {
		t.Fatal(err)
	}
	if got := data(t, s, b.ID, "related"); !reflect.DeepEqual(got, []any{a.ID}) {
		t.Fatalf("b.related = %v", got)
	}
}

func TestReferenceValidation(t *testing.T) {
	s := crm(t)
	acme := rec(t, s, "company", map[string]any{"name": "Acme"})
	ann := rec(t, s, "person", map[string]any{"name": "Ann"})
	if _, err := s.UpdateRecord(member, ann.ID, map[string]any{"company": ann.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("person as company: %v", err)
	}
	if _, err := s.UpdateRecord(member, ann.ID, map[string]any{"company": "rec_missing"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing id: %v", err)
	}
	// Same record id seen from another workspace does not exist there.
	mustObjectIn(t, s, "ws2", "company")
	if _, err := s.CreateRecord(other, "company", map[string]any{"name": "x", "related": []any{acme.ID}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("cross-workspace link: %v", err)
	}
}

func mustObjectIn(t *testing.T, s *Store, ws, slug string) {
	t.Helper()
	a := Actor{Workspace: ws, Kind: "system"}
	if _, err := s.DefineObject(a, ObjectSpec{Slug: slug, Attributes: []Attribute{{Slug: "name", Type: TypeText}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DefineAttribute(a, slug, Attribute{Slug: "related", Type: TypeRecord, Multi: true,
		Config: AttrConfig{Target: slug, Inverse: "related"}}); err != nil {
		t.Fatal(err)
	}
}

func TestBacklinksAndOneWay(t *testing.T) {
	s := crm(t)
	// One-way: a ticket references a company; company has no inverse.
	mustObject(t, s, ObjectSpec{Slug: "ticket", TitleAttr: "subject", Attributes: []Attribute{
		{Slug: "subject", Type: TypeText},
		{Slug: "company", Type: TypeRecord, Config: AttrConfig{Target: "company"}},
	}})
	acme := rec(t, s, "company", map[string]any{"name": "Acme"})
	rec(t, s, "person", map[string]any{"name": "Ann", "company": acme.ID})
	rec(t, s, "ticket", map[string]any{"subject": "Broken", "company": acme.ID})
	bl, err := s.Backlinks(member, acme.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(bl) != 2 || bl[0].Object != "person" || bl[1].Title != "Broken" {
		t.Fatalf("backlinks: %+v", bl)
	}
}

func TestInverseAddedLaterBackfills(t *testing.T) {
	s := open(t)
	mustObject(t, s, ObjectSpec{Slug: "project", Attributes: []Attribute{{Slug: "name", Type: TypeText}}})
	mustObject(t, s, ObjectSpec{Slug: "task", Attributes: []Attribute{
		{Slug: "name", Type: TypeText},
		{Slug: "project", Type: TypeRecord, Config: AttrConfig{Target: "project"}},
	}})
	p := rec(t, s, "project", map[string]any{"name": "P"})
	tk := rec(t, s, "task", map[string]any{"name": "T", "project": p.ID})
	if _, err := s.DefineAttribute(sys, "task", Attribute{Slug: "project", Type: TypeRecord,
		Config: AttrConfig{Target: "project", Inverse: "tasks"}}); err != nil {
		t.Fatal(err)
	}
	if got := data(t, s, p.ID, "tasks"); !reflect.DeepEqual(got, []any{tk.ID}) {
		t.Fatalf("backfilled project.tasks = %v", got)
	}
	// Deleting the forward attribute releases the inverse.
	if err := s.DeleteAttribute(sys, "task", "project"); err != nil {
		t.Fatal(err)
	}
	o, _ := s.Object(member, "project")
	if o.Attr("tasks").Config.Inverse != "" {
		t.Fatal("inverse not released")
	}
}
