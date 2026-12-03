package gateway

import "testing"

func TestGoalLineInARoom(t *testing.T) {
	for in, want := range map[string]string{
		"@bomclaw /goal tests pass":      "/goal tests pass",
		"@bomclaw @bomclaw2 /goal clear": "/goal clear",
		"/goal x\ncheck: go test ./...":  "/goal x\ncheck: go test ./...",
		"  @bomclaw   /goal  ":           "/goal",
	} {
		got, ok := goalLine(in)
		if !ok || got != want {
			t.Errorf("goalLine(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"@bomclaw please /goal x", "@bomclaw", "deploy it", "@bomclaw /goals"} {
		if _, ok := goalLine(in); ok {
			t.Errorf("goalLine(%q) took an ordinary line for a goal", in)
		}
	}
}
