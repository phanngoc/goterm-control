package coord

import (
	"fmt"
	"time"
)

// Failure is a piece of real work that went wrong, with what is known about
// how: the raw material of a replay suite (internal/bench Harvest).
type Failure struct {
	Task *Task
	// Signal is how it is known to have gone wrong:
	//   rejected    — a reader (or its own checks) found it short of its criteria
	//   exhausted   — it used every attempt or continuation without finishing
	//   interrupted — the owner stopped a run to say something else
	Signal string
	// Detail is the words that go with the signal: the checker's finding,
	// the failure reason, what the owner typed when they cut in.
	Detail string
	At     time.Time
}

// Failure signals.
const (
	FailureRejected    = "rejected"
	FailureExhausted   = "exhausted"
	FailureInterrupted = "interrupted"
)

// Failures lists real work that went wrong since a point in time, newest
// first, one entry per task and signal. Bench and verification tasks are not
// work in this sense and are left out.
func (db *DB) Failures(since time.Time, limit int) ([]Failure, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var out []Failure
	add := func(taskID, signal, detail, at string) error {
		t, err := db.GetTask(taskID)
		if err != nil {
			return nil // the task is gone; so is the lesson
		}
		if t.CreatedBy == "bench" || t.Kind == KindVerify {
			return nil
		}
		out = append(out, Failure{Task: t, Signal: signal, Detail: detail, At: parseTS(at)})
		return nil
	}
	collect := func(query string, signal string, args ...any) error {
		rows, err := db.conn.Query(query, args...)
		if err != nil {
			return fmt.Errorf("failures (%s): %w", signal, err)
		}
		type row struct{ id, detail, at string }
		var found []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.id, &r.detail, &r.at); err != nil {
				rows.Close()
				return err
			}
			found = append(found, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, r := range found {
			if err := add(r.id, signal, r.detail, r.at); err != nil {
				return err
			}
		}
		return nil
	}

	// What a reading — or the work's own checks — found short: the subject
	// is the verification's parent, the words are the verification's result.
	if err := collect(`SELECT v.parent_id, v.result, v.updated_at FROM tasks v
		WHERE v.kind = ? AND v.state = ? AND v.updated_at >= ?
		ORDER BY v.updated_at DESC LIMIT ?`, FailureRejected,
		KindVerify, TaskRejected, ts(since), limit); err != nil {
		return nil, err
	}
	// Work that ran out of attempts or continuations.
	if err := collect(`SELECT id, fail_reason || CASE WHEN result <> '' THEN ': ' || result ELSE '' END, updated_at
		FROM tasks
		WHERE state = ? AND fail_reason IN ('exhausted', 'continuations-exhausted', 'empty-exhausted')
		  AND updated_at >= ?
		ORDER BY updated_at DESC LIMIT ?`, FailureExhausted,
		TaskFailed, ts(since), limit); err != nil {
		return nil, err
	}
	// Runs the owner cut into. What they typed is the most direct statement
	// there is of what the agent should have been doing instead.
	if err := collect(`SELECT task_id, body, created_at FROM task_followups
		WHERE mode = ? AND created_at >= ?
		ORDER BY created_at DESC LIMIT ?`, FailureInterrupted,
		FollowUpInterrupt, ts(since), limit); err != nil {
		return nil, err
	}
	return out, nil
}
