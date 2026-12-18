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

// The dashboard marks a ticket's PR as in review, as `bomclaw task review`
// does, held to the room like tasks.start; and takes it out again.
func TestDashboardMarksATicketInReview(t *testing.T) {
	f := newWSFixture(t)
	task, err := f.deps.Coord.CreateTask(coord.NewTask{CreatedBy: "bomclaw", Title: "fix", Level: "task", ChannelID: f.acmeGe})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.chi, "tasks.review", map[string]any{"id": task.ID, "pr": "12"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("another workspace marking it: %v, want forbidden", err)
	}
	// The API takes a link, the one form the board shows: a number alone, or
	// a link anywhere but a GitHub PR, is refused.
	for _, bad := range []string{"not a pr", "12", "https://evil.example/acme/app/pull/12", "http://github.com/acme/app/pull/12"} {
		if _, err := f.as(f.an, "tasks.review", map[string]any{"id": task.ID, "pr": bad}); err == nil {
			t.Fatalf("PR %q was accepted", bad)
		}
	}
	if _, err := f.as(f.an, "tasks.review", map[string]any{"id": task.ID, "pr": "https://github.com/acme/app/pull/12", "clear": true}); err == nil {
		t.Fatal("pr and clear together were accepted")
	}
	raw, err := f.as(f.an, "tasks.review", map[string]any{"id": task.ID, "pr": "https://github.com/acme/app/pull/12"})
	if err != nil {
		t.Fatal(err)
	}
	var got coord.Task
	_ = json.Unmarshal(raw, &got)
	if got.Stage != coord.StageReview || got.PRURL != "https://github.com/acme/app/pull/12" || got.State != coord.TaskSubmitted {
		t.Fatalf("review: stage %q pr %q state %s", got.Stage, got.PRURL, got.State)
	}
	evs, _ := f.deps.Coord.TaskEvents(task.ID)
	if last := evs[len(evs)-1]; last.AgentID != "an" {
		t.Errorf("review attributed to %q, want the person who clicked", last.AgentID)
	}
	raw, err = f.as(f.an, "tasks.review", map[string]any{"id": task.ID, "clear": true})
	if err != nil {
		t.Fatal(err)
	}
	var cleared coord.Task
	_ = json.Unmarshal(raw, &cleared)
	if cleared.Stage != "" || cleared.PRURL == "" {
		t.Fatalf("cleared: stage %q pr %q", cleared.Stage, cleared.PRURL)
	}
}

func TestTasksReviewIsReachable(t *testing.T) {
	if !memberMethods["tasks.review"] || !DetachedMethods["tasks.review"] {
		t.Fatalf("tasks.review: member=%v detached=%v", memberMethods["tasks.review"], DetachedMethods["tasks.review"])
	}
}

// Marking a review is speaking in the ticket's room: a member of a read-only
// room cannot, its manager can.
func TestAReadOnlyRoomsTicketIsNotMarkedByAMember(t *testing.T) {
	f := newWSFixture(t)
	task, err := f.deps.Coord.CreateTask(coord.NewTask{CreatedBy: "bomclaw", Title: "fix", Level: "task", ChannelID: f.acmeGe})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.deps.Coord.JoinChannel(f.acmeGe, coord.MemberUser, f.binh.AccountID); err != nil {
		t.Fatal(err)
	}
	if err := f.deps.Coord.SetChannelReadOnly(f.acmeGe, true); err != nil {
		t.Fatal(err)
	}
	pr := map[string]any{"id": task.ID, "pr": "https://github.com/acme/app/pull/3"}
	if _, err := f.as(f.binh, "tasks.review", pr); !errors.Is(err, ErrForbidden) {
		t.Fatalf("tasks.review in a read-only room by a member: %v, want forbidden", err)
	}
	if _, err := f.as(f.binh, "tasks.review", map[string]any{"id": task.ID, "clear": true}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("clearing in a read-only room by a member: %v, want forbidden", err)
	}
	if _, err := f.as(f.an, "tasks.review", pr); err != nil {
		t.Fatalf("the workspace owner: %v", err)
	}
}
