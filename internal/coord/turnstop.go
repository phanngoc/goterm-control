package coord

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// FollowUpStop asks the turn in flight to end, saying nothing new: the
// person pressed ■ Dừng. It sits in task_followups beside the interrupts but
// under its own mode, keyed by a task id or — for a room turn that has not
// become a task yet — by TurnLogKey(message id), so nothing that reads
// follow-ups (the runner's queue, failure mining) ever sees one.
const FollowUpStop = "stop"

// AddStop asks whatever turn is running under key to stop.
func (db *DB) AddStop(key, author string) error {
	now := time.Now()
	_, err := db.conn.Exec(`INSERT INTO task_followups (id, task_id, author, body, state, mode, created_at, updated_at)
		VALUES (?, ?, ?, '', ?, ?, ?, ?)`, "fu_"+uuid.NewString()[:13], key, author,
		FollowUpQueued, FollowUpStop, ts(now), ts(now))
	if err != nil {
		return fmt.Errorf("stop %s: %w", key, err)
	}
	return nil
}

// StopPending reports whether a stop is waiting under any of keys, without
// taking it. The turn's own watcher takes it at its next poll (every couple
// of seconds); until then a line typed after ■ Dừng must not be steered into
// the turn — it would be marked read and die with it, answered by nobody.
func (db *DB) StopPending(keys ...string) bool {
	in, args := stopKeys(keys)
	if in == "" {
		return false
	}
	var n int
	_ = db.conn.QueryRow(`SELECT count(*) FROM task_followups
		WHERE state = ? AND mode = ? AND task_id IN (`+in+`)`,
		append([]any{FollowUpQueued, FollowUpStop}, args...)...).Scan(&n)
	return n > 0
}

// stopKeys is the IN list for keys, the empty ones left out.
func stopKeys(keys []string) (string, []any) {
	var args []any
	for _, k := range keys {
		if k != "" {
			args = append(args, k)
		}
	}
	if len(args) == 0 {
		return "", nil
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(args)), ","), args
}

// TakeStop reports whether a stop is waiting under any of keys, and takes
// it: one press stops one turn.
func (db *DB) TakeStop(keys ...string) bool {
	in, ks := stopKeys(keys)
	if in == "" {
		return false
	}
	args := append([]any{FollowUpAnswered, ts(time.Now()), FollowUpQueued, FollowUpStop}, ks...)
	res, err := db.conn.Exec(`UPDATE task_followups SET state = ?, updated_at = ?
		WHERE state = ? AND mode = ? AND task_id IN (`+in+`)`, args...)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// RearmMentions makes the agents a message addressed answer it again — the
// person pressed "Gửi lại", or edited the line. Returns the agents to ring.
func (db *DB) RearmMentions(messageID string) ([]string, error) {
	rows, err := db.conn.Query(`SELECT member_id FROM channel_mentions
		WHERE message_id = ? AND member_kind = ?`, messageID, MemberAgent)
	if err != nil {
		return nil, fmt.Errorf("mentions of %s: %w", messageID, err)
	}
	var agents []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		agents = append(agents, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if _, err := db.conn.Exec(`UPDATE channel_mentions SET read_at = ''
		WHERE message_id = ? AND member_kind = ?`, messageID, MemberAgent); err != nil {
		return nil, fmt.Errorf("rearm %s: %w", messageID, err)
	}
	return agents, nil
}
