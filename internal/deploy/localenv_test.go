package deploy

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
)

// A customer's agent writes its project folder from inside the sandbox; the
// publish that copies its .env runs outside. A .env that is a link, or a
// project folder that is a link out of the workspace, must not carry the
// operator's secrets into the build (docs/design/byo-agents.md, H3).
func TestCopyLocalEnvRefusesLinks(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "ws")
	coord.SetWorkspacesRoot(root)
	defer coord.SetWorkspacesRoot("")
	secretDir := filepath.Join(dir, "bomclaw")
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretDir, ".env"), []byte("TELEGRAM_TOKEN=x"), 0o600); err != nil {
		t.Fatal(err)
	}
	quiet := func(string, ...any) {}

	// A real .env is copied; one that is a link is not.
	proj := filepath.Join(root, "w_acme", "projects", "app")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(proj, ".env"), []byte("API=1"), 0o600)
	if err := os.Symlink(filepath.Join(secretDir, ".env"), filepath.Join(proj, ".env.production")); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	copyLocalEnv(proj, out, quiet)
	if b, _ := os.ReadFile(filepath.Join(out, ".env")); string(b) != "API=1" {
		t.Fatalf(".env: %q", b)
	}
	if _, err := os.Stat(filepath.Join(out, ".env.production")); err == nil {
		t.Fatal("a .env link was copied")
	}

	// The project folder itself swapped for a link to the gateway's folder.
	swapped := filepath.Join(root, "w_acme", "projects", "site")
	if err := os.Symlink(secretDir, swapped); err != nil {
		t.Fatal(err)
	}
	out2 := t.TempDir()
	copyLocalEnv(swapped, out2, quiet)
	if _, err := os.Stat(filepath.Join(out2, ".env")); err == nil {
		t.Fatal("a project folder linked out of its workspace had its .env copied")
	}

	// The operator's own projects, outside the workspaces root, are untouched.
	op := filepath.Join(dir, "goterm-projects", "mine")
	_ = os.MkdirAll(op, 0o700)
	_ = os.WriteFile(filepath.Join(op, ".env"), []byte("OP=1"), 0o600)
	out3 := t.TempDir()
	copyLocalEnv(op, out3, quiet)
	if b, _ := os.ReadFile(filepath.Join(out3, ".env")); string(b) != "OP=1" {
		t.Fatalf("operator .env: %q", b)
	}
}
