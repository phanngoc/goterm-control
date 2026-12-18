package coord

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Project templates (plans/plugin-theo-du-an.md §4.3).
//
// Once a project picks its plugins (bomclaw.json "plugins", behind
// plugins.project_scoped), a new project starts with none of the library's,
// and the agent working in it has to remember to turn preview or publish on.
// A template is the kind of project it is, chosen when it is made, and all it
// does is write the plugins that kind of project uses into "plugins". After
// that the list is the project's, edited like any other.

// ProjectManifest is the project file the plugins are written into, the same
// file preview, deploy and connectors are declared in.
const ProjectManifest = "bomclaw.json"

// ProjectTemplate is one kind of project a person can start from.
type ProjectTemplate struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Plugins are written into bomclaw.json "plugins", in this order.
	Plugins []string `json:"plugins"`
	// IfInstalled are those of Plugins written only when this machine has
	// them: a name no agent here has would load nowhere and only show as
	// pending in every turn.
	IfInstalled []string `json:"if_installed,omitempty"`
}

var projectTemplates = []ProjectTemplate{
	{ID: "game", Title: "Game",
		Plugins: []string{"game-studio", "preview", "publish"}, IfInstalled: []string{"game-studio"}},
	{ID: "webapp", Title: "Web app",
		Plugins: []string{"preview", "publish", "connectors"}},
	// Research and documents need nothing beyond the core; the template is
	// there so choosing it is a choice, not a forgotten field.
	{ID: "docs", Title: "Tài liệu / nghiên cứu"},
}

// ProjectTemplates lists the templates a project can be made from.
func ProjectTemplates() []ProjectTemplate {
	out := make([]ProjectTemplate, len(projectTemplates))
	copy(out, projectTemplates)
	return out
}

// ProjectTemplateByID finds a template by id, as a person would type it.
// "" is no template.
func ProjectTemplateByID(id string) (ProjectTemplate, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, t := range projectTemplates {
		if t.ID == id {
			return t, true
		}
	}
	return ProjectTemplate{}, false
}

// ProjectTemplateIDs is the ids, for a usage line or an error.
func ProjectTemplateIDs() []string {
	ids := make([]string, len(projectTemplates))
	for i, t := range projectTemplates {
		ids[i] = t.ID
	}
	return ids
}

// ProjectOptions is what a project can be made with beyond its name.
type ProjectOptions struct {
	// Template is a ProjectTemplate id; "" makes the project as before.
	Template string
}

// projectTemplate resolves opt.Template; nil when there is none.
func (opt ProjectOptions) projectTemplate() (*ProjectTemplate, error) {
	if strings.TrimSpace(opt.Template) == "" {
		return nil, nil
	}
	t, ok := ProjectTemplateByID(opt.Template)
	if !ok {
		return nil, fmt.Errorf("no project template %q (choose %s)", opt.Template, strings.Join(ProjectTemplateIDs(), ", "))
	}
	return &t, nil
}

// templatePlugins is what a template writes on this machine.
func (db *DB) templatePlugins(t *ProjectTemplate) []string {
	var out []string
	for _, name := range t.Plugins {
		if slices.Contains(t.IfInstalled, name) && !db.pluginInstalled(name) {
			continue
		}
		out = append(out, name)
	}
	return out
}

// pluginInstalled says some agent on this machine has a plugin by that name,
// where a turn's toolkit looks for one: its workspace's plugins/, or the
// .agents/plugins of the code in it. Hosted agents have no workspace here.
func (db *DB) pluginInstalled(name string) bool {
	agents, err := db.ListAgents()
	if err != nil {
		return false
	}
	for _, a := range agents {
		ws := LoadPath(a.Workspace)
		if ws == "" {
			continue
		}
		for _, root := range []string{"plugins", filepath.Join(".agents", "plugins")} {
			if st, err := os.Stat(filepath.Join(ws, root, name, "plugin.yaml")); err == nil && !st.IsDir() {
				return true
			}
		}
	}
	return false
}

// seedProjectPlugins adds names to a project's bomclaw.json "plugins". What
// the file already says stays: every other key, every entry already listed
// (one carrying a source keeps it), and nothing is listed twice. A file that
// is not a JSON object is someone's, in a state this does not understand, and
// is left alone with an error.
func seedProjectPlugins(dir string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	path := filepath.Join(dir, ProjectManifest)
	doc := map[string]json.RawMessage{}
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
			if err == nil {
				err = errors.New("null")
			}
			return fmt.Errorf("%s is not a JSON object, not touching it: %w", path, err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	var list []json.RawMessage
	if cur, ok := doc["plugins"]; ok && string(cur) != "null" {
		if err := json.Unmarshal(cur, &list); err != nil {
			return fmt.Errorf("%s: \"plugins\" is not a list, not touching it: %w", path, err)
		}
	}
	have := map[string]bool{}
	for _, e := range list {
		have[pluginEntryName(e)] = true
	}
	added := false
	for _, n := range names {
		if have[n] {
			continue
		}
		b, _ := json.Marshal(n)
		list = append(list, b)
		have[n], added = true, true
	}
	if !added {
		return nil
	}
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	doc["plugins"] = b
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(out, '\n'))
}

// DeclaredPlugins is the names a project's bomclaw.json lists in "plugins",
// in order. No file, or no key: none.
func DeclaredPlugins(dir string) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, ProjectManifest))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var mf struct {
		Plugins []json.RawMessage `json:"plugins"`
	}
	if err := json.Unmarshal(raw, &mf); err != nil {
		return nil, fmt.Errorf("%s: %w", ProjectManifest, err)
	}
	var out []string
	for _, e := range mf.Plugins {
		if n := pluginEntryName(e); n != "" {
			out = append(out, n)
		}
	}
	return out, nil
}

// pluginEntryName is the name of one "plugins" entry: "preview", or
// {"name": "x", "source": …}. "" for anything else.
func pluginEntryName(raw json.RawMessage) string {
	var name string
	if json.Unmarshal(raw, &name) == nil {
		return name
	}
	var obj struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return obj.Name
	}
	return ""
}

// writeFileAtomic replaces a file whole, so a gateway reading it for a turn
// never sees half of it.
func writeFileAtomic(path string, data []byte) error {
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".bomclaw-json-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
