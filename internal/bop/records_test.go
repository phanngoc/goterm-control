package bop

import (
	"errors"
	"path/filepath"
	"testing"
)

var (
	sys    = Actor{Workspace: "ws1", Kind: "system"}
	member = Actor{Workspace: "ws1", Kind: "user", ID: "u1", Role: "member"}
	other  = Actor{Workspace: "ws2", Kind: "user", ID: "u2", Role: "owner"}
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "bop.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func mustObject(t *testing.T, s *Store, spec ObjectSpec) *Object {
	t.Helper()
	o, err := s.DefineObject(sys, spec)
	if err != nil {
		t.Fatalf("define %s: %v", spec.Slug, err)
	}
	return o
}

func customerSpec() ObjectSpec {
	return ObjectSpec{
		Slug: "customer", Singular: "Customer", Plural: "Customers", TitleAttr: "name",
		Attributes: []Attribute{
			{Slug: "name", Type: TypeText, Required: true},
			{Slug: "email", Type: TypeEmail, Unique: true},
			{Slug: "tier", Type: TypeSelect, Config: AttrConfig{
				Options: []Option{{Value: "free"}, {Value: "pro"}}, Default: "free"}},
			{Slug: "revenue", Type: TypeCurrency, Config: AttrConfig{Currency: "USD"}},
			{Slug: "tags", Type: TypeMultiSelect, Config: AttrConfig{Options: []Option{{Value: "vip"}, {Value: "late"}}}},
			{Slug: "signed", Type: TypeDate},
			{Slug: "score", Type: TypeRating},
			{Slug: "phones", Type: TypePhone, Multi: true},
		},
	}
}

func TestReopenKeepsSchema(t *testing.T) {
	p := filepath.Join(t.TempDir(), "bop.db")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	mustObject(t, s, customerSpec())
	s.Close()
	s, err = Open(p)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	if _, err := s.Object(member, "customer"); err != nil {
		t.Fatal(err)
	}
}

func TestCreateNormalizesAndDefaults(t *testing.T) {
	s := open(t)
	mustObject(t, s, customerSpec())
	r, err := s.CreateRecord(member, "customer", map[string]any{
		"name": "  Acme  ", "email": "Ops@Acme.IO", "revenue": "1,234.567",
		"tags": []any{"vip", "vip"}, "signed": "2026-11-01T10:00:00Z", "score": 4,
		"phones": "+84 (90) 123-4567",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"name": "Acme", "email": "ops@acme.io", "tier": "free", "revenue": 1234.57,
		"signed": "2026-11-01"}
	for k, v := range want {
		if r.Data[k] != v {
			t.Errorf("%s = %#v, want %#v", k, r.Data[k], v)
		}
	}
	if tags := r.Data["tags"].([]any); len(tags) != 1 {
		t.Errorf("tags not deduped: %v", tags)
	}
	if p := r.Data["phones"].([]any); p[0] != "+84901234567" {
		t.Errorf("phones = %v", p)
	}
	if r.Title != "Acme" || r.CreatedBy != "user:u1" {
		t.Errorf("title %q created_by %q", r.Title, r.CreatedBy)
	}
}

func TestValidationRejects(t *testing.T) {
	s := open(t)
	mustObject(t, s, customerSpec())
	cases := []map[string]any{
		{"email": "x@y.io"},                    // name required
		{"name": "A", "email": "not-an-email"}, // bad email
		{"name": "A", "tier": "gold"},          // not an option
		{"name": "A", "score": 6},              // out of range
		{"name": "A", "nope": 1},               // unknown attribute
		{"name": "A", "signed": "yesterday"},   // bad date
	}
	for _, c := range cases {
		if _, err := s.CreateRecord(member, "customer", c); !errors.Is(err, ErrInvalid) {
			t.Errorf("%v: err = %v, want ErrInvalid", c, err)
		}
	}
}

func TestUniqueAndUpdate(t *testing.T) {
	s := open(t)
	mustObject(t, s, customerSpec())
	a, _ := s.CreateRecord(member, "customer", map[string]any{"name": "A", "email": "a@x.io"})
	b, _ := s.CreateRecord(member, "customer", map[string]any{"name": "B"})
	if _, err := s.UpdateRecord(member, b.ID, map[string]any{"email": "A@x.io"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("dup email: %v", err)
	}
	// Updating a record to its own unique value is fine.
	if _, err := s.UpdateRecord(member, a.ID, map[string]any{"email": "a@x.io", "tier": "pro"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateRecord(member, a.ID, map[string]any{"name": nil}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("clearing required: %v", err)
	}
	r, _ := s.UpdateRecord(member, a.ID, map[string]any{"email": nil})
	if _, has := r.Data["email"]; has {
		t.Fatal("null did not clear email")
	}
	ev, _ := s.Events(member, a.ID, 0)
	if len(ev) != 3 || ev[0].Kind != "record.updated" || ev[2].Kind != "record.created" {
		t.Fatalf("events: %+v", ev)
	}
}

func TestWorkspaceIsolationAndRoles(t *testing.T) {
	s := open(t)
	mustObject(t, s, customerSpec())
	r, _ := s.CreateRecord(member, "customer", map[string]any{"name": "A"})
	if _, err := s.GetRecord(other, r.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-workspace read: %v", err)
	}
	if _, err := s.UpdateRecord(other, r.ID, map[string]any{"name": "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-workspace write: %v", err)
	}
	if _, err := s.DefineObject(member, ObjectSpec{Slug: "x"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member defined schema: %v", err)
	}
	if _, err := s.CreateRecord(Actor{Workspace: "ws1", Kind: "user"}, "customer", nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("anonymous write: %v", err)
	}
}

func TestSchemaEvolution(t *testing.T) {
	s := open(t)
	mustObject(t, s, customerSpec())
	r, _ := s.CreateRecord(member, "customer", map[string]any{"name": "A", "email": "a@x.io"})
	if _, err := s.DefineAttribute(sys, "customer", Attribute{Slug: "email", Type: TypeText}); !errors.Is(err, ErrConflict) {
		t.Fatalf("type change with data: %v", err)
	}
	if _, err := s.DefineAttribute(sys, "customer", Attribute{Slug: "notes", Type: TypeLongText}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAttribute(sys, "customer", "email"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetRecord(member, r.ID)
	if _, has := got.Data["email"]; has {
		t.Fatal("deleted attribute's value survived")
	}
	if _, err := s.DefineObject(sys, ObjectSpec{Slug: "Bad Slug"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad slug: %v", err)
	}
	if _, err := s.DefineAttribute(sys, "customer", Attribute{Slug: "kind", Type: TypeSelect}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("select without options: %v", err)
	}
}

func TestHookCanRejectAndModify(t *testing.T) {
	s := open(t)
	mustObject(t, s, customerSpec())
	s.RegisterHooks("customer", &Hooks{Validate: func(a Actor, old, next map[string]any) error {
		if next["name"] == "forbidden" {
			return errors.New("that name is reserved")
		}
		next["score"] = float64(5)
		return nil
	}})
	if _, err := s.CreateRecord(member, "customer", map[string]any{"name": "forbidden"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("hook reject: %v", err)
	}
	r, err := s.CreateRecord(member, "customer", map[string]any{"name": "ok"})
	if err != nil || r.Data["score"] != float64(5) {
		t.Fatalf("hook modify: %v %v", err, r)
	}
}
