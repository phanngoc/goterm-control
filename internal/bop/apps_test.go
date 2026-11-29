package bop

import (
	"context"
	"errors"
	"testing"
)

func TestAllTemplatesInstallTogetherTwice(t *testing.T) {
	s := open(t)
	apps, err := Templates()
	if err != nil || len(apps) != 4 {
		t.Fatalf("templates: %v %d", err, len(apps))
	}
	for round := 0; round < 2; round++ { // idempotent
		for _, app := range apps {
			if _, err := s.InstallApp(sys, app); err != nil {
				t.Fatalf("round %d, %s: %v", round, app.Slug, err)
			}
		}
	}
	installed, _ := s.InstalledApps(member)
	if len(installed) != 4 {
		t.Fatalf("installed: %+v", installed)
	}
	// CRM and Support share Company: both its inverses are there.
	co, _ := s.Object(member, "company")
	if co.Attr("people") == nil || co.Attr("tickets") == nil || co.Attr("industry") == nil {
		t.Fatalf("merged company: %+v", co.Attributes)
	}
	// Every saved view renders.
	views, _ := s.Views(member)
	if len(views) < 10 {
		t.Fatalf("views: %d", len(views))
	}
	for _, v := range views {
		if _, err := s.RunView(member, v.Slug, 0, 0); err != nil {
			t.Errorf("view %s: %v", v.Slug, err)
		}
	}
	if _, err := s.InstallApp(member, apps[0]); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member installing an app: %v", err)
	}
}

func TestTemplateScenarios(t *testing.T) {
	s := open(t)
	for _, slug := range []string{"crm", "support", "hrm", "release"} {
		app, _ := Template(slug)
		if _, err := s.InstallApp(sys, *app); err != nil {
			t.Fatal(err)
		}
	}
	owner := Actor{Workspace: "ws1", Kind: "user", ID: "boss", Role: "owner"}

	// CRM: a company in the sales pipeline shows on the board's Qualified column.
	acme := rec(t, s, "company", map[string]any{"name": "Acme", "industry": "software"})
	e, err := s.AddToList(member, "sales", acme.ID, map[string]any{"value": 12000})
	if err != nil {
		t.Fatal(err)
	}
	s.UpdateEntry(member, e.ID, map[string]any{"stage": "qualified"})
	board, _ := s.RunView(member, "sales_board", 0, 0)
	if board.Columns[1].Key != "qualified" || len(board.Columns[1].Entries) != 1 {
		t.Fatalf("sales board: %+v", board.Columns)
	}
	fc, _ := s.RunView(member, "sales_forecast", 0, 0)
	if fc.Groups[0].Values["sum:entry.value"] != 12000 {
		t.Fatalf("forecast: %+v", fc.Groups)
	}

	// Support: the lifecycle and its guard.
	tk := rec(t, s, "ticket", map[string]any{"subject": "Can't log in", "company": acme.ID})
	s.Transition(member, TransitionRequest{Record: tk.ID, Transition: "start"})
	if _, err := s.Transition(member, TransitionRequest{Record: tk.ID, Transition: "resolve"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("resolve without resolution: %v", err)
	}
	r, _ := s.Transition(member, TransitionRequest{Record: tk.ID, Transition: "resolve", Input: map[string]any{"resolution": "SSO fixed"}})
	if r.Data["status"] != "resolved" || r.Data["resolved_on"] == nil {
		t.Fatalf("resolved ticket: %v", r.Data)
	}

	// HRM: an agent drafts and submits leave; only a person approves.
	if _, err := s.CreateRecord(member, "employee", map[string]any{"name": "Nope"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member created an employee: %v", err)
	}
	ann, _ := s.CreateRecord(owner, "employee", map[string]any{"name": "Ann", "email": "ann@x.io"})
	lv, err := s.CreateRecord(bot, "leave_request", map[string]any{"summary": "Tết", "employee": ann.ID,
		"from_date": "2027-02-01", "to_date": "2027-02-05", "days": 5})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Transition(bot, TransitionRequest{Record: lv.ID, Transition: "submit"}); err != nil {
		t.Fatal(err)
	}
	adminBot := Actor{Workspace: "ws1", Kind: "agent", ID: "bomclaw", Role: "admin"}
	if _, err := s.Transition(adminBot, TransitionRequest{Record: lv.ID, Transition: "approve"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an agent approved leave: %v", err)
	}
	r, _ = s.Transition(owner, TransitionRequest{Record: lv.ID, Transition: "approve"})
	if r.Data["status"] != "approved" || r.Data["approver"] != "boss" {
		t.Fatalf("approved leave: %v", r.Data)
	}

	// Release: approving ships through the deploy runner and smoke test.
	RegisterRunner("deploy", func(ctx context.Context, c RunnerCall) (map[string]any, error) {
		return map[string]any{"url": healthy(t, 200)}, nil
	})
	rel := rec(t, s, "release", map[string]any{"version": "2.0.0", "project": "ch_shop"})
	if _, err := s.Transition(bot, TransitionRequest{Record: rel.ID, Transition: "approve"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an agent shipped a release: %v", err)
	}
	if _, err := s.Transition(owner, TransitionRequest{Record: rel.ID, Transition: "approve"}); err != nil {
		t.Fatal(err)
	}
	s.RunPending(context.Background(), "test")
	r, _ = s.GetRecord(member, rel.ID)
	if r.Data["status"] != "live" || r.Data["url"] == nil || r.Data["shipped_at"] == nil {
		t.Fatalf("shipped release: %v", r.Data)
	}
}

func TestParseAppRejectsTypos(t *testing.T) {
	if _, err := ParseApp([]byte(`{"slug":"x","objekts":[]}`)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown field: %v", err)
	}
	if _, err := Template("../etc/passwd"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("path in slug: %v", err)
	}
}
