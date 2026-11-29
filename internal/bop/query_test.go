package bop

import (
	"errors"
	"testing"
)

// desk: support tickets with customers, priorities, tags, and a pipeline list.
func desk(t *testing.T) (*Store, map[string]*Record) {
	s := supportDesk(t)
	mustObject(t, s, ObjectSpec{Slug: "customer", TitleAttr: "name", Attributes: []Attribute{
		{Slug: "name", Type: TypeText}, {Slug: "email", Type: TypeEmail},
	}})
	for _, at := range []Attribute{
		{Slug: "customer", Type: TypeRecord, Config: AttrConfig{Target: "customer", Inverse: "tickets"}},
		{Slug: "priority", Type: TypeSelect, Config: AttrConfig{Options: []Option{{Value: "high"}, {Value: "medium"}, {Value: "low"}}}},
		{Slug: "tags", Type: TypeMultiSelect, Config: AttrConfig{Options: []Option{{Value: "billing"}, {Value: "bug"}}}},
		{Slug: "hours", Type: TypeNumber},
		{Slug: "due", Type: TypeDate},
		{Slug: "urgent", Type: TypeCheckbox},
	} {
		if _, err := s.DefineAttribute(sys, "ticket", at); err != nil {
			t.Fatal(err)
		}
	}
	r := map[string]*Record{}
	r["acme"] = rec(t, s, "customer", map[string]any{"name": "Acme", "email": "ops@acme.io"})
	r["beta"] = rec(t, s, "customer", map[string]any{"name": "Beta 100%"})
	r["t1"] = rec(t, s, "ticket", map[string]any{"subject": "Invoice wrong", "customer": r["acme"].ID,
		"priority": "low", "tags": []any{"billing"}, "hours": 2, "due": "2026-12-01"})
	r["t2"] = rec(t, s, "ticket", map[string]any{"subject": "Crash on login", "customer": r["acme"].ID,
		"priority": "high", "tags": []any{"bug", "billing"}, "hours": 5, "urgent": true})
	r["t3"] = rec(t, s, "ticket", map[string]any{"subject": "Feature ask", "customer": r["beta"].ID,
		"priority": "medium", "hours": 1, "due": "2026-11-15"})
	if _, err := s.Transition(member, TransitionRequest{Record: r["t2"].ID, Transition: "start"}); err != nil {
		t.Fatal(err)
	}
	return s, r
}

func titles(res *Result) []string {
	var out []string
	for _, r := range res.Records {
		out = append(out, r.Title)
	}
	for _, e := range res.Entries {
		out = append(out, e.Record.Title)
	}
	return out
}

func q(t *testing.T, s *Store, query Query) []string {
	t.Helper()
	res, err := s.Query(member, query)
	if err != nil {
		t.Fatalf("%+v: %v", query, err)
	}
	return titles(res)
}

func TestQueryOperators(t *testing.T) {
	s, _ := desk(t)
	cases := []struct {
		f    Filter
		want int
	}{
		{Filter{Attr: "priority", Op: "eq", Value: "high"}, 1},
		{Filter{Attr: "priority", Op: "neq", Value: "high"}, 2},
		{Filter{Attr: "priority", Op: "in", Value: []any{"high", "low"}}, 2},
		{Filter{Attr: "tags", Op: "eq", Value: "billing"}, 2},             // multi: contains
		{Filter{Attr: "tags", Op: "is_empty"}, 1},                         // t3
		{Filter{Attr: "hours", Op: "gte", Value: "2"}, 2},                 // normalized number
		{Filter{Attr: "due", Op: "lt", Value: "2026-11-20T00:00:00Z"}, 1}, // normalized date
		{Filter{Attr: "subject", Op: "contains", Value: "LOGIN"}, 1},
		{Filter{Attr: "subject", Op: "starts_with", Value: "in"}, 1},
		{Filter{Attr: "status", Op: "category", Value: "todo"}, 2},
		{Filter{Attr: "status", Op: "category", Value: "done"}, 0},
		{Filter{Attr: "urgent", Op: "eq", Value: true}, 1},
		{Filter{Attr: "customer.name", Op: "eq", Value: "Acme"}, 2}, // relation path
		{Filter{Attr: "customer.email", Op: "eq", Value: "OPS@ACME.IO"}, 2},
		{Filter{Or: []Filter{{Attr: "priority", Op: "eq", Value: "high"}, {Attr: "due", Op: "is_empty"}}}, 1},
		{Filter{Not: &Filter{Attr: "customer.name", Op: "eq", Value: "Acme"}}, 1},
	}
	for _, c := range cases {
		got := q(t, s, Query{Object: "ticket", Filter: &c.f})
		if len(got) != c.want {
			t.Errorf("%+v → %v, want %d", c.f, got, c.want)
		}
	}
	// LIKE wildcards in input are literal.
	if got := q(t, s, Query{Object: "customer", Filter: &Filter{Attr: "name", Op: "contains", Value: "100%"}}); len(got) != 1 {
		t.Errorf("literal %%: %v", got)
	}
	if got := q(t, s, Query{Object: "customer", Filter: &Filter{Attr: "name", Op: "contains", Value: "%"}}); len(got) != 1 {
		t.Errorf("bare %% matched %v", got)
	}
}

func TestQuerySortPageAndErrors(t *testing.T) {
	s, _ := desk(t)
	got := q(t, s, Query{Object: "ticket", Sort: []SortKey{{Attr: "priority"}}})
	if got[0] != "Crash on login" || got[2] != "Invoice wrong" {
		t.Fatalf("option-order sort: %v", got)
	}
	got = q(t, s, Query{Object: "ticket", Sort: []SortKey{{Attr: "due", Dir: "desc"}}})
	if got[2] != "Crash on login" {
		t.Fatalf("nulls last: %v", got)
	}
	res, _ := s.Query(member, Query{Object: "ticket", Limit: 1, Offset: 1, Sort: []SortKey{{Attr: "hours"}}})
	if res.Total != 3 || len(res.Records) != 1 || res.Records[0].Title != "Invoice wrong" {
		t.Fatalf("page: %+v", res)
	}
	bad := []Query{
		{Object: "ticket", Filter: &Filter{Attr: "nope", Op: "eq", Value: 1}},
		{Object: "ticket", Filter: &Filter{Attr: "priority", Op: "eq", Value: "urgent"}},
		{Object: "ticket", Filter: &Filter{Attr: "priority", Op: "like", Value: "x"}},
		{Object: "ticket", Filter: &Filter{Attr: "subject", Op: "category", Value: "done"}},
		{Object: "ticket", Filter: &Filter{Attr: "customer.tickets.customer.tickets.subject", Op: "eq", Value: "x"}}, // 4 hops
		{Object: "ticket", Filter: &Filter{Attr: "subject.name", Op: "eq", Value: "x"}},                              // not a relation
		{Object: "ticket", Filter: &Filter{Attr: "x') OR 1=1 --", Op: "eq", Value: "x"}},
		{Object: "ticket", Sort: []SortKey{{Attr: "tags"}}},
		{Object: "ticket", Filter: &Filter{}},
	}
	for _, b := range bad {
		if _, err := s.Query(member, b); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: err = %v, want ErrInvalid", b, err)
		}
	}
	if res, _ := s.Query(other, Query{Object: "ticket"}); res != nil {
		t.Errorf("other workspace saw tickets")
	}
}

func TestListQueryAndAggregate(t *testing.T) {
	s, r := desk(t)
	s.DefineList(sys, List{Slug: "escalations", Object: "ticket", Attributes: []Attribute{
		{Slug: "level", Type: TypeSelect, Config: AttrConfig{Options: []Option{{Value: "l1"}, {Value: "l2"}}}},
	}})
	s.AddToList(member, "escalations", r["t1"].ID, map[string]any{"level": "l2"})
	s.AddToList(member, "escalations", r["t2"].ID, map[string]any{"level": "l1"})
	got := q(t, s, Query{List: "escalations", Filter: &Filter{Attr: "entry.level", Op: "eq", Value: "l2"}})
	if len(got) != 1 || got[0] != "Invoice wrong" {
		t.Fatalf("list query: %v", got)
	}
	got = q(t, s, Query{List: "escalations", Sort: []SortKey{{Attr: "entry.level"}}})
	if got[0] != "Crash on login" {
		t.Fatalf("list sort: %v", got)
	}
	if _, err := s.Query(member, Query{Object: "ticket", Filter: &Filter{Attr: "entry.level", Op: "is_empty"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("entry field outside list: %v", err)
	}
	groups, err := s.Aggregate(member, Query{Object: "ticket"}, "customer", []Metric{{Op: "count"}, {Op: "sum", Attr: "hours"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 || groups[0].Count != 2 || groups[0].Values["sum:hours"] != 7 {
		t.Fatalf("aggregate: %+v", groups)
	}
	if _, err := s.Aggregate(member, Query{Object: "ticket"}, "", []Metric{{Op: "sum", Attr: "subject"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("sum of text: %v", err)
	}
}

func TestViews(t *testing.T) {
	s, _ := desk(t)
	board, err := s.SaveView(member, View{Slug: "triage", Layout: LayoutBoard,
		Query: Query{Object: "ticket"}, Config: ViewConfig{GroupBy: "status"}})
	if err != nil {
		t.Fatal(err)
	}
	vr, err := s.RunView(member, board.Slug, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(vr.Columns) != 4 || vr.Columns[0].Key != "open" || len(vr.Columns[0].Records) != 2 ||
		len(vr.Columns[1].Records) != 1 || len(vr.Columns[3].Records) != 0 {
		t.Fatalf("board: %+v", vr.Columns)
	}
	tl, _ := s.Render(member, View{Slug: "due", Layout: LayoutTimeline, Query: Query{Object: "ticket"},
		Config: ViewConfig{Start: "due"}}, 0, 0)
	if got := titles(tl.Rows); len(got) != 2 || got[0] != "Feature ask" {
		t.Fatalf("timeline: %v", got)
	}
	dash, err := s.Render(member, View{Slug: "load", Layout: LayoutDashboard, Query: Query{Object: "ticket"},
		Config: ViewConfig{GroupBy: "priority", Metrics: []Metric{{Op: "avg", Attr: "hours"}}}}, 0, 0)
	if err != nil || dash.Total != 3 || len(dash.Groups) != 3 {
		t.Fatalf("dashboard: %v %+v", err, dash)
	}
	bad := []View{
		{Slug: "b1", Layout: LayoutBoard, Query: Query{Object: "ticket"}, Config: ViewConfig{GroupBy: "subject"}},
		{Slug: "b2", Layout: LayoutTimeline, Query: Query{Object: "ticket"}, Config: ViewConfig{Start: "hours"}},
		{Slug: "b3", Layout: LayoutTimeline, Query: Query{Object: "ticket"}},
		{Slug: "b4", Layout: "gantt", Query: Query{Object: "ticket"}},
		{Slug: "b5", Query: Query{Object: "ticket"}, Config: ViewConfig{Columns: []string{"nope"}}},
	}
	for _, b := range bad {
		if _, err := s.SaveView(member, b); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", b.Slug, err)
		}
	}
	vs, _ := s.Views(member)
	if len(vs) != 1 {
		t.Fatalf("views: %+v", vs)
	}
	if _, err := s.View(other, "triage"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-workspace view: %v", err)
	}
}

func TestMultiHopPaths(t *testing.T) {
	s, r := desk(t)
	mustObject(t, s, ObjectSpec{Slug: "rep", TitleAttr: "name", Attributes: []Attribute{
		{Slug: "name", Type: TypeText},
		{Slug: "region", Type: TypeSelect, Config: AttrConfig{Options: []Option{{Value: "north"}, {Value: "south"}}}},
	}})
	s.DefineAttribute(sys, "customer", Attribute{Slug: "rep", Type: TypeRecord, Config: AttrConfig{Target: "rep", Inverse: "customers"}})
	north := rec(t, s, "rep", map[string]any{"name": "Zed", "region": "north"})
	south := rec(t, s, "rep", map[string]any{"name": "Amy", "region": "south"})
	s.UpdateRecord(member, r["acme"].ID, map[string]any{"rep": north.ID})
	s.UpdateRecord(member, r["beta"].ID, map[string]any{"rep": south.ID})

	// ticket → customer → rep.region: 2 hops.
	got := q(t, s, Query{Object: "ticket", Filter: &Filter{Attr: "customer.rep.region", Op: "eq", Value: "north"}})
	if len(got) != 2 {
		t.Fatalf("2-hop filter: %v", got)
	}
	// rep → customers (multi) → tickets (multi) → priority: 2 hops through multi values.
	got = q(t, s, Query{Object: "rep", Filter: &Filter{Attr: "customers.tickets.priority", Op: "eq", Value: "high"}})
	if len(got) != 1 || got[0] != "Zed" {
		t.Fatalf("multi-hop through multi: %v", got)
	}
	// 3 hops, and values normalized at the leaf: ticket → customer → rep → customers.email.
	got = q(t, s, Query{Object: "ticket", Filter: &Filter{Attr: "customer.rep.customers.email", Op: "eq", Value: "OPS@ACME.IO"}})
	if len(got) != 2 {
		t.Fatalf("3-hop: %v", got)
	}
	// Sort by a single-valued path: Amy (south, Beta's rep) before Zed.
	got = q(t, s, Query{Object: "ticket", Sort: []SortKey{{Attr: "customer.rep.name"}, {Attr: "subject"}}})
	if got[0] != "Feature ask" {
		t.Fatalf("path sort: %v", got)
	}
	got = q(t, s, Query{Object: "ticket", Sort: []SortKey{{Attr: "customer.name", Dir: "desc"}, {Attr: "subject"}}})
	if got[0] != "Feature ask" {
		t.Fatalf("1-hop desc sort: %v", got)
	}
	if _, err := s.Query(member, Query{Object: "rep", Sort: []SortKey{{Attr: "customers.name"}}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("sort through a multi relation: %v", err)
	}
}
