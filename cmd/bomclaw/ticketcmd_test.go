package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
)

// runCLI runs this test binary as `bomclaw` (TestMain hands it to main when
// BOMCLAW_TEST_CLI=1) against dbPath.
func runCLI(t *testing.T, dbPath string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	return runCLIEnv(t, dbPath, nil, args...)
}

// runCLIEnv is runCLI with extra variables, set after the rest.
func runCLIEnv(t *testing.T, dbPath string, extra []string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, args...)
	// Nothing of the environment this test happens to run in: an agent's turn
	// exports its own room, workspaces root and token, and the command would
	// file the work there.
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "BOMCLAW_") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "BOMCLAW_TEST_CLI=1", "BOMCLAW_COORD_DB="+dbPath,
		"BOMCLAW_ARTIFACTS_DIR="+filepath.Join(filepath.Dir(dbPath), "artifacts"), "BOMCLAW_AGENT_ID=bomclaw")
	cmd.Env = append(cmd.Env, extra...)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		return out.String(), errOut.String(), ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return out.String(), errOut.String(), 0
}

// The ticket workflow end to end through the real commands: a backlog task
// nobody can claim, a start refused until the plan is there, then the queue.
func TestTicketBacklogPlanStartCLI(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "coord.db")

	out, errOut, code := runCLI(t, dbPath, "task", "new", "--title", "cấp ticket", "--level", "task", "--backlog")
	if code != 0 {
		t.Fatalf("task new: exit %d: %s", code, errOut)
	}
	id := strings.TrimSpace(out)
	if !strings.Contains(errOut, "task start --id "+id) {
		t.Errorf("no hint on how the ticket leaves the backlog: %q", errOut)
	}
	if _, errOut, code := runCLI(t, dbPath, "task", "claim", "--agent", "bomclaw3"); code != 2 {
		t.Fatalf("claim with only a backlog task: exit %d (%s), want 2 (nothing claimable)", code, errOut)
	}
	if out, _, _ := runCLI(t, dbPath, "task", "list"); !strings.Contains(out, "LEVEL") ||
		!strings.Contains(out, "backlog  task") || !strings.Contains(out, "[Task] cấp ticket") {
		t.Errorf("list should show state, level and the prefixed title:\n%s", out)
	}

	_, errOut, code = runCLI(t, dbPath, "task", "start", "--id", id)
	if code != 1 || !strings.Contains(errOut, "plan") || !strings.Contains(errOut, "acceptance") {
		t.Fatalf("start without a plan: exit %d, %q — want a refusal naming plan and acceptance", code, errOut)
	}
	if out, _, _ := runCLI(t, dbPath, "task", "show", "--id", id); !strings.Contains(out, "level task") ||
		!strings.Contains(out, "before `bomclaw task start` it needs") {
		t.Errorf("show should say the level and what start needs:\n%s", out)
	}

	plan := filepath.Join(dir, "plan.md")
	if err := os.WriteFile(plan, []byte("# Plan\n- do it\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := runCLI(t, dbPath, "task", "plan", "--id", id, "--file", plan); code != 0 || !strings.Contains(out, "plan v1") {
		t.Fatalf("task plan: exit %d %q %q", code, out, errOut)
	}
	if _, errOut, code := runCLI(t, dbPath, "task", "accept", "--id", id, "--acceptance", "1. ok"); code != 0 {
		t.Fatalf("accept: %s", errOut)
	}
	if out, errOut, code := runCLI(t, dbPath, "task", "start", "--id", id); code != 0 || !strings.Contains(out, "submitted") {
		t.Fatalf("start with plan: exit %d %q %q", code, out, errOut)
	}
	if out, errOut, code := runCLI(t, dbPath, "task", "claim", "--agent", "bomclaw3"); code != 0 || !strings.Contains(out, id) {
		t.Fatalf("claim after start: exit %d %q %q", code, out, errOut)
	}

	db, err := coord.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got, _ := db.GetTask(id); got.State != coord.TaskWorking || got.Level != coord.LevelTask {
		t.Fatalf("after claim: %s %q", got.State, got.Level)
	}
}

// The commands advertise the new flags, which is what the epic's check reads.
func TestTicketFlagsAreDocumented(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "coord.db")
	_, errOut, _ := runCLI(t, dbPath, "task", "new", "--help")
	if !strings.Contains(errOut, "-level") || !strings.Contains(errOut, "-backlog") {
		t.Errorf("task new --help:\n%s", errOut)
	}
	_, errOut, _ = runCLI(t, dbPath, "task", "--help")
	for _, want := range []string{"start", "plan", "--level", "--backlog"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("task --help lacks %q:\n%s", want, errOut)
		}
	}
}

// A parent that blocks on children which are all in the backlog is told it
// will wait until they are started, and how (review M1).
func TestBlockOnBacklogChildrenWarns(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "coord.db")
	out, errOut, code := runCLI(t, dbPath, "task", "new", "--title", "parent")
	if code != 0 {
		t.Fatalf("new: %s", errOut)
	}
	parent := strings.TrimSpace(out)
	if _, errOut, code := runCLI(t, dbPath, "task", "claim"); code != 0 {
		t.Fatalf("claim: %s", errOut)
	}
	out, errOut, code = runCLI(t, dbPath, "task", "sub", "--parent", parent, "--title", "child", "--backlog",
		"--body", "a brief that stands on its own for whoever claims it", "--acceptance", "1. ok")
	if code != 0 {
		t.Fatalf("sub: %s", errOut)
	}
	child := strings.TrimSpace(out)
	if strings.Contains(errOut, "wakes you") {
		t.Errorf("sub promised a wake-up for a child nobody can claim:\n%s", errOut)
	}
	_, errOut, code = runCLI(t, dbPath, "task", "block", "--id", parent, "--on", "children", "--note", "waiting")
	if code != 0 {
		t.Fatalf("block: exit %d %s", code, errOut)
	}
	if !strings.Contains(errOut, "backlog") || !strings.Contains(errOut, "task start --id "+child) {
		t.Errorf("block on backlog-only children should warn and say how to start them:\n%s", errOut)
	}
}
