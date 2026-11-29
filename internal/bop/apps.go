package bop

import (
	"database/sql"
	"embed"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Apps: business applications as metadata.
//
// An app is a bundle — objects, workflows, lists, pipelines, views — and
// installing it is a sequence of the same Define calls an admin makes by
// hand. Installing is idempotent (everything upserts by slug), and apps that
// share an object (CRM and Support both have Company) merge into it rather
// than fight over it: that sharing is the point of one platform.

func init() {
	register("apps", []string{
		// v3 — installed apps.
		`CREATE TABLE apps (
			workspace    TEXT NOT NULL,
			slug         TEXT NOT NULL,
			name         TEXT NOT NULL,
			version      TEXT NOT NULL,
			installed_by TEXT NOT NULL,
			installed_at TEXT NOT NULL,
			PRIMARY KEY(workspace, slug)
		) STRICT`,
	})
}

//go:embed apps/*.json
var templateFS embed.FS

// App is an installable bundle.
type App struct {
	Slug        string       `json:"slug"`
	Name        string       `json:"name"`
	Version     string       `json:"version"`
	Description string       `json:"description,omitempty"`
	Objects     []ObjectSpec `json:"objects,omitempty"`
	Workflows   []Workflow   `json:"workflows,omitempty"`
	Lists       []List       `json:"lists,omitempty"`
	Pipelines   []Pipeline   `json:"pipelines,omitempty"`
	Views       []View       `json:"views,omitempty"`
	Rules       []Rule       `json:"rules,omitempty"`
}

// Templates lists the bundled apps.
func Templates() ([]App, error) {
	entries, err := templateFS.ReadDir("apps")
	if err != nil {
		return nil, err
	}
	var out []App
	for _, e := range entries {
		app, err := Template(strings.TrimSuffix(e.Name(), ".json"))
		if err != nil {
			return nil, err
		}
		out = append(out, *app)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out, nil
}

// Template loads one bundled app by slug.
func Template(slug string) (*App, error) {
	if !slugRe.MatchString(slug) {
		return nil, invalid("app slug %q", slug)
	}
	b, err := templateFS.ReadFile("apps/" + slug + ".json")
	if err != nil {
		return nil, fmt.Errorf("%w: no bundled app %q", ErrNotFound, slug)
	}
	return ParseApp(b)
}

// ParseApp reads an app bundle, refusing fields it does not know: a typo in
// metadata should fail loudly, not install half of what was meant.
func ParseApp(b []byte) (*App, error) {
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	var app App
	if err := dec.Decode(&app); err != nil {
		return nil, invalid("app bundle: %v", err)
	}
	if err := checkSlug("app", app.Slug); err != nil {
		return nil, err
	}
	if app.Name == "" {
		app.Name = app.Slug
	}
	if app.Version == "" {
		app.Version = "1"
	}
	return &app, nil
}

// InstallReport says what an install defined.
type InstallReport struct {
	App        string   `json:"app"`
	Version    string   `json:"version"`
	Objects    []string `json:"objects"`
	Attributes int      `json:"attributes"`
	Workflows  []string `json:"workflows,omitempty"`
	Lists      []string `json:"lists,omitempty"`
	Pipelines  []string `json:"pipelines,omitempty"`
	Views      []string `json:"views,omitempty"`
	Rules      []string `json:"rules,omitempty"`
}

// InstallApp defines everything in the bundle. Record attributes go second,
// once every object they may point at exists; then workflows, lists,
// pipelines, views and rules, each of which validates against what came
// before.
//
// Each step commits on its own. A failure part way leaves the earlier steps
// in place, and installing again — idempotent — finishes the job.
func (s *Store) InstallApp(a Actor, app App) (*InstallReport, error) {
	if err := a.requireSchema(); err != nil {
		return nil, err
	}
	rep := &InstallReport{App: app.Slug, Version: app.Version}
	var deferred []struct {
		object string
		at     Attribute
	}
	for _, spec := range app.Objects {
		plain := spec
		plain.Attributes = nil
		for _, at := range spec.Attributes {
			if at.Type == TypeRecord {
				deferred = append(deferred, struct {
					object string
					at     Attribute
				}{spec.Slug, at})
			} else {
				plain.Attributes = append(plain.Attributes, at)
			}
		}
		if _, err := s.DefineObject(a, plain); err != nil {
			return rep, fmt.Errorf("object %s: %w", spec.Slug, err)
		}
		rep.Objects = append(rep.Objects, spec.Slug)
		rep.Attributes += len(plain.Attributes)
	}
	for _, d := range deferred {
		if _, err := s.DefineAttribute(a, d.object, d.at); err != nil {
			return rep, fmt.Errorf("attribute %s.%s: %w", d.object, d.at.Slug, err)
		}
		rep.Attributes++
	}
	for _, w := range app.Workflows {
		if _, err := s.DefineWorkflow(a, w); err != nil {
			return rep, fmt.Errorf("workflow %s: %w", w.Slug, err)
		}
		rep.Workflows = append(rep.Workflows, w.Slug)
	}
	for _, l := range app.Lists {
		if _, err := s.DefineList(a, l); err != nil {
			return rep, fmt.Errorf("list %s: %w", l.Slug, err)
		}
		rep.Lists = append(rep.Lists, l.Slug)
	}
	for _, p := range app.Pipelines {
		if _, err := s.DefinePipeline(a, p); err != nil {
			return rep, fmt.Errorf("pipeline %s: %w", p.Slug, err)
		}
		rep.Pipelines = append(rep.Pipelines, p.Slug)
	}
	for _, v := range app.Views {
		if _, err := s.SaveView(a, v); err != nil {
			return rep, fmt.Errorf("view %s: %w", v.Slug, err)
		}
		rep.Views = append(rep.Views, v.Slug)
	}
	for _, r := range app.Rules {
		if _, err := s.DefineRule(a, r); err != nil {
			return rep, fmt.Errorf("rule %s: %w", r.Slug, err)
		}
		rep.Rules = append(rep.Rules, r.Slug)
	}
	err := s.tx(func(t *sql.Tx) error {
		if _, err := t.Exec(`INSERT INTO apps(workspace, slug, name, version, installed_by, installed_at) VALUES(?,?,?,?,?,?)
			ON CONFLICT(workspace, slug) DO UPDATE SET name=excluded.name, version=excluded.version,
				installed_by=excluded.installed_by, installed_at=excluded.installed_at`,
			a.Workspace, app.Slug, app.Name, app.Version, a.String(), s.stamp()); err != nil {
			return err
		}
		return s.emit(t, a, "", "", "app.installed", rep)
	})
	return rep, err
}

// InstalledApp is a row of the apps table.
type InstalledApp struct {
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	InstalledBy string `json:"installed_by"`
	InstalledAt string `json:"installed_at"`
}

// InstalledApps lists the apps installed in the workspace.
func (s *Store) InstalledApps(a Actor) ([]InstalledApp, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	rows, err := s.conn.Query(`SELECT slug, name, version, installed_by, installed_at FROM apps WHERE workspace=? ORDER BY slug`, a.Workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []InstalledApp
	for rows.Next() {
		var x InstalledApp
		if err := rows.Scan(&x.Slug, &x.Name, &x.Version, &x.InstalledBy, &x.InstalledAt); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
