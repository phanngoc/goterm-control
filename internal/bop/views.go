package bop

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// View & Query Engine — the view half. A view is a saved query plus how to
// lay it out. Any member may save one: views change how data is seen, never
// the data or its rules.

func init() {
	migrations = append(migrations, []string{
		// v6 — saved views.
		`CREATE TABLE views (
			id         TEXT PRIMARY KEY,
			workspace  TEXT NOT NULL,
			slug       TEXT NOT NULL,
			name       TEXT NOT NULL,
			layout     TEXT NOT NULL,
			query      TEXT NOT NULL,
			config     TEXT NOT NULL DEFAULT '{}',
			created_by TEXT NOT NULL,
			created_at TEXT NOT NULL,
			UNIQUE(workspace, slug)
		) STRICT`,
	})
}

// Layouts.
const (
	LayoutTable     = "table"
	LayoutBoard     = "board"
	LayoutTimeline  = "timeline"
	LayoutDashboard = "dashboard"
)

// ViewConfig is the layout-specific part of a view.
type ViewConfig struct {
	Columns []string `json:"columns,omitempty"`  // table: attributes shown, in order
	GroupBy string   `json:"group_by,omitempty"` // board columns; dashboard buckets
	Start   string   `json:"start,omitempty"`    // timeline: date/datetime attribute
	End     string   `json:"end,omitempty"`      // timeline: optional end attribute
	Metrics []Metric `json:"metrics,omitempty"`  // dashboard
}

// View is a saved query and its layout.
type View struct {
	Slug   string     `json:"slug"`
	Name   string     `json:"name"`
	Layout string     `json:"layout"`
	Query  Query      `json:"query"`
	Config ViewConfig `json:"config"`
}

// check compiles the view once so a broken view is refused when saved, not
// when someone opens it.
func (s *Store) checkView(a Actor, v *View) error {
	if err := checkSlug("view", v.Slug); err != nil {
		return err
	}
	_, c, err := s.prepare(a, v.Query)
	if err != nil {
		return err
	}
	for _, col := range v.Config.Columns {
		if _, err := c.field(col); err != nil {
			return err
		}
	}
	switch v.Layout {
	case "", LayoutTable:
		v.Layout = LayoutTable
	case LayoutBoard:
		fd, err := c.field(v.Config.GroupBy)
		if err != nil {
			return invalid("board group_by: %v", err)
		}
		if fd.at.Type != TypeSelect && fd.at.Type != TypeStatus {
			return invalid("a board groups by a select or status, not %s", fd.at.Type)
		}
	case LayoutTimeline:
		dates := []string{v.Config.Start} // required
		if v.Config.End != "" {
			dates = append(dates, v.Config.End)
		}
		for _, f := range dates {
			fd, err := c.field(f)
			if err != nil {
				return invalid("timeline: %v", err)
			}
			if fd.at.Type != TypeDate && fd.at.Type != TypeDateTime {
				return invalid("timeline %s is a %s, not a date", f, fd.at.Type)
			}
		}
	case LayoutDashboard:
		if len(v.Config.Metrics) == 0 {
			v.Config.Metrics = []Metric{{Op: "count"}}
		}
		if _, err := s.Aggregate(a, Query{Object: v.Query.Object, List: v.Query.List}, v.Config.GroupBy, v.Config.Metrics); err != nil {
			return err
		}
	default:
		return invalid("layout must be table, board, timeline or dashboard")
	}
	return nil
}

// SaveView creates or replaces a view.
func (s *Store) SaveView(a Actor, v View) (*View, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if v.Name == "" {
		v.Name = v.Slug
	}
	if err := s.checkView(a, &v); err != nil {
		return nil, err
	}
	q, _ := json.Marshal(v.Query)
	cfg, _ := json.Marshal(v.Config)
	err := s.tx(func(t *sql.Tx) error {
		_, err := t.Exec(`INSERT INTO views(id, workspace, slug, name, layout, query, config, created_by, created_at)
			VALUES(?,?,?,?,?,?,?,?,?)
			ON CONFLICT(workspace, slug) DO UPDATE SET name=excluded.name, layout=excluded.layout,
				query=excluded.query, config=excluded.config`,
			newID("view"), a.Workspace, v.Slug, v.Name, v.Layout, string(q), string(cfg), a.String(), s.stamp())
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.View(a, v.Slug)
}

// View loads a saved view.
func (s *Store) View(a Actor, slug string) (*View, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	v := &View{}
	var q, cfg string
	err := s.conn.QueryRow(`SELECT slug, name, layout, query, config FROM views WHERE workspace=? AND slug=?`,
		a.Workspace, slug).Scan(&v.Slug, &v.Name, &v.Layout, &q, &cfg)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: view %q", ErrNotFound, slug)
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(q), &v.Query)
	_ = json.Unmarshal([]byte(cfg), &v.Config)
	return v, nil
}

// Views lists the workspace's saved views.
func (s *Store) Views(a Actor) ([]View, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	rows, err := s.conn.Query(`SELECT slug FROM views WHERE workspace=? ORDER BY name`, a.Workspace)
	if err != nil {
		return nil, err
	}
	var slugs []string
	for rows.Next() {
		var sl string
		rows.Scan(&sl)
		slugs = append(slugs, sl)
	}
	rows.Close()
	var out []View
	for _, sl := range slugs {
		v, err := s.View(a, sl)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, nil
}

// DeleteView removes a saved view.
func (s *Store) DeleteView(a Actor, slug string) error {
	if err := a.check(); err != nil {
		return err
	}
	res, err := s.conn.Exec(`DELETE FROM views WHERE workspace=? AND slug=?`, a.Workspace, slug)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: view %q", ErrNotFound, slug)
	}
	return nil
}

// Column is one board column.
type Column struct {
	Key     string   `json:"key"` // option value; "" for records with none
	Label   string   `json:"label"`
	Color   string   `json:"color,omitempty"`
	Records []Record `json:"records,omitempty"`
	Entries []Entry  `json:"entries,omitempty"`
}

// ViewResult is a view's data, shaped by its layout.
type ViewResult struct {
	View    View     `json:"view"`
	Total   int      `json:"total"`
	Rows    *Result  `json:"rows,omitempty"`    // table, timeline
	Columns []Column `json:"columns,omitempty"` // board
	Groups  []Group  `json:"groups,omitempty"`  // dashboard
}

// boardCap bounds how many items a board loads; past it, filter the view.
const boardCap = 1000

// RunView runs a saved view. page applies to table and timeline.
func (s *Store) RunView(a Actor, slug string, limit, offset int) (*ViewResult, error) {
	v, err := s.View(a, slug)
	if err != nil {
		return nil, err
	}
	return s.Render(a, *v, limit, offset)
}

// Render runs a view definition without saving it.
func (s *Store) Render(a Actor, v View, limit, offset int) (*ViewResult, error) {
	if err := s.checkView(a, &v); err != nil {
		return nil, err
	}
	out := &ViewResult{View: v}
	q := v.Query
	switch v.Layout {
	case LayoutTable:
		q.Limit, q.Offset = limit, offset
		res, err := s.Query(a, q)
		if err != nil {
			return nil, err
		}
		out.Rows, out.Total = res, res.Total
	case LayoutTimeline:
		q.Filter = and(q.Filter, &Filter{Attr: v.Config.Start, Op: "not_empty"})
		q.Sort = append([]SortKey{{Attr: v.Config.Start}}, q.Sort...)
		q.Limit, q.Offset = limit, offset
		res, err := s.Query(a, q)
		if err != nil {
			return nil, err
		}
		out.Rows, out.Total = res, res.Total
	case LayoutBoard:
		q.Limit, q.Offset = boardCap, 0
		res, err := s.Query(a, q)
		if err != nil {
			return nil, err
		}
		out.Total = res.Total
		_, c, _ := s.prepare(a, v.Query)
		fd, _ := c.field(v.Config.GroupBy)
		idx := map[string]int{}
		for _, o := range fd.at.Config.Options {
			idx[o.Value] = len(out.Columns)
			label := o.Label
			if label == "" {
				label = o.Value
			}
			out.Columns = append(out.Columns, Column{Key: o.Value, Label: label, Color: o.Color})
		}
		col := func(data map[string]any) int {
			k, _ := data[fd.at.Slug].(string)
			if i, ok := idx[k]; ok {
				return i
			}
			if _, ok := idx[""]; !ok {
				idx[""] = len(out.Columns)
				out.Columns = append(out.Columns, Column{Key: "", Label: "No " + fd.at.Name})
			}
			return idx[""]
		}
		for _, r := range res.Records {
			i := col(r.Data)
			out.Columns[i].Records = append(out.Columns[i].Records, r)
		}
		for _, e := range res.Entries {
			data := e.Record.Data
			if fd.entry {
				data = e.Data
			}
			i := col(data)
			out.Columns[i].Entries = append(out.Columns[i].Entries, e)
		}
	case LayoutDashboard:
		groups, err := s.Aggregate(a, q, v.Config.GroupBy, v.Config.Metrics)
		if err != nil {
			return nil, err
		}
		out.Groups = groups
		for _, g := range groups {
			out.Total += g.Count
		}
	}
	return out, nil
}

func and(a, b *Filter) *Filter {
	if a == nil {
		return b
	}
	return &Filter{And: []Filter{*a, *b}}
}
