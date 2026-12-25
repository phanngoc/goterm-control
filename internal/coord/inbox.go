package coord

import (
	"fmt"
	"strings"
	"time"
)

// What is waiting on a person.
//
// An agent that stops for a decision says so once: a Telegram notice and a
// line in the thread. After that the question lived on a card on one room's
// board, among every other card, and nowhere else — there was no place to ask
// "what is waiting for me?", and nothing ever asked a second time. One goal
// sat for 106 minutes that way with its agent idle (2026-11-13).
//
// This is that place. It is a view, not a new kind of thing: every entry is an
// ordinary task that is blocked on a human, which already covers a question an
// agent asked, a goal that spent its budget, and a rework sent back twice
// (verify.go). Answering one is the unblock that already exists.

// Waiting is one task that cannot go on until a person says something.
type Waiting struct {
	Task *Task `json:"task"`
	// Question is the one line the person is asked (AttentionQuestion).
	Question string `json:"question"`
	// Agent is who will carry on once it is answered.
	Agent string `json:"agent"`
	// ChannelName and ThreadRoot say where the work came from, when it came
	// from a room.
	ChannelName string    `json:"channel_name,omitempty"`
	ThreadRoot  string    `json:"thread_root,omitempty"`
	Since       time.Time `json:"since"`
}

// WaitingOnPerson lists every task blocked on a human, longest-waiting first.
func (db *DB) WaitingOnPerson(limit int) ([]Waiting, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := db.conn.Query(`SELECT `+taskCols+` FROM tasks
		WHERE state = ? AND blocked_on = ?
		ORDER BY updated_at LIMIT ?`, TaskBlocked, BlockedOnHuman, limit)
	if err != nil {
		return nil, fmt.Errorf("waiting on a person: %w", err)
	}
	var tasks []*Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		tasks = append(tasks, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]Waiting, 0, len(tasks))
	for _, t := range tasks {
		w := Waiting{Task: t, Question: AttentionQuestion(t), Since: t.UpdatedAt, Agent: t.ClaimedBy}
		if w.Agent == "" {
			w.Agent = t.AssignedTo
		}
		if t.ChannelID != "" {
			if c, err := db.GetChannel(t.ChannelID); err == nil {
				w.ChannelName = c.Name
			}
		}
		if root, _, err := db.TaskThread(t.ID); err == nil {
			w.ThreadRoot = root
		}
		out = append(out, w)
	}
	return out, nil
}

// DueReminders lists the tasks agentID is responsible for that have waited on
// a person longer than after and have not been asked about a second time.
//
// Scoped to one agent because the notice a reply can answer is a message from
// that agent's own Telegram bot (bot/taskreply.go): a reminder from a peer's
// bot would be a second conversation about the same question.
func (db *DB) DueReminders(agentID string, after time.Duration, now time.Time, limit int) ([]Task, error) {
	if after <= 0 || agentID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	rows, err := db.conn.Query(`SELECT `+taskCols+` FROM tasks
		WHERE state = ? AND blocked_on = ? AND reminded_at = '' AND updated_at < ?
		  AND (claimed_by = ? OR (claimed_by = '' AND assigned_to = ?))
		ORDER BY updated_at LIMIT ?`,
		TaskBlocked, BlockedOnHuman, ts(now.Add(-after)), agentID, agentID, limit)
	if err != nil {
		return nil, fmt.Errorf("due reminders: %w", err)
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// MarkReminded records that a waiting task was asked about again, and reports
// whether this caller is the one that gets to ask. One reminder per wait: the
// mark is cleared when the task is unblocked, so a task that stops a second
// time may be asked about a second time.
func (db *DB) MarkReminded(taskID string, now time.Time) (bool, error) {
	res, err := db.conn.Exec(`UPDATE tasks SET reminded_at = ?
		WHERE id = ? AND state = ? AND blocked_on = ? AND reminded_at = ''`,
		ts(now), taskID, TaskBlocked, BlockedOnHuman)
	if err != nil {
		return false, fmt.Errorf("mark %s reminded: %w", taskID, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// The return leg of a hand-off.
//
// An agent that hands work to a peer with `task new --to` got nothing back:
// the result went to the owner and into the thread, where an agent's line
// wakes nobody — rightly, as a rule, since a report is an answer and not a
// summons. But it left the delegating agent with no way to wait for a peer
// except to restructure the work as a sub-task, and "do your part, then I
// integrate" is most of what two agents in one room are for.
//
// So the agent that opens the task may ask to be called back. It is opt-in and
// per task: the default stays "the result is posted, nobody is woken".

func taskReturnKey(taskID string) string { return "task_return:" + taskID }

// SetTaskReturn records that agentID wants to be named when taskID finishes.
func (db *DB) SetTaskReturn(taskID, agentID string) error {
	if taskID == "" || agentID == "" {
		return fmt.Errorf("coord: a return leg needs a task and an agent")
	}
	return db.SetMeta(taskReturnKey(taskID), agentID)
}

// TaskReturn is the agent to name when taskID finishes, or "".
func (db *DB) TaskReturn(taskID string) string {
	return db.Meta(taskReturnKey(taskID))
}

// WorkingOn is the title of a task agentID is running right now, or "" when it
// holds none. For the roster one agent is shown of the others.
func (db *DB) WorkingOn(agentID string) string {
	var title string
	var n int
	_ = db.conn.QueryRow(`SELECT COUNT(*), COALESCE(MAX(CASE WHEN rn = 1 THEN title END), '') FROM (
			SELECT title, ROW_NUMBER() OVER (ORDER BY updated_at DESC) AS rn FROM tasks
			WHERE claimed_by = ? AND state = ? AND lease_until > ?)`,
		agentID, TaskWorking, ts(time.Now())).Scan(&n, &title)
	if n > 1 {
		// Threads run side by side now: one title would hide the rest.
		return fmt.Sprintf("%d việc, mới nhất: %s", n, title)
	}
	return title
}

// CreateWaitingTask records work that is already waiting on a person: a chat
// /goal the judge gave up on, or one that ran out of turns. It is created and
// parked in one transaction, so no runner can claim it in between; a person's
// answer to it (bot/taskreply.go) returns it to the queue like any other
// blocked task, and it goes on as a task with the goal as its criteria.
func (db *DB) CreateWaitingTask(n NewTask, question string) (*Task, error) {
	t, err := db.CreateTask(n)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	res, err := db.conn.Exec(`UPDATE tasks SET state = ?, blocked_on = ?, question = ?, updated_at = ?
		WHERE id = ? AND state = ? AND claimed_by = ''`,
		TaskBlocked, BlockedOnHuman, strings.TrimSpace(question), ts(now), t.ID, TaskSubmitted)
	if err != nil {
		return nil, fmt.Errorf("park task: %w", err)
	}
	if k, _ := res.RowsAffected(); k == 0 {
		// Claimed in the instant between the two statements. It is being
		// worked on, which is not worse than waiting; say what it is.
		return t, nil
	}
	_ = db.appendEvent(t.ID, n.CreatedBy, TaskSubmitted, TaskBlocked, "blocked on "+BlockedOnHuman+": "+truncateNote(question))
	t.State, t.BlockedOn, t.UpdatedAt = TaskBlocked, BlockedOnHuman, now
	return t, nil
}
