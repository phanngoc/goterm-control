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

// TestDarwinSandboxShutsOtherProcesses: every turn runs as the operator's
// uid, so without process rules a turn reads the gateway's environment and
// another turn's token through sysctl kern.procargs2, signals them, and
// hands commands to programs outside the sandbox (byo-agents.md, C2).
func TestDarwinSandboxShutsOtherProcesses(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	// A process outside the sandbox with a secret in its environment, as
	// the gateway has its .env.
	victim := exec.Command("/bin/sleep", "30")
	victim.Env = append(os.Environ(), "GATEWAY_SECRET_TOKEN=s3cr3t-value")
	if err := victim.Start(); err != nil {
		t.Fatal(err)
	}
	defer victim.Process.Kill()
	reader := filepath.Join(t.TempDir(), "procargs.py")
	if err := os.WriteFile(reader, []byte(`import ctypes, sys
libc = ctypes.CDLL(None)
mib = (ctypes.c_int*3)(1, 49, int(sys.argv[1]))
size = ctypes.c_size_t(1<<20); buf = ctypes.create_string_buffer(size.value)
if libc.sysctl(mib, 3, buf, ctypes.byref(size), None, 0) != 0:
    print("DENIED-PROCARGS")
elif b"s3cr3t-value" in buf.raw[:size.value]:
    print("LEAK-PROCARGS")
else:
    print("NO-SECRET")
`), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	m, err := New(Config{Enabled: true, Root: root, Deny: []string{filepath.Dir(reader)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ws := filepath.Join(root, "w_acme", "rooms", "r")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	// The reader script inside the workspace, where the turn can read it.
	inside := filepath.Join(ws, "procargs.py")
	b, _ := os.ReadFile(reader)
	if err := os.WriteFile(inside, b, 0o644); err != nil {
		t.Fatal(err)
	}
	pid := fmt.Sprint(victim.Process.Pid)
	script := strings.Join([]string{
		py + ` -I ` + inside + ` ` + pid,
		`kill -0 ` + pid + ` 2>/dev/null && echo LEAK-SIGNAL || echo DENIED-SIGNAL`,
		`/usr/bin/security find-generic-password -s bomclaw-vault-key >/dev/null 2>&1 && echo LEAK-KEYCHAIN || echo DENIED-KEYCHAIN`,
		`/usr/bin/osascript -e 1 >/dev/null 2>&1 && echo LEAK-OSA || echo DENIED-OSA`,
		`sleep 5 & kill $! && echo OWN-CHILD-OK`,
	}, "\n")
	p, err := m.Prepare(egress.Scope{Workspace: "w_acme"}, "/bin/sh", []string{"-c", script}, ws,
		append(os.Environ(), "ANTHROPIC_API_KEY=sk-ant-api03-standin"))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	cmd := exec.Command(p.Path, p.Args[1:]...)
	cmd.Dir, cmd.Env = p.Dir, p.Env
	out, _ := cmd.CombinedOutput()
	got := string(out)
	for _, want := range []string{"DENIED-PROCARGS", "DENIED-SIGNAL", "DENIED-KEYCHAIN", "DENIED-OSA", "OWN-CHILD-OK"} {
		if !strings.Contains(got, want) {
			t.Errorf("want %s in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "LEAK") {
		t.Errorf("a process fence leaked:\n%s", got)
	}
}
