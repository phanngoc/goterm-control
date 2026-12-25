package coord

import (
	"fmt"
	"strings"
	"time"
)

// Turns that have gone quiet.
//
// A turn has no time limit (2026-12-25), so nothing kills one that is stuck.
// What replaces the limit is a notice: the gateway running a turn that has
// streamed nothing and used no CPU for turns.stall_notice_minutes says so on
// the turn's card and here, and the Infra page's alerts list it (source
// turn_stalled, gateway/alerts.go). Nothing is killed: `gh pr checks --watch`
// or a long sleep look just like a hang, and a person decides with ■ Dừng.

// v45
const turnStallsSchema = `CREATE TABLE IF NOT EXISTS turn_stalls (
	message_id  TEXT PRIMARY KEY,           -- the line the turn answers
	agent_id    TEXT NOT NULL,
	channel_id  TEXT NOT NULL,
	thread_root TEXT NOT NULL,
	progress_id TEXT NOT NULL DEFAULT '',   -- the turn's card
	task_id     TEXT NOT NULL DEFAULT '',
	since       TEXT NOT NULL               -- the last sign of progress
) STRICT`

// TurnStall is one turn that has shown no progress for a while.
type TurnStall struct {
	MessageID  string
	AgentID    string
	ChannelID  string
	ThreadRoot string
	ProgressID string
	TaskID     string
	Since      time.Time
}

// NoteTurnStall records that a turn has gone quiet since s.Since.
func (db *DB) NoteTurnStall(s TurnStall) error {
	_, err := db.conn.Exec(`INSERT INTO turn_stalls
		(message_id, agent_id, channel_id, thread_root, progress_id, task_id, since)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(message_id) DO UPDATE SET agent_id = excluded.agent_id,
			progress_id = excluded.progress_id, task_id = excluded.task_id, since = excluded.since`,
		s.MessageID, s.AgentID, s.ChannelID, s.ThreadRoot, s.ProgressID, s.TaskID, ts(s.Since))
	if err != nil {
		return fmt.Errorf("note turn stall %s: %w", s.MessageID, err)
	}
	return nil
}

// ClearTurnStall forgets the stall of the turn answering messageID: it moved
// again, or it ended.
func (db *DB) ClearTurnStall(messageID string) {
	_, _ = db.conn.Exec(`DELETE FROM turn_stalls WHERE message_id = ?`, messageID)
}

// ClearTurnStallsOf forgets every stall of agentID's turns: its gateway just
// started, so none of them is running.
func (db *DB) ClearTurnStallsOf(agentID string) {
	_, _ = db.conn.Exec(`DELETE FROM turn_stalls WHERE agent_id = ?`, agentID)
}

// TurnStalls lists the turns that are quiet now. A row whose card is gone or
// is no longer a progress line belongs to a turn that ended without clearing
// it — its gateway was killed — and is dropped rather than reported.
func (db *DB) TurnStalls() ([]TurnStall, error) {
	rows, err := db.conn.Query(`SELECT s.message_id, s.agent_id, s.channel_id, s.thread_root,
			s.progress_id, s.task_id, s.since, COALESCE(m.body, '')
		FROM turn_stalls s LEFT JOIN channel_messages m ON m.id = s.progress_id
		ORDER BY s.since`)
	if err != nil {
		return nil, fmt.Errorf("turn stalls: %w", err)
	}
	var out []TurnStall
	var dead []string
	for rows.Next() {
		var s TurnStall
		var since, card string
		if err := rows.Scan(&s.MessageID, &s.AgentID, &s.ChannelID, &s.ThreadRoot, &s.ProgressID, &s.TaskID, &since, &card); err != nil {
			rows.Close()
			return nil, err
		}
		if s.ProgressID == "" || !strings.HasPrefix(card, ProgressPrefix) {
			dead = append(dead, s.MessageID)
			continue
		}
		s.Since = parseTS(since)
		out = append(out, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range dead {
		db.ClearTurnStall(id)
	}
	return out, nil
}
