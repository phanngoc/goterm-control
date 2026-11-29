package bop

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
)

// Record and page permissions.
//
// Two layers on top of workspace + role:
//
//   - an object's Access policy says, per action, who may act on its records:
//     everyone ("all", the default), only their own ("own": created by them,
//     or naming them in one of OwnerAttrs), or only owners and admins;
//   - a record or note may carry restrictions (Confluence's page
//     restrictions): while it has any, only admins, its creator and the
//     subjects granted see it — the object policy no longer applies to it.
//
// Owners and admins (and system actors) see and do everything in their
// workspace. Everything is enforced by one SQL predicate per alias, so a
// list, a board, an aggregate, a search and a relation path all agree on
// what a person can see. A record you may not see is "not found".

func init() {
	migrations = append(migrations, []string{
		// v9 — permissions.
		`ALTER TABLE objects ADD COLUMN access TEXT NOT NULL DEFAULT '{}'`,
		`CREATE TABLE record_access (
			record_id TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE,
			subject   TEXT NOT NULL,   -- user:<id> | agent:<id> | role:<owner|admin|member>
			level     TEXT NOT NULL,   -- view | edit
			PRIMARY KEY(record_id, subject)
		) STRICT`,
		`CREATE TABLE note_access (
			note_id TEXT NOT NULL REFERENCES notes(id) ON DELETE CASCADE,
			subject TEXT NOT NULL,
			level   TEXT NOT NULL,
			PRIMARY KEY(note_id, subject)
		) STRICT`,
	})
}

// Policy values.
const (
	PolicyAll    = "all"
	PolicyOwn    = "own"
	PolicyAdmins = "admins"
)

// Access is an object's permission policy. Empty fields mean "all".
type Access struct {
	Read   string `json:"read,omitempty"`
	Write  string `json:"write,omitempty"`
	Create string `json:"create,omitempty"`
	Delete string `json:"delete,omitempty"`
	// OwnerAttrs are user attributes; a record naming you in one is yours
	// for the "own" policy (the employee on a leave request, the assignee).
	OwnerAttrs []string `json:"owner_attrs,omitempty"`
}

func (ac *Access) check(obj *Object) error {
	for name, v := range map[string]string{"read": ac.Read, "write": ac.Write, "create": ac.Create, "delete": ac.Delete} {
		switch v {
		case "", PolicyAll, PolicyOwn, PolicyAdmins:
		default:
			return invalid("access.%s must be all, own or admins", name)
		}
	}
	if ac.Create == PolicyOwn {
		return invalid("access.create cannot be own: a record that does not exist has no owner")
	}
	for _, s := range ac.OwnerAttrs {
		at := obj.Attr(s)
		if at == nil || at.Type != TypeUser {
			return invalid("access.owner_attrs: %q is not a user attribute of %s", s, obj.Slug)
		}
	}
	return nil
}

// Grant gives one subject access to a restricted record or note.
type Grant struct {
	Subject string `json:"subject"` // user:<id> | agent:<id> | role:<owner|admin|member>
	Level   string `json:"level"`   // view | edit
}

var subjectRe = regexp.MustCompile(`^(user|agent):[A-Za-z0-9_.@-]{1,128}$|^role:(owner|admin|member)$`)

func checkGrants(gs []Grant) error {
	seen := map[string]bool{}
	for _, g := range gs {
		if !subjectRe.MatchString(g.Subject) {
			return invalid("grant subject %q: user:<id>, agent:<id> or role:<owner|admin|member>", g.Subject)
		}
		if g.Level != "view" && g.Level != "edit" {
			return invalid("grant level %q: view or edit", g.Level)
		}
		if seen[g.Subject] {
			return invalid("grant subject %s twice", g.Subject)
		}
		seen[g.Subject] = true
	}
	return nil
}

// --- the predicate --------------------------------------------------------------

// vis builds a SQL predicate over the records alias x that holds when actor a
// may perform action ("read", "write", "delete") on that record. Its args
// must be appended where the predicate appears in the statement.
func vis(a Actor, x, action string) (string, []any) {
	if a.ManagesSchema() {
		return "1", nil
	}
	levels := "'view','edit'"
	if action != "read" {
		levels = "'edit'"
	}
	policy := fmt.Sprintf(`COALESCE(json_extract((SELECT access FROM objects WHERE id=%s.object_id), '$.%s'), 'all')`, x, action)
	sql := fmt.Sprintf(`(CASE WHEN EXISTS (SELECT 1 FROM record_access ra WHERE ra.record_id=%[1]s.id)
		THEN (%[1]s.created_by=? OR EXISTS (SELECT 1 FROM record_access ra WHERE ra.record_id=%[1]s.id
			AND ra.subject IN (?,?) AND ra.level IN (%[2]s)))
		ELSE (%[3]s='all' OR (%[3]s='own' AND (%[1]s.created_by=? OR EXISTS (
			SELECT 1 FROM json_each((SELECT access FROM objects WHERE id=%[1]s.object_id), '$.owner_attrs') oa,
				json_each(%[1]s.data, '$.'||oa.value) ov WHERE ov.value=?))))
		END)`, x, levels, policy)
	return sql, []any{a.String(), a.String(), "role:" + a.Role, a.String(), a.ID}
}

// noteVis is vis for notes (alias n): a restricted note follows its grants;
// otherwise a note on a record follows the record (read: see the record;
// write: may write the record), and a standalone page is open to members.
func noteVis(a Actor, n, action string) (string, []any) {
	if a.ManagesSchema() {
		return "1", nil
	}
	levels := "'view','edit'"
	recAction := "read"
	if action != "read" {
		levels, recAction = "'edit'", "write"
	}
	rv, rargs := vis(a, "nr", recAction)
	sql := fmt.Sprintf(`(CASE WHEN EXISTS (SELECT 1 FROM note_access na WHERE na.note_id=%[1]s.id)
		THEN (%[1]s.created_by=? OR EXISTS (SELECT 1 FROM note_access na WHERE na.note_id=%[1]s.id
			AND na.subject IN (?,?) AND na.level IN (%[2]s)))
		ELSE (%[1]s.record_id IS NULL OR EXISTS (SELECT 1 FROM records nr WHERE nr.id=%[1]s.record_id AND %[3]s))
		END)`, n, levels, rv)
	return sql, append([]any{a.String(), a.String(), "role:" + a.Role}, rargs...)
}

// canRecord reports whether a may act on record id: ErrNotFound when it
// cannot even see it, ErrForbidden when it sees it but may not do this.
func canRecord(q querier, a Actor, id, action string) error {
	check := func(act string) (bool, error) {
		p, args := vis(a, "r", act)
		var n int
		err := q.QueryRow(`SELECT COUNT(*) FROM records r WHERE r.id=? AND r.workspace=? AND `+p,
			append([]any{id, a.Workspace}, args...)...).Scan(&n)
		return n > 0, err
	}
	ok, err := check("read")
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: record %s", ErrNotFound, id)
	}
	if action == "read" {
		return nil
	}
	if ok, err = check(action); err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: you may not %s record %s", ErrForbidden, action, id)
	}
	return nil
}

// canCreate checks the object's create policy.
func canCreate(a Actor, obj *Object) error {
	if obj.Access.Create == PolicyAdmins && !a.ManagesSchema() {
		return fmt.Errorf("%w: only owners and admins create %s", ErrForbidden, obj.Plural)
	}
	return nil
}

// canNote is canRecord for notes.
func canNote(q querier, a Actor, id, action string) error {
	check := func(act string) (bool, error) {
		p, args := noteVis(a, "n", act)
		var c int
		err := q.QueryRow(`SELECT COUNT(*) FROM notes n WHERE n.id=? AND n.workspace=? AND `+p,
			append([]any{id, a.Workspace}, args...)...).Scan(&c)
		return c > 0, err
	}
	ok, err := check("read")
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: note %s", ErrNotFound, id)
	}
	if action == "read" {
		return nil
	}
	if ok, err = check("write"); err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: you may not edit note %s", ErrForbidden, id)
	}
	return nil
}

// --- restrictions ---------------------------------------------------------------

// SetRecordAccess replaces a record's restrictions. An empty list lifts them,
// and the object's policy applies again. Owners, admins and the record's
// creator may change them.
func (s *Store) SetRecordAccess(a Actor, id string, grants []Grant) ([]Grant, error) {
	return s.setAccess(a, "record", id, grants)
}

// SetNoteAccess is SetRecordAccess for a note or page.
func (s *Store) SetNoteAccess(a Actor, id string, grants []Grant) ([]Grant, error) {
	return s.setAccess(a, "note", id, grants)
}

func (s *Store) setAccess(a Actor, kind, id string, grants []Grant) ([]Grant, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if err := checkGrants(grants); err != nil {
		return nil, err
	}
	table, col, src := "record_access", "record_id", "records"
	if kind == "note" {
		table, col, src = "note_access", "note_id", "notes"
	}
	err := s.tx(func(t *sql.Tx) error {
		var creator string
		var err error
		if kind == "note" {
			err = canNote(t, a, id, "read")
		} else {
			err = canRecord(t, a, id, "read")
		}
		if err != nil {
			return err
		}
		t.QueryRow(`SELECT created_by FROM `+src+` WHERE id=?`, id).Scan(&creator)
		if !a.ManagesSchema() && creator != a.String() {
			return fmt.Errorf("%w: only its creator, owners and admins restrict this %s", ErrForbidden, kind)
		}
		if _, err := t.Exec(`DELETE FROM `+table+` WHERE `+col+`=?`, id); err != nil {
			return err
		}
		for _, g := range grants {
			if _, err := t.Exec(`INSERT INTO `+table+`(`+col+`, subject, level) VALUES(?,?,?)`, id, g.Subject, g.Level); err != nil {
				return err
			}
		}
		rec := id
		if kind == "note" {
			var r sql.NullString
			t.QueryRow(`SELECT record_id FROM notes WHERE id=?`, id).Scan(&r)
			rec = r.String
		}
		if rec == "" {
			return nil
		}
		return s.emit(t, a, rec, "", "access.changed", map[string]any{kind: id, "grants": grants})
	})
	if err != nil {
		return nil, err
	}
	return s.accessOf(a, kind, id)
}

// RecordAccess lists a record's restrictions (empty: the object policy applies).
func (s *Store) RecordAccess(a Actor, id string) ([]Grant, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if err := canRecord(s.conn, a, id, "read"); err != nil {
		return nil, err
	}
	return s.accessOf(a, "record", id)
}

// NoteAccess lists a note's restrictions.
func (s *Store) NoteAccess(a Actor, id string) ([]Grant, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if err := canNote(s.conn, a, id, "read"); err != nil {
		return nil, err
	}
	return s.accessOf(a, "note", id)
}

func (s *Store) accessOf(a Actor, kind, id string) ([]Grant, error) {
	table, col := "record_access", "record_id"
	if kind == "note" {
		table, col = "note_access", "note_id"
	}
	rows, err := s.conn.Query(`SELECT subject, level FROM `+table+` WHERE `+col+`=? ORDER BY subject`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Grant{}
	for rows.Next() {
		var g Grant
		if err := rows.Scan(&g.Subject, &g.Level); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// inheritNoteAccess copies a parent page's restrictions to a new child, the
// way Confluence's view restrictions carry down the tree.
func inheritNoteAccess(t *sql.Tx, parent, child string) error {
	_, err := t.Exec(`INSERT INTO note_access(note_id, subject, level) SELECT ?, subject, level FROM note_access WHERE note_id=?`, child, parent)
	return err
}

func decodeAccess(raw string) Access {
	var ac Access
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &ac)
	}
	return ac
}
