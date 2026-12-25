package coord

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Waiting for CI without holding a turn open.
//
// Until 2026-12-25 an agent that pushed a pull request sat in its turn on
// `gh pr checks --watch` until the checks were done: 48% of all the time its
// shell spent. The turn held a slot, the thread looked busy, and nothing was
// being done. Now the turn writes the wait down here (`bomclaw ci wait`) and
// ends. The agent's own gateway watches the checks (gateway/ciwait.go) and
// opens that same session again with the outcome — after merging and
// deploying, when the turn asked for that.
//
// A row belongs to one agent, and only that agent's gateway moves it: the CLI
// session it goes back to lives there. Rows survive a restart.

// v47
const ciWaitsSchema = `CREATE TABLE IF NOT EXISTS ci_waits (
	id         TEXT PRIMARY KEY,
	agent_id   TEXT NOT NULL,
	repo       TEXT NOT NULL,              -- owner/name
	pr         INTEGER NOT NULL,
	title      TEXT NOT NULL DEFAULT '',
	sha        TEXT NOT NULL,              -- the head it waits on; another head is never merged
	merge      INTEGER NOT NULL DEFAULT 0, -- merge when green
	deploy     TEXT NOT NULL DEFAULT '',   -- then deploy.sh with this mode: all | dashboard
	project    TEXT NOT NULL DEFAULT '',   -- $BOMCLAW_PROJECT of the turn
	task_id    TEXT NOT NULL DEFAULT '',   -- the session to go back to: a task run…
	mention_id TEXT NOT NULL DEFAULT '',   -- …or a room turn, by the line it answered
	thread     TEXT NOT NULL DEFAULT '',   -- that line's thread
	state      TEXT NOT NULL,
	note       TEXT NOT NULL DEFAULT '',   -- how it ended
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS ci_waits_live ON ci_waits(agent_id, state)`

// The states of a wait. Every one but done is live.
const (
	CIWaiting   = "waiting"   // the checks are running
	CIMerging   = "merging"   // green; the merge call is out
	CIMerged    = "merged"    // merged; the deploy has not started
	CIDeploying = "deploying" // deploy.sh is running, or its restart is
	CIDone      = "done"
)

// MaxCIWaitsPerPR stops a session that pushes, waits, fails and pushes again
// for ever. Nobody is watching between the rounds, so the stop is a number.
const MaxCIWaitsPerPR = 10

// CIWait is one pull request a session is waiting on.
type CIWait struct {
	ID        string
	AgentID   string
	Repo      string
	PR        int
	Title     string
	SHA       string
	Merge     bool
	Deploy    string
	Project   string
	TaskID    string
	MentionID string
	Thread    string
	State     string
	Note      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

const ciWaitCols = `id, agent_id, repo, pr, title, sha, merge, deploy, project, task_id, mention_id, thread, state, note, created_at, updated_at`

func scanCIWaits(rows *sql.Rows, err error) ([]CIWait, error) {
	if err != nil {
		return nil, fmt.Errorf("ci waits: %w", err)
	}
	defer rows.Close()
	var out []CIWait
	for rows.Next() {
		var w CIWait
		var created, updated string
		if err := rows.Scan(&w.ID, &w.AgentID, &w.Repo, &w.PR, &w.Title, &w.SHA, &w.Merge, &w.Deploy, &w.Project,
			&w.TaskID, &w.MentionID, &w.Thread, &w.State, &w.Note, &created, &updated); err != nil {
			return nil, err
		}
		w.CreatedAt, w.UpdatedAt = parseTS(created), parseTS(updated)
		out = append(out, w)
	}
	return out, rows.Err()
}

// AddCIWait records that a session waits on a pull request. An agent has one
// live wait per pull request: a second one, after a new push, replaces it.
//
// Only for the operator's own workspace. The watcher acts with the machine's
// GitHub login, and a customer's turn must not reach that.
func (db *DB) AddCIWait(w CIWait) (*CIWait, error) {
	w.Repo = strings.TrimSpace(w.Repo)
	if w.AgentID == "" || w.Repo == "" || w.PR <= 0 || w.SHA == "" {
		return nil, fmt.Errorf("ci wait: agent, repo, pull request and head commit are required")
	}
	switch w.Deploy {
	case "":
	case "all", "dashboard":
		if !w.Merge {
			return nil, fmt.Errorf("ci wait: a deploy ships main, so it needs the merge first")
		}
	default:
		return nil, fmt.Errorf("ci wait: deploy is all or dashboard, not %q", w.Deploy)
	}
	var ws string
	switch {
	case w.MentionID != "":
		m, err := db.GetMessage(w.MentionID)
		if err != nil {
			return nil, fmt.Errorf("ci wait: line %s: %w", w.MentionID, err)
		}
		w.Thread = ThreadKey(*m)
		if ws, err = db.ChannelWorkspace(m.ChannelID); err != nil {
			return nil, fmt.Errorf("ci wait: room %s: %w", m.ChannelID, err)
		}
	case w.TaskID != "":
		t, err := db.GetTask(w.TaskID)
		if err != nil {
			return nil, fmt.Errorf("ci wait: task %s: %w", w.TaskID, err)
		}
		if ws, err = db.TaskWorkspaceID(t); err != nil {
			return nil, fmt.Errorf("ci wait: task %s: %w", w.TaskID, err)
		}
	default:
		return nil, fmt.Errorf("ci wait: no session to come back to — run it inside a turn")
	}
	if !Trusted(ws) {
		return nil, fmt.Errorf("ci wait: not available in this workspace")
	}

	tx, err := db.conn.Begin()
	if err != nil {
		return nil, fmt.Errorf("ci wait: %w", err)
	}
	defer tx.Rollback()
	now := time.Now()
	// A wait past its merge is no longer about the checks: the pull request
	// is in, and its deploy must not be dropped by a late second call.
	if _, err := tx.Exec(`UPDATE ci_waits SET state = ?, note = 'replaced by a later wait', updated_at = ?
		WHERE agent_id = ? AND repo = ? AND pr = ? AND state = ?`,
		CIDone, ts(now), w.AgentID, w.Repo, w.PR, CIWaiting); err != nil {
		return nil, fmt.Errorf("ci wait: %w", err)
	}
	var live, past int
	if err := tx.QueryRow(`SELECT COALESCE(SUM(state != ?), 0), COUNT(*) FROM ci_waits
		WHERE agent_id = ? AND repo = ? AND pr = ?`, CIDone, w.AgentID, w.Repo, w.PR).Scan(&live, &past); err != nil {
		return nil, fmt.Errorf("ci wait: %w", err)
	}
	if live > 0 {
		return nil, fmt.Errorf("ci wait: %s#%d is already being merged or deployed", w.Repo, w.PR)
	}
	if past >= MaxCIWaitsPerPR {
		return nil, fmt.Errorf("ci wait: %s#%d has been waited on %d times — tell the person what keeps failing instead", w.Repo, w.PR, past)
	}
	w.ID, w.State, w.CreatedAt, w.UpdatedAt = "cw_"+uuid.NewString()[:13], CIWaiting, now, now
	if _, err := tx.Exec(`INSERT INTO ci_waits (`+ciWaitCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,'',?,?)`,
		w.ID, w.AgentID, w.Repo, w.PR, w.Title, w.SHA, w.Merge, w.Deploy, w.Project, w.TaskID, w.MentionID, w.Thread,
		w.State, ts(now), ts(now)); err != nil {
		return nil, fmt.Errorf("ci wait: %w", err)
	}
	return &w, tx.Commit()
}

// LiveCIWaits lists what agentID ("" for every agent) waits on, oldest first.
func (db *DB) LiveCIWaits(agentID string) ([]CIWait, error) {
	return scanCIWaits(db.conn.Query(`SELECT `+ciWaitCols+` FROM ci_waits
		WHERE state != ? AND (? = '' OR agent_id = ?) ORDER BY created_at`, CIDone, agentID, agentID))
}

// RecentCIWaits lists the latest waits, ended ones included, newest first.
func (db *DB) RecentCIWaits(limit int) ([]CIWait, error) {
	return scanCIWaits(db.conn.Query(`SELECT `+ciWaitCols+` FROM ci_waits ORDER BY created_at DESC LIMIT ?`, limit))
}

// ThreadCIWaits lists what agentID waits on for a thread.
func (db *DB) ThreadCIWaits(agentID, thread string) ([]CIWait, error) {
	if thread == "" {
		return nil, nil
	}
	return scanCIWaits(db.conn.Query(`SELECT `+ciWaitCols+` FROM ci_waits
		WHERE state != ? AND agent_id = ? AND thread = ? ORDER BY created_at`, CIDone, agentID, thread))
}

// TaskCIWaits lists what a task's session waits on.
func (db *DB) TaskCIWaits(taskID string) ([]CIWait, error) {
	if taskID == "" {
		return nil, nil
	}
	return scanCIWaits(db.conn.Query(`SELECT `+ciWaitCols+` FROM ci_waits
		WHERE state != ? AND task_id = ? AND mention_id = '' ORDER BY created_at`, CIDone, taskID))
}

// MoveCIWait takes a wait from one state to the next, and reports whether it
// was still in the first: a cancel that got in between wins.
func (db *DB) MoveCIWait(id, from, to, note string) (bool, error) {
	res, err := db.conn.Exec(`UPDATE ci_waits SET state = ?, note = ?, updated_at = ? WHERE id = ? AND state = ?`,
		to, truncateNote(note), ts(time.Now()), id, from)
	if err != nil {
		return false, fmt.Errorf("ci wait %s → %s: %w", id, to, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// CancelCIWait drops a wait: nothing is merged, deployed or reopened for it.
// Once the merge is out there is nothing left to take back but the deploy.
func (db *DB) CancelCIWait(id, by string) error {
	for _, from := range []string{CIWaiting, CIMerged} {
		if ok, err := db.MoveCIWait(id, from, CIDone, "canceled by "+by); err != nil || ok {
			return err
		}
	}
	return fmt.Errorf("ci wait %s: not there, already over, or past the point of canceling", id)
}

// CancelTurnCIWaits drops what a stopped turn left waiting: the person pressed
// ■ Dừng, and a merge and a deploy ten minutes later is not stopped.
func (db *DB) CancelTurnCIWaits(taskID, mentionID string) error {
	if taskID == "" && mentionID == "" {
		return nil
	}
	_, err := db.conn.Exec(`UPDATE ci_waits SET state = ?, note = 'the turn was stopped', updated_at = ?
		WHERE state IN (?, ?) AND ((? != '' AND mention_id = ?) OR (? != '' AND mention_id = '' AND task_id = ?))`,
		CIDone, ts(time.Now()), CIWaiting, CIMerged, mentionID, mentionID, taskID, taskID)
	if err != nil {
		return fmt.Errorf("cancel ci waits: %w", err)
	}
	return nil
}

// CloseDeployedCIWaits ends the waits whose deploy just came back to their
// session (ResumeAfterDeploy).
func (db *DB) CloseDeployedCIWaits(agentID, taskID, mentionID string) error {
	_, err := db.conn.Exec(`UPDATE ci_waits SET state = ?, note = 'deployed', updated_at = ?
		WHERE state = ? AND agent_id = ? AND task_id = ? AND mention_id = ?`,
		CIDone, ts(time.Now()), CIDeploying, agentID, taskID, mentionID)
	if err != nil {
		return fmt.Errorf("close ci waits: %w", err)
	}
	return nil
}

// WakeTaskOnCI puts a task parked on CI back in the queue with what came of
// it, pinned to the agent whose CLI holds its conversation, and gives back
// the attempt the parked run took: waiting is not a failure, and three waits
// must not use up a task's three attempts. False when the task is not parked
// on CI (any more).
func (db *DB) WakeTaskOnCI(taskID, note string) (bool, error) {
	t, err := db.GetTask(taskID)
	if err != nil {
		return false, err
	}
	if t.State != TaskBlocked || t.BlockedOn != BlockedOnCI {
		return false, nil
	}
	checkpoint := strings.TrimSpace(t.Checkpoint)
	if note = strings.TrimSpace(note); note != "" {
		checkpoint = strings.TrimSpace(checkpoint + "\n\n" + note)
	}
	now := ts(time.Now())
	res, err := db.conn.Exec(`UPDATE tasks SET state = ?, blocked_on = '', checkpoint = ?,
			assigned_to = CASE WHEN claimed_by != '' THEN claimed_by ELSE assigned_to END,
			attempts = MAX(attempts - 1, 0), lease_until = ?, updated_at = ?
		WHERE id = ? AND state = ? AND blocked_on = ?`,
		TaskSubmitted, checkpoint, now, now, taskID, TaskBlocked, BlockedOnCI)
	if err != nil {
		return false, fmt.Errorf("wake %s: %w", taskID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	return true, db.appendEvent(taskID, "system", TaskBlocked, TaskSubmitted, "CI wait over: "+truncateNote(note))
}

// StrandedCITasks lists agentID's tasks parked on CI with nothing waiting for
// them: the wait was canceled, or it ended in the moment between the run's end
// and the park. Nothing else would ever move them.
func (db *DB) StrandedCITasks(agentID string) ([]string, error) {
	rows, err := db.conn.Query(`SELECT id FROM tasks t WHERE state = ? AND blocked_on = ? AND claimed_by = ?
		AND NOT EXISTS (SELECT 1 FROM ci_waits w WHERE w.task_id = t.id AND w.mention_id = '' AND w.state != ?)`,
		TaskBlocked, BlockedOnCI, agentID, CIDone)
	if err != nil {
		return nil, fmt.Errorf("stranded ci tasks: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// RefundThreadTurn gives an agent back one of a thread's turns. The cap on a
// thread is there to stop two agents answering each other for ever; a session
// the system opens again — its deploy is live, its CI is done — is the same
// job going on, and used to leave the person two lines before the agent went
// quiet on them. The first turn stays counted: a thread at zero is one the
// agent has not spoken in.
func (db *DB) RefundThreadTurn(thread, agentID string) error {
	_, err := db.conn.Exec(`UPDATE channel_sessions SET turns = turns - 1
		WHERE thread_key = ? AND agent_id = ? AND turns > 1`, thread, agentID)
	if err != nil {
		return fmt.Errorf("refund turn in %s: %w", thread, err)
	}
	return nil
}

// CIWaitRule tells a turn not to sit on CI. Only where `bomclaw ci` runs: the
// operator's own workspace.
const CIWaitRule = "Never wait for CI inside a turn — no `gh pr checks --watch`, no sleep loop. Once the pull request is " +
	"pushed and you have read your own diff, run `bomclaw ci wait <pr> --merge --deploy all` (leave out what this project " +
	"or the person does not want: without --deploy it only merges, without --merge it only watches), say in one line " +
	"what is waiting, and end the turn. When CI is red this same session is opened again with the failing log; when it is " +
	"green the merge and the deploy are done for you and the session is opened again to check the result and report."
