// Package bop is the Business Object Platform: a small set of general
// engines — objects, relationships, workflows, process lists, knowledge,
// views — that business applications (CRM, support, HRM…) are defined on top
// of as metadata instead of being hardcoded one module at a time.
//
// Design and the decisions behind it: docs/business-objects.md.
//
// The package owns its own SQLite file (bop.db) and imports nothing from the
// gateway: callers pass an Actor that says who is acting and with which
// workspace role, and every engine checks it.
package bop

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/ngocp/goterm-control/internal/storage"

	_ "modernc.org/sqlite"
)

// Errors callers branch on. Wrapped with detail; test with errors.Is.
var (
	ErrNotFound  = errors.New("not found")
	ErrInvalid   = errors.New("invalid")
	ErrForbidden = errors.New("forbidden")
	ErrConflict  = errors.New("conflict")
)

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Actor is who performs an operation, inside one workspace.
type Actor struct {
	Workspace string
	// Kind is "user", "agent", "hook" (an inbound webhook, ID = its slug) or
	// "system". System is for installers and tests; it may do anything.
	Kind string
	ID   string
	// Role is the actor's workspace role: owner, admin or member.
	Role string
	// chain is how many automation rules deep this change is: 0 for a person
	// or agent, n for the action of a rule the n-th rule of a cascade ran.
	chain int
}

// String is how an actor is recorded on events and records.
func (a Actor) String() string { return a.Kind + ":" + a.ID }

// ManagesSchema reports whether the actor may change metadata (objects,
// attributes, workflows, lists, views). Data changes only need membership.
func (a Actor) ManagesSchema() bool {
	return a.Kind == "system" || a.Role == "owner" || a.Role == "admin"
}

func (a Actor) check() error {
	if a.Workspace == "" {
		return fmt.Errorf("%w: no workspace", ErrForbidden)
	}
	switch a.Kind {
	case "user", "agent", "hook", "system":
	default:
		return fmt.Errorf("%w: unknown actor kind %q", ErrForbidden, a.Kind)
	}
	if a.Kind != "system" && a.ID == "" {
		return fmt.Errorf("%w: anonymous actor", ErrForbidden)
	}
	return nil
}

func (a Actor) requireSchema() error {
	if err := a.check(); err != nil {
		return err
	}
	if !a.ManagesSchema() {
		return fmt.Errorf("%w: changing the schema needs a workspace owner or admin", ErrForbidden)
	}
	return nil
}

// Store is the platform's database.
type Store struct {
	conn *sql.DB
	path string
	now  func() time.Time
	// hooks are domain-logic extension points keyed by object slug.
	hooks map[string]*Hooks
	// wake nudges Work when a run is queued; running cancels in-process runs.
	wake    chan struct{}
	runMu   sync.Mutex
	running map[string]context.CancelFunc
	// taskProbe follows linked coord tasks; set by the gateway (WatchTasks).
	taskProbe    TaskProbe
	lastTaskPoll time.Time
	linkCheck    LinkChecker
}

// DefaultPath puts bop.db beside the shared coordination database.
// $BOMCLAW_BOP_DB overrides it.
func DefaultPath(coordPath string) string {
	if p := strings.TrimSpace(os.Getenv("BOMCLAW_BOP_DB")); p != "" {
		return p
	}
	return filepath.Join(filepath.Dir(coordPath), "bop.db")
}

// Open opens (or creates) the database at path and migrates it.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("bop: mkdir: %w", err)
	}
	// Immediate transactions for the same reason as coord: several processes
	// (three gateways, the CLI, the MCP server) write this file at once, and
	// a deferred transaction cannot upgrade its lock once another wrote.
	conn, err := sql.Open("sqlite", storage.DSN(path)+"&_txlock=immediate")
	if err != nil {
		return nil, fmt.Errorf("bop: open: %w", err)
	}
	s := &Store{conn: conn, path: path, now: time.Now, hooks: map[string]*Hooks{},
		wake: make(chan struct{}, 1), running: map[string]context.CancelFunc{}}
	if err := s.migrate(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("bop: migrate: %w", err)
	}
	return s, nil
}

// Close releases the database.
func (s *Store) Close() error { return s.conn.Close() }

// Path is the database file.
func (s *Store) Path() string { return s.path }

func (s *Store) stamp() string { return s.now().UTC().Format(time.RFC3339Nano) }

func newID(prefix string) string {
	return prefix + "_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:20]
}

var slugRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

func checkSlug(what, slug string) error {
	if !slugRe.MatchString(slug) {
		return invalid("%s slug %q: lowercase letters, digits and _, starting with a letter", what, slug)
	}
	return nil
}

// tx runs fn in one immediate transaction.
func (s *Store) tx(fn func(*sql.Tx) error) error {
	t, err := s.conn.Begin()
	if err != nil {
		return err
	}
	if err := fn(t); err != nil {
		t.Rollback()
		return err
	}
	return t.Commit()
}

// Event is one entry of the append-only change log. The activity timeline,
// automation triggers and audit all read it.
type Event struct {
	ID       int64           `json:"id"`
	RecordID string          `json:"record_id,omitempty"`
	Object   string          `json:"object,omitempty"`
	Kind     string          `json:"kind"`
	Actor    string          `json:"actor"`
	Data     json.RawMessage `json:"data,omitempty"`
	At       string          `json:"at"`
}

func (s *Store) emit(t *sql.Tx, a Actor, recordID, object, kind string, data any) error {
	var b []byte
	if data != nil {
		var err error
		if b, err = json.Marshal(data); err != nil {
			return err
		}
	}
	res, err := t.Exec(`INSERT INTO events(workspace, record_id, object, kind, actor, data, at)
		VALUES(?,?,?,?,?,?,?)`, a.Workspace, recordID, object, kind, a.String(), string(b), s.stamp())
	if err != nil || recordID == "" {
		return err
	}
	id, _ := res.LastInsertId()
	return s.matchRules(t, a, id, recordID, object, kind, b)
}

// Events lists a record's change log, newest first. An empty recordID lists
// the whole workspace.
func (s *Store) Events(a Actor, recordID string, limit int) ([]Event, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT id, record_id, object, kind, actor, data, at FROM events WHERE workspace=?`
	args := []any{a.Workspace}
	if !a.ManagesSchema() {
		// Events of records the actor cannot see stay hidden; so do those of
		// deleted records, whose snapshot may hold what was restricted.
		p, pargs := vis(a, "r", "read")
		q += ` AND (record_id='' OR EXISTS (SELECT 1 FROM records r WHERE r.id=events.record_id AND ` + p + `))`
		args = append(args, pargs...)
	}
	if recordID != "" {
		q += ` AND record_id=?`
		args = append(args, recordID)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.conn.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var data string
		if err := rows.Scan(&e.ID, &e.RecordID, &e.Object, &e.Kind, &e.Actor, &data, &e.At); err != nil {
			return nil, err
		}
		if data != "" {
			e.Data = json.RawMessage(data)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
