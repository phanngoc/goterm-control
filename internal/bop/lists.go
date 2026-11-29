package bop

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Process Context Engine.
//
// A list is a process a record takes part in — a sales pipeline, a hiring
// round, a renewal campaign. The record keeps its identity on the object;
// the list entry carries what only matters inside that process (stage, deal
// value, owner). One record can sit in many lists at once, each with its own
// context.

func init() {
	migrations = append(migrations, []string{
		// v4 — Process Context Engine.
		`CREATE TABLE lists (
			id         TEXT PRIMARY KEY,
			workspace  TEXT NOT NULL,
			slug       TEXT NOT NULL,
			name       TEXT NOT NULL,
			object_id  TEXT NOT NULL REFERENCES objects(id) ON DELETE CASCADE,
			attributes TEXT NOT NULL DEFAULT '[]',
			created_at TEXT NOT NULL,
			UNIQUE(workspace, slug)
		) STRICT`,
		`CREATE TABLE list_entries (
			id         TEXT PRIMARY KEY,
			list_id    TEXT NOT NULL REFERENCES lists(id) ON DELETE CASCADE,
			record_id  TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE,
			data       TEXT NOT NULL DEFAULT '{}',
			created_by TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(list_id, record_id)
		) STRICT`,
		`CREATE INDEX list_entries_record ON list_entries(record_id)`,
	})
}

// List is a process over one object.
type List struct {
	Slug       string      `json:"slug"`
	Name       string      `json:"name"`
	Object     string      `json:"object"`
	Attributes []Attribute `json:"attributes"`
}

// asObject lets list attributes reuse the object engine's validation.
func (l *List) asObject() *Object {
	return &Object{Slug: l.Slug, Singular: l.Name + " entry", Attributes: l.Attributes}
}

// Entry is a record's membership in a list.
type Entry struct {
	ID        string         `json:"id"`
	List      string         `json:"list"`
	Record    Record         `json:"record"`
	Data      map[string]any `json:"data"`
	CreatedBy string         `json:"created_by"`
	CreatedAt string         `json:"created_at"`
	UpdatedAt string         `json:"updated_at"`
}

// DefineList creates or redefines a list. Redefining replaces its attribute
// set; values of attributes that are dropped stay in entries but are no
// longer shown or validated.
func (s *Store) DefineList(a Actor, l List) (*List, error) {
	if err := a.requireSchema(); err != nil {
		return nil, err
	}
	if err := checkSlug("list", l.Slug); err != nil {
		return nil, err
	}
	if l.Name == "" {
		l.Name = l.Slug
	}
	seen := map[string]bool{}
	for i := range l.Attributes {
		at := &l.Attributes[i]
		if err := checkSlug("list attribute", at.Slug); err != nil {
			return nil, err
		}
		if seen[at.Slug] {
			return nil, invalid("list %s: attribute %s twice", l.Slug, at.Slug)
		}
		seen[at.Slug] = true
		if !knownTypes[at.Type] {
			return nil, invalid("list attribute %s: unknown type %q", at.Slug, at.Type)
		}
		if at.Unique || at.Config.Inverse != "" || at.Config.Workflow != "" {
			return nil, invalid("list attribute %s: unique, inverse and workflow are object-level features", at.Slug)
		}
		if at.Type == TypeMultiSelect {
			at.Multi = true
		}
		if at.Multi && !multiCapable[at.Type] && at.Type != TypeMultiSelect {
			return nil, invalid("list attribute %s: type %s cannot be multi", at.Slug, at.Type)
		}
		if (at.Type == TypeSelect || at.Type == TypeStatus || at.Type == TypeMultiSelect) && len(at.Config.Options) == 0 {
			return nil, invalid("list attribute %s: %s needs options", at.Slug, at.Type)
		}
		if at.Type == TypeRecord && at.Config.Target == "" {
			return nil, invalid("list attribute %s: a record attribute needs a target", at.Slug)
		}
		if at.Name == "" {
			at.Name = at.Slug
		}
		at.Position = i + 1
	}
	err := s.tx(func(t *sql.Tx) error {
		oid, err := objectID(t, a.Workspace, l.Object)
		if err != nil {
			return err
		}
		for _, at := range l.Attributes {
			if at.Type == TypeRecord {
				if _, err := objectID(t, a.Workspace, at.Config.Target); err != nil {
					return invalid("list attribute %s: target %v", at.Slug, err)
				}
			}
		}
		attrs, _ := json.Marshal(l.Attributes)
		var existing string
		err = t.QueryRow(`SELECT object_id FROM lists WHERE workspace=? AND slug=?`, a.Workspace, l.Slug).Scan(&existing)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			_, err = t.Exec(`INSERT INTO lists(id, workspace, slug, name, object_id, attributes, created_at) VALUES(?,?,?,?,?,?,?)`,
				newID("lst"), a.Workspace, l.Slug, l.Name, oid, string(attrs), s.stamp())
		case err != nil:
			return err
		case existing != oid:
			return fmt.Errorf("%w: list %s is over another object", ErrConflict, l.Slug)
		default:
			_, err = t.Exec(`UPDATE lists SET name=?, attributes=? WHERE workspace=? AND slug=?`, l.Name, string(attrs), a.Workspace, l.Slug)
		}
		if err != nil {
			return err
		}
		return s.emit(t, a, "", l.Object, "schema.list", map[string]any{"slug": l.Slug})
	})
	if err != nil {
		return nil, err
	}
	return s.List(a, l.Slug)
}

// List loads a list definition.
func (s *Store) List(a Actor, slug string) (*List, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	l, _, err := loadList(s.conn, a.Workspace, slug)
	return l, err
}

func loadList(q querier, workspace, slug string) (*List, string, error) {
	l := &List{}
	var id, attrs string
	err := q.QueryRow(`SELECT l.id, l.slug, l.name, o.slug, l.attributes FROM lists l JOIN objects o ON o.id=l.object_id
		WHERE l.workspace=? AND l.slug=?`, workspace, slug).Scan(&id, &l.Slug, &l.Name, &l.Object, &attrs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", fmt.Errorf("%w: list %q", ErrNotFound, slug)
	}
	if err != nil {
		return nil, "", err
	}
	return l, id, json.Unmarshal([]byte(attrs), &l.Attributes)
}

// Lists lists the workspace's lists.
func (s *Store) Lists(a Actor) ([]List, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	rows, err := s.conn.Query(`SELECT slug FROM lists WHERE workspace=? ORDER BY slug`, a.Workspace)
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
	out := make([]List, 0, len(slugs))
	for _, sl := range slugs {
		l, _, err := loadList(s.conn, a.Workspace, sl)
		if err != nil {
			return nil, err
		}
		out = append(out, *l)
	}
	return out, nil
}

// applyEntry validates a patch against the list's attributes into next.
func (s *Store) applyEntry(t *sql.Tx, a Actor, l *List, next, patch map[string]any) error {
	obj := l.asObject()
	keys := make([]string, 0, len(patch))
	for k := range patch {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		at := obj.Attr(k)
		if at == nil {
			return invalid("list %s has no attribute %q", l.Slug, k)
		}
		if patch[k] == nil {
			delete(next, k)
			continue
		}
		n, err := normalize(at, patch[k])
		if err != nil {
			return invalid("%s.%s: %v", l.Slug, k, err)
		}
		if empty(n) {
			delete(next, k)
		} else {
			next[k] = n
		}
	}
	for _, at := range obj.Attributes {
		if at.Required && empty(next[at.Slug]) {
			return invalid("%s.%s is required", l.Slug, at.Slug)
		}
	}
	return s.checkReferences(t, a, obj, next)
}

// AddToList puts a record into a list with its process-specific values.
func (s *Store) AddToList(a Actor, list, recordID string, values map[string]any) (*Entry, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	var id string
	err := s.tx(func(t *sql.Tx) error {
		l, lid, err := loadList(t, a.Workspace, list)
		if err != nil {
			return err
		}
		var objSlug string
		err = t.QueryRow(`SELECT o.slug FROM records r JOIN objects o ON o.id=r.object_id WHERE r.id=? AND r.workspace=?`,
			recordID, a.Workspace).Scan(&objSlug)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: record %s", ErrNotFound, recordID)
		}
		if err != nil {
			return err
		}
		if objSlug != l.Object {
			return invalid("list %s holds %s records, not %s", l.Slug, l.Object, objSlug)
		}
		if err := canRecord(t, a, recordID, "write"); err != nil {
			return err
		}
		data := map[string]any{}
		for _, at := range l.Attributes {
			if at.Config.Default != nil {
				data[at.Slug] = at.Config.Default
			}
		}
		if err := s.applyEntry(t, a, l, data, values); err != nil {
			return err
		}
		b, _ := json.Marshal(data)
		id = newID("ent")
		now := s.stamp()
		if _, err := t.Exec(`INSERT INTO list_entries(id, list_id, record_id, data, created_by, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?)`, id, lid, recordID, string(b), a.String(), now, now); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: record %s is already in %s", ErrConflict, recordID, l.Slug)
			}
			return err
		}
		return s.emit(t, a, recordID, l.Object, "list.added", map[string]any{"list": l.Slug, "entry": id, "data": data})
	})
	if err != nil {
		return nil, err
	}
	return s.Entry(a, id)
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// UpdateEntry patches an entry's list values.
func (s *Store) UpdateEntry(a Actor, entryID string, patch map[string]any) (*Entry, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	err := s.tx(func(t *sql.Tx) error {
		listSlug, recordID, raw, err := entryForWrite(t, a, entryID)
		if err != nil {
			return err
		}
		l, _, err := loadList(t, a.Workspace, listSlug)
		if err != nil {
			return err
		}
		old := map[string]any{}
		_ = json.Unmarshal([]byte(raw), &old)
		next := map[string]any{}
		for k, v := range old {
			next[k] = v
		}
		if err := s.applyEntry(t, a, l, next, patch); err != nil {
			return err
		}
		changes := diff(old, next)
		if len(changes) == 0 {
			return nil
		}
		b, _ := json.Marshal(next)
		if _, err := t.Exec(`UPDATE list_entries SET data=?, updated_at=? WHERE id=?`, string(b), s.stamp(), entryID); err != nil {
			return err
		}
		return s.emit(t, a, recordID, l.Object, "list.updated", map[string]any{"list": l.Slug, "entry": entryID, "changes": changes})
	})
	if err != nil {
		return nil, err
	}
	return s.Entry(a, entryID)
}

func entryForWrite(t *sql.Tx, a Actor, entryID string) (list, record, data string, err error) {
	err = t.QueryRow(`SELECT l.slug, e.record_id, e.data FROM list_entries e JOIN lists l ON l.id=e.list_id
		WHERE e.id=? AND l.workspace=?`, entryID, a.Workspace).Scan(&list, &record, &data)
	if errors.Is(err, sql.ErrNoRows) {
		err = fmt.Errorf("%w: entry %s", ErrNotFound, entryID)
	}
	if err == nil {
		if cerr := canRecord(t, a, record, "write"); errors.Is(cerr, ErrNotFound) {
			err = fmt.Errorf("%w: entry %s", ErrNotFound, entryID)
		} else {
			err = cerr
		}
	}
	return
}

// RemoveEntry takes a record out of a list. The record itself stays.
func (s *Store) RemoveEntry(a Actor, entryID string) error {
	if err := a.check(); err != nil {
		return err
	}
	return s.tx(func(t *sql.Tx) error {
		listSlug, recordID, raw, err := entryForWrite(t, a, entryID)
		if err != nil {
			return err
		}
		if _, err := t.Exec(`DELETE FROM list_entries WHERE id=?`, entryID); err != nil {
			return err
		}
		var objSlug string
		t.QueryRow(`SELECT o.slug FROM lists l JOIN objects o ON o.id=l.object_id WHERE l.workspace=? AND l.slug=?`,
			a.Workspace, listSlug).Scan(&objSlug)
		return s.emit(t, a, recordID, objSlug, "list.removed", map[string]any{"list": listSlug, "entry": entryID, "data": json.RawMessage(raw)})
	})
}

const entrySelect = `SELECT e.id, l.slug, e.data, e.created_by, e.created_at, e.updated_at,
	r.id, o.slug, o.title_attr, r.data, r.created_by, r.created_at, r.updated_at
	FROM list_entries e JOIN lists l ON l.id=e.list_id
	JOIN records r ON r.id=e.record_id JOIN objects o ON o.id=r.object_id `

func (s *Store) scanEntries(tail string, args ...any) ([]Entry, error) {
	rows, err := s.conn.Query(entrySelect+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var e Entry
		var edata, titleAttr, rdata string
		if err := rows.Scan(&e.ID, &e.List, &edata, &e.CreatedBy, &e.CreatedAt, &e.UpdatedAt,
			&e.Record.ID, &e.Record.Object, &titleAttr, &rdata, &e.Record.CreatedBy, &e.Record.CreatedAt, &e.Record.UpdatedAt); err != nil {
			return nil, err
		}
		e.Data, e.Record.Data = map[string]any{}, map[string]any{}
		_ = json.Unmarshal([]byte(edata), &e.Data)
		_ = json.Unmarshal([]byte(rdata), &e.Record.Data)
		e.Record.Title = title(e.Record.Data, titleAttr, e.Record.ID)
		out = append(out, e)
	}
	return out, rows.Err()
}

// Entry loads one entry with its record.
func (s *Store) Entry(a Actor, id string) (*Entry, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	p, pargs := vis(a, "r", "read")
	es, err := s.scanEntries(`WHERE e.id=? AND l.workspace=? AND `+p, append([]any{id, a.Workspace}, pargs...)...)
	if err != nil {
		return nil, err
	}
	if len(es) == 0 {
		return nil, fmt.Errorf("%w: entry %s", ErrNotFound, id)
	}
	return &es[0], nil
}

// Entries lists a list's entries, oldest first (pipeline order).
func (s *Store) Entries(a Actor, list string, limit, offset int) ([]Entry, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if _, _, err := loadList(s.conn, a.Workspace, list); err != nil {
		return nil, err
	}
	p, pargs := vis(a, "r", "read")
	return s.scanEntries(`WHERE l.workspace=? AND l.slug=? AND `+p+` ORDER BY e.created_at, e.rowid LIMIT ? OFFSET ?`,
		append(append([]any{a.Workspace, list}, pargs...), limit, offset)...)
}

// ListsOf is a record's whole process context: every list it is in, with
// the values it has there.
func (s *Store) ListsOf(a Actor, recordID string) ([]Entry, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	p, pargs := vis(a, "r", "read")
	return s.scanEntries(`WHERE e.record_id=? AND l.workspace=? AND `+p+` ORDER BY l.slug`,
		append([]any{recordID, a.Workspace}, pargs...)...)
}
