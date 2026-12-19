package coord

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// tasksPausedKey is the meta row that holds the queue still. Present means
// paused; its value says who paused it and when.
const tasksPausedKey = "tasks_paused"

// notPaused keeps claimSQL from handing out work while the queue is paused.
// It sits inside the claim's own statement, so a pause and a claim cannot
// pass each other: whichever commits first wins, and nothing is claimed after
// the pause lands.
const notPaused = ` AND NOT EXISTS (SELECT 1 FROM meta WHERE key = '` + tasksPausedKey + `')`

// TasksPause is the queue's pause switch as the dashboard shows it.
type TasksPause struct {
	Paused bool      `json:"paused"`
	By     string    `json:"by,omitempty"`
	At     time.Time `json:"at,omitempty"`
}

// TasksPaused reports whether the queue is paused, and by whom.
func (db *DB) TasksPaused() TasksPause {
	var v string
	if err := db.conn.QueryRow(`SELECT value FROM meta WHERE key = ?`, tasksPausedKey).Scan(&v); err != nil {
		return TasksPause{}
	}
	p := TasksPause{Paused: true}
	_ = json.Unmarshal([]byte(v), &p)
	p.Paused = true
	return p
}

// SetTasksPaused turns the pause on or off. On: nothing is claimed any more,
// and every run in flight is stopped by its runner's watcher and goes back
// to the queue with its attempt refunded (see taskrunner.watchSteer). Off:
// the queue carries on where it stood. Nothing is cancelled either way.
func (db *DB) SetTasksPaused(on bool, by string) (TasksPause, error) {
	if !on {
		if _, err := db.conn.Exec(`DELETE FROM meta WHERE key = ?`, tasksPausedKey); err != nil {
			return TasksPause{}, fmt.Errorf("unpause tasks: %w", err)
		}
		return TasksPause{}, nil
	}
	if p := db.TasksPaused(); p.Paused {
		return p, nil // already paused: keep who did it first
	}
	p := TasksPause{Paused: true, By: by, At: time.Now().UTC()}
	b, _ := json.Marshal(p)
	if _, err := db.conn.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO NOTHING`,
		tasksPausedKey, string(b)); err != nil {
		return TasksPause{}, fmt.Errorf("pause tasks: %w", err)
	}
	return db.TasksPaused(), nil
}

// CancelTaskByPerson is CancelTaskTree on a person's say-so: the task and
// everything cancelled with it remember who, so RestartTask can bring them
// back.
func (db *DB) CancelTaskByPerson(taskID, person string) ([]string, error) {
	if person == "" {
		return nil, errors.New("coord: a person's cancel needs the person")
	}
	return db.cancelTree(taskID, person, person)
}

// RestartTask reopens a task a person cancelled, together with every task
// that cancel took down with it. A descendant someone cancelled on its own
// stays cancelled, and so does anything an agent cancelled. Returns the ids
// reopened, the task itself first.
//
// Each reopened task goes back to where it can carry on: a backlog ticket to
// the backlog; a task with reopened children to blocked-on-children, so it
// waits for them as it did before and WakeParents brings it round; anything
// else to the queue, with at least one attempt left.
func (db *DB) RestartTask(taskID, by string) ([]string, error) {
	root, err := db.GetTask(taskID)
	if err != nil {
		return nil, err
	}
	switch {
	case root.State != TaskCanceled:
		return nil, fmt.Errorf("coord: task %s is %s — only a cancelled task is restarted", taskID, root.State)
	case root.CanceledWith != "":
		return nil, fmt.Errorf("coord: task %s was cancelled with %s — restart that one, it brings this back too", taskID, root.CanceledWith)
	case root.CanceledBy == "":
		return nil, fmt.Errorf("coord: task %s was not cancelled by a person — it ended on its own", taskID)
	}

	tx, err := db.conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	type row struct{ id, parent, from string }
	rows, err := tx.Query(`SELECT id, parent_id, canceled_from FROM tasks
		WHERE state = ? AND (id = ? OR canceled_with = ?)`, TaskCanceled, taskID, taskID)
	if err != nil {
		return nil, fmt.Errorf("restart %s: %w", taskID, err)
	}
	var tree []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.parent, &r.from); err != nil {
			rows.Close()
			return nil, err
		}
		tree = append(tree, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Which reopened tasks have a reopened child that will actually run.
	waits := map[string]bool{}
	for _, r := range tree {
		if r.id != taskID && r.from != TaskBacklog {
			waits[r.parent] = true
		}
	}

	now := ts(time.Now())
	var reopened []string
	for _, r := range tree {
		state, blockedOn := TaskSubmitted, ""
		switch {
		case waits[r.id]:
			state, blockedOn = TaskBlocked, BlockedOnChildren
		case r.from == TaskBacklog:
			state = TaskBacklog
		}
		// Guarded on canceled, so a second click reopens nothing.
		res, err := tx.Exec(`UPDATE tasks SET state = ?, blocked_on = ?, fail_reason = '',
				lease_until = ?, updated_at = ?,
				canceled_by = '', canceled_with = '', canceled_from = '',
				max_attempts = CASE WHEN attempts >= max_attempts THEN attempts + 3 ELSE max_attempts END,
				continuations = CASE WHEN kind = 'mention' AND continuations = 0 THEN 1 ELSE continuations END
			WHERE id = ? AND state = ?`, state, blockedOn, now, now, r.id, TaskCanceled)
		if err != nil {
			return nil, fmt.Errorf("restart %s: %w", r.id, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		note := "restarted by " + by
		if r.id != taskID {
			note = "restarted with " + taskID + " by " + by
		}
		if _, err := tx.Exec(`INSERT INTO task_events (task_id, agent_id, from_state, to_state, note, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`, r.id, by, TaskCanceled, state, note, now); err != nil {
			return nil, err
		}
		if r.id == taskID {
			reopened = append([]string{r.id}, reopened...)
		} else {
			reopened = append(reopened, r.id)
		}
	}
	if len(reopened) == 0 || reopened[0] != taskID {
		return nil, fmt.Errorf("coord: task %s moved on before the restart applied — check its state", taskID)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return reopened, nil
}

// canceledBefore43 is canceled_by on a cancel from before v43: someone
// cancelled it from the dashboard or the CLI, but the row never said who.
const canceledBefore43 = "trước v43"

// backfillCanceledBy gives the cancels from before v43 what RestartTask
// needs, read out of task_events, once per database. A task whose last cancel
// event is the bare "canceled" CancelTaskTree writes was cancelled on
// purpose; "canceled with parent X" went down with X. A task closed with a
// reason (CloseTask: "closed by …") ended its own work and is left alone, as
// is anything an agent finished as cancelled itself (FinishTask, empty note).
func (db *DB) backfillCanceledBy() error {
	const key = "canceled_by_backfilled"
	if db.Meta(key) != "" {
		return nil
	}
	last := `(SELECT e.note FROM task_events e WHERE e.task_id = tasks.id AND e.to_state = '` + TaskCanceled + `'
			ORDER BY e.id DESC LIMIT 1)`
	closed := `EXISTS (SELECT 1 FROM task_events e WHERE e.task_id = tasks.id AND e.note LIKE 'closed by %')`
	if _, err := db.conn.Exec(`UPDATE tasks SET canceled_by = ?
		WHERE state = ? AND canceled_by = '' AND `+last+` = 'canceled' AND NOT `+closed,
		canceledBefore43, TaskCanceled); err != nil {
		return err
	}
	// A descendant comes back with its root only if the root came back.
	if _, err := db.conn.Exec(`UPDATE tasks SET canceled_by = ?,
			canceled_with = substr(`+last+`, length('canceled with parent ') + 1)
		WHERE state = ? AND canceled_by = '' AND `+last+` LIKE 'canceled with parent %'
		  AND EXISTS (SELECT 1 FROM tasks r WHERE r.id = substr(`+last+`, length('canceled with parent ') + 1)
		              AND r.canceled_by = ? AND r.canceled_with = '')`,
		canceledBefore43, TaskCanceled, canceledBefore43); err != nil {
		return err
	}
	return db.SetMeta(key, ts(time.Now()))
}
