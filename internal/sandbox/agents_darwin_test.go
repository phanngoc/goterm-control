package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/egress"
)

// TestDarwinHostedAgentsAreApart runs a hosted agent's turn and checks that
// it works in its own folder, with its own home, and cannot read another
// agent's of the same workspace (owner decision 2, 2026-12-10).
func TestDarwinHostedAgentsAreApart(t *testing.T) {
	root := t.TempDir()
	m, err := New(Config{Enabled: true, Root: root}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	peer := filepath.Join(root, "w_acme", "agents", "qa-acme", "home")
	if err := os.MkdirAll(peer, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(peer, "MEMORY.md"), []byte("peer secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	mine := filepath.Join(root, "w_acme", "agents", "claude-acme")
	script := strings.Join([]string{
		`cat ` + filepath.Join(peer, "MEMORY.md") + ` 2>/dev/null && echo LEAK-PEER || echo DENIED-PEER`,
		`echo kept > ` + filepath.Join(mine, "state", "x") + ` && echo OWN-OK`,
		`echo "HOME=$HOME"`,
	}, "\n")
	room := filepath.Join(root, "w_acme", "rooms", "room-x")
	p, err := m.Prepare(egress.Scope{Workspace: "w_acme", Agent: "claude-acme", Hosted: true}, "/bin/sh", []string{"-c", script}, room,
		append(os.Environ(), "ANTHROPIC_API_KEY=sk-ant-oat01-TEST"))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	cmd := exec.Command(p.Path, p.Args[1:]...)
	cmd.Dir, cmd.Env = p.Dir, p.Env
	out, _ := cmd.CombinedOutput()
	got := string(out)
	for _, want := range []string{"DENIED-PEER", "OWN-OK"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "LEAK") {
		t.Errorf("leak:\n%s", got)
	}
	if !strings.Contains(got, "HOME="+filepath.Join(mine, "home")) && !strings.Contains(got, "/agents/claude-acme/home") {
		t.Errorf("home is not the agent's own:\n%s", got)
	}
}
