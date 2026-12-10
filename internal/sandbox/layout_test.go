package sandbox

import (
	"path/filepath"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
)

// TestTreeMatchesLayout keeps the folders the sandbox makes and mounts equal
// to the ones coord resolves paths into: a folder coord names that the
// sandbox does not make is one a turn cannot reach.
func TestTreeMatchesLayout(t *testing.T) {
	dir := t.TempDir()
	db, err := coord.Open(filepath.Join(dir, "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	coord.SetWorkspacesRoot(filepath.Join(dir, "ws"))
	defer coord.SetWorkspacesRoot("")
	l, err := db.WorkspaceLayout("w_acme")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, d := range []string{l.Projects, l.Rooms, l.Runs, l.Artifacts, l.Uploads, l.Home, l.Tmp, l.Agents} {
		got[filepath.Base(d)] = true
	}
	if len(got) != len(treeDirs) {
		t.Fatalf("layout has %v, sandbox makes %v", got, treeDirs)
	}
	for _, d := range treeDirs {
		if !got[d] {
			t.Errorf("sandbox makes %s, layout has no such folder", d)
		}
	}
}

// TestAgentDirsMatchLayout keeps a hosted agent's folders the same in the
// sandbox and in coord: the transcripts coord names must be where the sandbox
// lets the agent's turns write.
func TestAgentDirsMatchLayout(t *testing.T) {
	if len(agentDirNames) != len(coord.AgentDirNames) {
		t.Fatalf("sandbox %v, coord %v", agentDirNames, coord.AgentDirNames)
	}
	for i := range agentDirNames {
		if agentDirNames[i] != coord.AgentDirNames[i] {
			t.Fatalf("sandbox %v, coord %v", agentDirNames, coord.AgentDirNames)
		}
	}
}
