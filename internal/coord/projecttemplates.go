package coord

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ngocp/goterm-control/internal/plugins"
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
const ProjectManifest = plugins.ProjectFile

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

// templateManifest is the bomclaw.json a template leaves in a new project's
// folder: the file there (if any) with the template's plugins added, as
// people wrote it otherwise. nil when the template adds nothing. Computed
// before the room exists, so a file that cannot take them refuses the project
// with nothing half-made; and never through a link, which renaming over would
// silently turn into a copy of whatever it pointed at.
func (db *DB) templateManifest(p *projectPlace, t *ProjectTemplate) (*pendingFile, error) {
	names := db.templatePlugins(t)
	if len(names) == 0 {
		return nil, nil
	}
	name := filepath.Join(p.rel, ProjectManifest)
	var raw []byte
	perm := os.FileMode(0o644)
	st, err := p.fs.Lstat(name)
	switch {
	case err == nil && !st.Mode().IsRegular():
		return nil, fmt.Errorf("template %s: %s is a link or not a file; a template does not replace it", t.ID, ProjectManifest)
	case err == nil:
		if raw, err = p.readSmall(name, maxManifest); err != nil {
			return nil, fmt.Errorf("template %s: read %s: %w", t.ID, ProjectManifest, err)
		}
		perm = st.Mode().Perm()
	case !os.IsNotExist(err):
		return nil, fmt.Errorf("template %s: %s: %w", t.ID, ProjectManifest, p.clean(err))
	}
	out, changed, err := plugins.AddProjectPlugins(raw, names)
	if err != nil {
		return nil, fmt.Errorf("template %s: %w", t.ID, err)
	}
	if !changed {
		return nil, nil
	}
	return &pendingFile{name: name, data: out, perm: perm}, nil
}

// maxManifest is the largest bomclaw.json a template reads. The file is a
// few hundred bytes; one a customer's turn made huge is not read into the
// host's memory.
const maxManifest = 1 << 20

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
//
// "Some agent", not the one that will run the project's turns: which agent
// that is, and for a customer's workspace which kit its turns get, is not
// known when the project is made (plan §6). An agent without the plugin then
// lists it as pending, which says what to install rather than hiding it.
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
