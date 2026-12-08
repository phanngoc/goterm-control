package sandbox

import (
	"fmt"
	"github.com/ngocp/goterm-control/internal/egress"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestDarwinSandboxFences runs a real shell inside the macOS sandbox and
// checks the fences hold: no secret in its environment, no reading a denied
// folder or another workspace, no network but the proxy.
func TestDarwinSandboxFences(t *testing.T) {
	root := t.TempDir()
	secretDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(secretDir, "token"), []byte("sk-ant-oat01-SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "w_other", "projects")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "plan.txt"), []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Something listening on loopback that is NOT the proxy, like the gateway.
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "gateway") }))
	defer gw.Close()
	_, gwPort, _ := net.SplitHostPort(gw.Listener.Addr().String())

	m, err := New(Config{Enabled: true, Root: root, Deny: []string{secretDir}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	script := strings.Join([]string{
		`env | grep -c SECRET || true`,
		`cat ` + filepath.Join(secretDir, "token") + ` 2>/dev/null && echo LEAK-FILE || echo DENIED-FILE`,
		`cat ` + filepath.Join(other, "plan.txt") + ` 2>/dev/null && echo LEAK-OTHER || echo DENIED-OTHER`,
		`echo mine > ./note.txt && cat ./note.txt`,
		`/usr/bin/curl -s -m 3 --noproxy '*' http://127.0.0.1:` + gwPort + ` && echo LEAK-NET || echo DENIED-NET`,
	}, "\n")
	room := filepath.Join(root, "w_acme", "rooms", "room-x")
	p, err := m.Prepare(egress.Scope{Workspace: "w_acme"}, "/bin/sh", []string{"-c", script}, room,
		append(os.Environ(), "ANTHROPIC_API_KEY=sk-ant-oat01-SECRET"))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	cmd := exec.Command(p.Path, p.Args[1:]...)
	cmd.Dir, cmd.Env = p.Dir, p.Env
	out, _ := cmd.CombinedOutput()
	got := string(out)
	for _, want := range []string{"DENIED-FILE", "DENIED-OTHER", "mine", "DENIED-NET"} {
		if !strings.Contains(got, want) {
			t.Errorf("want %s in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "LEAK") || !strings.HasPrefix(strings.TrimSpace(got), "0") {
		t.Errorf("a fence leaked:\n%s", got)
	}
	if !strings.HasSuffix(p.Dir, filepath.Join("w_acme", "rooms", "room-x")) {
		t.Errorf("workdir %s", p.Dir)
	}
}
