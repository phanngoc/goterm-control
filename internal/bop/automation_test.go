package bop

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// calls records what the fake "notify" runner was handed, by rule.
var (
	callsMu sync.Mutex
	calls   []RunnerCall
)

func init() {
	RegisterRunner("notify", func(ctx context.Context, c RunnerCall) (map[string]any, error) {
		callsMu.Lock()
		calls = append(calls, c)
		callsMu.Unlock()
		if c.With["fail"] == true {
			return nil, errors.New("room is archived")
		}
		return map[string]any{"message": "cm_1"}, nil
	})
}

func takeCalls() []RunnerCall {
	callsMu.Lock()
	defer callsMu.Unlock()
	out := calls
	calls = nil
	return out
}

func dealDesk(t *testing.T) *Store {
	s := open(t)
	takeCalls()
	mustObject(t, s, ObjectSpec{Slug: "deal", TitleAttr: "name", Attributes: []Attribute{
		{Slug: "name", Type: TypeText, Required: true},
		{Slug: "amount", Type: TypeNumber},
		{Slug: "big", Type: TypeCheckbox},
		{Slug: "a", Type: TypeText}, {Slug: "b", Type: TypeText}, {Slug: "c", Type: TypeText}, {Slug: "d", Type: TypeText},
	}})
	if _, err := s.DefineWorkflow(sys, Workflow{Slug: "deal_flow", Object: "deal",
		States:      []State{{Key: "open"}, {Key: "won", Category: CategoryDone}},
		Transitions: []Transition{{Key: "win", From: []string{"open"}, To: "won"}}}); err != nil {
		t.Fatal(err)
	}
	return s
}

func mustRule(t *testing.T, s *Store, r Rule) {
	t.Helper()
	if _, err := s.DefineRule(admin, r); err != nil {
		t.Fatalf("define %s: %v", r.Slug, err)
	}
}

func TestSchemaOrderIsFrozen(t *testing.T) {
	// The first nine are what shipped as bop.db v9; moving one corrupts
	// every database already out there.
	shipped := []string{"objects", "access", "apps", "knowledge", "lists", "pipeline", "relations", "views", "workflow"}
	if !slices.Equal(schemaOrder[:len(shipped)], shipped) {
		t.Fatalf("schemaOrder changed: %v", schemaOrder)
	}
	s := open(t)
	var v string
	s.conn.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v)
	if v != fmt.Sprint(len(schemaOrder)) {
		t.Fatalf("schema_version %s", v)
	}
	// Re-running migrate on an up-to-date file is a no-op.
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
}

func TestRuleOnFieldChangeWithCondition(t *testing.T) {
	s := dealDesk(t)
	mustRule(t, s, Rule{Slug: "big_deal", Object: "deal",
		When: When{Event: "record.updated", Attribute: "amount"},
		If:   &Filter{Attr: "amount", Op: "gte", Value: 1000},
		Do: []RuleAction{
			{Type: "set", Attribute: "big", Value: true},
			{Type: "uses", ID: "ping", Uses: "notify", With: map[string]any{
				"text": "${record.name}: ${event.amount.from} → ${event.amount.to}", "big": "$record.big"}},
			{Type: "uses", Uses: "notify", With: map[string]any{"after": "$jobs.ping.message"}},
		}})
	d := rec(t, s, "deal", map[string]any{"name": "Acme", "amount": 10})
	if _, err := s.UpdateRecord(member, d.ID, map[string]any{"name": "Acme Corp"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateRecord(member, d.ID, map[string]any{"amount": 500}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateRecord(member, d.ID, map[string]any{"amount": 2000}); err != nil {
		t.Fatal(err)
	}
	// The name change queues nothing; 500 is judged at once (skipped, on the
	// record as that edit left it — not on the 2000 that followed); 2000 runs.
	if n := s.RunPending(context.Background(), "test"); n != 1 {
		t.Fatalf("ran %d", n)
	}
	runs, err := s.RuleRuns(admin, "big_deal", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].Status != RunSuccess || runs[1].Status != RuleSkipped {
		t.Fatalf("2000 runs, 500 is skipped by if: %+v", runs)
	}
	got, _ := s.GetRecord(member, d.ID)
	if got.Data["big"] != true {
		t.Fatalf("set step: %v", got.Data)
	}
	c := takeCalls()
	if len(c) != 2 {
		t.Fatalf("calls %d", len(c))
	}
	if c[0].With["text"] != "Acme Corp: 500 → 2000" || c[0].With["big"] != true {
		t.Fatalf("templates read the event and the record after earlier steps: %v", c[0].With)
	}
	if c[1].With["after"] != "cm_1" || c[0].Actor != "system:rule:big_deal" || c[0].Pipeline != "rule:big_deal" {
		t.Fatalf("a step reads an earlier step's output: %+v", c[1])
	}
	// Whoever can see the record sees its runs; the workspace-wide list is
	// for the people who write rules.
	if r, err := s.RuleRuns(member, "", d.ID, 0); err != nil || len(r) != 2 {
		t.Fatalf("member, own record: %v %d", err, len(r))
	}
	if _, err := s.RuleRuns(member, "big_deal", "", 0); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member, all runs: %v", err)
	}
}

func TestRuleOnTransitionAndStepFailure(t *testing.T) {
	s := dealDesk(t)
	mustRule(t, s, Rule{Slug: "won", Object: "deal", When: When{Event: "transition", State: "won"},
		Do: []RuleAction{
			{Type: "uses", Uses: "notify", With: map[string]any{"fail": true}},
			{Type: "set", Attribute: "a", Value: "never"},
		}})
	d := rec(t, s, "deal", map[string]any{"name": "Acme"})
	if _, err := s.Transition(member, TransitionRequest{Record: d.ID, Transition: "win"}); err != nil {
		t.Fatal(err)
	}
	s.RunPending(context.Background(), "test")
	runs, _ := s.RuleRuns(admin, "won", "", 0)
	if len(runs) != 1 || runs[0].Status != RunFailure || !strings.Contains(runs[0].Error, "room is archived") ||
		runs[0].Trigger != "transition" || runs[0].Event["to"] != "won" {
		t.Fatalf("%+v", runs)
	}
	if got, _ := s.GetRecord(member, d.ID); got.Data["a"] != nil {
		t.Fatal("a failed step stops the steps after it")
	}
}

func TestRuleLoopsStop(t *testing.T) {
	s := dealDesk(t)
	// A rule that changes what it watches does not wake itself.
	mustRule(t, s, Rule{Slug: "self", Object: "deal", When: When{Event: "record.updated", Attribute: "amount"},
		Do: []RuleAction{{Type: "set", Attribute: "amount", Value: 1}}})
	// a → b → c → d: the fourth rule is past the chain limit.
	for _, p := range [][2]string{{"a", "b"}, {"b", "c"}, {"c", "d"}, {"d", "name"}} {
		mustRule(t, s, Rule{Slug: "chain_" + p[0], Object: "deal", When: When{Event: "record.updated", Attribute: p[0]},
			Do: []RuleAction{{Type: "set", Attribute: p[1], Value: "from " + p[0]}}})
	}
	d := rec(t, s, "deal", map[string]any{"name": "Acme"})
	s.UpdateRecord(member, d.ID, map[string]any{"amount": 5, "a": "go"})
	for s.RunPending(context.Background(), "test") > 0 {
	}
	got, _ := s.GetRecord(member, d.ID)
	if got.Data["amount"] != float64(1) || got.Data["d"] != "from c" || got.Data["name"] != "Acme" {
		t.Fatalf("%v", got.Data)
	}
	self, _ := s.RuleRuns(admin, "self", "", 0)
	if len(self) != 1 {
		t.Fatalf("self ran %d times", len(self))
	}
	last, _ := s.RuleRuns(admin, "chain_d", "", 0)
	if len(last) != 1 || last[0].Status != RuleSkipped || !strings.Contains(last[0].Error, "loop limit") {
		t.Fatalf("%+v", last)
	}
}

func TestScheduledRule(t *testing.T) {
	s := dealDesk(t)
	now := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	mustRule(t, s, Rule{Slug: "nudge", Object: "deal", When: When{Every: "1h"},
		If: &Filter{And: []Filter{{Attr: "amount", Op: "gte", Value: 100}, {Attr: "big", Op: "is_empty"}}},
		Do: []RuleAction{{Type: "set", Attribute: "big", Value: true}}})
	small := rec(t, s, "deal", map[string]any{"name": "s", "amount": 5})
	large := rec(t, s, "deal", map[string]any{"name": "l", "amount": 500})
	if n := s.RunPending(context.Background(), "test"); n != 0 {
		t.Fatalf("not due yet, ran %d", n)
	}
	now = now.Add(61 * time.Minute)
	if n := s.RunPending(context.Background(), "test"); n != 1 {
		t.Fatalf("one matching record, ran %d", n)
	}
	if g, _ := s.GetRecord(member, large.ID); g.Data["big"] != true {
		t.Fatal(g.Data)
	}
	if g, _ := s.GetRecord(member, small.ID); g.Data["big"] != nil {
		t.Fatal(g.Data)
	}
	if n := s.RunPending(context.Background(), "test"); n != 0 {
		t.Fatalf("booked an hour ahead, ran %d", n)
	}
}

func TestRuleAfterPipelineAndOnDelete(t *testing.T) {
	s := releaseDesk(t, healthy(t, 500))
	takeCalls()
	mustRule(t, s, Rule{Slug: "ship_failed", Object: "release", When: When{Event: "pipeline.failed", Pipeline: "ship"},
		Do: []RuleAction{{Type: "uses", Uses: "notify", With: map[string]any{"text": "${record.version} failed: ${event.error}"}}}})
	mustRule(t, s, Rule{Slug: "gone", Object: "release", When: When{Event: "record.deleted"},
		Do: []RuleAction{{Type: "uses", Uses: "notify", With: map[string]any{"text": "deleted ${record.version}"}}}})
	r := rec(t, s, "release", map[string]any{"version": "2.0", "project": "shop"})
	s.Transition(admin, TransitionRequest{Record: r.ID, Transition: "approve"})
	for s.RunPending(context.Background(), "test") > 0 {
	}
	if err := s.DeleteRecord(admin, r.ID); err != nil {
		t.Fatal(err)
	}
	s.RunPending(context.Background(), "test")
	c := takeCalls()
	if len(c) != 2 || !strings.HasPrefix(c[0].With["text"].(string), "2.0 failed: job smoke failed") || c[1].With["text"] != "deleted 2.0" {
		for _, x := range c {
			t.Log(x.With)
		}
		t.Fatal("pipeline failure and deletion both reach rules")
	}
}

func TestRuleValidationAndPower(t *testing.T) {
	s := dealDesk(t)
	bad := map[string]Rule{
		"deploy is a pipeline step": {Slug: "x", Object: "deal", When: When{Event: "record.created"},
			Do: []RuleAction{{Type: "uses", Uses: "deploy"}}},
		"unknown transition": {Slug: "x", Object: "deal", When: When{Event: "record.created"},
			Do: []RuleAction{{Type: "transition", Transition: "lose"}}},
		"status is the workflow's": {Slug: "x", Object: "deal", When: When{Event: "record.created"},
			Do: []RuleAction{{Type: "set", Attribute: "status", Value: "won"}}},
		"bad if": {Slug: "x", Object: "deal", When: When{Event: "record.created"}, If: &Filter{Attr: "nope", Op: "eq", Value: 1},
			Do: []RuleAction{{Type: "clear", Attribute: "a"}}},
		"short schedule": {Slug: "x", Object: "deal", When: When{Every: "10s"}, Do: []RuleAction{{Type: "clear", Attribute: "a"}}},
		"no trigger":     {Slug: "x", Object: "deal", Do: []RuleAction{{Type: "clear", Attribute: "a"}}},
		"no steps":       {Slug: "x", Object: "deal", When: When{Event: "record.created"}},
	}
	for name, r := range bad {
		if _, err := s.DefineRule(admin, r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	ok := Rule{Slug: "x", Object: "deal", When: When{Event: "record.created"}, Do: []RuleAction{{Type: "clear", Attribute: "a"}}}
	if _, err := s.DefineRule(member, ok); !errors.Is(err, ErrForbidden) {
		t.Fatalf("members do not write rules: %v", err)
	}
	mustRule(t, s, ok)
	ok.Disabled = true
	mustRule(t, s, ok)
	rec(t, s, "deal", map[string]any{"name": "quiet"})
	if n := s.RunPending(context.Background(), "test"); n != 0 {
		t.Fatalf("a disabled rule does not run, ran %d", n)
	}
	d := rec(t, s, "deal", map[string]any{"name": "by hand"})
	if _, err := s.TriggerRule(admin, "x", d.ID); err != nil {
		t.Fatal(err)
	}
	if n := s.RunPending(context.Background(), "test"); n != 1 {
		t.Fatalf("manual trigger, ran %d", n)
	}
	if err := s.DeleteRule(admin, "x"); err != nil {
		t.Fatal(err)
	}
}
