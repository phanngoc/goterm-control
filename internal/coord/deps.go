package coord

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Dependencies between tickets: B made `--after A` is not claimed until A is
// completed. The board had only the parent/child tree, so "do B, then A, then
// C" between siblings held only by giving all three to one agent and counting
// on tasks.concurrency being 1.
//
// The rule lives in the claim query (depsReady), so every way a task is
// claimed honours it and nothing has to remember to check. A dependency that
// failed or was closed holds the ticket after it where it is: it does not run
// on its own, and show/tree say why (StuckDeps).

// v42. WITHOUT ROWID: the primary key is the table, so the claim's probe
// "does this task wait on anything open" is one b-tree search on task_id.
// idx_task_deps_needs is the other direction — who waits on A — read when A
// completes and by `task show`.
var depsSchema = []string{
	`CREATE TABLE IF NOT EXISTS task_deps (
		task_id    TEXT NOT NULL,   -- the task that waits
		needs_id   TEXT NOT NULL,   -- the task it waits for
		created_by TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (task_id, needs_id)
	) WITHOUT ROWID`,
	`CREATE INDEX IF NOT EXISTS idx_task_deps_needs ON task_deps(needs_id, task_id)`,
}

// depsReady is the claim's condition: nothing this task waits for is still
// short of completed. A task with no dependencies costs one index probe that
// finds no row. A dependency whose row is gone holds the ticket too — the
// same meaning StuckDeps gives it, so show never says "will not run" about a
// ticket the claim would hand out.
const depsReady = ` AND NOT EXISTS (SELECT 1 FROM task_deps d LEFT JOIN tasks n ON n.id = d.needs_id
				WHERE d.task_id = tasks.id AND (n.id IS NULL OR n.state != '` + TaskCompleted + `'))`

// wedgedCTE names every queued ticket that nobody will ever claim as things
// stand: it waits for one that failed, was closed or rejected, or is gone —
// or, through a chain of queued tickets, for one of those. WakeParents counts
// such a child as done for this wave; without that, a parent blocked on its
// children would wait for B forever once its sibling A failed, and nobody
// would be told.
//
// The seed reads task_deps whole. It holds only --after edges, so it stays
// small, and the sweep that uses this runs a few times a minute.
const wedgedCTE = `WITH RECURSIVE wedged(id) AS (
		SELECT d.task_id FROM task_deps d
		  JOIN tasks t ON t.id = d.task_id AND t.state = '` + TaskSubmitted + `'
		  LEFT JOIN tasks n ON n.id = d.needs_id
		 WHERE n.id IS NULL OR n.state IN ('` + TaskFailed + `', '` + TaskCanceled + `', '` + TaskRejected + `')
		UNION
		SELECT d.task_id FROM wedged w
		  JOIN task_deps d ON d.needs_id = w.id
		  JOIN tasks t ON t.id = d.task_id AND t.state = '` + TaskSubmitted + `'
	) `

// TaskDep is one edge: TaskID waits for NeedsID. State, Title and ChannelID
// are the other end's — NeedsID's from TaskDeps, TaskID's from
// TaskDependents. ChannelID is there so a turn scoped to one workspace can
// tell which ends it may see.
type TaskDep struct {
	TaskID    string `json:"task_id"`
	NeedsID   string `json:"needs_id"`
	State     string `json:"state"`
	Title     string `json:"title"`
	ChannelID string `json:"channel_id,omitempty"`
}

// StuckDeps are the dependencies that will not complete by themselves: failed,
// closed (canceled) or rejected — or gone. The ticket waiting on them does not
// run until someone resumes the dependency or drops it.
func StuckDeps(deps []TaskDep) []TaskDep {
	var out []TaskDep
	for _, d := range deps {
		switch d.State {
		case TaskFailed, TaskCanceled, TaskRejected, "":
			out = append(out, d)
		}
	}
	return out
}

// CleanIDs trims a list of task ids and drops blanks and repeats, keeping the
// order they were given in.
func CleanIDs(ids []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// addDepsTx records that taskID waits for each of needs, inside tx. Every id
// must name a task that can still complete, and no edge may close a cycle;
// the first refusal aborts the lot (the caller rolls tx back). Edges already
// there are left as they are. Returns the ids actually added.
//
// The tx is BEGIN IMMEDIATE (see Open), so the cycle check and the insert
// cannot interleave with another writer adding the opposite edge.
func addDepsTx(tx *sql.Tx, taskID, byAgent string, needs []string) ([]string, error) {
	now := ts(time.Now())
	var added []string
	for _, n := range needs {
		if n == taskID {
			return nil, fmt.Errorf("coord: %s cannot wait for itself", taskID)
		}
		var state string
		err := tx.QueryRow(`SELECT state FROM tasks WHERE id = ?`, n).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("coord: no task %s — --after takes the full id of an existing task", n)
		}
		if err != nil {
			return nil, fmt.Errorf("coord: read %s: %w", n, err)
		}
		if state == TaskCanceled || state == TaskRejected {
			return nil, fmt.Errorf("coord: %s is %s and will never complete — a task after it would never run", n, state)
		}
		// A cycle: n already waits, directly or through others, for taskID.
		// Walk up from n along "waits for". The CTE's only column is the id,
		// so UNION keeps each task once: the walk costs the graph's edges,
		// not its paths (a ladder of diamonds has 2^depth of those), and it
		// ends on a hand-made loop too.
		var hit int
		err = tx.QueryRow(`WITH RECURSIVE up(id) AS (
				SELECT ?
				UNION
				SELECT d.needs_id FROM task_deps d JOIN up ON d.task_id = up.id
			)
			SELECT 1 FROM up WHERE id = ? LIMIT 1`, n, taskID).Scan(&hit)
		if err == nil {
			return nil, fmt.Errorf("coord: that would make a cycle — %s already comes after %s (%s), so %s cannot come after %s",
				n, taskID, depPath(tx, n, taskID), taskID, n)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("coord: cycle check: %w", err)
		}
		res, err := tx.Exec(`INSERT INTO task_deps (task_id, needs_id, created_by, created_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (task_id, needs_id) DO NOTHING`, taskID, n, byAgent, now)
		if err != nil {
			return nil, fmt.Errorf("coord: record %s after %s: %w", taskID, n, err)
		}
		if k, _ := res.RowsAffected(); k > 0 {
			added = append(added, n)
		}
	}
	return added, nil
}

// AddTaskDeps makes an existing ticket wait for more tickets. Only a ticket
// that has not started its run may gain one — backlog, submitted, or blocked
// (the next run is still ahead of it). A run in flight is refused: the
// dependency could not stop it, and saying yes would suggest it had.
func (db *DB) AddTaskDeps(taskID, byAgent string, needs []string) error {
	needs = CleanIDs(needs)
	if len(needs) == 0 {
		return fmt.Errorf("coord: name at least one task for %s to come after", taskID)
	}
	tx, err := db.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var state string
	if err := tx.QueryRow(`SELECT state FROM tasks WHERE id = ?`, taskID).Scan(&state); errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("coord: no task %s", taskID)
	} else if err != nil {
		return err
	}
	switch state {
	case TaskBacklog, TaskSubmitted, TaskBlocked:
	case TaskWorking:
		return fmt.Errorf("coord: %s is working right now — a dependency is set before the run starts", taskID)
	default:
		return fmt.Errorf("coord: %s is already %s", taskID, state)
	}
	added, err := addDepsTx(tx, taskID, byAgent, needs)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("coord: add dependencies to %s: %w", taskID, err)
	}
	if len(added) > 0 {
		_ = db.appendEvent(taskID, byAgent, "", state, "after "+strings.Join(added, ", "))
	}
	return nil
}

// DropTaskDeps takes dependencies off a ticket — the way out when the ticket
// it waited for failed or was closed and the work should go ahead anyway.
func (db *DB) DropTaskDeps(taskID, byAgent string, needs []string) error {
	needs = CleanIDs(needs)
	if len(needs) == 0 {
		return fmt.Errorf("coord: name the tasks %s should no longer wait for", taskID)
	}
	tx, err := db.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var state string
	if err := tx.QueryRow(`SELECT state FROM tasks WHERE id = ?`, taskID).Scan(&state); errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("coord: no task %s", taskID)
	} else if err != nil {
		return err
	}
	var dropped []string
	for _, n := range needs {
		res, err := tx.Exec(`DELETE FROM task_deps WHERE task_id = ? AND needs_id = ?`, taskID, n)
		if err != nil {
			return fmt.Errorf("coord: drop %s from %s: %w", n, taskID, err)
		}
		if k, _ := res.RowsAffected(); k > 0 {
			dropped = append(dropped, n)
		}
	}
	if len(dropped) == 0 {
		return fmt.Errorf("coord: %s does not wait for %s", taskID, strings.Join(needs, ", "))
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("coord: drop dependencies of %s: %w", taskID, err)
	}
	_ = db.appendEvent(taskID, byAgent, "", state, "no longer after "+strings.Join(dropped, ", "))
	return nil
}

// TaskDeps lists what taskID waits for, each with its state and title, in the
// order they were added. A dependency whose task is gone has State "".
func (db *DB) TaskDeps(taskID string) ([]TaskDep, error) {
	return db.queryDeps(`SELECT d.task_id, d.needs_id, COALESCE(n.state, ''), COALESCE(n.title, ''), COALESCE(n.channel_id, '')
		FROM task_deps d LEFT JOIN tasks n ON n.id = d.needs_id
		WHERE d.task_id = ? ORDER BY d.created_at, d.needs_id`, taskID)
}

// TaskDependents lists the tasks waiting for needsID, each with its own state
// and title.
func (db *DB) TaskDependents(needsID string) ([]TaskDep, error) {
	return db.queryDeps(`SELECT d.task_id, d.needs_id, t.state, t.title, t.channel_id
		FROM task_deps d JOIN tasks t ON t.id = d.task_id
		WHERE d.needs_id = ? ORDER BY t.created_at`, needsID)
}

func (db *DB) queryDeps(q, id string) ([]TaskDep, error) {
	rows, err := db.conn.Query(q, id)
	if err != nil {
		return nil, fmt.Errorf("coord: dependencies of %s: %w", id, err)
	}
	defer rows.Close()
	var out []TaskDep
	for rows.Next() {
		var d TaskDep
		if err := rows.Scan(&d.TaskID, &d.NeedsID, &d.State, &d.Title, &d.ChannelID); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ReadyDependents are the queued tasks that were waiting for needsID and now
// wait for nothing — called when needsID completes, so their agents can be
// rung instead of finding them at the next poll.
func (db *DB) ReadyDependents(needsID string) ([]WokenParent, error) {
	rows, err := db.conn.Query(`SELECT tasks.id, tasks.assigned_to
		FROM task_deps w JOIN tasks ON tasks.id = w.task_id
		WHERE w.needs_id = ? AND tasks.state = ?`+depsReady+`
		ORDER BY tasks.priority DESC, tasks.created_at`, needsID, TaskSubmitted)
	if err != nil {
		return nil, fmt.Errorf("coord: tasks after %s: %w", needsID, err)
	}
	defer rows.Close()
	var out []WokenParent
	for rows.Next() {
		var w WokenParent
		if err := rows.Scan(&w.TaskID, &w.AssignedTo); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// depPath is one way from -> ... -> to along "waits for", for the cycle
// refusal's message: a breadth-first walk that visits each task once.
func depPath(tx *sql.Tx, from, to string) string {
	prev := map[string]string{from: ""}
	queue := []string{from}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == to {
			var p []string
			for at := to; at != ""; at = prev[at] {
				p = append([]string{at}, p...)
			}
			return strings.Join(p, " → ")
		}
		rows, err := tx.Query(`SELECT needs_id FROM task_deps WHERE task_id = ?`, cur)
		if err != nil {
			return from + " → … → " + to
		}
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				if _, seen := prev[n]; !seen {
					prev[n] = cur
					queue = append(queue, n)
				}
			}
		}
		rows.Close()
	}
	return from + " → … → " + to
}
