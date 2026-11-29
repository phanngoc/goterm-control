package bop

import (
	"errors"
	"testing"
)

func pipeline(t *testing.T) (*Store, *Record) {
	s := crm(t)
	for _, l := range []List{
		{Slug: "sales_2026", Name: "Sales 2026", Object: "company", Attributes: []Attribute{
			{Slug: "stage", Type: TypeStatus, Config: AttrConfig{Default: "lead",
				Options: []Option{{Value: "lead"}, {Value: "qualified"}, {Value: "won"}, {Value: "lost"}}}},
			{Slug: "value", Type: TypeCurrency, Config: AttrConfig{Currency: "USD"}},
			{Slug: "owner", Type: TypeUser},
			{Slug: "champion", Type: TypeRecord, Config: AttrConfig{Target: "person"}},
		}},
		{Slug: "renewals", Name: "Q3 renewals", Object: "company", Attributes: []Attribute{
			{Slug: "renew_on", Type: TypeDate, Required: true},
		}},
	} {
		if _, err := s.DefineList(sys, l); err != nil {
			t.Fatal(err)
		}
	}
	return s, rec(t, s, "company", map[string]any{"name": "Acme"})
}

func TestListContext(t *testing.T) {
	s, acme := pipeline(t)
	e, err := s.AddToList(member, "sales_2026", acme.ID, map[string]any{"value": "50000", "owner": "u1"})
	if err != nil {
		t.Fatal(err)
	}
	if e.Data["stage"] != "lead" || e.Data["value"] != 50000.0 || e.Record.Title != "Acme" {
		t.Fatalf("entry: %+v", e)
	}
	if _, err := s.AddToList(member, "renewals", acme.ID, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("required list attribute: %v", err)
	}
	if _, err := s.AddToList(member, "renewals", acme.ID, map[string]any{"renew_on": "2026-09-01"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddToList(member, "sales_2026", acme.ID, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("second entry in same list: %v", err)
	}
	e, err = s.UpdateEntry(member, e.ID, map[string]any{"stage": "qualified"})
	if err != nil || e.Data["stage"] != "qualified" || e.Data["value"] != 50000.0 {
		t.Fatalf("update: %v %+v", err, e)
	}
	ctx, _ := s.ListsOf(member, acme.ID)
	if len(ctx) != 2 || ctx[0].List != "renewals" || ctx[1].Data["stage"] != "qualified" {
		t.Fatalf("process context: %+v", ctx)
	}
	ev, _ := s.Events(member, acme.ID, 1)
	if ev[0].Kind != "list.updated" {
		t.Fatalf("timeline: %+v", ev[0])
	}
}

func TestListValidationAndCascade(t *testing.T) {
	s, acme := pipeline(t)
	ann := rec(t, s, "person", map[string]any{"name": "Ann"})
	if _, err := s.AddToList(member, "sales_2026", ann.ID, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("person into company list: %v", err)
	}
	e, _ := s.AddToList(member, "sales_2026", acme.ID, nil)
	if _, err := s.UpdateEntry(member, e.ID, map[string]any{"champion": acme.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("champion must be a person: %v", err)
	}
	if _, err := s.UpdateEntry(member, e.ID, map[string]any{"stage": "maybe"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad stage: %v", err)
	}
	if _, err := s.UpdateEntry(other, e.ID, map[string]any{"stage": "won"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-workspace entry: %v", err)
	}
	if _, err := s.DefineList(sys, List{Slug: "bad", Object: "company", Attributes: []Attribute{
		{Slug: "x", Type: TypeText, Unique: true}}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unique list attribute: %v", err)
	}
	if err := s.DeleteRecord(member, acme.ID); err != nil {
		t.Fatal(err)
	}
	if es, _ := s.Entries(member, "sales_2026", 0, 0); len(es) != 0 {
		t.Fatalf("entries survived their record: %+v", es)
	}
}

func TestRemoveEntryKeepsRecord(t *testing.T) {
	s, acme := pipeline(t)
	e, _ := s.AddToList(member, "sales_2026", acme.ID, nil)
	if err := s.RemoveEntry(member, e.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetRecord(member, acme.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddToList(member, "sales_2026", acme.ID, nil); err != nil {
		t.Fatalf("re-adding after removal: %v", err)
	}
}
