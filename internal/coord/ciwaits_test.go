package coord

import (
	"strings"
	"testing"
)

func ciTask(t *testing.T, db *DB) *Task {
	t.Helper()
	if _, err := db.CreateTask(NewTask{CreatedBy: "owner", AssignedTo: "a2", Title: "ship"}); err != nil {
		t.Fatal(err)
	}
	task, err := db.ClaimTask("a2")
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func ciWaitOf(taskID string) CIWait {
	return CIWait{AgentID: "a2", Repo: "o/r", PR: 7, SHA: "abc", TaskID: taskID}
}

func TestACIWaitNeedsASessionAndTheOperatorsWorkspace(t *testing.T) {
	db := testDB(t)
	if _, err := db.AddCIWait(CIWait{AgentID: "a2", Repo: "o/r", PR: 7, SHA: "abc"}); err == nil {
		t.Error("a wait nobody comes back from was accepted")
	}
	task := ciTask(t, db)
	w := ciWaitOf(task.ID)
	w.Deploy = "all"
	if _, err := db.AddCIWait(w); err == nil {
		t.Error("a deploy without the merge was accepted")
	}
	w.Merge, w.Deploy = true, "rm -rf"
	if _, err := db.AddCIWait(w); err == nil {
		t.Error("a deploy mode of its own was accepted")
	}

	// A customer's turn must not reach the operator's GitHub login.
	an := mustAccount(t, db, "an", "")
	acme, err := db.CreateWorkspace("Acme", "", an.ID)
	if err != nil {
		t.Fatal(err)
	}
	room, err := db.CreateChannelIn(acme.ID, "launch", ChannelPublic, "", an.ID, []Member{{Kind: MemberUser, ID: an.ID}})
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := db.PostMessage(NewChannelMessage{ChannelID: room.ID, AuthorKind: MemberUser, AuthorID: an.ID, Body: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddCIWait(CIWait{AgentID: "a2", Repo: "o/r", PR: 7, SHA: "abc", MentionID: m.ID}); err == nil ||
		!strings.Contains(err.Error(), "not available in this workspace") {
		t.Errorf("a customer's room: %v", err)
	}
}

func TestALaterWaitReplacesTheOneBeforeAndRoundsRunOut(t *testing.T) {
	db := testDB(t)
	task := ciTask(t, db)
	for i := 0; i < MaxCIWaitsPerPR; i++ {
		if _, err := db.AddCIWait(ciWaitOf(task.ID)); err != nil {
			t.Fatalf("wait %d: %v", i, err)
		}
		if live, _ := db.LiveCIWaits("a2"); len(live) != 1 {
			t.Fatalf("%d live waits for one pull request", len(live))
		}
	}
	if _, err := db.AddCIWait(ciWaitOf(task.ID)); err == nil {
		t.Error("pushes and waits for ever")
	}
}

func TestAWaitPastItsMergeIsNotReplaced(t *testing.T) {
	db := testDB(t)
	task := ciTask(t, db)
	w, err := db.AddCIWait(ciWaitOf(task.ID))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := db.MoveCIWait(w.ID, CIWaiting, CIDeploying, ""); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, err := db.AddCIWait(ciWaitOf(task.ID)); err == nil {
		t.Error("a second wait dropped a deploy under way")
	}
	if err := db.CancelCIWait(w.ID, "x"); err == nil {
		t.Error("canceled a deploy that is running")
	}
	if ok, _ := db.MoveCIWait(w.ID, CIWaiting, CIMerging, ""); ok {
		t.Error("moved from a state it is not in")
	}
}

// Waiting is not failing: a task may wait for CI more often than it has
// attempts, and goes back to the agent whose CLI holds its conversation.
func TestATaskParkedOnCIComesBackAsOftenAsItWaits(t *testing.T) {
	db := testDB(t)
	task := ciTask(t, db)
	for i := 0; i < task.MaxAttempts+2; i++ {
		run, err := db.StartRun(task.ID, "a2", task.Attempts, "")
		if err != nil {
			t.Fatal(err)
		}
		w, err := db.AddCIWait(ciWaitOf(task.ID))
		if err != nil {
			t.Fatal(err)
		}
		parked, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunBlocked, BlockedOn: BlockedOnCI, Checkpoint: "PR #7 mở"})
		if err != nil || parked.State != TaskBlocked || parked.BlockedOn != BlockedOnCI {
			t.Fatalf("parked = %+v, %v", parked, err)
		}
		if s, _ := db.StrandedCITasks("a2"); len(s) != 0 {
			t.Fatal("stranded while it waits")
		}
		if ok, err := db.WakeTaskOnCI(task.ID, "[ci] đỏ"); !ok || err != nil {
			t.Fatalf("wake: %v %v", ok, err)
		}
		if ok, _ := db.WakeTaskOnCI(task.ID, "again"); ok {
			t.Fatal("woken twice")
		}
		_, _ = db.MoveCIWait(w.ID, CIWaiting, CIDone, "")
		if task, err = db.ClaimTask("a2"); err != nil {
			t.Fatalf("round %d: the task cannot be claimed again: %v", i, err)
		}
		if task.AssignedTo != "a2" || !strings.Contains(task.Checkpoint, "PR #7 mở") || !strings.Contains(task.Checkpoint, "[ci] đỏ") {
			t.Fatalf("came back as %+v", task)
		}
	}
}

func TestATaskParkedWithNothingToWaitForIsFound(t *testing.T) {
	db := testDB(t)
	task := ciTask(t, db)
	run, _ := db.StartRun(task.ID, "a2", task.Attempts, "")
	w, err := db.AddCIWait(ciWaitOf(task.ID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.FinishRun(run.ID, RunOutcome{Liveness: RunBlocked, BlockedOn: BlockedOnCI}); err != nil {
		t.Fatal(err)
	}
	if err := db.CancelCIWait(w.ID, "ngoc"); err != nil {
		t.Fatal(err)
	}
	if s, err := db.StrandedCITasks("a2"); err != nil || len(s) != 1 || s[0] != task.ID {
		t.Errorf("stranded = %v, %v", s, err)
	}
}
