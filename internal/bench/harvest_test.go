package bench

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

func harvestDB(t *testing.T) *coord.DB {
	t.Helper()
	db, err := coord.Open(filepath.Join(t.TempDir(), "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, id := range []string{"a1", "a2"} {
		if err := db.RegisterAgent(coord.Agent{ID: id, DisplayName: id}); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

// The replay suite is made of what really went wrong, each case carrying how
// it is known to have gone wrong — and none of it scoreable until somebody
// writes the check.
func TestHarvestTurnsRecordedFailuresIntoDraftCases(t *testing.T) {
	db := harvestDB(t)

	// A goal a reader sent back.
	goal, _ := db.CreateTask(coord.NewTask{
		CreatedBy: "owner", AssignedTo: "a1", Title: "viewer v2",
		Body: "dựng viewer", Acceptance: "1) có test\ncheck: go test ./...",
	})
	c, _ := db.ClaimTask("a1")
	_ = db.FinishTask(c.ID, "a1", coord.TaskCompleted, "xong", c.Attempts)
	goal, _ = db.GetTask(goal.ID)
	peers, _ := db.ListAgents()
	v, err := db.OpenVerification(*goal, peers)
	if err != nil || v == nil {
		t.Fatalf("verification: %+v %v", v, err)
	}
	vc, _ := db.ClaimTask(v.AssignedTo)
	_ = db.FinishTask(vc.ID, v.AssignedTo, coord.TaskRejected, "tiêu chí 1 chưa đạt: không có test cho phần lọc", vc.Attempts)

	// A run the owner stopped to say something else.
	steered, _ := db.CreateTask(coord.NewTask{CreatedBy: "owner", AssignedTo: "a2", Title: "scout video"})
	if _, err := db.ClaimTask("a2"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddFollowUp(steered.ID, "owner", "dừng, chỉ làm video Nhật", true); err != nil {
		t.Fatal(err)
	}

	// A bench case that went wrong is the bench's business, not a lesson.
	bt, _ := db.CreateTask(coord.NewTask{CreatedBy: Creator, AssignedTo: "a1", Title: "bench case"})
	if _, err := db.ClaimTask("a1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddFollowUp(bt.ID, "owner", "dừng lại", true); err != nil {
		t.Fatal(err)
	}

	s, err := Harvest(db, time.Now().Add(-time.Hour), 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Cases) != 2 {
		t.Fatalf("harvested %d cases, want the rejected goal and the interrupted run: %+v", len(s.Cases), s.Cases)
	}
	by := map[string]Case{}
	for _, c := range s.Cases {
		by[c.Source.TaskID] = c
	}
	rejected, ok := by[goal.ID]
	if !ok || rejected.Source.Signal != coord.FailureRejected ||
		!strings.Contains(rejected.Source.Detail, "không có test cho phần lọc") {
		t.Fatalf("the rejected goal was harvested as %+v", rejected)
	}
	if rejected.Check != "go test ./..." {
		t.Errorf("the goal's own check line was not carried into the case: %q", rejected.Check)
	}
	if rejected.Title != "viewer v2" || rejected.Acceptance == "" || !rejected.Draft {
		t.Errorf("case = %+v, want the task as given, marked a draft", rejected)
	}
	cut, ok := by[steered.ID]
	if !ok || cut.Source.Signal != coord.FailureInterrupted || cut.Source.Detail != "dừng, chỉ làm video Nhật" {
		t.Fatalf("the interrupted run was harvested as %+v", cut)
	}

	// Drafts cannot be scored by accident...
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "draft") {
		t.Fatalf("a suite of drafts validated: %v", err)
	}
	// ...and survive a round trip through the file a person edits.
	path := filepath.Join(t.TempDir(), "replay.json")
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadSuiteWithDrafts(path)
	if err != nil || len(loaded.Cases) != 2 {
		t.Fatalf("reload: %+v %v", loaded, err)
	}
	if n := len(loaded.Ready().Cases); n != 0 {
		t.Fatalf("%d drafts counted as ready", n)
	}
	// Once a person has written the check, the case runs like any other.
	loaded.Cases[0].Draft = false
	loaded.Cases[0].Setup, loaded.Cases[0].Check = "git init -q .", "test -d .git"
	ready := loaded.Ready()
	if len(ready.Cases) != 1 {
		t.Fatalf("ready = %d cases, want the finished one", len(ready.Cases))
	}
	if err := ready.Validate(); err != nil {
		t.Fatalf("a finished case does not validate: %v", err)
	}
	if !strings.Contains(HarvestSummary(s), "2 case(s)") {
		t.Errorf("summary: %s", HarvestSummary(s))
	}
}

// Nothing on record is not an error, and not a suite.
func TestHarvestOfAQuietMonthIsEmpty(t *testing.T) {
	s, err := Harvest(harvestDB(t), time.Now().Add(-time.Hour), 50)
	if err != nil || len(s.Cases) != 0 {
		t.Fatalf("harvest = %+v %v", s, err)
	}
}
