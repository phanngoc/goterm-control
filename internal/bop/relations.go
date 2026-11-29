package bop

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// Relationship Engine.
//
// A record-typed attribute points at records of its target object. The
// relations table is the source of truth; each record's data keeps a copy
// of its own side so a read is one row. When the attribute has an inverse,
// every link is stored twice — once per direction — and both records' data
// are kept in step inside the same transaction.
//
// The mirrored side is written indirectly: it does not run required checks
// or hooks, because the person writing one record cannot be asked to satisfy
// the rules of another.

func init() {
	migrations = append(migrations, []string{
		// v2 — Relationship Engine.
		`CREATE TABLE relations (
			id          INTEGER PRIMARY KEY AUTOINCREMENT,
			workspace   TEXT NOT NULL,
			from_record TEXT NOT NULL,
			attr_id     TEXT NOT NULL,
			to_record   TEXT NOT NULL,
			UNIQUE(from_record, attr_id, to_record)
		) STRICT`,
		`CREATE INDEX relations_to ON relations(to_record)`,
		`CREATE INDEX relations_attr ON relations(attr_id)`,
	})
}

// ids reads a stored record-attribute value as a list of record ids.
func ids(v any) []string {
	switch x := v.(type) {
	case string:
		if x != "" {
			return []string{x}
		}
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// linkInverse wires a record attribute to its inverse on the target object,
// creating the inverse when it does not exist yet, and backfills mirror rows
// for links made before the inverse existed.
func (s *Store) linkInverse(t *sql.Tx, a Actor, ownID string, at *Attribute) error {
	targetID, err := objectID(t, a.Workspace, at.Config.Target)
	if err != nil {
		return invalid("attribute %s: target %v (define it first)", at.Slug, err)
	}
	if at.Config.Inverse == "" {
		return nil
	}
	if err := checkSlug("inverse attribute", at.Config.Inverse); err != nil {
		return err
	}
	var ownSlug, ownPlural, atID string
	t.QueryRow(`SELECT slug, plural FROM objects WHERE id=?`, ownID).Scan(&ownSlug, &ownPlural)
	t.QueryRow(`SELECT id FROM attributes WHERE object_id=? AND slug=?`, ownID, at.Slug).Scan(&atID)

	var invID string
	if targetID == ownID && at.Config.Inverse == at.Slug {
		invID = atID // symmetric: "related tickets"
	} else {
		var typ, cfgRaw string
		err := t.QueryRow(`SELECT id, type, config FROM attributes WHERE object_id=? AND slug=?`,
			targetID, at.Config.Inverse).Scan(&invID, &typ, &cfgRaw)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			invID = newID("att")
			cfg, _ := json.Marshal(AttrConfig{Target: ownSlug, Inverse: at.Slug})
			if _, err := t.Exec(`INSERT INTO attributes(id, object_id, slug, name, type, multi, config, position)
				VALUES(?,?,?,?,?,1,?,(SELECT COALESCE(MAX(position),0)+1 FROM attributes WHERE object_id=?))`,
				invID, targetID, at.Config.Inverse, ownPlural, TypeRecord, string(cfg), targetID); err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			var cfg AttrConfig
			_ = json.Unmarshal([]byte(cfgRaw), &cfg)
			if typ != TypeRecord || cfg.Target != ownSlug {
				return invalid("inverse %s.%s must be a record attribute targeting %s", at.Config.Target, at.Config.Inverse, ownSlug)
			}
			if cfg.Inverse != "" && cfg.Inverse != at.Slug {
				return fmt.Errorf("%w: %s.%s is already the inverse of %s", ErrConflict, at.Config.Target, at.Config.Inverse, cfg.Inverse)
			}
			cfg.Inverse = at.Slug
			b, _ := json.Marshal(cfg)
			if _, err := t.Exec(`UPDATE attributes SET config=? WHERE id=?`, string(b), invID); err != nil {
				return err
			}
		}
	}
	// Backfill both directions, then refresh every record whose side grew.
	for _, pair := range [][2]string{{atID, invID}, {invID, atID}} {
		rows, err := t.Query(`SELECT r.to_record, r.from_record FROM relations r
			WHERE r.attr_id=? AND NOT EXISTS (SELECT 1 FROM relations m
				WHERE m.attr_id=? AND m.from_record=r.to_record AND m.to_record=r.from_record)`, pair[0], pair[1])
		if err != nil {
			return err
		}
		var missing [][2]string
		for rows.Next() {
			var from, to string
			rows.Scan(&from, &to)
			missing = append(missing, [2]string{from, to})
		}
		rows.Close()
		for _, m := range missing {
			if err := s.insertLink(t, a, m[0], pair[1], m[1]); err != nil {
				return err
			}
			if err := s.refresh(t, m[0], pair[1]); err != nil {
				return err
			}
		}
	}
	return nil
}

// inverseOf returns the id of at's inverse attribute, or "".
func inverseOf(q querier, workspace string, at *Attribute) (string, error) {
	if at.Config.Inverse == "" {
		return "", nil
	}
	var id string
	err := q.QueryRow(`SELECT a.id FROM attributes a JOIN objects o ON o.id=a.object_id
		WHERE o.workspace=? AND o.slug=? AND a.slug=?`, workspace, at.Config.Target, at.Config.Inverse).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// checkReferences: every id in a record attribute must be a record of the
// attribute's target object, in the actor's workspace.
func (s *Store) checkReferences(t *sql.Tx, a Actor, obj *Object, next map[string]any) error {
	for i := range obj.Attributes {
		at := &obj.Attributes[i]
		if at.Type != TypeRecord {
			continue
		}
		refs := ids(next[at.Slug])
		if len(refs) == 0 {
			continue
		}
		tid, err := objectID(t, a.Workspace, at.Config.Target)
		if err != nil {
			return err
		}
		for _, r := range refs {
			var n int
			p, pargs := vis(a, "r", "read")
			if err := t.QueryRow(`SELECT COUNT(*) FROM records r WHERE r.id=? AND r.object_id=? AND r.workspace=? AND `+p,
				append([]any{r, tid, a.Workspace}, pargs...)...).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return invalid("%s.%s: %s is not a %s", obj.Slug, at.Slug, r, at.Config.Target)
			}
		}
	}
	return nil
}

// afterWrite keeps derived state in step with a record that just changed.
func (s *Store) afterWrite(t *sql.Tx, a Actor, obj *Object, id string, old, next map[string]any) error {
	if err := s.syncRelations(t, a, obj, id, next); err != nil {
		return err
	}
	return s.indexRecord(t, a, obj, id, next)
}

func (s *Store) syncRelations(t *sql.Tx, a Actor, obj *Object, id string, next map[string]any) error {
	for i := range obj.Attributes {
		at := &obj.Attributes[i]
		if at.Type != TypeRecord {
			continue
		}
		want := map[string]bool{}
		for _, r := range ids(next[at.Slug]) {
			want[r] = true
		}
		have := map[string]bool{}
		rows, err := t.Query(`SELECT to_record FROM relations WHERE from_record=? AND attr_id=?`, id, at.ID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var r string
			rows.Scan(&r)
			have[r] = true
		}
		rows.Close()
		inv, err := inverseOf(t, a.Workspace, at)
		if err != nil {
			return err
		}
		for r := range have {
			if want[r] {
				continue
			}
			if err := s.unlink(t, a, id, at.ID, r, inv); err != nil {
				return err
			}
		}
		for r := range want {
			if have[r] {
				continue
			}
			if err := s.insertLink(t, a, id, at.ID, r); err != nil {
				return err
			}
			if inv == "" || r == id {
				continue
			}
			if err := s.claimSingle(t, a, r, inv, id, at.ID); err != nil {
				return err
			}
			if err := s.insertLink(t, a, r, inv, id); err != nil {
				return err
			}
			if err := s.refresh(t, r, inv); err != nil {
				return err
			}
			if err := s.emitLink(t, a, r, "relation.linked", inv, id); err != nil {
				return err
			}
		}
	}
	return nil
}

// claimSingle: when record r's inverse attribute holds one value, linking it
// to `to` displaces whatever it pointed at before — and that record's forward
// link back to r has to go too.
func (s *Store) claimSingle(t *sql.Tx, a Actor, r, invID, to, fwdID string) error {
	var multi bool
	if err := t.QueryRow(`SELECT multi FROM attributes WHERE id=?`, invID).Scan(&multi); err != nil || multi {
		return err
	}
	rows, err := t.Query(`SELECT to_record FROM relations WHERE from_record=? AND attr_id=? AND to_record<>?`, r, invID, to)
	if err != nil {
		return err
	}
	var displaced []string
	for rows.Next() {
		var x string
		rows.Scan(&x)
		displaced = append(displaced, x)
	}
	rows.Close()
	for _, x := range displaced {
		if err := s.unlink(t, a, r, invID, x, fwdID); err != nil {
			return err
		}
		if err := s.refresh(t, r, invID); err != nil {
			return err
		}
	}
	return nil
}

// unlink removes from→to on attr and, when inv is set, the mirror to→from,
// refreshing the mirrored record. It does not refresh `from`: during a write
// that is the record being saved, whose data is already final.
func (s *Store) unlink(t *sql.Tx, a Actor, from, attr, to, inv string) error {
	if _, err := t.Exec(`DELETE FROM relations WHERE from_record=? AND attr_id=? AND to_record=?`, from, attr, to); err != nil {
		return err
	}
	if inv == "" {
		return nil
	}
	if _, err := t.Exec(`DELETE FROM relations WHERE from_record=? AND attr_id=? AND to_record=?`, to, inv, from); err != nil {
		return err
	}
	if err := s.refresh(t, to, inv); err != nil {
		return err
	}
	return s.emitLink(t, a, to, "relation.unlinked", inv, from)
}

func (s *Store) insertLink(t *sql.Tx, a Actor, from, attr, to string) error {
	_, err := t.Exec(`INSERT OR IGNORE INTO relations(workspace, from_record, attr_id, to_record) VALUES(?,?,?,?)`,
		a.Workspace, from, attr, to)
	return err
}

// refresh rewrites one record's copy of a relation attribute from the
// relations table.
func (s *Store) refresh(t *sql.Tx, record, attrID string) error {
	var slug string
	var multi bool
	if err := t.QueryRow(`SELECT slug, multi FROM attributes WHERE id=?`, attrID).Scan(&slug, &multi); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	rows, err := t.Query(`SELECT to_record FROM relations WHERE from_record=? AND attr_id=? ORDER BY id`, record, attrID)
	if err != nil {
		return err
	}
	var list []string
	for rows.Next() {
		var r string
		rows.Scan(&r)
		list = append(list, r)
	}
	rows.Close()
	var q string
	var arg any
	switch {
	case len(list) == 0:
		q = `UPDATE records SET data=json_remove(data, '$.'||?) WHERE id=?`
		_, err = t.Exec(q, slug, record)
		return err
	case multi:
		b, _ := json.Marshal(list)
		q, arg = `UPDATE records SET data=json_set(data, '$.'||?, json(?)) WHERE id=?`, string(b)
	default:
		q, arg = `UPDATE records SET data=json_set(data, '$.'||?, ?) WHERE id=?`, list[len(list)-1]
	}
	_, err = t.Exec(q, slug, arg, record)
	return err
}

func (s *Store) emitLink(t *sql.Tx, a Actor, record, kind, attrID, other string) error {
	var slug, object string
	t.QueryRow(`SELECT a.slug, o.slug FROM attributes a JOIN objects o ON o.id=a.object_id WHERE a.id=?`, attrID).Scan(&slug, &object)
	return s.emit(t, a, record, object, kind, map[string]any{"attribute": slug, "record": other})
}

// beforeDelete drops every link to or from a record and refreshes the
// records on the other end.
func (s *Store) beforeDelete(t *sql.Tx, a Actor, obj *Object, id string) error {
	rows, err := t.Query(`SELECT from_record, attr_id FROM relations WHERE to_record=? AND from_record<>?`, id, id)
	if err != nil {
		return err
	}
	var touched [][2]string
	for rows.Next() {
		var from, attr string
		rows.Scan(&from, &attr)
		touched = append(touched, [2]string{from, attr})
	}
	rows.Close()
	if _, err := t.Exec(`DELETE FROM relations WHERE from_record=? OR to_record=?`, id, id); err != nil {
		return err
	}
	if err := s.unindexRecord(t, id); err != nil {
		return err
	}
	for _, tc := range touched {
		if err := s.refresh(t, tc[0], tc[1]); err != nil {
			return err
		}
		if err := s.emitLink(t, a, tc[0], "relation.unlinked", tc[1], id); err != nil {
			return err
		}
	}
	return nil
}

// afterAttributeDelete drops the attribute's links and releases its inverse,
// which stays as a one-way attribute with the values it has.
func (s *Store) afterAttributeDelete(t *sql.Tx, a Actor, attrID string, cfg AttrConfig) error {
	if _, err := t.Exec(`DELETE FROM relations WHERE attr_id=?`, attrID); err != nil {
		return err
	}
	if cfg.Inverse == "" {
		return nil
	}
	_, err := t.Exec(`UPDATE attributes SET config=json_remove(config, '$.inverse')
		WHERE id IN (SELECT a.id FROM attributes a JOIN objects o ON o.id=a.object_id
			WHERE o.workspace=? AND o.slug=? AND a.slug=?)`, a.Workspace, cfg.Target, cfg.Inverse)
	return err
}

// Backlink is a record that points at another one.
type Backlink struct {
	Object    string `json:"object"`
	Attribute string `json:"attribute"`
	Record    string `json:"record"`
	Title     string `json:"title"`
}

// Backlinks lists the records whose record attributes point at id —
// including one-way attributes that have no inverse to show it.
func (s *Store) Backlinks(a Actor, id string) ([]Backlink, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if err := canRecord(s.conn, a, id, "read"); err != nil {
		return nil, err
	}
	p, pargs := vis(a, "r", "read")
	rows, err := s.conn.Query(`SELECT o.slug, at.slug, r.id, o.title_attr, r.data
		FROM relations l
		JOIN attributes at ON at.id=l.attr_id
		JOIN objects o ON o.id=at.object_id
		JOIN records r ON r.id=l.from_record
		WHERE l.to_record=? AND l.workspace=? AND `+p+` ORDER BY o.slug, at.slug, l.id`,
		append([]any{id, a.Workspace}, pargs...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Backlink
	for rows.Next() {
		var b Backlink
		var titleAttr, raw string
		if err := rows.Scan(&b.Object, &b.Attribute, &b.Record, &titleAttr, &raw); err != nil {
			return nil, err
		}
		data := map[string]any{}
		_ = json.Unmarshal([]byte(raw), &data)
		b.Title = title(data, titleAttr, b.Record)
		out = append(out, b)
	}
	return out, rows.Err()
}
