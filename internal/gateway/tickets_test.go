package gateway

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
)

// The dashboard opens a ticket in the backlog and starts it, through the same
// gate as `bomclaw task start`.
func TestDashboardOpensAndStartsATicket(t *testing.T) {
	f := newWSFixture(t)
	raw, err := f.as(f.an, "tasks.create", map[string]any{
		"title": "cấp ticket", "channel_id": f.acmeGe, "level": "task", "backlog": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var task coord.Task
	_ = json.Unmarshal(raw, &task)
	if task.State != coord.TaskBacklog || task.Level != coord.LevelTask || task.Title != "[Task] cấp ticket" {
		t.Fatalf("created: state=%s level=%q title=%q", task.State, task.Level, task.Title)
	}
	if _, err := f.deps.Coord.ClaimTask("bomclaw"); !errors.Is(err, coord.ErrNoTask) {
		t.Fatalf("a backlog ticket was claimable: %v", err)
	}

	// Another workspace cannot start it.
	if _, err := f.as(f.chi, "tasks.start", map[string]any{"id": task.ID}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("another workspace starting it: %v, want forbidden", err)
	}
	// No plan, no acceptance: refused, and the refusal says what is missing.
	_, err = f.as(f.an, "tasks.start", map[string]any{"id": task.ID})
	var gate *coord.StartGateError
	if !errors.As(err, &gate) || !strings.Contains(err.Error(), "plan") || !strings.Contains(err.Error(), "acceptance") {
		t.Fatalf("start without plan: %v", err)
	}

	if err := f.deps.Coord.SetAcceptance(task.ID, "1. ok"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.deps.Coord.PutPlan(task.ID, "bomclaw", []byte("# plan"), ""); err != nil {
		t.Fatal(err)
	}
	raw, err = f.as(f.an, "tasks.start", map[string]any{"id": task.ID})
	if err != nil {
		t.Fatalf("start with plan: %v", err)
	}
	_ = json.Unmarshal(raw, &task)
	if task.State != coord.TaskSubmitted {
		t.Fatalf("started: %s", task.State)
	}
	evs, _ := f.deps.Coord.TaskEvents(task.ID)
	if last := evs[len(evs)-1]; last.AgentID != "an" || last.ToState != coord.TaskSubmitted {
		t.Errorf("start attributed to %q → %s, want the person who clicked", last.AgentID, last.ToState)
	}

	// Without the new fields, tasks.create does what it always did.
	raw, err = f.as(f.an, "tasks.create", map[string]any{"title": "plain", "channel_id": f.acmeGe})
	if err != nil {
		t.Fatal(err)
	}
	var plain coord.Task
	_ = json.Unmarshal(raw, &plain)
	if plain.State != coord.TaskSubmitted || plain.Level != "" {
		t.Fatalf("plain create: state=%s level=%q", plain.State, plain.Level)
	}
}

// tasks.start is a member-facing method, so it must be in both lists: one
// lets a member call it, the other lets the dashboard answer it without an
// agent.
func TestTasksStartIsReachable(t *testing.T) {
	if !memberMethods["tasks.start"] || !DetachedMethods["tasks.start"] {
		t.Fatalf("tasks.start: member=%v detached=%v", memberMethods["tasks.start"], DetachedMethods["tasks.start"])
	}
}
