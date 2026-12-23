package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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

// One request is one task: the CLI offers no way to file a leveled, parked or
// chained ticket, and a sub-task cannot be split again.
func TestTasksArePlain(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "coord.db")
	for _, flag := range []string{"--level=task", "--backlog", "--after=t_x"} {
		if _, errOut, code := runCLI(t, dbPath, "task", "new", "--title", "x", flag); code == 0 {
			t.Errorf("task new %s was accepted: %s", flag, errOut)
		}
	}
	_, usage, _ := runCLI(t, dbPath, "task", "--help")
	for _, gone := range []string{"--level", "--backlog", "--after", "  plan ", "  start "} {
		if strings.Contains(usage, gone) {
			t.Errorf("task --help still offers %q", gone)
		}
	}

	out, errOut, code := runCLI(t, dbPath, "task", "new", "--title", "parent")
	if code != 0 {
		t.Fatalf("new: %s", errOut)
	}
	parent := strings.TrimSpace(out)
	sub := func(of string) (string, string, int) {
		return runCLI(t, dbPath, "task", "sub", "--parent", of, "--title", "part",
			"--body", "a brief that stands on its own for whoever claims it", "--acceptance", "1. ok")
	}
	out, errOut, code = sub(parent)
	if code != 0 || !strings.Contains(errOut, "wakes you") {
		t.Fatalf("sub: exit %d %s", code, errOut)
	}
	if _, errOut, code := sub(strings.TrimSpace(out)); code != 1 || !strings.Contains(errOut, "not split again") {
		t.Errorf("a sub-task was split again: exit %d %s", code, errOut)
	}
}
