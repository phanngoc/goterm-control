package storage

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// GoalStore keeps the gateway's account of each session's /goal (bot/goal.go)
// in the meta table, one row per session under "goal:<session id>". A goal
// outlives the gateway process — the CLI keeps it in the conversation — so
// the gateway's knowledge of it has to as well, or a restart leaves a goal
// nobody knows about, ready to take over the next message in that session.
type GoalStore struct{ db *DB }

// NewGoalStore returns the store on db.
func NewGoalStore(db *DB) *GoalStore { return &GoalStore{db: db} }

const goalKeyPrefix = "goal:"

// Put writes a session's goal record.
func (s *GoalStore) Put(sessionID, value string) error {
	_, err := s.db.conn.Exec(`INSERT INTO meta(key, value) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, goalKeyPrefix+sessionID, value)
	if err != nil {
		return fmt.Errorf("put goal: %w", err)
	}
	return nil
}

// Get reads a session's goal record; "" when it has none.
func (s *GoalStore) Get(sessionID string) (string, error) {
	var v string
	err := s.db.conn.QueryRow(`SELECT value FROM meta WHERE key = ?`, goalKeyPrefix+sessionID).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// All returns every goal record, keyed by session id.
func (s *GoalStore) All() (map[string]string, error) {
	rows, err := s.db.conn.Query(`SELECT key, value FROM meta WHERE key LIKE 'goal:%'`)
	if err != nil {
		return nil, fmt.Errorf("list goals: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[strings.TrimPrefix(k, goalKeyPrefix)] = v
	}
	return out, rows.Err()
}
