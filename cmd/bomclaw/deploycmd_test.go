package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ngocp/goterm-control/internal/gateway"
)

// deploy.sh appends one row per session that ran it; a session that ran it
// twice into the same restart is resumed once, and a row with nowhere to go
// back to (a terminal) is skipped.
func TestReadDeployWaiters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions")
	rows := "bomclaw\t\tcm_1\n" +
		"bomclaw3\tt_9\t\n" +
		"bomclaw\t\tcm_1\n" +
		"bomclaw2\t\t\n" +
		"\n"
	if err := os.WriteFile(path, []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readDeployWaiters(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []gateway.DeployWaiter{{Agent: "bomclaw", MentionID: "cm_1"}, {Agent: "bomclaw3", TaskID: "t_9"}}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if none, err := readDeployWaiters(filepath.Join(t.TempDir(), "missing")); err != nil || len(none) != 0 {
		t.Errorf("a missing file: %v %v", none, err)
	}
}
