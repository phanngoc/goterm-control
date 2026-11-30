package bop

import (
	"context"
	"errors"
	"testing"
)

func TestLinksBothWays(t *testing.T) {
	s := dealDesk(t)
	d := rec(t, s, "deal", map[string]any{"name": "Acme"})
	hidden, err := s.CreateRecord(admin, "deal", map[string]any{"name": "Secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetRecordAccess(admin, hidden.ID, []Grant{{Subject: "user:boss", Level: "edit"}}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*Record{d, hidden} {
		if err := s.AddLink(admin, r.ID, LinkRoom, "ch_sales", "sales"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddLink(member, d.ID, LinkTask, "t1", "Call Acme"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddLink(member, d.ID, LinkTask, "t1", "Call Acme back"); err != nil {
		t.Fatalf("linking twice refreshes: %v", err)
	}
	if err := s.AddLink(member, hidden.ID, LinkTask, "t2", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a record you cannot see cannot be linked: %v", err)
	}
	if err := s.AddLink(member, d.ID, "email", "x", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown kind: %v", err)
	}
	links, err := s.Links(member, d.ID)
	if err != nil || len(links) != 2 || links[0].Kind != LinkRoom || links[1].Title != "Call Acme back" {
		t.Fatalf("%v %+v", err, links)
	}
	// The room's records are the ones the reader may see.
	if got, _ := s.LinkedRecords(member, LinkRoom, "ch_sales", 0); len(got) != 1 || got[0].ID != d.ID {
		t.Fatalf("member: %+v", got)
	}
	if got, _ := s.LinkedRecords(admin, LinkRoom, "ch_sales", 0); len(got) != 2 {
		t.Fatalf("admin: %d", len(got))
	}
	ctx, err := s.Context(member, d.ID)
	if err != nil || len(ctx.Links) != 2 {
		t.Fatalf("the record's context carries its links: %v", err)
	}
	if err := s.RemoveLink(member, d.ID, LinkRoom, "ch_sales"); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveLink(member, d.ID, LinkRoom, "ch_sales"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestFinishedTaskReachesRules(t *testing.T) {
	s := dealDesk(t)
	mustRule(t, s, Rule{Slug: "agent_done", Object: "deal", When: When{Event: "task.finished"},
		If: &Filter{Attr: "amount", Op: "gte", Value: 1},
		Do: []RuleAction{
			{Type: "set", Attribute: "a", Value: "${event.state}: ${event.result}"},
			{Type: "transition", Transition: "win"},
		}})
	d := rec(t, s, "deal", map[string]any{"name": "Acme", "amount": 5})
	if err := s.AddLink(member, d.ID, LinkTask, "t1", "Close Acme"); err != nil {
		t.Fatal(err)
	}
	state := "working"
	s.WatchTasks(func(id string) (string, string, bool) {
		if id != "t1" {
			return "", "", false
		}
		return state, "signed", true
	})
	s.pollTasks()
	if l, _ := s.Links(member, d.ID); l[0].State != "working" {
		t.Fatalf("state followed: %+v", l)
	}
	if n := s.RunPending(context.Background(), "test"); n != 0 {
		t.Fatalf("working is not finished, ran %d", n)
	}
	state = "completed"
	s.lastTaskPoll = s.lastTaskPoll.Add(-taskPollEvery)
	s.pollTasks()
	if n := s.RunPending(context.Background(), "test"); n != 1 {
		t.Fatalf("ran %d", n)
	}
	got, _ := s.GetRecord(member, d.ID)
	if got.Data["a"] != "completed: signed" || got.Data["status"] != "won" {
		t.Fatalf("%v", got.Data)
	}
	// Ended tasks are no longer polled, and the timeline says it finished.
	s.lastTaskPoll = s.lastTaskPoll.Add(-taskPollEvery)
	s.pollTasks()
	evs, _ := s.Events(member, d.ID, 50)
	n := 0
	for _, e := range evs {
		if e.Kind == "task.finished" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("task.finished written %d times", n)
	}
}
