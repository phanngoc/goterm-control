package bop

import (
	"database/sql"
	"fmt"
)

// Each engine registers its schema step from its own file, by name, and
// schemaOrder fixes the order the steps run in: index+1 is the schema
// version. The order used to be whatever order Go ran the files' init
// functions in, which is file-name order, so a new file sorting before an old
// one shifted every later step — and an existing bop.db would then re-run a
// step it already had. The list below is that file-name order as shipped
// (bop.db v9). Never reorder or edit it: append.
var schemaOrder = []string{
	"objects",    // v1 Universal Object Engine
	"access",     // v2 permissions
	"apps",       // v3 installed apps
	"knowledge",  // v4 Knowledge Engine
	"lists",      // v5 Process Context Engine
	"pipeline",   // v6 Pipeline Engine
	"relations",  // v7 Relationship Engine
	"views",      // v8 saved views
	"workflow",   // v9 State Machine Engine
	"automation", // v10 automation rules
	"links",      // v11 links to rooms, tasks and messages
	"hooks",      // v12 inbound webhooks
}

var steps = map[string][]string{}

// register records an engine's schema step under its name in schemaOrder.
func register(name string, stmts []string) {
	if _, dup := steps[name]; dup {
		panic("bop: schema step " + name + " registered twice")
	}
	steps[name] = stmts
}

// migrations lists the steps in version order. A name with no step is a
// programming error that would silently skip a version, so it panics.
func migrations() [][]string {
	out := make([][]string, len(schemaOrder))
	for i, name := range schemaOrder {
		st, ok := steps[name]
		if !ok {
			panic("bop: schema step " + name + " is not registered")
		}
		out[i] = st
	}
	if len(steps) != len(schemaOrder) {
		panic("bop: a registered schema step is missing from schemaOrder")
	}
	return out
}

func init() {
	// v1 — Universal Object Engine.
	register("objects", []string{
		`CREATE TABLE objects (
			id          TEXT PRIMARY KEY,
			workspace   TEXT NOT NULL,
			slug        TEXT NOT NULL,
			singular    TEXT NOT NULL,
			plural      TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			title_attr  TEXT NOT NULL DEFAULT '',  -- slug of the attribute that names a record
			created_at  TEXT NOT NULL,
			UNIQUE(workspace, slug)
		) STRICT`,
		`CREATE TABLE attributes (
			id         TEXT PRIMARY KEY,
			object_id  TEXT NOT NULL REFERENCES objects(id) ON DELETE CASCADE,
			slug       TEXT NOT NULL,
			name       TEXT NOT NULL,
			type       TEXT NOT NULL,
			required   INTEGER NOT NULL DEFAULT 0,
			is_unique  INTEGER NOT NULL DEFAULT 0,
			multi      INTEGER NOT NULL DEFAULT 0,
			config     TEXT NOT NULL DEFAULT '{}',  -- options, target, default, max, currency…
			position   INTEGER NOT NULL DEFAULT 0,
			UNIQUE(object_id, slug)
		) STRICT`,
		`CREATE TABLE records (
			id         TEXT PRIMARY KEY,
			workspace  TEXT NOT NULL,
			object_id  TEXT NOT NULL REFERENCES objects(id) ON DELETE CASCADE,
			data       TEXT NOT NULL DEFAULT '{}',
			created_by TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		) STRICT`,
		`CREATE INDEX records_object ON records(object_id, created_at)`,
		`CREATE TABLE events (
			id        INTEGER PRIMARY KEY AUTOINCREMENT,
			workspace TEXT NOT NULL,
			record_id TEXT NOT NULL DEFAULT '',
			object    TEXT NOT NULL DEFAULT '',
			kind      TEXT NOT NULL,
			actor     TEXT NOT NULL,
			data      TEXT NOT NULL DEFAULT '',
			at        TEXT NOT NULL
		) STRICT`,
		`CREATE INDEX events_record ON events(record_id, id)`,
		`CREATE INDEX events_workspace ON events(workspace, id)`,
	})
}

func (s *Store) migrate() error {
	if _, err := s.conn.Exec(`CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL) STRICT`); err != nil {
		return err
	}
	migrations := migrations()
	return s.tx(func(t *sql.Tx) error {
		var v int
		err := t.QueryRow(`SELECT CAST(value AS INTEGER) FROM meta WHERE key='schema_version'`).Scan(&v)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if v > len(migrations) {
			return fmt.Errorf("bop.db is schema v%d, this binary knows v%d — upgrade bomclaw", v, len(migrations))
		}
		for i := v; i < len(migrations); i++ {
			for _, stmt := range migrations[i] {
				if _, err := t.Exec(stmt); err != nil {
					return fmt.Errorf("v%d: %w", i+1, err)
				}
			}
		}
		_, err = t.Exec(`INSERT INTO meta(key, value) VALUES('schema_version', ?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value`, fmt.Sprint(len(migrations)))
		return err
	})
}
