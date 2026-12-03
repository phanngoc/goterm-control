package chat

import (
	"slices"
	"testing"
)

func TestParseGoal(t *testing.T) {
	cases := []struct {
		in     string
		ok     bool
		kind   GoalKind
		cond   string
		checks []string
	}{
		{"/goal", true, GoalStatus, "", nil},
		{"  /goal  ", true, GoalStatus, "", nil},
		{"/goal clear", true, GoalClear, "", nil},
		{"/goal STOP", true, GoalClear, "", nil},
		{"/goal resume", true, GoalResume, "", nil},
		{"/goal@Goterm_bot clear", true, GoalClear, "", nil},
		{"/goal tests pass", true, GoalSet, "tests pass", nil},
		{"/goal@Goterm_bot tests pass", true, GoalSet, "tests pass", nil},
		{"/goal the build is green\ncheck: go build ./...\n- check: `go test ./...`\nand the docs say so",
			true, GoalSet, "the build is green\nand the docs say so", []string{"go build ./...", "go test ./..."}},
		{"/goals", false, "", "", nil},
		{"/goalkeeper x", false, "", "", nil},
		{"please /goal x", false, "", "", nil},
		{"hello", false, "", "", nil},
	}
	for _, c := range cases {
		got, ok := ParseGoal(c.in)
		if ok != c.ok {
			t.Errorf("ParseGoal(%q) ok = %v, want %v", c.in, ok, c.ok)
			continue
		}
		if !ok {
			continue
		}
		if got.Kind != c.kind || got.Condition != c.cond || !slices.Equal(got.Checks, c.checks) {
			t.Errorf("ParseGoal(%q) = %+v, want kind=%s cond=%q checks=%q", c.in, got, c.kind, c.cond, c.checks)
		}
	}
}

func TestGoalActive(t *testing.T) {
	if !GoalActive("Goal active: x (not yet evaluated)") {
		t.Error("an active goal read as inactive")
	}
	if GoalActive("No goal set") {
		t.Error("no goal read as active")
	}
}
