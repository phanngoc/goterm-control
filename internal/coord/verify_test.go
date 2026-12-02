package coord

import (
	"strings"
	"testing"
	"time"
)

func verifyDB(t *testing.T) *DB {
	t.Helper()
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2", "bomclaw3")
	return db
}

// finishedGoal is a root task with criteria that an agent declared done.
func finishedGoal(t *testing.T, db *DB, by, acceptance string) *Task {
	t.Helper()
	g, err := db.CreateTask(NewTask{
		Title: "viewer v2", Body: "dựng viewer", CreatedBy: "owner", Acceptance: acceptance,
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := db.ClaimTask(by)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.FinishTask(c.ID, by, TaskCompleted, "xong rồi", c.Attempts); err != nil {
		t.Fatal(err)
	}
	g, err = db.GetTask(g.ID)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func peers(t *testing.T, db *DB) []Agent {
	t.Helper()
	list, err := db.ListAgents()
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// A goal with criteria gets read by somebody who did not write it. The whole
// value of the check is the distance between the checker and the work — the
// same model reconsidering its own answer is worth nothing.
func TestAFinishedGoalIsReadByAPeer(t *testing.T) {
	db := verifyDB(t)
	goal := finishedGoal(t, db, "bomclaw", "1) tải dưới 2s; 2) có test")

	pending, err := db.NeedsVerification(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].ID != goal.ID {
		t.Fatalf("the goal is not queued for reading: %+v", pending)
	}

	v, err := db.OpenVerification(pending[0], peers(t, db))
	if err != nil || v == nil {
		t.Fatalf("no verification opened: %+v %v", v, err)
	}
	if v.AssignedTo == "bomclaw" {
		t.Fatal("the agent that did the work was asked to check it — that is the same model\n" +
			"with the same context reconsidering its own answer")
	}
	if v.Kind != KindVerify || v.ParentID != goal.ID || v.ContextID != goal.ContextID {
		t.Errorf("the verification is not attached to its goal: %+v", v)
	}
	if !strings.Contains(v.Body, "tải dưới 2s") {
		t.Error("the checker was not given the criteria it is meant to check")
	}

	// Once opened, it is not opened again.
	again, err := db.NeedsVerification(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 {
		t.Fatalf("the same goal was queued for a second reading: %+v", again)
	}
}

// A goal with no criteria has nothing to be read against, and a child's bar
// belongs to its parent, which already saw it when it woke.
func TestOnlyGoalsWithCriteriaAreRead(t *testing.T) {
	db := verifyDB(t)
	finishedGoal(t, db, "bomclaw", "")

	pending, err := db.NeedsVerification(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("a goal with no criteria was queued for reading: %+v", pending)
	}
}

// Nobody else to ask is a reason to leave the goal plainly unverified, not to
// stamp it with a check worth nothing.
func TestAGoalIsNotCheckedByTheAgentThatDidIt(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	goal := finishedGoal(t, db, "bomclaw", "phải có test")

	v, err := db.OpenVerification(*goal, peers(t, db))
	if err != nil {
		t.Fatal(err)
	}
	if v != nil {
		t.Fatalf("with one agent on the machine it checked its own work: %+v", v)
	}
}

// The heart of it: a rejection must not touch the goal. Terminal states are
// immutable here — that came from A2A with the state names — so the tree gains
// a new open task instead, which is A2A's own rule for this situation.
func TestARejectionOpensNewWorkAndLeavesTheGoalFinished(t *testing.T) {
	db := verifyDB(t)
	goal := finishedGoal(t, db, "bomclaw", "1) tải dưới 2s; 2) có test")
	v, err := db.OpenVerification(*goal, peers(t, db))
	if err != nil || v == nil {
		t.Fatalf("verification: %+v %v", v, err)
	}

	// The checker reads it and says no.
	c, err := db.ClaimTask(v.AssignedTo)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.FinishTask(c.ID, v.AssignedTo, TaskRejected,
		"tiêu chí 2 chưa đạt: không có test nào cho phần lọc", c.Attempts); err != nil {
		t.Fatal(err)
	}

	rejected, err := db.RejectedVerifications(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rejected) != 1 {
		t.Fatalf("the rejection was not picked up: %+v", rejected)
	}
	follow, err := db.FollowUpRejection(rejected[0], time.Now())
	if err != nil || follow == nil {
		t.Fatalf("no follow-up work: %+v %v", follow, err)
	}

	// The goal is untouched.
	after, err := db.GetTask(goal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.State != TaskCompleted {
		t.Fatalf("the rejection moved the goal out of a terminal state (%s) — nothing else in\n"+
			"this package does that, and the immutability is deliberate", after.State)
	}

	// But the TREE is no longer finished, which is the true statement.
	p, err := db.ContextProgress(goal.ContextID)
	if err != nil {
		t.Fatal(err)
	}
	if p.Done() {
		t.Fatal("the tree still reports itself finished although its goal was rejected")
	}
	if follow.AssignedTo != "bomclaw" {
		t.Errorf("the rework went to %q, not the agent that did the original", follow.AssignedTo)
	}
	if follow.ContextID != goal.ContextID {
		t.Error("the rework landed outside the goal's tree, so its budget does not apply")
	}
	if !strings.Contains(follow.Body, "không có test nào") {
		t.Error("the rework does not carry the checker's words, so it has to guess what was wrong")
	}
	if follow.Acceptance != goal.Acceptance {
		t.Error("the rework lost the criteria it will be judged against")
	}
}

// Three gateways run this sweep. The loser must not open a second copy of the
// same work.
func TestOneRejectionOpensOneFollowUp(t *testing.T) {
	db := verifyDB(t)
	goal := finishedGoal(t, db, "bomclaw", "phải có test")
	v, err := db.OpenVerification(*goal, peers(t, db))
	if err != nil || v == nil {
		t.Fatal(err)
	}
	c, _ := db.ClaimTask(v.AssignedTo)
	if err := db.FinishTask(c.ID, v.AssignedTo, TaskRejected, "thiếu test", c.Attempts); err != nil {
		t.Fatal(err)
	}
	rejected, _ := db.RejectedVerifications(10)

	first, err := db.FollowUpRejection(rejected[0], time.Now())
	if err != nil || first == nil {
		t.Fatalf("first: %+v %v", first, err)
	}
	second, err := db.FollowUpRejection(rejected[0], time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if second != nil {
		t.Fatalf("a second sweep opened a duplicate rework: %s and %s", first.ID, second.ID)
	}
	left, err := db.RejectedVerifications(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("the handled rejection is still queued: %+v", left)
	}
}

// A passed reading changes nothing and opens nothing.
func TestAPassLeavesEverythingAlone(t *testing.T) {
	db := verifyDB(t)
	goal := finishedGoal(t, db, "bomclaw", "phải có test")
	v, err := db.OpenVerification(*goal, peers(t, db))
	if err != nil || v == nil {
		t.Fatal(err)
	}
	c, _ := db.ClaimTask(v.AssignedTo)
	if err := db.FinishTask(c.ID, v.AssignedTo, TaskCompleted, "pass: đã chạy test", c.Attempts); err != nil {
		t.Fatal(err)
	}
	rejected, err := db.RejectedVerifications(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rejected) != 0 {
		t.Fatalf("a pass was treated as a rejection: %+v", rejected)
	}
	p, err := db.ContextProgress(goal.ContextID)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Done() {
		t.Error("a verified goal left the tree looking unfinished")
	}
}

// And the verification itself is never verified, or the system would spend a
// turn checking its own checking, forever.
func TestAVerificationIsNotItselfVerified(t *testing.T) {
	db := verifyDB(t)
	goal := finishedGoal(t, db, "bomclaw", "phải có test")
	v, err := db.OpenVerification(*goal, peers(t, db))
	if err != nil || v == nil {
		t.Fatal(err)
	}
	c, _ := db.ClaimTask(v.AssignedTo)
	if err := db.FinishTask(c.ID, v.AssignedTo, TaskCompleted, "pass", c.Attempts); err != nil {
		t.Fatal(err)
	}
	pending, err := db.NeedsVerification(10)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pending {
		if p.Kind == KindVerify {
			t.Fatalf("a verification was queued to be verified: %s", p.ID)
		}
	}
}

// Criteria were meant to be written by whoever scoped the work, and for the
// first eighty-nine tasks nobody did. Asking at the entry point helped; this is
// the other half — the agent about to do a goal writes what done means.
func TestAGoalWithoutABarCanBeGivenOne(t *testing.T) {
	db := verifyDB(t)
	goal, err := db.CreateTask(NewTask{Title: "việc lớn", CreatedBy: "bomclaw"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetAcceptance(goal.ID, "1) chạy được; 2) có test"); err != nil {
		t.Fatal(err)
	}
	after, err := db.GetTask(goal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Acceptance == "" {
		t.Fatal("the bar was not written")
	}
	// And it is now in the verification queue, which it was not before.
	if _, err := db.conn.Exec(`UPDATE tasks SET state = ? WHERE id = ?`, TaskCompleted, goal.ID); err != nil {
		t.Fatal(err)
	}
	pending, err := db.NeedsVerification(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 {
		t.Fatalf("a goal that gained criteria is still not checked: %+v", pending)
	}
}

// Write-once. An agent that can rewrite the bar it is judged against while
// being judged is not being judged — and the rejection path exists precisely so
// that falling short is answered with more work, not a lower bar.
func TestTheBarCannotBeLoweredOnceItIsSet(t *testing.T) {
	db := verifyDB(t)
	goal, err := db.CreateTask(NewTask{
		Title: "việc lớn", CreatedBy: "bomclaw", Acceptance: "1) chạy được; 2) có test",
	})
	if err != nil {
		t.Fatal(err)
	}
	err = db.SetAcceptance(goal.ID, "1) chạy được")
	if err == nil {
		t.Fatal("an agent lowered the bar it was about to be judged against")
	}
	if !strings.Contains(err.Error(), "already has criteria") {
		t.Errorf("the refusal does not say why: %v", err)
	}
	after, _ := db.GetTask(goal.ID)
	if !strings.Contains(after.Acceptance, "có test") {
		t.Fatal("the original criteria were overwritten anyway")
	}
	if err := db.SetAcceptance(goal.ID, "   "); err == nil {
		t.Error("empty criteria were accepted as a definition of done")
	}
}

// rejectAndFollowUp drives one reading of subject to a rejection and returns
// the work that rejection opened.
func rejectAndFollowUp(t *testing.T, db *DB, subject *Task, words string) *Task {
	t.Helper()
	v, err := db.OpenVerification(*subject, peers(t, db))
	if err != nil || v == nil {
		t.Fatalf("verification of %s: %+v %v", subject.ID, v, err)
	}
	c, err := db.ClaimTask(v.AssignedTo)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.FinishTask(c.ID, v.AssignedTo, TaskRejected, words, c.Attempts); err != nil {
		t.Fatal(err)
	}
	rejected, err := db.RejectedVerifications(10)
	if err != nil || len(rejected) != 1 {
		t.Fatalf("rejections = %+v %v, want exactly the one just made", rejected, err)
	}
	follow, err := db.FollowUpRejection(rejected[0], time.Now())
	if err != nil || follow == nil {
		t.Fatalf("no follow-up for %s: %+v %v", v.ID, follow, err)
	}
	return follow
}

// finish has agent claim its next task and declare it done.
func finish(t *testing.T, db *DB, agent, wantID string) *Task {
	t.Helper()
	c, err := db.ClaimTask(agent)
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != wantID {
		t.Fatalf("%s claimed %s, want %s", agent, c.ID, wantID)
	}
	if err := db.FinishTask(c.ID, agent, TaskCompleted, "đã sửa", c.Attempts); err != nil {
		t.Fatal(err)
	}
	done, err := db.GetTask(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	return done
}

// The loop a rejection opens has to close. A rework is the same agent saying
// "done" a second time about the thing a peer just found short — the one
// declaration in the system with a known reason to doubt it — and until this
// it was the one declaration nobody read: 10 of 191 readings came back
// negative, and none of the ten fixes was ever looked at.
func TestAReworkIsReadAgain(t *testing.T) {
	db := verifyDB(t)
	goal := finishedGoal(t, db, "bomclaw", "1) có test; 2) tải dưới 2s")
	rework := rejectAndFollowUp(t, db, goal, "tiêu chí 1 chưa đạt: không có test")
	rework = finish(t, db, "bomclaw", rework.ID)

	pending, err := db.NeedsVerification(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].ID != rework.ID {
		t.Fatalf("awaiting verification = %+v, want the finished rework %s", pending, rework.ID)
	}

	v, err := db.OpenVerification(pending[0], peers(t, db))
	if err != nil || v == nil {
		t.Fatalf("second reading: %+v %v", v, err)
	}
	if v.AssignedTo == "bomclaw" {
		t.Error("the rework is being read by the agent that did it")
	}
	if !strings.Contains(v.Body, "không có test") {
		t.Error("the second reader is not told what the first one found short")
	}
	// Read once, like a goal.
	if again, _ := db.NeedsVerification(10); len(again) != 0 {
		t.Errorf("the rework is queued for a second reading while the first is open: %+v", again)
	}
}

// Fix-verify-fix cannot run forever, and it must not end in silence either.
// After MaxReworkRounds fixes that still fall short, the next step belongs to
// a person: the follow-up is opened already waiting on them, asking the one
// thing they can decide.
func TestReworkStopsAtAPersonNotAtSilence(t *testing.T) {
	db := verifyDB(t)
	subject := finishedGoal(t, db, "bomclaw", "phải có test")
	for round := 1; round <= MaxReworkRounds; round++ {
		rework := rejectAndFollowUp(t, db, subject, "vẫn chưa có test")
		if rework.State != TaskSubmitted {
			t.Fatalf("rework %d was opened %s, want it in the queue", round, rework.State)
		}
		subject = finish(t, db, "bomclaw", rework.ID)
	}

	last := rejectAndFollowUp(t, db, subject, "vòng 2 vẫn chưa có test cho phần lọc")
	if last.State != TaskBlocked || last.BlockedOn != BlockedOnHuman {
		t.Fatalf("after %d reworks the next one is %s/%s, want blocked on a person",
			MaxReworkRounds, last.State, last.BlockedOn)
	}
	if !strings.Contains(last.Question, "vòng 2 vẫn chưa có test") {
		t.Errorf("the person is asked %q — without the checker's words they cannot decide", last.Question)
	}
	if _, err := db.ClaimTask("bomclaw"); err != ErrNoTask {
		t.Errorf("a task waiting on a person was claimable (err=%v)", err)
	}

	// Their answer puts it back in the queue with the decision attached.
	if err := db.UnblockTask(last.ID, "owner", "chấp nhận, bỏ tiêu chí test cho phần lọc"); err != nil {
		t.Fatal(err)
	}
	back, err := db.ClaimTask("bomclaw")
	if err != nil || back.ID != last.ID {
		t.Fatalf("the answered rework did not come back: %+v %v", back, err)
	}
	if !strings.Contains(back.Checkpoint, "chấp nhận, bỏ tiêu chí") {
		t.Errorf("the person's decision did not reach the run: %q", back.Checkpoint)
	}
}

// Reworks that finished before this existed stay as they were: reading a
// month-old fix now would reopen work nobody is waiting for.
func TestOldReworksAreNotDugUp(t *testing.T) {
	db := verifyDB(t)
	goal := finishedGoal(t, db, "bomclaw", "phải có test")
	rework := rejectAndFollowUp(t, db, goal, "chưa có test")
	rework = finish(t, db, "bomclaw", rework.ID)

	// The feature arrives after that rework was finished.
	if err := db.SetMeta(reworkVerifySinceKey, ts(time.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	pending, err := db.NeedsVerification(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("a rework from before the cutoff was queued for reading: %+v", pending)
	}
}

// A reading of somebody's report is the weakest check available. The checker
// is asked to run what can be run and to cite it, and — because it stands in
// the tree's scratch folder, not the project — is told where the work is.
func TestTheCheckerIsToldToRunThingsAndWhereTheWorkIs(t *testing.T) {
	db := verifyDB(t)
	p, err := db.CreateProject("arcade", "", "owner", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	g, err := db.CreateTask(NewTask{
		Title: "ship v2", CreatedBy: "owner", ChannelID: p.ID, Acceptance: "1) go test xanh",
	})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := db.ClaimTask("bomclaw")
	if err := db.FinishTask(c.ID, "bomclaw", TaskCompleted, "test đã xanh", c.Attempts); err != nil {
		t.Fatal(err)
	}
	g, _ = db.GetTask(g.ID)
	v, err := db.OpenVerification(*g, peers(t, db))
	if err != nil || v == nil {
		t.Fatalf("verification: %+v %v", v, err)
	}
	if !strings.Contains(v.Body, p.Workspace) {
		t.Errorf("the checker is not told where the work is (%s):\n%s", p.Workspace, v.Body)
	}
	for _, want := range []string{"Run it yourself", "A command that fails is a criterion not met", "Change nothing"} {
		if !strings.Contains(v.Body, want) {
			t.Errorf("the checker's brief does not say %q", want)
		}
	}
}
