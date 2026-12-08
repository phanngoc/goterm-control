package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/egress"
)

// TestDarwinHomeIsShut runs a shell in a customer's sandbox with a home laid
// out like the operator's: the shared tree every workspace's artifacts and
// run folders were in, the agents' own workspaces, another customer's tree.
// None of it may be read or written; the turn's own tree may, and a toolchain
// on the PATH may be read.
func TestDarwinHomeIsShut(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	write := func(rel, body string) string {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	notes := write("goterm-shared/NOTES.md", "operator")
	run := write("goterm-shared/runs/ctx_1/out.txt", "other task")
	agentWS := write("goterm-workspace-3/ml/README.md", "agent 3")
	other := write("bomclaw-ws/w_other/projects/p/plan.txt", "theirs")
	tool := write(".nvm/versions/node/v1/bin/tool.txt", "toolchain")
	t.Setenv("PATH", filepath.Join(home, ".nvm/versions/node/v1/bin")+":/usr/bin:/bin")

	m, err := New(Config{Enabled: true, Root: filepath.Join(home, "bomclaw-ws")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	check := func(label, path string) string {
		return `cat ` + path + ` >/dev/null 2>&1 && echo LEAK-` + label + ` || echo DENIED-` + label
	}
	script := strings.Join([]string{
		check("NOTES", notes), check("RUN", run), check("AGENT", agentWS), check("OTHER", other),
		`echo x > ` + filepath.Join(home, "goterm-shared", "planted") + ` 2>/dev/null && echo LEAK-WRITE || echo DENIED-WRITE`,
		`cat ` + tool + ` && echo`,
		`echo mine > "$BOMCLAW_WORKSPACE_DIR/runs/ctx_9.txt" && cat "$BOMCLAW_WORKSPACE_DIR/runs/ctx_9.txt"`,
		`echo tmp > "$TMPDIR/t" && cat "$TMPDIR/t"`,
	}, "\n")
	room := filepath.Join(home, "bomclaw-ws", "w_acme", "rooms", "general")
	p, err := m.Prepare(egress.Scope{Workspace: "w_acme"}, "/bin/sh", []string{"-c", script}, room,
		append(os.Environ(), "ANTHROPIC_API_KEY=sk-ant-api03-x"))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	cmd := exec.Command(p.Path, p.Args[1:]...)
	cmd.Dir, cmd.Env = p.Dir, p.Env
	out, _ := cmd.CombinedOutput()
	got := string(out)
	for _, want := range []string{"DENIED-NOTES", "DENIED-RUN", "DENIED-AGENT", "DENIED-OTHER", "DENIED-WRITE",
		"toolchain", "mine", "tmp"} {
		if !strings.Contains(got, want) {
			t.Errorf("want %s in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "LEAK") {
		t.Errorf("a fence leaked:\n%s", got)
	}
}

func TestPrepareRefusesAFolderOutsideTheTree(t *testing.T) {
	root := t.TempDir()
	m, err := New(Config{Enabled: true, Root: root}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, dir := range []string{"/somewhere/room-x", filepath.Join(root, "w_other", "projects", "p"), filepath.Join(root, "w_acme", "..", "w_other")} {
		if _, err := m.Prepare(egress.Scope{Workspace: "w_acme"}, "/bin/sh", []string{"-c", "true"}, dir,
			[]string{"ANTHROPIC_API_KEY=sk-ant-api03-x"}); err == nil || !strings.Contains(err.Error(), "outside") {
			t.Errorf("%s: want a refusal, got %v", dir, err)
		}
	}
}
