package bop

import (
	"errors"
	"testing"
)

func TestImportConvertsTextAndUpserts(t *testing.T) {
	s := open(t)
	mustObject(t, s, customerSpec())
	admin := Actor{Workspace: "ws1", Kind: "user", ID: "u0", Role: "admin"}

	rows := []map[string]string{
		{"Name": "Acme", "email": "a@acme.vn", "tier": "PRO", "revenue": "1.234.567", "tags": "vip; late", "signed": "05/11/2026", "không có cột": "x"},
		{"name": "Beta", "email": "b@beta.vn", "revenue": "12,5"},
		{"name": "", "email": ""}, // empty row -> skipped
		{"name": "Gamma", "email": "not-an-email"},
	}
	rep, err := s.ImportRecords(admin, "customer", rows, ImportOptions{UpsertBy: "email"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Created != 2 || rep.Updated != 0 || rep.Skipped != 1 || len(rep.Errors) != 1 || rep.Errors[0].Row != 4 {
		t.Fatalf("report = %+v", rep)
	}
	if len(rep.Ignored) != 1 || rep.Ignored[0] != "không có cột" {
		t.Errorf("ignored = %v", rep.Ignored)
	}
	acme, _ := s.GetRecord(admin, rep.IDs[0])
	d := acme.Data
	if d["tier"] != "pro" || d["revenue"] != 1234567.0 || d["signed"] != "2026-11-05" {
		t.Errorf("acme = %+v", d)
	}
	if tags, _ := d["tags"].([]any); len(tags) != 2 {
		t.Errorf("tags = %v", d["tags"])
	}
	beta, _ := s.GetRecord(admin, rep.IDs[1])
	if beta.Data["revenue"] != 12.5 {
		t.Errorf("12,5 -> %v", beta.Data["revenue"])
	}

	// Second import of the same email updates, not duplicates.
	rep, err = s.ImportRecords(admin, "customer", []map[string]string{{"email": "a@acme.vn", "tier": "free"}}, ImportOptions{UpsertBy: "email"})
	if err != nil || rep.Updated != 1 || rep.Created != 0 {
		t.Fatalf("upsert: %+v %v", rep, err)
	}
	res, _ := s.Query(admin, Query{Object: "customer"})
	if res.Total != 2 {
		t.Errorf("total = %d, want 2", res.Total)
	}

	// Dry run writes nothing, but reports the rows the real import would refuse.
	rep, _ = s.ImportRecords(admin, "customer", []map[string]string{{"name": "Delta"}, {"name": "Eps", "tier": "gold"}}, ImportOptions{DryRun: true})
	res, _ = s.Query(admin, Query{Object: "customer"})
	if rep.Created != 1 || len(rep.Errors) != 1 || rep.Errors[0].Row != 2 || res.Total != 2 {
		t.Errorf("dry run: %+v total=%d", rep, res.Total)
	}
	// Another workspace cannot see the object.
	if _, err := s.ImportRecords(other, "customer", rows, ImportOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("other workspace: %v", err)
	}
}

func TestParseNumberFormats(t *testing.T) {
	for in, want := range map[string]float64{
		"1,234.5": 1234.5, "1.234,5": 1234.5, "1.234.567": 1234567, "1,234,567": 1234567,
		"1,234": 1234, "12,5": 12.5, "15.000 ₫": 15000, "42%": 42, "-3.25": -3.25,
	} {
		got, err := parseNumber(in, true)
		if err != nil || got != want {
			t.Errorf("parseNumber(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if got, _ := parseNumber("1.234", false); got != 1.234 {
		t.Errorf("a plain number keeps its decimal point: %v", got)
	}
}

func TestHookCreatesAndUpdatesWithSecret(t *testing.T) {
	s := open(t)
	mustObject(t, s, customerSpec())
	admin := Actor{Workspace: "ws1", Kind: "user", ID: "u0", Role: "admin"}

	if _, err := s.DefineHook(member, HookSpec{Slug: "form", Object: "customer"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member defined a hook: %v", err)
	}
	h, err := s.DefineHook(admin, HookSpec{Slug: "form", Name: "Web form", Object: "customer", UpsertBy: "email"})
	if err != nil || h.Secret == "" {
		t.Fatalf("define: %+v %v", h, err)
	}
	if _, err := s.ReceiveHook(h.ID, "wrong", map[string]any{"name": "X"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong secret: %v", err)
	}
	r1, err := s.ReceiveHook(h.ID, h.Secret, map[string]any{"name": "Acme", "email": "a@acme.vn", "revenue": "1.500.000"})
	if err != nil || !r1.Created {
		t.Fatalf("first call: %+v %v", r1, err)
	}
	r2, err := s.ReceiveHook(h.ID, h.Secret, map[string]any{"values": map[string]any{"email": "a@acme.vn", "tier": "pro"}})
	if err != nil || r2.Created || r2.Record != r1.Record {
		t.Fatalf("second call should update the same record: %+v %v", r2, err)
	}
	rec, _ := s.GetRecord(admin, r1.Record)
	if rec.Data["tier"] != "pro" || rec.Data["revenue"] != 1500000.0 || rec.CreatedBy != "hook:form" {
		t.Errorf("record = %+v", rec)
	}
	list, _ := s.Hooks(admin)
	if len(list) != 1 || list[0].Calls != 2 || list[0].Secret != "" {
		t.Errorf("hooks = %+v", list)
	}
	// Redefining keeps the secret; rotating changes it.
	h2, _ := s.DefineHook(admin, HookSpec{Slug: "form", Object: "customer", UpsertBy: "email"})
	if h2.Secret != "" {
		t.Error("redefine must not reveal or change the secret")
	}
	h3, _ := s.DefineHook(admin, HookSpec{Slug: "form", Object: "customer", Rotate: true})
	if _, err := s.ReceiveHook(h.ID, h.Secret, map[string]any{"name": "Y"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("old secret still works after rotate: %v", err)
	}
	if _, err := s.ReceiveHook(h.ID, h3.Secret, map[string]any{"name": "Y"}); err != nil {
		t.Errorf("new secret: %v", err)
	}
	if err := s.DeleteHook(admin, "form"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReceiveHook(h.ID, h3.Secret, map[string]any{"name": "Z"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted hook still works: %v", err)
	}
}
