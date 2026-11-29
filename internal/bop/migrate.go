package bop

import (
	"database/sql"
	"fmt"
)

// migrations are applied in order; the index+1 is the schema version. Never
// edit a shipped step — append a new one.
var migrations = [][]string{
	// v1 — Universal Object Engine.
	{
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
	},
}

func (s *Store) migrate() error {
	if _, err := s.conn.Exec(`CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL) STRICT`); err != nil {
		return err
	}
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
