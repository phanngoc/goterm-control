package bop

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
)

// Record is one instance of an object.
type Record struct {
	ID        string         `json:"id"`
	Object    string         `json:"object"`
	Title     string         `json:"title"`
	Data      map[string]any `json:"data"`
	CreatedBy string         `json:"created_by"`
	CreatedAt string         `json:"created_at"`
	UpdatedAt string         `json:"updated_at"`
}

// Hooks are where domain logic that metadata cannot express plugs in — an
// invoice number sequence, a payroll rule. They run inside the write
// transaction, after typed validation, and an error aborts the write.
// Register them before the store serves requests.
type Hooks struct {
	// Validate sees the record before (nil when creating) and after the
	// change, and may modify next.
	Validate func(a Actor, old, next map[string]any) error
}

// RegisterHooks attaches hooks to every object with this slug.
func (s *Store) RegisterHooks(object string, h *Hooks) { s.hooks[object] = h }

// writeOpts are the privileges an engine grants a write it performs itself.
type writeOpts struct {
	// workflow lets a transition set the status attribute it owns.
	workflow string
}

// CreateRecord validates values against the object and stores a new record.
func (s *Store) CreateRecord(a Actor, object string, values map[string]any) (*Record, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	var id string
	err := s.tx(func(t *sql.Tx) error {
		var err error
		id, err = s.createRecord(t, a, object, values, writeOpts{})
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.GetRecord(a, id)
}

func (s *Store) createRecord(t *sql.Tx, a Actor, object string, values map[string]any, opt writeOpts) (string, error) {
	obj, err := loadObject(t, a.Workspace, object)
	if err != nil {
		return "", err
	}
	data := map[string]any{}
	for i := range obj.Attributes {
		at := &obj.Attributes[i]
		if at.Config.Default != nil {
			data[at.Slug] = at.Config.Default
		}
	}
	if err := s.initialState(t, a, obj, data, values, &opt); err != nil {
		return "", err
	}
	id := newID("rec")
	if err := s.apply(t, a, obj, id, nil, data, values, opt); err != nil {
		return "", err
	}
	b, _ := json.Marshal(data)
	now := s.stamp()
	if _, err := t.Exec(`INSERT INTO records(id, workspace, object_id, data, created_by, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?)`, id, a.Workspace, obj.ID, string(b), a.String(), now, now); err != nil {
		return "", err
	}
	if err := s.afterWrite(t, a, obj, id, nil, data); err != nil {
		return "", err
	}
	return id, s.emit(t, a, id, obj.Slug, "record.created", data)
}

// UpdateRecord applies a patch: listed attributes are set, null clears one,
// unlisted attributes are untouched.
func (s *Store) UpdateRecord(a Actor, id string, patch map[string]any) (*Record, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	err := s.tx(func(t *sql.Tx) error { return s.updateRecord(t, a, id, patch, writeOpts{}) })
	if err != nil {
		return nil, err
	}
	return s.GetRecord(a, id)
}

func (s *Store) updateRecord(t *sql.Tx, a Actor, id string, patch map[string]any, opt writeOpts) error {
	obj, old, err := s.loadForWrite(t, a, id)
	if err != nil {
		return err
	}
	next := map[string]any{}
	for k, v := range old {
		next[k] = v
	}
	if err := s.apply(t, a, obj, id, old, next, patch, opt); err != nil {
		return err
	}
	changes := diff(old, next)
	if len(changes) == 0 {
		return nil
	}
	b, _ := json.Marshal(next)
	if _, err := t.Exec(`UPDATE records SET data=?, updated_at=? WHERE id=?`, string(b), s.stamp(), id); err != nil {
		return err
	}
	if err := s.afterWrite(t, a, obj, id, old, next); err != nil {
		return err
	}
	return s.emit(t, a, id, obj.Slug, "record.updated", changes)
}

// loadForWrite reads a record and its object inside a transaction.
func (s *Store) loadForWrite(t *sql.Tx, a Actor, id string) (*Object, map[string]any, error) {
	var slug, raw string
	err := t.QueryRow(`SELECT o.slug, r.data FROM records r JOIN objects o ON o.id=r.object_id
		WHERE r.id=? AND r.workspace=?`, id, a.Workspace).Scan(&slug, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, fmt.Errorf("%w: record %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, nil, err
	}
	obj, err := loadObject(t, a.Workspace, slug)
	if err != nil {
		return nil, nil, err
	}
	data := map[string]any{}
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return nil, nil, err
	}
	return obj, data, nil
}

// apply validates patch against obj and merges it into next. old is the
// stored data (nil when creating).
func (s *Store) apply(t *sql.Tx, a Actor, obj *Object, id string, old, next, patch map[string]any, opt writeOpts) error {
	keys := make([]string, 0, len(patch))
	for k := range patch {
		keys = append(keys, k)
	}
	sort.Strings(keys) // deterministic error messages
	for _, k := range keys {
		v := patch[k]
		at := obj.Attr(k)
		if at == nil {
			return invalid("%s has no attribute %q", obj.Slug, k)
		}
		if at.Config.Workflow != "" && at.Config.Workflow != opt.workflow {
			if old == nil || !reflect.DeepEqual(old[k], v) {
				return fmt.Errorf("%w: %s.%s is governed by workflow %q; change it with a transition", ErrForbidden, obj.Slug, k, at.Config.Workflow)
			}
		}
		if v == nil {
			delete(next, k)
			continue
		}
		n, err := normalize(at, v)
		if err != nil {
			return invalid("%s.%s: %v", obj.Slug, k, err)
		}
		if empty(n) {
			delete(next, k)
			continue
		}
		next[k] = n
	}
	for i := range obj.Attributes {
		at := &obj.Attributes[i]
		v, has := next[at.Slug]
		if at.Required && (!has || empty(v)) {
			return invalid("%s.%s is required", obj.Slug, at.Slug)
		}
		if at.Unique && has {
			var n int
			if err := t.QueryRow(`SELECT COUNT(*) FROM records WHERE object_id=? AND id<>?
				AND json_extract(data, '$.'||?) = ?`, obj.ID, id, at.Slug, v).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return fmt.Errorf("%w: another %s already has %s = %v", ErrConflict, obj.Singular, at.Slug, v)
			}
		}
	}
	if err := s.checkReferences(t, a, obj, next); err != nil {
		return err
	}
	if h := s.hooks[obj.Slug]; h != nil && h.Validate != nil {
		if err := h.Validate(a, old, next); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	}
	return nil
}

// diff is the per-attribute change list recorded on record.updated.
func diff(old, next map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range next {
		if !reflect.DeepEqual(old[k], v) {
			out[k] = map[string]any{"from": old[k], "to": v}
		}
	}
	for k, v := range old {
		if _, ok := next[k]; !ok {
			out[k] = map[string]any{"from": v, "to": nil}
		}
	}
	return out
}

// GetRecord loads one record.
func (s *Store) GetRecord(a Actor, id string) (*Record, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	rs, err := s.scanRecords(`WHERE r.id=? AND r.workspace=?`, id, a.Workspace)
	if err != nil {
		return nil, err
	}
	if len(rs) == 0 {
		return nil, fmt.Errorf("%w: record %s", ErrNotFound, id)
	}
	return &rs[0], nil
}

// DeleteRecord removes a record. The event keeps a snapshot of its data.
func (s *Store) DeleteRecord(a Actor, id string) error {
	if err := a.check(); err != nil {
		return err
	}
	return s.tx(func(t *sql.Tx) error {
		obj, old, err := s.loadForWrite(t, a, id)
		if err != nil {
			return err
		}
		if err := s.beforeDelete(t, a, obj, id); err != nil {
			return err
		}
		if _, err := t.Exec(`DELETE FROM records WHERE id=?`, id); err != nil {
			return err
		}
		return s.emit(t, a, id, obj.Slug, "record.deleted", old)
	})
}

// scanRecords runs a record SELECT with the given tail (WHERE/ORDER/LIMIT).
func (s *Store) scanRecords(tail string, args ...any) ([]Record, error) {
	rows, err := s.conn.Query(`SELECT r.id, o.slug, o.title_attr, r.data, r.created_by, r.created_at, r.updated_at
		FROM records r JOIN objects o ON o.id=r.object_id `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		var r Record
		var titleAttr, raw string
		if err := rows.Scan(&r.ID, &r.Object, &titleAttr, &raw, &r.CreatedBy, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Data = map[string]any{}
		_ = json.Unmarshal([]byte(raw), &r.Data)
		r.Title = title(r.Data, titleAttr, r.ID)
		out = append(out, r)
	}
	return out, rows.Err()
}

func title(data map[string]any, attr, fallback string) string {
	if v, ok := data[attr]; ok && !empty(v) {
		if l, isList := v.([]any); isList {
			return fmt.Sprint(l[0])
		}
		return fmt.Sprint(v)
	}
	return fallback
}

// Records lists an object's records, newest first. The View & Query Engine
// (Query) is the general form; this is the plain listing.
func (s *Store) Records(a Actor, object string, limit, offset int) ([]Record, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	oid, err := objectID(s.conn, a.Workspace, object)
	if err != nil {
		return nil, err
	}
	return s.scanRecords(`WHERE r.object_id=? ORDER BY r.created_at DESC, r.id LIMIT ? OFFSET ?`, oid, limit, offset)
}

// --- extension points other engines fill in ---------------------------------

// initialState lets the State Machine put a new record in its workflow's
// initial state. Phase 1: nothing owns a status yet.
func (s *Store) initialState(t *sql.Tx, a Actor, obj *Object, data, values map[string]any, opt *writeOpts) error {
	return nil
}

// checkReferences validates record-typed values (Relationship Engine).
func (s *Store) checkReferences(t *sql.Tx, a Actor, obj *Object, next map[string]any) error {
	return nil
}

// afterWrite keeps derived tables (relations, search index) in step.
func (s *Store) afterWrite(t *sql.Tx, a Actor, obj *Object, id string, old, next map[string]any) error {
	return nil
}

// beforeDelete lets engines refuse or cascade a record deletion.
func (s *Store) beforeDelete(t *sql.Tx, a Actor, obj *Object, id string) error { return nil }
