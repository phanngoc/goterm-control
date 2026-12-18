package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// Dependencies through the real commands: B --after A waits, a cycle and an
// unknown id are refused, show/tree say what B waits for, and B is claimed
// once A is done.
func TestAfterCLI(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "coord.db")
	newTask := func(args ...string) string {
		t.Helper()
		out, errOut, code := runCLI(t, dbPath, append([]string{"task", "new"}, args...)...)
		if code != 0 {
			t.Fatalf("task new %v: exit %d: %s", args, code, errOut)
		}
		return strings.TrimSpace(out)
	}

	a := newTask("--title", "A", "--to", "bomclaw2")
	out, errOut, code := runCLI(t, dbPath, "task", "new", "--title", "B", "--after", a)
	if code != 0 {
		t.Fatalf("task new --after: exit %d: %s", code, errOut)
	}
	b := strings.TrimSpace(out)
	if !strings.Contains(errOut, "waits for 1") || !strings.Contains(errOut, "sau: "+a+" (submitted)") {
		t.Errorf("no word on what B waits for: %q", errOut)
	}
	if _, errOut, code := runCLI(t, dbPath, "task", "claim", "--agent", "bomclaw3"); code != 2 {
		t.Fatalf("B claimed while A is open: exit %d (%s), want 2", code, errOut)
	}

	if _, errOut, code := runCLI(t, dbPath, "task", "after", "--id", a, "--on", b); code != 1 || !strings.Contains(errOut, "cycle") {
		t.Fatalf("A after B (B is after A): exit %d %q, want a cycle refusal", code, errOut)
	}
	if _, errOut, code := runCLI(t, dbPath, "task", "new", "--title", "C", "--after", "t_nope"); code != 1 || !strings.Contains(errOut, "t_nope") {
		t.Fatalf("--after an unknown id: exit %d %q", code, errOut)
	}

	if out, _, _ := runCLI(t, dbPath, "task", "show", "--id", b); !strings.Contains(out, "sau: "+a+" (submitted) A") {
		t.Errorf("show B should say it comes after A:\n%s", out)
	}
	if out, _, _ := runCLI(t, dbPath, "task", "show", "--id", a); !strings.Contains(out, "chờ ticket này: "+b+" (submitted) B") {
		t.Errorf("show A should say B waits for it:\n%s", out)
	}

	if out, errOut, code := runCLI(t, dbPath, "task", "claim", "--agent", "bomclaw2"); code != 0 || !strings.Contains(out, a) {
		t.Fatalf("claim A: exit %d %q %q", code, out, errOut)
	}
	if _, errOut, code := runCLI(t, dbPath, "task", "done", "--id", a, "--agent", "bomclaw2", "--result", "ok"); code != 0 {
		t.Fatalf("done A: %s", errOut)
	}
	if out, errOut, code := runCLI(t, dbPath, "task", "claim", "--agent", "bomclaw3"); code != 0 || !strings.Contains(out, b) {
		t.Fatalf("B not claimed once A completed: exit %d %q %q", code, out, errOut)
	}
}

// A dependency that failed holds the ticket after it, and show/tree say so
// with the way out; dropping the dependency releases it.
func TestAfterFailedDependencyWarnsCLI(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "coord.db")
	out, _, _ := runCLI(t, dbPath, "task", "new", "--title", "D", "--to", "bomclaw2")
	d := strings.TrimSpace(out)
	out, _, _ = runCLI(t, dbPath, "task", "new", "--title", "E", "--to", "bomclaw3", "--after", d, "--context", "ctx_after_test")
	e := strings.TrimSpace(out)
	if _, errOut, code := runCLI(t, dbPath, "task", "claim", "--agent", "bomclaw2"); code != 0 {
		t.Fatalf("claim D: %s", errOut)
	}
	if _, errOut, code := runCLI(t, dbPath, "task", "fail", "--id", d, "--agent", "bomclaw2", "--result", "broke"); code != 0 {
		t.Fatalf("fail D: %s", errOut)
	}
	if _, _, code := runCLI(t, dbPath, "task", "claim", "--agent", "bomclaw3"); code != 2 {
		t.Fatalf("E ran after D failed: exit %d", code)
	}
	out, _, _ = runCLI(t, dbPath, "task", "show", "--id", e)
	for _, want := range []string{"sau: " + d + " (failed)", "⚠ không tự chạy: " + d + " đã failed",
		"task resume --id " + d, "task after --id " + e + " --drop " + d} {
		if !strings.Contains(out, want) {
			t.Errorf("show E lacks %q:\n%s", want, out)
		}
	}
	if out, _, _ := runCLI(t, dbPath, "task", "tree", "--id", e); !strings.Contains(out, "sau: "+d+" (failed)") ||
		!strings.Contains(out, "⚠ không tự chạy") {
		t.Errorf("tree should show E's dependency and the warning:\n%s", out)
	}

	if out, errOut, code := runCLI(t, dbPath, "task", "after", "--id", e, "--drop", d); code != 0 || !strings.Contains(out, "waits for nothing") {
		t.Fatalf("drop: exit %d %q %q", code, out, errOut)
	}
	if out, errOut, code := runCLI(t, dbPath, "task", "claim", "--agent", "bomclaw3"); code != 0 || !strings.Contains(out, e) {
		t.Fatalf("E after its dependency was dropped: exit %d %q %q", code, out, errOut)
	}
}

func TestAfterFlagIsDocumented(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "coord.db")
	for _, sub := range []string{"new", "sub"} {
		if _, errOut, _ := runCLI(t, dbPath, "task", sub, "--help"); !strings.Contains(errOut, "-after") {
			t.Errorf("task %s --help lacks -after:\n%s", sub, errOut)
		}
	}
	if _, errOut, _ := runCLI(t, dbPath, "task", "--help"); !strings.Contains(errOut, "--after") || !strings.Contains(errOut, "after  --id") {
		t.Errorf("task --help lacks after:\n%s", errOut)
	}
}
