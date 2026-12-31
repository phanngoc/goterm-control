package plugins

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ngocp/goterm-control/internal/skills"
)

// The bundled environments plugin loads by itself where a PROD is declared,
// and nowhere else.
func TestEnvironmentsLoadsWithAProd(t *testing.T) {
	ws := t.TempDir()
	if _, err := skills.EnsureDefaults(ws); err != nil {
		t.Fatal(err)
	}
	for raw, want := range map[string]Status{
		`{"deploy":{"target":"host","recipe":"bomclaw"}}`: Active,
		`{"deploy":{"static":"dist"},"plugins":[]}`:       Active,
		`{"preview":{"command":"x"}}`:                     Available,
		`{"deploy":null}`:                                 Available,
	} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, ProjectFile), []byte(raw), 0o644)
		k := Load(ws, dir, ProjectScoped(true))
		p := mustFind(t, k, "environments")
		if p.Status != want || LoadsWithProd("environments", dir) != (want == Active) {
			t.Errorf("%s: %s %v, want %s", raw, p.Status, p.Reasons, want)
		}
		if _, on := k.Servers["bomclaw-env"]; on != (want == Active) {
			t.Errorf("%s: server loaded = %v", raw, on)
		}
	}
	if p := mustFind(t, Load(ws, t.TempDir(), ProjectScoped(true)), "environments"); p.Status != Available {
		t.Errorf("outside a project: %s", p.Status)
	}
}
