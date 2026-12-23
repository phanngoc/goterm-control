package coord

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/plugins"
)

// declaredPlugins reads a project's bomclaw.json "plugins" as names. ok is
// false when there is no bomclaw.json at all.
func declaredPlugins(t *testing.T, dir string) (names []string, ok bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, ProjectManifest))
	if os.IsNotExist(err) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	list, err := plugins.ProjectPluginsFromBytes(raw)
	if err != nil {
		t.Fatalf("bomclaw.json: %v\n%s", err, raw)
	}
	for _, p := range list {
		names = append(names, p.Name)
	}
	return names, true
}

// installPlugin puts a plugin in an agent's workspace the way the toolkit
// finds one: a folder under plugins/ with a plugin.yaml.
func installPlugin(t *testing.T, workspace, name string) {
	t.Helper()
	dir := filepath.Join(workspace, "plugins", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte("name: "+name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func createWith(t *testing.T, db *DB, dir, name, template string) *Channel {
	t.Helper()
	c, err := db.CreateProjectWith(DefaultWorkspaceID, name, "", "bomclaw", dir,
		[]Member{{Kind: MemberAgent, ID: "bomclaw"}}, ProjectOptions{Template: template})
	if err != nil {
		t.Fatalf("create %s with template %q: %v", name, template, err)
	}
	return c
}

// The acceptance line of the ticket: a "Web app" project starts with the
// plugins a web app uses, in that order.
func TestTemplateWebAppDeclaresItsPlugins(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	c := createWith(t, db, t.TempDir(), "Shop", "webapp")

	got, ok := declaredPlugins(t, c.Workspace)
	if !ok {
		t.Fatal("a web app project has no bomclaw.json")
	}
	if want := []string{"preview", "publish", "connectors"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("plugins = %v, want %v", got, want)
	}
	// The brief is seeded as it always was.
	if _, err := os.Stat(filepath.Join(c.Workspace, AgentsFile)); err != nil {
		t.Fatalf("no brief: %v", err)
	}
}

// game-studio is not a plugin every machine has. Declaring one nobody has
// would only show as pending, so a game starts with it only when some
// agent here has it.
func TestTemplateGameAddsGameStudioOnlyWhenInstalled(t *testing.T) {
	db := testDB(t)
	ws := t.TempDir()
	if err := db.RegisterAgent(Agent{ID: "bomclaw", DisplayName: "bomclaw", WSAddr: "ws://127.0.0.1:0/ws", Workspace: ws}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()

	c := createWith(t, db, dir, "Snake", "game")
	got, _ := declaredPlugins(t, c.Workspace)
	if want := []string{"preview", "publish"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("no agent has game-studio: plugins = %v, want %v", got, want)
	}

	installPlugin(t, ws, "game-studio")
	c = createWith(t, db, dir, "Tetris", "game")
	got, _ = declaredPlugins(t, c.Workspace)
	if want := []string{"game-studio", "preview", "publish"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("an agent has game-studio: plugins = %v, want %v", got, want)
	}
}

// A repo's own .agents/plugins counts too: that is where an agent keeps a
// plugin it brought with its workspace's code.
func TestTemplateGameFindsGameStudioInAnAgentsRepoPlugins(t *testing.T) {
	db := testDB(t)
	ws := t.TempDir()
	if err := db.RegisterAgent(Agent{ID: "bomclaw", DisplayName: "bomclaw", WSAddr: "ws://127.0.0.1:0/ws", Workspace: ws}); err != nil {
		t.Fatal(err)
	}
	installPlugin(t, filepath.Join(ws, ".agents"), "game-studio")
	c := createWith(t, db, t.TempDir(), "Pong", "game")
	if got, _ := declaredPlugins(t, c.Workspace); len(got) == 0 || got[0] != "game-studio" {
		t.Fatalf("plugins = %v, want game-studio first", got)
	}
}

// Research and documents need nothing beyond the core: the template writes
// no file, the same as choosing none.
func TestTemplateDocsWritesNothing(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	c := createWith(t, db, t.TempDir(), "Notes", "docs")
	if got, ok := declaredPlugins(t, c.Workspace); ok {
		t.Fatalf("a docs project got a bomclaw.json: %v", got)
	}
}

// Without a template a project is made exactly as before: a folder, a
// brief, and no bomclaw.json.
func TestNoTemplateWritesNoManifest(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	dir := t.TempDir()
	for _, c := range []*Channel{
		createWith(t, db, dir, "Plain", ""),
		mustProject(t, db, dir, "Old"),
	} {
		if got, ok := declaredPlugins(t, c.Workspace); ok {
			t.Fatalf("%s: no template, yet a bomclaw.json: %v", c.ID, got)
		}
		entries, err := os.ReadDir(c.Workspace)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != AgentsFile {
			t.Fatalf("%s: the folder holds %v, want only %s", c.ID, entries, AgentsFile)
		}
	}
}

func mustProject(t *testing.T, db *DB, dir, name string) *Channel {
	t.Helper()
	c, err := db.CreateProject(name, "", "bomclaw", dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A template nobody knows is refused before anything exists: no room, no
// folder, so the person fixes the name and tries again.
func TestUnknownTemplateMakesNoRoom(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	dir := t.TempDir()
	_, err := db.CreateProjectWith(DefaultWorkspaceID, "Shop", "", "bomclaw", dir, nil, ProjectOptions{Template: "website"})
	if err == nil {
		t.Fatal("an unknown template was accepted")
	}
	for _, id := range []string{"game", "webapp", "docs"} {
		if !strings.Contains(err.Error(), id) {
			t.Errorf("the error does not name %q as a choice: %v", id, err)
		}
	}
	if _, err := db.GetChannel("ch_shop"); err == nil {
		t.Fatal("the room was made anyway")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a folder was made anyway: %v", entries)
	}
}

// Template ids are matched as a person types them.
func TestTemplateIDIgnoresCaseAndSpace(t *testing.T) {
	for _, in := range []string{"webapp", " WebApp ", "WEBAPP"} {
		if tpl, ok := ProjectTemplateByID(in); !ok || tpl.ID != "webapp" {
			t.Errorf("%q: got %+v, %v", in, tpl, ok)
		}
	}
	if _, ok := ProjectTemplateByID(""); ok {
		t.Error(`"" is no template, not a template`)
	}
}

// A folder can outlive its room; its bomclaw.json then already says things.
// The template adds what is missing and keeps the rest: the other keys, the
// entries already there (an entry carrying a source too), and no duplicate.
func TestTemplateKeepsWhatTheFolderAlreadyDeclares(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	dir := t.TempDir()
	folder := filepath.Join(dir, "shop")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	old := `{
  "preview": {"command": "npm run dev"},
  "plugins": ["publish", {"name": "remotion-video", "source": "github:o/r#remotion-video", "ref": "v1"}]
}
`
	if err := os.WriteFile(filepath.Join(folder, ProjectManifest), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}

	c := createWith(t, db, dir, "Shop", "webapp")
	got, _ := declaredPlugins(t, c.Workspace)
	if want := []string{"publish", "remotion-video", "preview", "connectors"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("plugins = %v, want %v", got, want)
	}
	raw, _ := os.ReadFile(filepath.Join(c.Workspace, ProjectManifest))
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc["preview"]), "npm run dev") {
		t.Errorf("preview was lost: %s", raw)
	}
	if !strings.Contains(string(doc["plugins"]), `"source"`) {
		t.Errorf("the entry with a source lost it: %s", raw)
	}
}

// A bomclaw.json that is not an object is someone's file in a state we do
// not understand: say so, and do not rewrite it.
func TestTemplateRefusesABrokenManifest(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	dir := t.TempDir()
	folder := filepath.Join(dir, "shop")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	const broken = "[1, 2"
	if err := os.WriteFile(filepath.Join(folder, ProjectManifest), []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := db.CreateProjectWith(DefaultWorkspaceID, "Shop", "", "bomclaw", dir, nil, ProjectOptions{Template: "webapp"})
	if err == nil || !strings.Contains(err.Error(), ProjectManifest) {
		t.Fatalf("err = %v, want one naming %s", err, ProjectManifest)
	}
	if raw, _ := os.ReadFile(filepath.Join(folder, ProjectManifest)); string(raw) != broken {
		t.Fatalf("the file was rewritten: %q", raw)
	}
	// Checked before the room is made: nothing is left half-made, and the
	// message names the file, not where the host keeps it.
	noRoom(t, db, DefaultWorkspaceID, "Shop")
	if strings.Contains(err.Error(), dir) {
		t.Errorf("the error shows a host path: %v", err)
	}
}

// A template only sets up a new project. Asked for one on a project that
// exists, it says so instead of returning the project as if it had applied:
// what that project declares by now is its own, changed in its Plugins panel.
// Without a template, making it again still gives it back.
func TestTemplateOnAnExistingProjectIsRefused(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	dir := t.TempDir()
	c := mustProject(t, db, dir, "Shop")
	_, err := db.CreateProjectWith(DefaultWorkspaceID, "Shop", "", "bomclaw", dir, nil, ProjectOptions{Template: "webapp"})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v, want one saying the project already exists", err)
	}
	if got, ok := declaredPlugins(t, c.Workspace); ok {
		t.Fatalf("an existing project's folder was changed: %v", got)
	}
	if again := createWith(t, db, dir, "Shop", ""); again.ID != c.ID {
		t.Fatalf("a second project: %s vs %s", again.ID, c.ID)
	}
}

// Every template the dashboard offers exists, and each names plugins once.
func TestProjectTemplatesAreWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, tpl := range ProjectTemplates() {
		if tpl.ID == "" || tpl.Title == "" || seen[tpl.ID] {
			t.Fatalf("bad or duplicate template: %+v", tpl)
		}
		seen[tpl.ID] = true
		names := map[string]bool{}
		for _, n := range tpl.Plugins {
			if names[n] {
				t.Fatalf("%s names %s twice", tpl.ID, n)
			}
			names[n] = true
		}
		for _, n := range tpl.IfInstalled {
			if !names[n] {
				t.Fatalf("%s: %s is conditional but not in its plugins", tpl.ID, n)
			}
		}
	}
	for _, id := range []string{"game", "webapp", "docs"} {
		if !seen[id] {
			t.Errorf("no %q template", id)
		}
	}
}
