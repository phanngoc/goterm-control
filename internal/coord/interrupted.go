package coord

import (
	"fmt"
	"strings"
	"time"
)

// RunInterrupted is a run that died with its gateway — a deploy, a restart, a
// crash. It is not a failure of the work and must not be counted as one.
const RunInterrupted = "interrupted"

// ReleaseInterruptedRuns puts back the work this agent was holding when it
// stopped.
//
// A run that dies with its process leaves two lies behind. The task_runs row
// says "running" although nothing is running, and the task says "working" with
// a ten-minute lease — so nothing touches it until that lease lapses, and then
// the reclaim charges it an attempt. Three deploys during one long task and
// the task is dead, having failed at nothing.
//
// Startup is the one moment this is unambiguously safe, the same reasoning as
// SweepProgressLines: the process has just begun, so any run still open under
// this agent's name is from an instance that no longer exists. Running it at
// shutdown too would be tidier, but a SIGKILL never gets there and this does.
//
// The attempt is given back. attempts is incremented at claim time, before any
// work happens, so an interrupted claim has consumed one without ever getting
// the chance to fail on its own terms. The task keeps its checkpoint and its
// CLI session, so the next run picks up where this one was — it loses the
// minutes, not the thread.
func (db *DB) ReleaseInterruptedRuns(agentID string) ([]string, error) {
	if agentID == "" {
		return nil, nil
	}
	rows, err := db.conn.Query(`SELECT task_id, id, attempt FROM task_runs
		WHERE liveness = ? AND agent_id = ?`, RunRunning, agentID)
	if err != nil {
		return nil, fmt.Errorf("interrupted runs of %s: %w", agentID, err)
	}
	type open struct {
		taskID, runID string
		attempt       int
	}
	var found []open
	for rows.Next() {
		var o open
		if err := rows.Scan(&o.taskID, &o.runID, &o.attempt); err != nil {
			rows.Close()
			return nil, err
		}
		found = append(found, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	now := time.Now()
	var freed []string
	for _, o := range found {
		if _, err := db.conn.Exec(`UPDATE task_runs SET liveness = ?, ended_at = ?,
				note = 'gateway restarted while this run was in flight'
			WHERE id = ? AND liveness = ?`, RunInterrupted, ts(now), o.runID, RunRunning); err != nil {
			return freed, fmt.Errorf("close interrupted run %s: %w", o.runID, err)
		}
		// Only the task this agent is still holding, and only for the claim
		// this run IS. attempts is the fencing token: a task can carry several
		// open run rows — one from a restart two deploys ago that the reaper
		// has not swept yet — and refunding once per row would hand back
		// attempts nobody lost. The stale rows are closed above and leave the
		// counters alone, which is exactly what ReapOrphanRuns does with them.
		//
		// A task that has already moved on — canceled by a person, reclaimed
		// elsewhere — is not ours to touch either, and the run row above is the
		// whole correction it needed.
		//
		// A room turn's record (mentiontasks.go) whose line is still unread
		// is resumed where it was asked: the watcher of the new gateway finds
		// the line, the record and the thread's session, and the turn goes on
		// in the thread within a minute (gateway/resume.go). It stays working,
		// its lease fresh so nothing reaps it before then. Until 2026-12-25 it
		// went to the task queue, where it could wait hours behind another
		// task.
		if db.keepForResume(o.taskID, agentID, now) {
			_ = db.appendEvent(o.taskID, agentID, TaskWorking, TaskWorking,
				"gateway restarted mid-turn — the turn resumes in its thread")
			freed = append(freed, o.taskID)
			continue
		}
		// A record whose line nobody will look at again — a turn the Telegram
		// bot started — is not claimable while it is a record: ClaimTask skips
		// it until it has been handed to the queue. So the restart hands it
		// off: pinned to this agent, counted as a continuation, with a note
		// saying where it stopped.
		//
		// A task anyone could take is pinned to this agent too. Its CLI holds
		// the run's conversation (written down when the CLI named it), and all
		// three gateways come back together after a deploy: a peer claiming it
		// first could not resume that session and would start the work over.
		res, err := db.conn.Exec(`UPDATE tasks SET
				state         = ?,
				lease_until   = ?,
				attempts      = CASE WHEN attempts > 0 THEN attempts - 1 ELSE 0 END,
				assigned_to   = CASE WHEN (kind = 'mention' AND continuations = 0) OR assigned_to = '' THEN ? ELSE assigned_to END,
				checkpoint    = CASE WHEN kind = 'mention' AND continuations = 0 AND checkpoint = '' THEN ? ELSE checkpoint END,
				continuations = CASE WHEN kind = 'mention' AND continuations = 0 THEN 1 ELSE continuations END,
				updated_at    = ?
			WHERE id = ? AND state = ? AND claimed_by = ? AND attempts = ?`,
			TaskSubmitted, ts(now.Add(-time.Second)), agentID, interruptedTurnNote, ts(now),
			o.taskID, TaskWorking, agentID, o.attempt)
		if err != nil {
			return freed, fmt.Errorf("requeue %s: %w", o.taskID, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		// The queue answers it now, so the turn must not run a second time
		// when the mention is swept again.
		db.settleMention(o.taskID, agentID)
		// Said in the history, because "why did this stop for ten minutes" is
		// exactly the question the board could not answer.
		_ = db.appendEvent(o.taskID, agentID, TaskWorking, TaskSubmitted,
			"gateway restarted mid-run — requeued, and the attempt was given back")
		freed = append(freed, o.taskID)
	}
	return freed, nil
}

// keepForResume leaves a room turn's record working for the watcher to resume,
// when taskID is one and its line is still unread for agentID: lease renewed,
// session kept, mention left as it is. Reports whether it did.
func (db *DB) keepForResume(taskID, agentID string, now time.Time) bool {
	res, err := db.conn.Exec(`UPDATE tasks SET lease_until = ?, updated_at = ?
		WHERE id = ? AND kind = ? AND continuations = 0 AND state = ? AND claimed_by = ?
		  AND context_id LIKE 'mention_%'
		  AND EXISTS (SELECT 1 FROM channel_mentions n
		      WHERE n.message_id = substr(tasks.context_id, 9)
		        AND n.member_kind = ? AND n.member_id = ? AND n.read_at = '')`,
		ts(now.Add(DefaultLease)), ts(now), taskID, KindMention, TaskWorking, agentID, MemberAgent, agentID)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// MentionStaleAfter is how long a cut-off room turn is still worth running by
// itself; the same day a mention stays answerable. A working record whose
// lease has not been renewed for this long is dead: its turn renews it every
// two minutes, and a restart resumes it within one.
const MentionStaleAfter = 24 * time.Hour

// interruptedTurnNote is the checkpoint a room turn carries into the queue
// when its gateway restarted under it.
const interruptedTurnNote = "The gateway restarted while this was being worked on in the thread; this run continues it. " +
	"Check what is already done before redoing anything, finish the job, then reply as you would have " +
	"in the thread — your reply is posted there."

// settleMention marks the mention behind a mention task as read for agent:
// once the task is in the queue, the queue answers it.
func (db *DB) settleMention(taskID, agentID string) {
	var kind, ctxID string
	if err := db.conn.QueryRow(`SELECT kind, context_id FROM tasks WHERE id = ?`, taskID).Scan(&kind, &ctxID); err != nil {
		return
	}
	if kind != KindMention || !strings.HasPrefix(ctxID, "mention_") {
		return
	}
	_, _ = db.MarkMentionsRead(MemberAgent, agentID, []string{strings.TrimPrefix(ctxID, "mention_")})
}

// ReapStrandedMentions deals with mention records nothing can move.
//
// A record is closed by the turn that opened it. When that turn is gone — the
// gateway was killed, or an earlier version requeued the record without
// handing it off — the row stays "submitted" or "working" for good: no runner
// may claim a record (ClaimTask), and no turn is coming back for it. Four of
// them sat in the Queued column for up to two weeks on 2026-12-01.
//
// One still fresh goes into the queue, as a restart now does at once. One
// older than staleAfter is closed: whoever asked has moved on, and running a
// two-week-old "continue" out of nowhere would be worse than saying it never
// ran. Closed as failed, so `task resume` can still bring it back.
func (db *DB) ReapStrandedMentions(staleAfter time.Duration) (queued, closed []string, err error) {
	now := time.Now()
	// A working record is only dead once nothing has renewed its lease for
	// staleAfter. Its turn renews it every two minutes; a lapse shorter than
	// that is a gateway restarting (resumed within a minute) or a Mac asleep
	// with the turn in it (which carries on when it wakes). Before 2026-12-25
	// the lease was a fixed day and any lapse meant dead — which a turn with
	// no time limit would have been, while still working.
	rows, err := db.conn.Query(`SELECT id, state, claimed_by, updated_at FROM tasks
		WHERE kind = ? AND continuations = 0
		  AND (state = ? OR (state = ? AND lease_until <= ?))`,
		KindMention, TaskSubmitted, TaskWorking, ts(now.Add(-staleAfter)))
	if err != nil {
		return nil, nil, fmt.Errorf("stranded mentions: %w", err)
	}
	type row struct{ id, state, holder, updated string }
	var found []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.state, &r.holder, &r.updated); err != nil {
			rows.Close()
			return nil, nil, err
		}
		found = append(found, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	for _, r := range found {
		// A working record found here has gone a day without its lease being
		// renewed, so it is stale by construction.
		stale := r.state == TaskWorking || parseTS(r.updated).Before(now.Add(-staleAfter))
		if stale {
			res, err := db.conn.Exec(`UPDATE tasks SET state = ?, fail_reason = ?, result = ?, updated_at = ?
				WHERE id = ? AND state = ? AND continuations = 0`,
				TaskFailed, FailInterrupted,
				"the turn working on this was cut off by a restart and never resumed", ts(now), r.id, r.state)
			if err != nil {
				return queued, closed, fmt.Errorf("close stranded %s: %w", r.id, err)
			}
			if n, _ := res.RowsAffected(); n == 0 {
				continue
			}
			_, _ = db.conn.Exec(`UPDATE task_runs SET liveness = ?, ended_at = ? WHERE task_id = ? AND liveness = ?`,
				RunLost, ts(now), r.id, RunRunning)
			_ = db.appendEvent(r.id, "system", r.state, TaskFailed,
				"its turn was cut off and never resumed; closed — `task resume` runs it from the queue")
			closed = append(closed, r.id)
		} else {
			res, err := db.conn.Exec(`UPDATE tasks SET continuations = 1, lease_until = ?,
					checkpoint = CASE WHEN checkpoint = '' THEN ? ELSE checkpoint END, updated_at = ?
				WHERE id = ? AND state = ? AND continuations = 0`,
				ts(now), interruptedTurnNote, ts(now), r.id, TaskSubmitted)
			if err != nil {
				return queued, closed, fmt.Errorf("queue stranded %s: %w", r.id, err)
			}
			if n, _ := res.RowsAffected(); n == 0 {
				continue
			}
			_ = db.appendEvent(r.id, "system", TaskSubmitted, TaskSubmitted,
				"its turn was cut off by a restart; handed to the task queue")
			queued = append(queued, r.id)
		}
		if r.holder != "" {
			db.settleMention(r.id, r.holder)
		}
	}
	return queued, closed, nil
}
