package coord

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Run liveness: how ONE claim of a task ended. Deliberately a different
// vocabulary from tasks.state. A task is where the work stands; a run is one
// bounded attempt at it. Writing "failed" on the task because one 15-minute
// run hit its cap is exactly the confusion this separation exists to prevent.
// (Vocabulary after Paperclip's run liveness; timed_out/canceled added so the
// cause is kept — see docs/design/scheduling-and-long-tasks.md §5.1.)
const (
	RunRunning   = "running"
	RunCompleted = "completed" // the deliverable is in; task is done
	RunAdvanced  = "advanced"  // real progress, not finished; call me back
	RunPlanOnly  = "plan_only" // the agent described work instead of doing it
	RunEmpty     = "empty"     // nothing came back
	RunBlocked   = "blocked"   // waiting on children or a person
	RunFailed    = "failed"    // the run itself broke (CLI error, exception)
	RunTimedOut  = "timed_out" // hit the per-run cap
	RunCanceled  = "canceled"  // ctx cancelled: shutdown or a person stopping it
	RunLost      = "lost"      // never closed: the process died, or the close failed; healed by ReapOrphanRuns
)

// TaskRun is one row of task_runs.
type TaskRun struct {
	ID        string    `json:"id"`
	TaskID    string    `json:"task_id"`
	AgentID   string    `json:"agent_id"`
	Attempt   int       `json:"attempt"`
	Liveness  string    `json:"liveness"`
	TraceID   string    `json:"trace_id,omitempty"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at,omitempty"`
	Note      string    `json:"note,omitempty"`
}

// RunOutcome is what the runner reports when a run ends.
type RunOutcome struct {
	Liveness     string
	Result       string     // the deliverable (completed) or the partial reply
	Checkpoint   string     // progress note written this run, if any
	ResetSession bool       // discard an explicitly rejected resume ID, preserving account
	SessionRef   SessionRef // the CLI session this run used; recorded for --resume
	BlockedOn    string     // for RunBlocked: children | human
	Note         string     // short human-readable reason (error text, cap hit…)
	// ReplyOnly is a RunAdvanced for a run that only replied: it wrote no
	// progress and typed none of the commands that end a task. Such a run on
	// a task whose children are still moving waits for them (FinishRun).
	ReplyOnly bool
}

// ErrTaskFinished means the task reached a terminal state (canceled by a
// person, say) while the run was still going. The run is recorded; the task
// is left alone.
var ErrTaskFinished = errors.New("coord: task already finished; run recorded, task untouched")

// StartRun opens the ledger row for one claim. attempt is the fencing token
// ClaimTask returned.
func (db *DB) StartRun(taskID, agentID string, attempt int, traceID string) (*TaskRun, error) {
	r := &TaskRun{
		ID: "tr_" + uuid.NewString(), TaskID: taskID, AgentID: agentID,
		Attempt: attempt, Liveness: RunRunning, TraceID: traceID, StartedAt: time.Now(),
	}
	_, err := db.conn.Exec(`INSERT INTO task_runs
		(id, task_id, agent_id, attempt, liveness, trace_id, started_at, ended_at, note)
		VALUES (?, ?, ?, ?, ?, ?, ?, '', '')`,
		r.ID, r.TaskID, r.AgentID, r.Attempt, r.Liveness, r.TraceID, ts(r.StartedAt))
	if err != nil {
		return nil, fmt.Errorf("start run: %w", err)
	}
	return r, nil
}

// FinishRun closes a run and moves the task accordingly — in one transaction,
// so a crash between the two cannot leave a run that says "advanced" beside a
// task that still says "working".
//
// The fencing check is the same as FinishTask's: the task must still be held
// by this run's agent at this run's attempt. Otherwise the lease was lost and
// only the run row is written, with ErrLostLease returned so the caller drops
// its result. A task that a person finished meanwhile (canceled) is likewise
// left alone, with ErrTaskFinished.
//
// Transitions (docs/design/scheduling-and-long-tasks.md §5.3):
//
//	completed  → completed
//	advanced   → submitted, continuations+1, pinned to this agent (session lives here)
//	plan_only  → as advanced
//	empty      → as advanced; the maxEmptyRuns-th empty fails the task instead
//	timed_out  → as advanced when a checkpoint was written this run;
//	             otherwise submitted and the attempt is spent (ClaimTask counted it)
//	blocked    → blocked, lease released
//	failed     → submitted for retry, or failed(exhausted) at max_attempts
//	canceled   → submitted, attempt refunded: a shutdown must not cost a retry
func (db *DB) FinishRun(runID string, o RunOutcome) (*Task, error) {
	tx, err := db.conn.Begin()
	if err != nil {
		return nil, fmt.Errorf("finish run: begin: %w", err)
	}
	defer tx.Rollback()

	var run TaskRun
	if err := tx.QueryRow(`SELECT id, task_id, agent_id, attempt, liveness FROM task_runs WHERE id = ?`, runID).
		Scan(&run.ID, &run.TaskID, &run.AgentID, &run.Attempt, &run.Liveness); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("finish run: load run: %w", err)
	}
	if run.Liveness != RunRunning && run.Liveness != RunLost {
		return nil, fmt.Errorf("coord: run %s already ended as %s", runID, run.Liveness)
	}
	// RunLost is a sweep's guess that nobody would report in; the runner
	// reporting in is the fact, and replaces it.

	t, err := scanTask(tx.QueryRow(`SELECT `+taskCols+` FROM tasks WHERE id = ?`, run.TaskID))
	if err != nil {
		return nil, fmt.Errorf("finish run: load task: %w", err)
	}

	now := time.Now()
	closeRun := func(liveness, note string) error {
		_, err := tx.Exec(`UPDATE task_runs SET liveness = ?, ended_at = ?, note = ? WHERE id = ?`,
			liveness, ts(now), truncateNote(note), runID)
		return err
	}
	event := func(from, to, note string) {
		_, _ = tx.Exec(`INSERT INTO task_events (task_id, agent_id, from_state, to_state, note, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`, t.ID, run.AgentID, from, to, note, ts(now))
	}

	// A person finished the task while the run was going. Record the run,
	// leave the task exactly as they set it.
	if isTerminal(t.State) {
		if err := closeRun(o.Liveness, "task was already "+t.State); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return t, ErrTaskFinished
	}

	// The agent parked the task itself with `bomclaw task block` during this
	// run: the task is already where it should be, only the run needs closing.
	// The session is still worth keeping: a parent that fanned out and blocked
	// on its children resumes THIS conversation when they finish (§5.2), and a
	// task waiting on a person picks up where it asked.
	if t.State == TaskBlocked && t.ClaimedBy == run.AgentID && t.Attempts == run.Attempt {
		if err := closeRun(RunBlocked, "blocked on "+t.BlockedOn); err != nil {
			return nil, err
		}
		// Blocking is not a failed attempt, so it is given back — the same
		// refund, for the same reason, as notDone below. Without it each
		// wave of children spent one of three attempts, and the third wake
		// put the parent back with none left: unclaimable, and failed as
		// stranded by the next ReapExhausted the moment its children were
		// done (t_78004e4d, 2026-09-26). A task asking a person on its last
		// attempt met the same end when the answer came.
		if t.Attempts > 0 {
			t.Attempts--
		}
		if o.ResetSession || o.SessionRef.SessionID != "" {
			t.SessionRef = o.SessionRef.String()
		}
		if _, err := tx.Exec(`UPDATE tasks SET session_ref = ?, attempts = ?, updated_at = ? WHERE id = ?`,
			t.SessionRef, t.Attempts, ts(now), t.ID); err != nil {
			return nil, fmt.Errorf("finish run: keep session: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return t, nil
	}

	// Fencing: still ours?
	if t.ClaimedBy != run.AgentID || t.Attempts != run.Attempt || t.State != TaskWorking {
		if err := closeRun(o.Liveness, "lease was lost; result discarded"); err != nil {
			return nil, err
		}
		event(TaskWorking, TaskWorking, "result discarded: lease was lost to another agent")
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return t, ErrLostLease
	}

	// Things every non-terminal outcome may carry.
	if o.Checkpoint != "" {
		t.Checkpoint = o.Checkpoint
	}
	if o.ResetSession || o.SessionRef.SessionID != "" {
		t.SessionRef = o.SessionRef.String()
	}

	// notDone is the shared path for "call me back": the task goes back to the
	// queue, pinned to this agent because the CLI session it would resume lives
	// in this agent's config directory. RelaxDeadAssignments lifts the pin if
	// the agent dies.
	notDone := func(reason string) error {
		// The tree's budget, before granting another run. Blocked on a person
		// rather than failed: the work is not wrong, it has become expensive,
		// and a person is the only one who can say whether to keep paying.
		// Failing it here would throw away a tree that may be nearly finished.
		if spent, runs, err := db.GoalBudgetSpent(t.ContextID); err == nil && spent {
			t.State, t.BlockedOn = TaskBlocked, BlockedOnHuman
			t.Checkpoint = appendNote(t.Checkpoint, fmt.Sprintf(
				"Stopped on budget: this goal has cost %d runs (max %d) and its last round "+
					"produced nothing, so it did not extend itself again. Unblock it to keep "+
					"going, or cancel the tree.", runs, goalLimitOf(db, t.ContextID)))
			t.LeaseUntil = now
			event(TaskWorking, TaskBlocked, fmt.Sprintf("goal budget spent after %d runs", runs))
			return nil
		}
		t.Continuations++
		if t.Continuations >= t.MaxContinuations {
			t.State, t.FailReason = TaskFailed, FailContinuationsExhausted
			event(TaskWorking, TaskFailed, fmt.Sprintf("continuations exhausted after %d runs; last checkpoint kept", t.Continuations))
			return nil
		}
		// Give the attempt back. ClaimTask increments attempts on every claim,
		// but the two counters mean different things — §5.3: "attempts là lỗi,
		// continuation là chưa xong" — and none of the runs that land here
		// failed: they advanced, planned, came back empty, or hit the time cap
		// with progress recorded.
		//
		// Without the refund a task making steady progress spent one of its
		// three attempts per continuation, so MaxContinuations (20, ~5 hours of
		// work) was unreachable and the fourth continuation requeued a task
		// with attempts == max_attempts. That state is a dead end: ClaimTask
		// needs attempts < max_attempts, so it is never claimed again, and
		// nothing else moved it either. RunCanceled already refunds for the
		// same reason, and this shares its one caveat — attempts doubles as the
		// fencing token, so a stale holder's write can match a later claim.
		// Bounded either way: continuations cap this path, empties cap theirs.
		if t.Attempts > 0 {
			t.Attempts--
		}
		t.State, t.AssignedTo, t.LeaseUntil = TaskSubmitted, run.AgentID, now
		event(TaskWorking, TaskSubmitted, reason)
		return nil
	}

	// A reply is not the end of a task whose children still hold it: they
	// report to it, and nothing else reads them. `task done` is refused for
	// the same reason (FinishTask); this is the run that ended on a reply
	// without typing it. What it does instead depends on the children
	// (ChildWait): with some still moving it waits for them, as `task block
	// --on children` would; when all that holds it waits on the backlog
	// (ChildWait.Stuck) nothing would ever wake it, so it asks a person to
	// start or close those tickets.
	var waits ChildWait
	if o.Liveness == RunCompleted || (o.Liveness == RunAdvanced && o.ReplyOnly) {
		if waits, err = db.childWaitQ(tx, t.ID); err != nil {
			return nil, fmt.Errorf("finish run: %w", err)
		}
	}
	replyNote := func(head string) string {
		if r := strings.TrimSpace(o.Result); r != "" {
			head += "\nReply of that run: " + truncateRunes(r, ChildResultRunes)
		}
		return head
	}
	// Both are a block, so both give the attempt back, as a typed block does
	// (above): a parent that waits wave after wave by replying must not run
	// out of attempts by its third wake.
	refund := func() {
		if t.Attempts > 0 {
			t.Attempts--
		}
	}
	waitOnChildren := func() {
		refund()
		t.State, t.BlockedOn, t.LeaseUntil = TaskBlocked, BlockedOnChildren, now
		t.Checkpoint = appendNote(t.Checkpoint, replyNote(fmt.Sprintf(
			"The run ended with a reply while %d child task(s) were still open, so this task waits "+
				"for them instead of finishing; the last one to finish wakes it.", len(waits.Holding()))))
		event(TaskWorking, TaskBlocked, fmt.Sprintf("blocked on children: replied with %d child task(s) still open", len(waits.Holding())))
	}
	askAboutBacklog := func() {
		stuck := append(append([]Task{}, waits.Backlog...), waits.Parked...)
		var ids []string
		for i, c := range stuck {
			if i == 3 {
				ids = append(ids, fmt.Sprintf("… +%d", len(stuck)-i))
				break
			}
			how := "backlog"
			if c.State != TaskBacklog {
				how = "chờ ticket backlog"
			}
			ids = append(ids, fmt.Sprintf("%s (%s, %s)", c.ID, truncateRunes(c.Title, 40), how))
		}
		refund()
		t.State, t.BlockedOn, t.LeaseUntil = TaskBlocked, BlockedOnHuman, now
		t.Question = fmt.Sprintf("%s còn %d con không tự chạy được: %s. Start ticket ở backlog thì %s tự chạy tiếp "+
			"khi chúng xong; đóng chúng thì nó xong được. Hay trả lời ở đây.",
			BacklogQuestionPrefix, len(stuck), strings.Join(ids, ", "), t.ID)
		t.Checkpoint = appendNote(t.Checkpoint, replyNote(fmt.Sprintf(
			"The run ended with a reply while %d child task(s) waited on the backlog (in it, or queued "+
				"behind a ticket that is). They hold this task (it is not done before them) but nothing "+
				"starts them, so a person is asked: start them (bomclaw task start --id <ticket>) and wait, "+
				"or close them and finish.", len(stuck))))
		event(TaskWorking, TaskBlocked, fmt.Sprintf("blocked on human: replied with %d child task(s) waiting on the backlog", len(stuck)))
	}

	liveness := o.Liveness
	switch liveness {
	case RunCompleted:
		switch {
		case len(waits.Moving) > 0:
			liveness = RunBlocked
			waitOnChildren()
		case waits.Stuck():
			liveness = RunBlocked
			askAboutBacklog()
		default:
			if err := closeWedgedChildren(tx, t.ID, run.AgentID, waits.Wedged, ts(now)); err != nil {
				return nil, fmt.Errorf("finish run: %w", err)
			}
			t.State, t.Result, t.FailReason = TaskCompleted, o.Result, ""
			note := ""
			if len(waits.Wedged) > 0 {
				note = fmt.Sprintf("closed %d child task(s) waiting on a dependency that will not complete", len(waits.Wedged))
			}
			event(TaskWorking, TaskCompleted, note)
		}

	case RunAdvanced:
		// A task with criteria that only replied is called back until it
		// types `task done` (classify). With children still moving, calling
		// it back only to be refused is a run spent on nothing — up to
		// MaxContinuations of them: it waits for them instead. With only the
		// backlog holding it, every call back is refused the same way, so a
		// person is asked, as for a plain reply.
		if o.ReplyOnly && len(waits.Moving) > 0 {
			liveness = RunBlocked
			waitOnChildren()
			break
		}
		if o.ReplyOnly && waits.Stuck() {
			liveness = RunBlocked
			askAboutBacklog()
			break
		}
		_ = notDone(fmt.Sprintf("advanced (continuation %d)", t.Continuations+1))

	case RunPlanOnly:
		_ = notDone(fmt.Sprintf("plan only, no work done (continuation %d)", t.Continuations+1))

	case RunEmpty:
		var empties int
		_ = tx.QueryRow(`SELECT count(*) FROM task_runs WHERE task_id = ? AND liveness = ?`,
			t.ID, RunEmpty).Scan(&empties)
		if empties+1 >= maxEmptyRuns {
			t.State, t.FailReason = TaskFailed, FailEmptyExhausted
			event(TaskWorking, TaskFailed, fmt.Sprintf("%d empty replies in a row", empties+1))
		} else {
			_ = notDone("empty reply; trying once more")
		}

	case RunTimedOut:
		if o.Checkpoint != "" {
			// It was working and said so: not a failure, a long job.
			_ = notDone(fmt.Sprintf("run hit its time cap with progress recorded (continuation %d)", t.Continuations+1))
		} else if t.Attempts >= t.MaxAttempts {
			t.State, t.FailReason = TaskFailed, FailExhausted
			event(TaskWorking, TaskFailed, "timed out with no progress on the last attempt")
		} else {
			t.State, t.LeaseUntil, t.AssignedTo = TaskSubmitted, now, run.AgentID
			event(TaskWorking, TaskSubmitted, fmt.Sprintf("timed out with no progress (attempt %d/%d)", t.Attempts, t.MaxAttempts))
		}

	case RunBlocked:
		t.State, t.BlockedOn, t.LeaseUntil = TaskBlocked, o.BlockedOn, now
		if t.BlockedOn == "" {
			t.BlockedOn = BlockedOnHuman
		}
		// Not a failure either (credit cap, criteria never written): the
		// attempt is given back, as for a block the agent typed above.
		if t.Attempts > 0 {
			t.Attempts--
		}
		event(TaskWorking, TaskBlocked, "blocked on "+t.BlockedOn+": "+truncateNote(o.Note))

	case RunFailed:
		if t.Attempts >= t.MaxAttempts {
			t.State, t.FailReason, t.Result = TaskFailed, FailExhausted, o.Result
			event(TaskWorking, TaskFailed, "exhausted: "+truncateNote(o.Note))
		} else {
			t.State, t.LeaseUntil = TaskSubmitted, now
			event(TaskWorking, TaskSubmitted, fmt.Sprintf("run failed (attempt %d/%d): %s", t.Attempts, t.MaxAttempts, truncateNote(o.Note)))
		}

	case RunCanceled:
		// The run never really happened; give the attempt back so a gateway
		// restart is free instead of costing one of three retries.
		t.State, t.LeaseUntil = TaskSubmitted, now
		if t.Attempts > 0 {
			t.Attempts--
		}
		event(TaskWorking, TaskSubmitted, "run canceled; attempt refunded")

	default:
		return nil, fmt.Errorf("coord: %q is not a run liveness", liveness)
	}

	if _, err := tx.Exec(`UPDATE tasks SET
			state = ?, result = ?, assigned_to = ?, lease_until = ?, attempts = ?,
			checkpoint = ?, session_ref = ?, continuations = ?, blocked_on = ?,
			fail_reason = ?, question = ?, updated_at = ?
		WHERE id = ?`,
		t.State, t.Result, t.AssignedTo, ts(t.LeaseUntil), t.Attempts,
		t.Checkpoint, t.SessionRef, t.Continuations, t.BlockedOn,
		t.FailReason, t.Question, ts(now), t.ID); err != nil {
		return nil, fmt.Errorf("finish run: update task: %w", err)
	}
	if err := closeRun(liveness, o.Note); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("finish run: commit: %w", err)
	}
	t.UpdatedAt = now
	if isTerminal(t.State) {
		t.Stage = "" // tasks_stage_ends_v1 did the same to the row
	}
	return t, nil
}

// ReapOrphanRuns closes runs still marked running that no process can still be
// inside: the claim is over (task finished, requeued, reclaimed by someone
// else) AND the run started longer ago than olderThan. A gateway crash mid-run
// leaves exactly this behind; so did a FinishRun that failed on a busy
// database. Marked lost, not failed — the outcome is unknown, and the task's
// own state already says what happened to the work.
//
// The age bound is not optional. The sweep runs in every gateway against the
// shared table, and a peer cannot tell whether MY run is still in flight: the
// agent typing `bomclaw task done` moves the task to completed while its CLI
// is still shutting down, and for those few seconds "task moved on, run still
// running" is the normal shape of a live run — a peer's sweep closed one as
// lost in exactly that window. Callers pass the run cap plus a lease: nothing
// live can be older than that.
//
// The age comparison is inclusive so that olderThan=0 means "no age bound",
// which is what the tests pass it for. With a strict started_at < now it did
// not: Windows' wall clock advances in ~1ms steps, so a run started
// microseconds earlier carries the very same timestamp as now and was left
// unreaped. Production callers pass a real duration, where the boundary
// instant makes no difference either way.
func (db *DB) ReapOrphanRuns(olderThan time.Duration) ([]string, error) {
	now := time.Now()
	rows, err := db.conn.Query(`UPDATE task_runs SET liveness = ?, ended_at = ?,
			note = 'run never closed; task moved on without it'
		WHERE liveness = ?
		  AND started_at <= ?
		  AND task_id IN (
		    SELECT t.id FROM tasks t WHERE t.id = task_runs.task_id
		      AND NOT (t.state = ? AND t.claimed_by = task_runs.agent_id
		               AND t.attempts = task_runs.attempt AND t.lease_until > ?)
		  )
		RETURNING id`,
		RunLost, ts(now), RunRunning, ts(now.Add(-olderThan)), TaskWorking, ts(now))
	if err != nil {
		return nil, fmt.Errorf("reap orphan runs: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return ids, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// TaskRuns lists a task's runs, oldest first.
func (db *DB) TaskRuns(taskID string) ([]TaskRun, error) {
	rows, err := db.conn.Query(`SELECT id, task_id, agent_id, attempt, liveness, trace_id,
		started_at, ended_at, note FROM task_runs WHERE task_id = ? ORDER BY started_at`, taskID)
	if err != nil {
		return nil, fmt.Errorf("task runs: %w", err)
	}
	defer rows.Close()
	out := []TaskRun{}
	for rows.Next() {
		var r TaskRun
		var started, ended string
		if err := rows.Scan(&r.ID, &r.TaskID, &r.AgentID, &r.Attempt, &r.Liveness, &r.TraceID,
			&started, &ended, &r.Note); err != nil {
			return nil, err
		}
		r.StartedAt, r.EndedAt = parseTS(started), parseTS(ended)
		out = append(out, r)
	}
	return out, rows.Err()
}

// PurgeTaskRunsBefore removes run rows older than cutoff for tasks that are
// finished. Runs of open tasks are kept: they are the task's memory.
func (db *DB) PurgeTaskRunsBefore(cutoff time.Time) (int64, error) {
	res, err := db.conn.Exec(`DELETE FROM task_runs WHERE started_at < ?
		AND task_id IN (SELECT id FROM tasks WHERE state IN (?, ?, ?, ?))`,
		ts(cutoff), TaskCompleted, TaskFailed, TaskCanceled, TaskRejected)
	if err != nil {
		return 0, fmt.Errorf("purge task runs: %w", err)
	}
	return res.RowsAffected()
}

func isTerminal(state string) bool {
	switch state {
	case TaskCompleted, TaskFailed, TaskCanceled, TaskRejected:
		return true
	}
	return false
}

// appendNote adds a line to a checkpoint without losing what was already there.
// The checkpoint is what the next run reads, and it is the only thing that
// survives when a conversation cannot be resumed — overwriting it to say one
// new thing throws away everything the previous runs recorded.
func appendNote(checkpoint, note string) string {
	checkpoint = strings.TrimSpace(checkpoint)
	if checkpoint == "" {
		return note
	}
	return checkpoint + "\n\n" + note
}

// goalLimitOf is the ceiling to quote in a message: the extended one when the
// goal earned it, so the number a person reads is the number that stopped it.
func goalLimitOf(db *DB, contextID string) int {
	if n, err := db.GoalLimit(contextID); err == nil && n > 0 {
		return n
	}
	return db.RunsPerGoal()
}
