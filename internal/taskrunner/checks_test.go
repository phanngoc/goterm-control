package taskrunner

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

func TestAChecksVerdictIsItsExitCode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the checks here are sh one-liners")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "built.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := checkTimeout
	checkTimeout = 300 * time.Millisecond
	t.Cleanup(func() { checkTimeout = old })

	results := runChecks(context.Background(), dir, []string{
		"test -f built.txt",                   // run in the project folder
		"echo 'FAIL: TestFilter' >&2; exit 3", // fails, and says why
		"sleep 5",                             // never finishes
	}, nil)
	if len(results) != 3 {
		t.Fatalf("ran %d of 3 checks — they all run, so one rework hears about everything", len(results))
	}
	if !results[0].Passed() {
		t.Errorf("a passing check was recorded as %+v", results[0])
	}
	if results[1].Passed() || results[1].ExitCode != 3 || !strings.Contains(results[1].Output, "FAIL: TestFilter") {
		t.Errorf("a failing check was recorded as %+v", results[1])
	}
	if results[2].Passed() || !strings.Contains(results[2].Problem, "did not finish") {
		t.Errorf("a check that ran out of time was recorded as %+v", results[2])
	}
	if coord.ChecksPassed(results) {
		t.Error("the set passed although two of three did not")
	}
}

// The whole loop: a goal declared done with a check that fails is sent back
// without a reader; fixed, it passes its check and only then is a peer asked.
func TestAGoalsChecksRunBeforeAnybodyReadsIt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the checks here are sh one-liners")
	}
	db := testDB(t)
	for _, id := range []string{"a2", "a3"} {
		if err := db.RegisterAgent(coord.Agent{ID: id, DisplayName: id}); err != nil {
			t.Fatal(err)
		}
	}
	p, err := db.CreateProject("arcade", "", "owner", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	goal, err := db.CreateTask(coord.NewTask{
		CreatedBy: "owner", AssignedTo: "a2", Title: "ship v2", ChannelID: p.ID,
		Acceptance: "1) bản build có mặt\ncheck: test -f dist/app.js",
	})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := db.ClaimTask("a2")
	if err := db.FinishTask(c.ID, "a2", coord.TaskCompleted, "đã build xong", c.Attempts); err != nil {
		t.Fatal(err)
	}

	// The peer's gateway leaves the checks to the agent that did the work:
	// they need the tools it built with, and gateways do not share a PATH.
	peer := New(db, &stubLLM{}, nil, Config{AgentID: "a3", Model: "m", Interval: time.Hour, VerifyGoals: true})
	peer.sweepVerifications()
	peer.runs.Wait()
	if kids, _ := db.Children(goal.ID); len(kids) != 0 {
		t.Fatalf("a peer ran the checks of work it did not do: %+v", kids)
	}

	r := New(db, &stubLLM{}, nil, Config{AgentID: "a2", Model: "m", Interval: time.Hour, VerifyGoals: true})
	r.sweepVerifications()
	r.runs.Wait()

	kids, err := db.Children(goal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(kids) != 1 || kids[0].Kind != coord.KindVerify || kids[0].State != coord.TaskRejected || kids[0].ClaimedBy != coord.CheckerID {
		t.Fatalf("after a failing check: %+v, want one verification rejected by the machine", kids)
	}
	if !strings.Contains(kids[0].Result, "test -f dist/app.js") {
		t.Errorf("the rejection does not name the check that failed: %q", kids[0].Result)
	}

	// The next sweep turns that into rework for whoever did it.
	r.sweepVerifications()
	r.runs.Wait()
	reworks, _ := db.Children(kids[0].ID)
	if len(reworks) != 1 || reworks[0].AssignedTo != "a2" {
		t.Fatalf("rework = %+v, want one for a2", reworks)
	}

	// a2 fixes it and declares the rework done.
	if err := os.MkdirAll(filepath.Join(p.Workspace, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Workspace, "dist", "app.js"), []byte("//"), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err = db.ClaimTask("a2")
	if err != nil || c.ID != reworks[0].ID {
		t.Fatalf("a2 claimed %+v %v, want the rework", c, err)
	}
	if err := db.FinishTask(c.ID, "a2", coord.TaskCompleted, "đã thêm bước build", c.Attempts); err != nil {
		t.Fatal(err)
	}

	r.sweepVerifications()
	r.runs.Wait()
	readings, _ := db.Children(reworks[0].ID)
	if len(readings) != 1 || readings[0].State != coord.TaskSubmitted || readings[0].AssignedTo != "a3" {
		t.Fatalf("after the check passes: %+v, want a reading queued for the peer", readings)
	}
	if !strings.Contains(readings[0].Body, "`test -f dist/app.js` → pass") {
		t.Errorf("the reader is not told the check passed:\n%s", readings[0].Body)
	}
}

// Criteria with no check lines are read by a peer exactly as before.
func TestAGoalWithoutChecksGoesStraightToAReader(t *testing.T) {
	db := testDB(t)
	for _, id := range []string{"a2", "a3"} {
		if err := db.RegisterAgent(coord.Agent{ID: id, DisplayName: id}); err != nil {
			t.Fatal(err)
		}
	}
	goal, _ := db.CreateTask(coord.NewTask{CreatedBy: "owner", AssignedTo: "a2", Title: "viết báo cáo", Acceptance: "1) có số liệu quý 3"})
	c, _ := db.ClaimTask("a2")
	_ = db.FinishTask(c.ID, "a2", coord.TaskCompleted, "xong", c.Attempts)

	r := New(db, &stubLLM{}, nil, Config{AgentID: "a3", Model: "m", Interval: time.Hour, VerifyGoals: true})
	r.sweepVerifications()
	r.runs.Wait()
	kids, _ := db.Children(goal.ID)
	if len(kids) != 1 || kids[0].State != coord.TaskSubmitted || kids[0].AssignedTo != "a3" {
		t.Fatalf("verification = %+v, want one queued for the peer", kids)
	}
}

// A criterion must not be the way around the approval gate. A check that
// falls under a rule is not run — the system would be running, with nobody
// asked, exactly what the rule says needs asking — and it settles nothing.
func TestACheckBehindAnApprovalRuleIsNotRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the checks here are sh one-liners")
	}
	dir := t.TempDir()
	gated := func(command string) (string, bool) {
		return "push to main", strings.Contains(command, "git push")
	}
	results := runChecks(context.Background(), dir, []string{
		"touch ran-the-push && echo git push origin main",
		"touch ran-the-test",
	}, gated)
	if _, err := os.Stat(filepath.Join(dir, "ran-the-push")); err == nil {
		t.Fatal("a check behind an approval rule was run by the system")
	}
	if _, err := os.Stat(filepath.Join(dir, "ran-the-test")); err != nil {
		t.Fatal("an ordinary check next to it was not run")
	}
	if results[0].Skipped == "" || !strings.Contains(results[0].Skipped, "push to main") {
		t.Fatalf("the skipped check is recorded as %+v", results[0])
	}
	if !coord.ChecksPassed(results) {
		t.Error("a check that was not run sent the goal back")
	}
	if out := coord.FormatChecks(results); !strings.Contains(out, "not run") {
		t.Errorf("the reader is not told the check was left to them:\n%s", out)
	}
}

// "pytest: command not found" on this gateway, or a criterion that began
// "Check:" and was a sentence: the shell could not run it, which says nothing
// about the work. It is left to the reader, and does not send the goal back.
func TestACommandTheShellCannotRunIsNotAVerdict(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the checks here are sh one-liners")
	}
	results := runChecks(context.Background(), t.TempDir(), []string{
		"no-such-tool-xyz --version",
		"old files are removed",
		"true",
	}, nil)
	for _, r := range results[:2] {
		if r.Skipped == "" || !r.Passed() {
			t.Errorf("%q was recorded as %+v, want it left to the reader", r.Command, r)
		}
	}
	if !coord.ChecksPassed(results) {
		t.Fatal("a command this machine could not run sent the goal back")
	}
}

// Shutdown kills the check in flight. The ones after it are not started: they
// would run with nobody left to read the verdict.
func TestChecksStopWhenOneIsInterrupted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the checks here are sh one-liners")
	}
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	results := runChecks(ctx, dir, []string{"sleep 5", "touch started-anyway"}, nil)
	if len(results) != 1 || results[0].Problem != problemInterrupted {
		t.Fatalf("results = %+v, want the one interrupted check", results)
	}
	if _, err := os.Stat(filepath.Join(dir, "started-anyway")); err == nil {
		t.Fatal("a check was started after the one before it was interrupted")
	}
}
