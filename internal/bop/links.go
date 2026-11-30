package bop

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Links: where a record meets the rest of the workspace.
//
// People and agents already work in project rooms, on tasks, in messages —
// coord's world, in coord.db. A business record is often the reason for that
// work: a deal is discussed in #sales, a release is shipped from its project
// room, an agent is handed a task about a ticket. A link records that, both
// ways: the record shows its room, its tasks (with their live state) and the
// messages about it; a room shows its records.
//
// bop does not import coord, so a link stores only a kind, a reference and
// the title it had when linked; the gateway, which has both databases, fills
// in what is live (a task's state, a room's name) when it serves a link, and
// tells bop when a linked task finishes so rules can react to it.

func init() {
	register("links", []string{
		// v11 — links to rooms, tasks and messages.
		`CREATE TABLE record_links (
			workspace  TEXT NOT NULL,
			record_id  TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE,
			kind       TEXT NOT NULL,              -- room | task | message
			ref        TEXT NOT NULL,              -- channel id, task id, message id
			title      TEXT NOT NULL DEFAULT '',
			state      TEXT NOT NULL DEFAULT '',   -- tasks: the last state seen
			created_by TEXT NOT NULL,
			created_at TEXT NOT NULL,
			PRIMARY KEY(record_id, kind, ref)
		) STRICT`,
		`CREATE INDEX record_links_ref ON record_links(workspace, kind, ref)`,
	})
}

// Link kinds.
const (
	LinkRoom    = "room"
	LinkTask    = "task"
	LinkMessage = "message"
)

var linkKinds = []string{LinkRoom, LinkTask, LinkMessage}

// Task states a linked task ends in (coord's A2A vocabulary).
var taskEnded = []string{"completed", "failed", "canceled", "rejected"}

// Link is one connection of a record to the workspace outside bop.
type Link struct {
	Record    string `json:"record"`
	Kind      string `json:"kind"`
	Ref       string `json:"ref"`
	Title     string `json:"title,omitempty"`
	State     string `json:"state,omitempty"`
	CreatedBy string `json:"created_by"`
	CreatedAt string `json:"created_at"`
}

// LinkChecker vouches for a reference before a person or an agent links it:
// that the room, task or message exists and belongs to the workspace — so a
// link can never become a window onto another company's rooms. It returns
// the title to store. The gateway and the agents' MCP server set it from
// coord; with none set (the operator's CLI, tests) references are taken as
// given. Links a pipeline or rule makes are not checked: its runner just
// created what it links.
type LinkChecker func(workspace, kind, ref string) (title string, err error)

// SetLinkChecker installs the checker.
func (s *Store) SetLinkChecker(c LinkChecker) { s.linkCheck = c }

// AddLink connects a record to a room, a task or a message. Linking changes
// what the record shows, so it needs write access to the record. Linking
// twice is a no-op that refreshes the title.
func (s *Store) AddLink(a Actor, recordID, kind, ref, title string) error {
	if err := a.check(); err != nil {
		return err
	}
	ref = strings.TrimSpace(ref)
	if !slices.Contains(linkKinds, kind) || ref == "" {
		return invalid("a link is a kind (room, task or message) and a reference")
	}
	if a.Kind != "system" && s.linkCheck != nil {
		checked, err := s.linkCheck(a.Workspace, kind, ref)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		if title == "" {
			title = checked
		}
	}
	return s.tx(func(t *sql.Tx) error {
		if err := canRecord(t, a, recordID, "write"); err != nil {
			return err
		}
		res, err := t.Exec(`INSERT INTO record_links(workspace, record_id, kind, ref, title, created_by, created_at)
			VALUES(?,?,?,?,?,?,?) ON CONFLICT(record_id, kind, ref) DO UPDATE SET title=excluded.title`,
			a.Workspace, recordID, kind, ref, title, a.String(), s.stamp())
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		return s.emit(t, a, recordID, "", "link.added", map[string]any{"kind": kind, "ref": ref, "title": title})
	})
}

// LinkMentions links a message to every record its text names (a card, a
// link, a pasted rec_… id) that the author can see — Attio's record mention:
// naming a record in conversation puts the conversation on the record. Seeing
// is enough here, unlike AddLink: talking about a record does not change it.
// Unknown or hidden ids are passed over in silence.
func (s *Store) LinkMentions(a Actor, text, messageID, title string) int {
	if a.check() != nil || messageID == "" {
		return 0
	}
	n := 0
	for _, id := range RecordIDs(text) {
		err := s.tx(func(t *sql.Tx) error {
			if err := canRecord(t, a, id, "read"); err != nil {
				return err
			}
			res, err := t.Exec(`INSERT INTO record_links(workspace, record_id, kind, ref, title, created_by, created_at)
				VALUES(?,?,?,?,?,?,?) ON CONFLICT(record_id, kind, ref) DO NOTHING`,
				a.Workspace, id, LinkMessage, messageID, title, a.String(), s.stamp())
			if err != nil {
				return err
			}
			if k, _ := res.RowsAffected(); k == 0 {
				return nil
			}
			n++
			return s.emit(t, a, id, "", "link.added", map[string]any{"kind": LinkMessage, "ref": messageID, "title": title})
		})
		_ = err
	}
	return n
}

// RemoveLink disconnects them.
func (s *Store) RemoveLink(a Actor, recordID, kind, ref string) error {
	if err := a.check(); err != nil {
		return err
	}
	return s.tx(func(t *sql.Tx) error {
		if err := canRecord(t, a, recordID, "write"); err != nil {
			return err
		}
		res, err := t.Exec(`DELETE FROM record_links WHERE record_id=? AND kind=? AND ref=?`, recordID, kind, ref)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("%w: link %s %s", ErrNotFound, kind, ref)
		}
		return s.emit(t, a, recordID, "", "link.removed", map[string]any{"kind": kind, "ref": ref})
	})
}

// CanWrite reports whether a may change record id: nil, ErrNotFound when it
// cannot see it, ErrForbidden when it sees it but may not change it.
func (s *Store) CanWrite(a Actor, id string) error {
	if err := a.check(); err != nil {
		return err
	}
	return canRecord(s.conn, a, id, "write")
}

// Links lists a record's links: rooms, then tasks, then messages, newest
// first within each.
func (s *Store) Links(a Actor, recordID string) ([]Link, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if err := canRecord(s.conn, a, recordID, "read"); err != nil {
		return nil, err
	}
	return s.scanLinks(`WHERE record_id=? ORDER BY CASE kind WHEN 'room' THEN 0 WHEN 'task' THEN 1 ELSE 2 END, created_at DESC, rowid DESC`, recordID)
}

func (s *Store) scanLinks(tail string, args ...any) ([]Link, error) {
	rows, err := s.conn.Query(`SELECT record_id, kind, ref, title, state, created_by, created_at FROM record_links `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Link{}
	for rows.Next() {
		var l Link
		if err := rows.Scan(&l.Record, &l.Kind, &l.Ref, &l.Title, &l.State, &l.CreatedBy, &l.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// LinkedRecords lists the records linked to one room, task or message that
// the actor can see — a room's records, the record a task is about.
func (s *Store) LinkedRecords(a Actor, kind, ref string, limit int) ([]Record, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	p, args := vis(a, "r", "read")
	return s.scanRecords(`WHERE r.workspace=? AND `+p+` AND r.id IN (SELECT record_id FROM record_links WHERE workspace=? AND kind=? AND ref=?)
		ORDER BY r.updated_at DESC, r.rowid DESC LIMIT ?`,
		append(append([]any{a.Workspace}, args...), a.Workspace, kind, ref, limit)...)
}

// --- linked tasks finishing ------------------------------------------------------

// TaskProbe tells bop where a coord task stands: its state and, once it has
// ended, its result. ok is false when the task is gone.
type TaskProbe func(taskID string) (state, result string, ok bool)

// WatchTasks makes Work follow linked tasks through probe. The gateway sets
// it: only it can read coord.
func (s *Store) WatchTasks(probe TaskProbe) { s.taskProbe = probe }

// taskPollEvery is how often Work looks at open linked tasks. A task takes
// minutes; a few seconds of lag on "the agent finished" is invisible.
const taskPollEvery = 10 * time.Second

// pollTasks updates the state of every open linked task and, when one ends,
// writes task.finished on its records — so a rule can move a ticket on when
// the agent working it is done, and the timeline says so.
func (s *Store) pollTasks() {
	if s.taskProbe == nil {
		return
	}
	if time.Since(s.lastTaskPoll) < taskPollEvery {
		return
	}
	s.lastTaskPoll = time.Now()
	q := `SELECT DISTINCT ref, state FROM record_links WHERE kind='task' AND state NOT IN (` +
		strings.TrimSuffix(strings.Repeat("?,", len(taskEnded)), ",") + `) LIMIT 500`
	args := make([]any, len(taskEnded))
	for i, st := range taskEnded {
		args[i] = st
	}
	rows, err := s.conn.Query(q, args...)
	if err != nil {
		return
	}
	type open struct{ ref, state string }
	var all []open
	for rows.Next() {
		var o open
		rows.Scan(&o.ref, &o.state)
		all = append(all, o)
	}
	rows.Close()
	for _, o := range all {
		state, result, ok := s.taskProbe(o.ref)
		if !ok {
			state = "canceled"
			result = "the task no longer exists"
		}
		if state == o.state {
			continue
		}
		s.SetTaskState(o.ref, state, result)
	}
}

// SetTaskState records a linked task's new state on every record it is
// linked to, and writes task.finished on them when it has ended.
func (s *Store) SetTaskState(taskID, state, result string) error {
	return s.tx(func(t *sql.Tx) error {
		rows, err := t.Query(`SELECT workspace, record_id, title FROM record_links WHERE kind='task' AND ref=? AND state!=?`, taskID, state)
		if err != nil {
			return err
		}
		type hit struct{ ws, rec, title string }
		var hits []hit
		for rows.Next() {
			var h hit
			rows.Scan(&h.ws, &h.rec, &h.title)
			hits = append(hits, h)
		}
		rows.Close()
		if _, err := t.Exec(`UPDATE record_links SET state=? WHERE kind='task' AND ref=?`, state, taskID); err != nil {
			return err
		}
		if !slices.Contains(taskEnded, state) {
			return nil
		}
		if len(result) > 2000 {
			result = result[:2000] + "…"
		}
		for _, h := range hits {
			sys := Actor{Workspace: h.ws, Kind: "system", ID: "task:" + taskID}
			if err := s.emit(t, sys, h.rec, "", "task.finished", map[string]any{
				"task": taskID, "title": h.title, "state": state, "result": result,
			}); err != nil {
				return err
			}
		}
		return nil
	})
}
