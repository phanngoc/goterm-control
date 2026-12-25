package gateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/plugins"
)

// The hints read the project's bomclaw.json like every other read of a file a
// repo brings: bounded, and never through a symlink out of the project.
func TestProjectPluginHintsReadsTheFileBounded(t *testing.T) {
	rows := map[string]*ProjectPluginRow{"publish": {}}
	body := `{"deploy": {"target": "pages"}}`

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, plugins.ProjectFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if h := projectPluginHints(dir, rows); len(h) != 1 || !strings.Contains(h[0], "publish") {
		t.Fatalf("a plain file is read; got %v", h)
	}

	outside := filepath.Join(t.TempDir(), "elsewhere.json")
	if err := os.WriteFile(outside, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	linked := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(linked, plugins.ProjectFile)); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if h := projectPluginHints(linked, rows); len(h) != 0 {
		t.Fatalf("a symlink out of the project is not followed; got %v", h)
	}

	big := t.TempDir()
	pad := strings.Repeat(" ", int(plugins.MaxProjectFileBytes))
	if err := os.WriteFile(filepath.Join(big, plugins.ProjectFile), []byte(`{"deploy": {"x": 1}`+pad+`}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if h := projectPluginHints(big, rows); len(h) != 0 {
		t.Fatalf("a file over the bound is not read; got %v", h)
	}
}
