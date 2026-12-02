package coord

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// Criteria say how to settle themselves on lines of their own, and only
// there: a sentence that happens to contain the word is not a command.
func TestChecksAreTheCheckLinesOfTheCriteria(t *testing.T) {
	acceptance := "1) trang tải dưới 2 giây\n" +
		"2) có test — check kỹ phần lọc\n" +
		"check: go test ./...\n" +
		"  - Check: `curl -sf http://localhost:3000/health`\n" +
		"check:\n"
	got := Checks(acceptance)
	want := []string{"go test ./...", "curl -sf http://localhost:3000/health"}
	if !slices.Equal(got, want) {
		t.Fatalf("checks = %q, want %q", got, want)
	}
	if n := len(Checks(strings.Repeat("check: true\n", 30))); n != MaxChecks {
		t.Fatalf("%d checks accepted, want the cap of %d", n, MaxChecks)
	}
	if got := Checks("1) không có lệnh nào"); len(got) != 0 {
		t.Fatalf("checks = %q from criteria that name none", got)
	}
}

// Three gateways sweep for goals to verify. One runs a goal's checks; a claim
// left behind by a gateway that died is taken over.
func TestOneGatewayRunsAGoalsChecks(t *testing.T) {
	db := testDB(t)
	now := time.Now()
	first, err := db.ClaimChecks("t_goal", now, time.Hour)
	if err != nil || !first {
		t.Fatalf("first claim: %v %v", first, err)
	}
	if again, _ := db.ClaimChecks("t_goal", now.Add(time.Minute), time.Hour); again {
		t.Fatal("a second gateway claimed checks that are being run")
	}
	if late, _ := db.ClaimChecks("t_goal", now.Add(2*time.Hour), time.Hour); !late {
		t.Fatal("a claim two hours old was not taken over")
	}
	if err := db.ReleaseChecks("t_goal"); err != nil {
		t.Fatal(err)
	}
	if back, _ := db.ClaimChecks("t_goal", now.Add(2*time.Hour+time.Second), time.Hour); !back {
		t.Fatal("a released claim could not be taken")
	}
}

// A goal whose own check fails goes back with the command's output, through
// the same rejection path a reader's "no" takes — and without a reader.
func TestAFailedCheckSendsTheGoalBackWithItsOutput(t *testing.T) {
	db := verifyDB(t)
	goal := finishedGoal(t, db, "bomclaw", "1) có test\ncheck: go test ./...")
	results := []CheckResult{
		{Command: "go test ./...", ExitCode: 1, Output: "--- FAIL: TestFilter\n    filter_test.go:12: got 3, want 2"},
	}
	v, err := db.RejectByChecks(*goal, results)
	if err != nil {
		t.Fatal(err)
	}
	if v.State != TaskRejected || v.Kind != KindVerify || v.ParentID != goal.ID {
		t.Fatalf("verification = %+v, want a rejected reading of the goal", v)
	}
	if _, err := db.ClaimTask(CheckerID); err != ErrNoTask {
		t.Errorf("the machine's verdict is sitting in the queue as claimable work (%v)", err)
	}
	// It is not read a second time by a peer...
	if pending, _ := db.NeedsVerification(10); len(pending) != 0 {
		t.Fatalf("a goal already rejected by its checks is queued for a reader: %+v", pending)
	}
	// ...and the rework carries what failed.
	rejected, err := db.RejectedVerifications(10)
	if err != nil || len(rejected) != 1 {
		t.Fatalf("rejections = %+v %v", rejected, err)
	}
	rework, err := db.FollowUpRejection(rejected[0], time.Now())
	if err != nil || rework == nil {
		t.Fatalf("no rework: %+v %v", rework, err)
	}
	for _, want := range []string{"go test ./...", "exit 1", "filter_test.go:12: got 3, want 2"} {
		if !strings.Contains(rework.Body, want) {
			t.Errorf("the rework does not say %q:\n%s", want, rework.Body)
		}
	}
	if rework.AssignedTo != "bomclaw" {
		t.Errorf("the rework went to %q", rework.AssignedTo)
	}
}

// When the checks pass, the reader is told what is already settled.
func TestAReaderIsToldWhatTheChecksSettled(t *testing.T) {
	db := verifyDB(t)
	goal := finishedGoal(t, db, "bomclaw", "1) có test\ncheck: go test ./...")
	v, err := db.OpenVerificationAfterChecks(*goal, peers(t, db),
		[]CheckResult{{Command: "go test ./...", ExitCode: 0}})
	if err != nil || v == nil {
		t.Fatalf("verification: %+v %v", v, err)
	}
	if !strings.Contains(v.Body, "`go test ./...` → pass") || !strings.Contains(v.Body, "do not run them again") {
		t.Fatalf("the reader is not told the checks passed:\n%s", v.Body)
	}
}

func TestFormatChecksShowsOutputOnlyForWhatFailed(t *testing.T) {
	out := FormatChecks([]CheckResult{
		{Command: "make build", ExitCode: 0, Output: "ok"},
		{Command: "make test", ExitCode: 2, Output: "FAIL pkg/x"},
		{Command: "make e2e", Problem: "did not finish in 10m0s", Output: "still waiting"},
	})
	if strings.Contains(out, "\n  ok\n") {
		t.Errorf("a passing check's output is noise:\n%s", out)
	}
	for _, want := range []string{"`make build` → pass", "`make test` → exit 2", "FAIL pkg/x", "`make e2e` → did not finish in 10m0s", "still waiting"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
