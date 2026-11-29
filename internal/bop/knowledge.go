package bop

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Knowledge Engine.
//
// Records say what is; notes say why. A note is markdown, attached to a
// record or standing alone as a page in a tree. Every edit keeps a version.
// A record id written in a note's body is a mention: the record then knows
// which documents talk about it. Records and notes share one full-text
// index, and Context assembles everything known about a record — the pack
// an AI agent reads before it acts.

func init() {
	register("knowledge", []string{
		// v4 — Knowledge Engine.
		`CREATE TABLE notes (
			id         TEXT PRIMARY KEY,
			workspace  TEXT NOT NULL,
			record_id  TEXT REFERENCES records(id) ON DELETE CASCADE,  -- NULL: a standalone page
			parent_id  TEXT REFERENCES notes(id) ON DELETE SET NULL,
			title      TEXT NOT NULL,
			body       TEXT NOT NULL DEFAULT '',
			version    INTEGER NOT NULL DEFAULT 1,
			created_by TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_by TEXT NOT NULL,
			updated_at TEXT NOT NULL
		) STRICT`,
		`CREATE INDEX notes_record ON notes(record_id)`,
		`CREATE INDEX notes_workspace ON notes(workspace, updated_at)`,
		`CREATE TABLE note_versions (
			note_id TEXT NOT NULL REFERENCES notes(id) ON DELETE CASCADE,
			version INTEGER NOT NULL,
			title   TEXT NOT NULL,
			body    TEXT NOT NULL,
			by      TEXT NOT NULL,
			at      TEXT NOT NULL,
			PRIMARY KEY(note_id, version)
		) STRICT`,
		`CREATE TABLE note_links (
			note_id   TEXT NOT NULL REFERENCES notes(id) ON DELETE CASCADE,
			record_id TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE,
			PRIMARY KEY(note_id, record_id)
		) STRICT`,
		`CREATE INDEX note_links_record ON note_links(record_id)`,
		`CREATE VIRTUAL TABLE search_index USING fts5(
			kind UNINDEXED, ref UNINDEXED, workspace UNINDEXED, object UNINDEXED,
			title, body,
			tokenize = 'unicode61 remove_diacritics 2'
		)`,
	})
}

// Note is a markdown document.
type Note struct {
	ID        string   `json:"id"`
	Record    string   `json:"record,omitempty"`
	Parent    string   `json:"parent,omitempty"`
	Title     string   `json:"title"`
	Body      string   `json:"body"`
	Version   int      `json:"version"`
	Mentions  []string `json:"mentions,omitempty"`
	CreatedBy string   `json:"created_by"`
	CreatedAt string   `json:"created_at"`
	UpdatedBy string   `json:"updated_by"`
	UpdatedAt string   `json:"updated_at"`
}

// NoteInput creates or edits a note.
type NoteInput struct {
	Record string `json:"record,omitempty"`
	Parent string `json:"parent,omitempty"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	// BaseVersion, when editing, is the version the editor started from;
	// a newer stored version means someone else saved first.
	BaseVersion int `json:"base_version,omitempty"`
}

var mentionRe = regexp.MustCompile(`rec_[0-9a-f]{20}`)

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// CreateNote writes a new note.
func (s *Store) CreateNote(a Actor, in NoteInput) (*Note, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Title) == "" {
		return nil, invalid("a note needs a title")
	}
	id := newID("note")
	err := s.tx(func(t *sql.Tx) error {
		if in.Record != "" {
			if err := recordInWorkspace(t, a, in.Record); err != nil {
				return err
			}
		}
		if in.Parent != "" {
			if err := noteInWorkspace(t, a, in.Parent); err != nil {
				return err
			}
		}
		now := s.stamp()
		if _, err := t.Exec(`INSERT INTO notes(id, workspace, record_id, parent_id, title, body, created_by, created_at, updated_by, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?)`, id, a.Workspace, nullable(in.Record), nullable(in.Parent),
			in.Title, in.Body, a.String(), now, a.String(), now); err != nil {
			return err
		}
		if in.Parent != "" {
			if err := inheritNoteAccess(t, in.Parent, id); err != nil {
				return err
			}
		}
		if err := s.afterNote(t, a, id, 1, in.Title, in.Body); err != nil {
			return err
		}
		if in.Record != "" {
			return s.emit(t, a, in.Record, "", "note.added", map[string]any{"note": id, "title": in.Title})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.Note(a, id)
}

// UpdateNote saves a new version of a note.
func (s *Store) UpdateNote(a Actor, id string, in NoteInput) (*Note, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	err := s.tx(func(t *sql.Tx) error {
		if err := canNote(t, a, id, "write"); err != nil {
			return err
		}
		var version int
		var record sql.NullString
		var oldTitle string
		err := t.QueryRow(`SELECT version, record_id, title FROM notes WHERE id=? AND workspace=?`, id, a.Workspace).
			Scan(&version, &record, &oldTitle)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: note %s", ErrNotFound, id)
		}
		if err != nil {
			return err
		}
		if in.BaseVersion != 0 && in.BaseVersion != version {
			return fmt.Errorf("%w: note %s is at version %d, you edited version %d", ErrConflict, id, version, in.BaseVersion)
		}
		if strings.TrimSpace(in.Title) == "" {
			in.Title = oldTitle
		}
		if in.Parent != "" {
			if in.Parent == id {
				return invalid("a note cannot be its own parent")
			}
			if err := noteInWorkspace(t, a, in.Parent); err != nil {
				return err
			}
		}
		version++
		if _, err := t.Exec(`UPDATE notes SET title=?, body=?, version=?, parent_id=COALESCE(?, parent_id), updated_by=?, updated_at=? WHERE id=?`,
			in.Title, in.Body, version, nullable(in.Parent), a.String(), s.stamp(), id); err != nil {
			return err
		}
		if err := s.afterNote(t, a, id, version, in.Title, in.Body); err != nil {
			return err
		}
		if record.Valid {
			return s.emit(t, a, record.String, "", "note.updated", map[string]any{"note": id, "version": version})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.Note(a, id)
}

// afterNote stores the version, re-derives mentions and re-indexes.
func (s *Store) afterNote(t *sql.Tx, a Actor, id string, version int, title, body string) error {
	if _, err := t.Exec(`INSERT INTO note_versions(note_id, version, title, body, by, at) VALUES(?,?,?,?,?,?)`,
		id, version, title, body, a.String(), s.stamp()); err != nil {
		return err
	}
	if _, err := t.Exec(`DELETE FROM note_links WHERE note_id=?`, id); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, m := range mentionRe.FindAllString(body, -1) {
		if seen[m] {
			continue
		}
		seen[m] = true
		// Only records of this workspace become links; anything else is text.
		if _, err := t.Exec(`INSERT INTO note_links(note_id, record_id)
			SELECT ?, id FROM records WHERE id=? AND workspace=?`, id, m, a.Workspace); err != nil {
			return err
		}
	}
	if _, err := t.Exec(`DELETE FROM search_index WHERE kind='note' AND ref=?`, id); err != nil {
		return err
	}
	_, err := t.Exec(`INSERT INTO search_index(kind, ref, workspace, object, title, body) VALUES('note',?,?,'',?,?)`,
		id, a.Workspace, title, body)
	return err
}

// DeleteNote removes a note and its history.
func (s *Store) DeleteNote(a Actor, id string) error {
	if err := a.check(); err != nil {
		return err
	}
	return s.tx(func(t *sql.Tx) error {
		if err := canNote(t, a, id, "write"); err != nil {
			return err
		}
		var record sql.NullString
		var title string
		err := t.QueryRow(`SELECT record_id, title FROM notes WHERE id=? AND workspace=?`, id, a.Workspace).Scan(&record, &title)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: note %s", ErrNotFound, id)
		}
		if err != nil {
			return err
		}
		if _, err := t.Exec(`DELETE FROM notes WHERE id=?`, id); err != nil {
			return err
		}
		if _, err := t.Exec(`DELETE FROM search_index WHERE kind='note' AND ref=?`, id); err != nil {
			return err
		}
		if record.Valid {
			return s.emit(t, a, record.String, "", "note.deleted", map[string]any{"note": id, "title": title})
		}
		return nil
	})
}

// recordInWorkspace: the record exists in a's workspace and a can see it.
func recordInWorkspace(q querier, a Actor, id string) error { return canRecord(q, a, id, "read") }

// noteInWorkspace: the note exists in a's workspace and a can see it.
func noteInWorkspace(q querier, a Actor, id string) error { return canNote(q, a, id, "read") }

const noteSelect = `SELECT n.id, COALESCE(n.record_id,''), COALESCE(n.parent_id,''), n.title, n.body, n.version,
	n.created_by, n.created_at, n.updated_by, n.updated_at,
	COALESCE((SELECT json_group_array(record_id) FROM note_links WHERE note_id=n.id), '[]')
	FROM notes n `

func (s *Store) scanNotes(tail string, args ...any) ([]Note, error) {
	rows, err := s.conn.Query(noteSelect+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Note
	for rows.Next() {
		var n Note
		var mentions string
		if err := rows.Scan(&n.ID, &n.Record, &n.Parent, &n.Title, &n.Body, &n.Version,
			&n.CreatedBy, &n.CreatedAt, &n.UpdatedBy, &n.UpdatedAt, &mentions); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(mentions), &n.Mentions)
		out = append(out, n)
	}
	return out, rows.Err()
}

// Note loads one note.
func (s *Store) Note(a Actor, id string) (*Note, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	p, pargs := noteVis(a, "n", "read")
	ns, err := s.scanNotes(`WHERE n.id=? AND n.workspace=? AND `+p, append([]any{id, a.Workspace}, pargs...)...)
	if err != nil {
		return nil, err
	}
	if len(ns) == 0 {
		return nil, fmt.Errorf("%w: note %s", ErrNotFound, id)
	}
	return &ns[0], nil
}

// Notes lists notes: those attached to recordID, or the standalone pages
// under parent ("" for the top level) when recordID is empty.
func (s *Store) Notes(a Actor, recordID, parent string) ([]Note, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	p, pargs := noteVis(a, "n", "read")
	if recordID != "" {
		return s.scanNotes(`WHERE n.workspace=? AND n.record_id=? AND `+p+` ORDER BY n.updated_at DESC`,
			append([]any{a.Workspace, recordID}, pargs...)...)
	}
	return s.scanNotes(`WHERE n.workspace=? AND n.record_id IS NULL AND COALESCE(n.parent_id,'')=? AND `+p+` ORDER BY n.title`,
		append([]any{a.Workspace, parent}, pargs...)...)
}

// NoteVersion is one saved version of a note.
type NoteVersion struct {
	Version int    `json:"version"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	By      string `json:"by"`
	At      string `json:"at"`
}

// NoteHistory lists a note's versions, newest first.
func (s *Store) NoteHistory(a Actor, id string) ([]NoteVersion, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if err := noteInWorkspace(s.conn, a, id); err != nil {
		return nil, err
	}
	rows, err := s.conn.Query(`SELECT version, title, body, by, at FROM note_versions WHERE note_id=? ORDER BY version DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NoteVersion
	for rows.Next() {
		var v NoteVersion
		if err := rows.Scan(&v.Version, &v.Title, &v.Body, &v.By, &v.At); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// --- search -------------------------------------------------------------------

// indexRecord re-indexes a record's title and text-like values.
func (s *Store) indexRecord(t *sql.Tx, a Actor, obj *Object, id string, data map[string]any) error {
	if _, err := t.Exec(`DELETE FROM search_index WHERE kind='record' AND ref=?`, id); err != nil {
		return err
	}
	var parts []string
	for _, at := range obj.Attributes {
		switch at.Type {
		case TypeText, TypeLongText, TypeEmail, TypeURL, TypePhone, TypeSelect, TypeMultiSelect, TypeStatus:
		default:
			continue
		}
		if at.Slug == obj.TitleAttr {
			continue
		}
		switch v := data[at.Slug].(type) {
		case string:
			parts = append(parts, v)
		case []any:
			for _, x := range v {
				parts = append(parts, fmt.Sprint(x))
			}
		}
	}
	_, err := t.Exec(`INSERT INTO search_index(kind, ref, workspace, object, title, body) VALUES('record',?,?,?,?,?)`,
		id, a.Workspace, obj.Slug, title(data, obj.TitleAttr, ""), strings.Join(parts, "\n"))
	return err
}

// unindexRecord drops a record and its attached notes from search; the rows
// themselves go by foreign-key cascade.
func (s *Store) unindexRecord(t *sql.Tx, id string) error {
	if _, err := t.Exec(`DELETE FROM search_index WHERE kind='note' AND ref IN (SELECT id FROM notes WHERE record_id=?)`, id); err != nil {
		return err
	}
	_, err := t.Exec(`DELETE FROM search_index WHERE kind='record' AND ref=?`, id)
	return err
}

// Hit is one search result.
type Hit struct {
	Kind    string `json:"kind"` // record | note
	ID      string `json:"id"`
	Object  string `json:"object,omitempty"`
	Title   string `json:"title"`
	Snippet string `json:"snippet"`
}

// ftsQuery turns free text into an FTS5 query: every word must match, as a
// prefix, and nothing the user types is read as FTS syntax.
func ftsQuery(q string) string {
	var terms []string
	for _, w := range strings.Fields(q) {
		w = strings.ReplaceAll(w, `"`, `""`)
		terms = append(terms, `"`+w+`"*`)
	}
	return strings.Join(terms, " ")
}

// Search finds records and notes. kind narrows to "record" or "note".
func (s *Store) Search(a Actor, q, kind string, limit int) ([]Hit, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	fq := ftsQuery(q)
	if fq == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rv, rargs := vis(a, "r", "read")
	nv, nargs := noteVis(a, "n", "read")
	sqlq := `SELECT kind, ref, object, title, snippet(search_index, 5, '[', ']', '…', 12)
		FROM search_index WHERE search_index MATCH ? AND workspace=?
		AND (kind<>'record' OR EXISTS (SELECT 1 FROM records r WHERE r.id=search_index.ref AND ` + rv + `))
		AND (kind<>'note' OR EXISTS (SELECT 1 FROM notes n WHERE n.id=search_index.ref AND ` + nv + `))`
	args := append(append([]any{fq, a.Workspace}, rargs...), nargs...)
	if kind != "" {
		sqlq += ` AND kind=?`
		args = append(args, kind)
	}
	sqlq += ` ORDER BY bm25(search_index, 0, 0, 0, 0, 5.0, 1.0) LIMIT ?`
	args = append(args, limit)
	rows, err := s.conn.Query(sqlq, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Hit
	for rows.Next() {
		var h Hit
		if err := rows.Scan(&h.Kind, &h.ID, &h.Object, &h.Title, &h.Snippet); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// --- context ------------------------------------------------------------------

// RelatedGroup is the records one relation attribute points at.
type RelatedGroup struct {
	Attribute string   `json:"attribute"`
	Object    string   `json:"object"`
	Records   []Record `json:"records"`
}

// RecordContext is everything the platform knows about one record.
type RecordContext struct {
	Record      Record         `json:"record"`
	Object      Object         `json:"object"`
	Related     []RelatedGroup `json:"related,omitempty"`
	Backlinks   []Backlink     `json:"backlinks,omitempty"`
	Lists       []Entry        `json:"lists,omitempty"`
	Notes       []Note         `json:"notes,omitempty"`
	MentionedIn []Note         `json:"mentioned_in,omitempty"`
	Transitions []Available    `json:"transitions,omitempty"`
	Activity    []Event        `json:"activity,omitempty"`
	// Links are the rooms, tasks and messages this record is part of.
	Links []Link `json:"links,omitempty"`
	// Automation is what rules did with this record lately.
	Automation []RuleRun `json:"automation,omitempty"`
}

// Context assembles a record's knowledge pack.
func (s *Store) Context(a Actor, recordID string) (*RecordContext, error) {
	r, err := s.GetRecord(a, recordID)
	if err != nil {
		return nil, err
	}
	obj, err := s.Object(a, r.Object)
	if err != nil {
		return nil, err
	}
	c := &RecordContext{Record: *r, Object: *obj}
	for _, at := range obj.Attributes {
		if at.Type != TypeRecord {
			continue
		}
		refs := ids(r.Data[at.Slug])
		if len(refs) == 0 {
			continue
		}
		g := RelatedGroup{Attribute: at.Slug, Object: at.Config.Target}
		for _, id := range refs {
			if rr, err := s.GetRecord(a, id); err == nil {
				g.Records = append(g.Records, *rr)
			}
		}
		c.Related = append(c.Related, g)
	}
	// Backlinks the inverse attributes already show are noise; keep the rest.
	shown := map[string]bool{}
	for _, g := range c.Related {
		for _, rr := range g.Records {
			shown[rr.ID] = true
		}
	}
	bl, err := s.Backlinks(a, recordID)
	if err != nil {
		return nil, err
	}
	for _, b := range bl {
		if !shown[b.Record] {
			c.Backlinks = append(c.Backlinks, b)
		}
	}
	if c.Lists, err = s.ListsOf(a, recordID); err != nil {
		return nil, err
	}
	if c.Notes, err = s.Notes(a, recordID, ""); err != nil {
		return nil, err
	}
	np, nargs := noteVis(a, "n", "read")
	if c.MentionedIn, err = s.scanNotes(`JOIN note_links l ON l.note_id=n.id
		WHERE l.record_id=? AND n.workspace=? AND COALESCE(n.record_id,'')<>? AND `+np+` ORDER BY n.updated_at DESC`,
		append([]any{recordID, a.Workspace, recordID}, nargs...)...); err != nil {
		return nil, err
	}
	if c.Transitions, err = s.AvailableTransitions(a, recordID); err != nil {
		return nil, err
	}
	if c.Activity, err = s.Events(a, recordID, 20); err != nil {
		return nil, err
	}
	if c.Links, err = s.Links(a, recordID); err != nil {
		return nil, err
	}
	if c.Automation, err = s.RuleRuns(a, "", recordID, 10); err != nil {
		return nil, err
	}
	sort.SliceStable(c.Related, func(i, j int) bool { return c.Related[i].Attribute < c.Related[j].Attribute })
	return c, nil
}
