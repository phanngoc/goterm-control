package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

func cliManifestPlugins(t *testing.T, dir string) ([]string, bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, coord.ProjectManifest))
	if os.IsNotExist(err) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	var mf struct {
		Plugins []string `json:"plugins"`
	}
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return mf.Plugins, true
}

// `bomclaw ch new --template` is how an agent makes a project of a kind: the
// plugins are written, and the command says which, so the agent knows what
// the project's turns will load.
func TestChNewTemplateCLI(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "coord.db")
	projects := filepath.Join(dir, "projects")

	out, errOut, code := runCLI(t, dbPath, "ch", "new", "shop", "--template", "webapp", "--projects-dir", projects)
	if code != 0 {
		t.Fatalf("ch new --template webapp: exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "plugins:   preview, publish, connectors") {
		t.Errorf("the output does not say what was turned on:\n%s", out)
	}
	if got, _ := cliManifestPlugins(t, filepath.Join(projects, "shop")); !reflect.DeepEqual(got, []string{"preview", "publish", "connectors"}) {
		t.Errorf("plugins = %v", got)
	}

	// No template: the same output and folder as before.
	out, errOut, code = runCLI(t, dbPath, "ch", "new", "notes", "--projects-dir", projects)
	if code != 0 {
		t.Fatalf("ch new: exit %d: %s", code, errOut)
	}
	if strings.Contains(out, "plugins:") {
		t.Errorf("no template, yet a plugins line:\n%s", out)
	}
	if got, ok := cliManifestPlugins(t, filepath.Join(projects, "notes")); ok {
		t.Errorf("no template, yet bomclaw.json says %v", got)
	}

	// docs turns nothing on, and says so.
	out, _, code = runCLI(t, dbPath, "ch", "new", "research", "--template", "docs", "--projects-dir", projects)
	if code != 0 || !strings.Contains(out, "plugins:   none (template docs)") {
		t.Errorf("ch new --template docs: exit %d\n%s", code, out)
	}

	// A template only sets up a new project: on one that exists it is refused,
	// and the project's bomclaw.json stays as it was.
	if _, errOut, code := runCLI(t, dbPath, "ch", "new", "notes", "--template", "webapp", "--projects-dir", projects); code == 0 || !strings.Contains(errOut, "already exists") {
		t.Errorf("template on an existing project: exit %d: %s", code, errOut)
	}
	if got, ok := cliManifestPlugins(t, filepath.Join(projects, "notes")); ok {
		t.Errorf("an existing project got plugins: %v", got)
	}

	// Refusals make nothing.
	if _, errOut, code := runCLI(t, dbPath, "ch", "new", "x", "--template", "website", "--projects-dir", projects); code == 0 || !strings.Contains(errOut, "game, webapp, docs") {
		t.Errorf("unknown template: exit %d: %s", code, errOut)
	}
	if _, errOut, code := runCLI(t, dbPath, "ch", "new", "y", "--no-workspace", "--template", "webapp"); code == 0 || !strings.Contains(errOut, "--no-workspace") {
		t.Errorf("--no-workspace with a template: exit %d: %s", code, errOut)
	}
	db, err := coord.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, id := range []string{"ch_x", "ch_y"} {
		if _, err := db.GetChannel(id); err == nil {
			t.Errorf("%s was made by a refused command", id)
		}
	}
}

// Inside a customer's sandboxed turn the template lands in the workspace's
// own project folder, like the rest of the project.
func TestRemoteChNewTemplate(t *testing.T) {
	f := newRemoteFixture(t)
	if err := f.db.SetWorkspacePlan(f.shop.WorkspaceID, coord.PlanTeam, time.Now().Add(time.Hour), "test", "test"); err != nil {
		t.Fatal(err)
	}
	out := f.mustRun("", "ch", "new", "kho", "--template", "webapp")
	id := strings.TrimSpace(strings.SplitN(out, "\n", 2)[0])
	c, err := f.db.GetChannel(id)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := cliManifestPlugins(t, c.Workspace); !reflect.DeepEqual(got, []string{"preview", "publish", "connectors"}) {
		t.Fatalf("plugins = %v in %s\n%s", got, c.Workspace, out)
	}
}
