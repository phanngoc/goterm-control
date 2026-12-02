package coord

import (
	"fmt"
	"strings"
	"time"
)

// Reading the criteria back at the end.
//
// A goal finishes because the agent that did the work typed `task done`. That
// is self-declared, and the survey of how these systems fail is blunt about it:
// writing acceptance criteria down and never reading them back is the most
// conspicuous unclosed loop in the field. Everything terminates on task
// exhaustion, a cap, or an orchestrator's opinion.
//
// The same survey is equally blunt about what a check is worth — only as good
// as the distance between the thing checked and the thing checking. In
// descending order: a compiler, a deterministic assertion, a DIFFERENT model
// with different context holding the criteria, and last and worthless, the same
// model asked to reconsider its own answer.
//
// Three agents on three backends is the third rung, available here for nothing.
// So a goal with criteria on it is read by a peer that did not do the work.
//
// This is not a manager. It assigns nothing, watches nobody, decides nothing
// about who does what. It answers one question and dies.
//
// And it cannot undo the goal. Terminal states are immutable here — that came
// from A2A along with the state names, and there is no path out of `completed`
// anywhere in this package. A rejection opens the NEXT task in the same
// context instead, which is A2A's own rule for the same situation. The goal
// stays finished; the tree stops being finished, which is the true statement.

const (
	// KindVerify marks a task whose only job is to read a finished goal
	// against the criteria it was given.
	KindVerify = "verify"

	// VerifyFollowedUp is written into a rejected verification's fail_reason
	// once its follow-up exists. It is the compare-and-set that stops three
	// gateways opening three follow-ups for one rejection — the same idiom as
	// MarkReported and ClaimSchedule.
	VerifyFollowedUp = "followed-up"

	// MaxReworkRounds is how many times a goal may be sent back and fixed
	// before the next step is a person's. Two: the first fix answers what the
	// reader found, the second answers a misunderstanding of the first. A
	// third round is two agents disagreeing about what the criteria mean, and
	// neither of them wrote the criteria.
	MaxReworkRounds = 2

	// reworkVerifySinceKey is the meta row holding when re-reading reworks
	// began on this database. Reworks finished before it are left alone.
	reworkVerifySinceKey = "rework_verify_since"
)

// NeedsVerification lists work that has finished and not yet been read.
//
// A goal here is a root task, completed, carrying criteria. Children are out:
// their bar belongs to their parent, which already saw it when it woke.
// Verifications are out, or the system would verify its own verifying.
//
// A rework is in. It is the follow-up a rejection opened (its parent is that
// verification), and its "done" is the one declaration with a known reason to
// doubt it: a peer just found this very work short. Leaving it unread made the
// rejection path end exactly where the check was needed most. Reworks that
// finished before this began (reworkVerifySinceKey) stay as they were —
// reading a month-old fix now would reopen work nobody is waiting for.
func (db *DB) NeedsVerification(limit int) ([]Task, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	since := db.Meta(reworkVerifySinceKey)
	if since == "" {
		since = ts(time.Now()) // unstamped: no rework is old enough to trust
	}
	rows, err := db.conn.Query(`SELECT `+taskCols+` FROM tasks g
		WHERE g.state = ?
		  AND g.acceptance <> ''
		  AND g.kind <> ?
		  AND (g.parent_id = ''
		       OR (g.updated_at >= ? AND EXISTS (
		             SELECT 1 FROM tasks p WHERE p.id = g.parent_id AND p.kind = ?)))
		  AND NOT EXISTS (SELECT 1 FROM tasks v WHERE v.parent_id = g.id AND v.kind = ?)
		ORDER BY g.updated_at
		LIMIT ?`, TaskCompleted, KindVerify, since, KindVerify, KindVerify, limit)
	if err != nil {
		return nil, fmt.Errorf("goals awaiting verification: %w", err)
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// reworkRounds counts how many times the work t belongs to has already been
// sent back: the reworks on the chain from t up to its goal, t included.
func (db *DB) reworkRounds(t *Task) (int, error) {
	rounds := 0
	// A chain is goal → verify → rework → verify → …; the bound is only a
	// guard against a parent loop that should not exist.
	for hops := 0; t.ParentID != "" && hops < 4*MaxReworkRounds+8; hops++ {
		parent, err := db.GetTask(t.ParentID)
		if err != nil {
			return 0, err
		}
		if parent.Kind == KindVerify && t.Kind != KindVerify {
			rounds++
		}
		t = parent
	}
	return rounds, nil
}

// OpenVerification creates the reading task for one goal, assigned to a peer
// that did not do the work.
//
// Returns nil when there is nobody else to ask. A goal checked by the agent
// that wrote it is the bottom rung — the same model, the same context,
// reconsidering its own answer — and the survey's word for that is theatre.
// Better to leave the goal plainly unverified than to stamp it with a check
// worth nothing.
func (db *DB) OpenVerification(goal Task, peers []Agent) (*Task, error) {
	return db.OpenVerificationAfterChecks(goal, peers, nil)
}

// OpenVerificationAfterChecks is OpenVerification for a goal whose own checks
// have been run and passed (checks.go): the reader is told what a machine has
// already settled, so it is not asked to settle it again.
func (db *DB) OpenVerificationAfterChecks(goal Task, peers []Agent, passed []CheckResult) (*Task, error) {
	checker := pickChecker(goal, peers, db.Judge())
	if checker == "" {
		return nil, nil
	}
	return db.CreateTask(NewTask{
		ContextID:  goal.ContextID,
		ChannelID:  goal.ChannelID,
		ParentID:   goal.ID,
		Kind:       KindVerify,
		CreatedBy:  "system",
		AssignedTo: checker,
		Title:      "Verify: " + goal.Title,
		Body:       verifyBody(goal, db.workFolder(goal), passed),
		// One look, not a job. A verification that needs five runs to decide
		// is a verification that has started doing the work itself.
		MaxContinuations: 2,
	})
}

// pickChecker chooses who reads the work: the fleet's judge when one is set
// and it did not do this work, otherwise anyone but whoever did it, online
// first.
//
// A fixed judge is what makes scores comparable. Each agent grading whoever
// it happened to be paired with gives three rulers; one third party reading
// everyone's work gives one. When the judge is the one who did the work, the
// rule above still wins: nobody grades themselves.
func pickChecker(goal Task, peers []Agent, judge string) string {
	did := goal.ClaimedBy
	if did == "" {
		did = goal.AssignedTo
	}
	if judge != "" && judge != did {
		for _, p := range peers {
			if p.ID == judge {
				return judge
			}
		}
	}
	var offline string
	for _, p := range peers {
		if p.ID == did || p.ID == "" {
			continue
		}
		if p.Online {
			return p.ID
		}
		if offline == "" {
			offline = p.ID
		}
	}
	return offline
}

// judgeKey is where the fleet's judge lives: in the shared database, so the
// three gateways that run the verification sweep agree on it without three
// config files having to.
const judgeKey = "judge_agent"

// Judge is the agent that grades finished goals, or "" for "any peer".
func (db *DB) Judge() string {
	var v string
	if err := db.conn.QueryRow(`SELECT value FROM meta WHERE key = ?`, judgeKey).Scan(&v); err != nil {
		return ""
	}
	return v
}

// SetJudge names the grading agent; "" goes back to any peer.
func (db *DB) SetJudge(agentID string) error {
	_, err := db.conn.Exec(`INSERT INTO meta (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, judgeKey, strings.TrimSpace(agentID))
	if err != nil {
		return fmt.Errorf("set judge: %w", err)
	}
	return nil
}

// SetScore records a verification's grade of the goal it read.
func (db *DB) SetScore(taskID string, score int) error {
	if score < 1 || score > 10 {
		return fmt.Errorf("coord: a score is 1–10, not %d", score)
	}
	res, err := db.conn.Exec(`UPDATE tasks SET score = ?, updated_at = ? WHERE id = ? AND kind = ?`,
		score, ts(time.Now()), taskID, KindVerify)
	if err != nil {
		return fmt.Errorf("score %s: %w", taskID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("coord: %s is not a verification; only a verification is scored", taskID)
	}
	return nil
}

// workFolder is where a goal's work was done, when it was done in a project:
// the folder a checker has to stand in to run anything against it.
func (db *DB) workFolder(goal Task) string {
	if goal.ChannelID == "" {
		return ""
	}
	c, err := db.GetChannel(goal.ChannelID)
	if err != nil {
		return ""
	}
	return c.Workspace
}

func verifyBody(goal Task, folder string, passed []CheckResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Another agent finished this goal and declared it done. Read the work against "+
		"the criteria below and say whether it meets them. You did not do this work and you are "+
		"not being asked to finish it.\n\n")
	fmt.Fprintf(&b, "Goal: %s (%s)\n", goal.Title, goal.ID)
	if goal.Body != "" {
		fmt.Fprintf(&b, "\nWhat was asked:\n%s\n", goal.Body)
	}
	fmt.Fprintf(&b, "\nAccepted when:\n%s\n", goal.Acceptance)
	if goal.Result != "" {
		fmt.Fprintf(&b, "\nWhat it reported:\n%s\n", truncateRunes(goal.Result, 2000))
	}
	fmt.Fprintf(&b, "\nRead what it actually produced, not only what it said about it: "+
		"`bomclaw artifact list --task %s --tree` and `bomclaw task tree --id %s`.\n", goal.ID, goal.ID)
	// A reading is the weakest check there is. Where a command can settle a
	// criterion, the command is the check: it does not share the doer's
	// model, context or optimism. The checker stands in the tree's scratch
	// folder, so it has to be told where the work is.
	if folder != "" {
		fmt.Fprintf(&b, "The work is in `%s`.\n", folder)
	}
	if len(passed) > 0 {
		b.WriteString("\nThe criteria's own checks were run by the system just now, in that folder:\n" +
			FormatChecks(passed) +
			"Take the ones that passed as settled and do not run them again. What is left is everything " +
			"no command above covers — and any check marked not run, which is yours to judge without running it.\n")
	}
	b.WriteString("\nCheck by running, wherever a command can settle it: the tests, the build, " +
		"the linter, a request to the URL that was supposed to work. Run it yourself — do not take the " +
		"report's word that it passed — and put each command and how it ended in your result, " +
		"e.g. `go test ./... → pass (41 tests)` or `curl -sI <url> → 404`. A command that fails is a " +
		"criterion not met, whatever the report says. Change nothing: you are checking the work, " +
		"not finishing it.\n\n")
	b.WriteString("Grade it 1–10 with --score, against the criteria and nothing else:\n" +
		"  10 every criterion met, with evidence you checked; nothing to fix\n" +
		"   8 met, with small things a careful reviewer would still mention\n" +
		"   6 met at the letter, thin in substance, or checked only by its own report\n" +
		"   4 one criterion short\n" +
		"   2 most of it missing, or not what was asked\n" +
		"The score is compared across agents, so judge the work, not the effort it took.\n\n" +
		"Then, in one run:\n" +
		"  meets every criterion → `bomclaw task done --id <this task> --score <1-10> --result \"Đạt: <one sentence>\n- <how you checked> …\"`\n" +
		"  falls short of any    → `bomclaw task reject --id <this task> --score <1-10> --result \"Chưa đạt: <which criterion>\n- <what is missing> …\"`\n\n" +
		ResultStyle + "\n" +
		"A rejection opens follow-up work for the agent that did the original, carrying your words, " +
		"so name the criterion and what is missing rather than describing the work in general. " +
		"Being unable to check something is a third answer: say so in a pass, do not reject for it.")
	return b.String()
}

// RejectedVerifications lists readings that came back negative and have not yet
// produced follow-up work.
func (db *DB) RejectedVerifications(limit int) ([]Task, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	rows, err := db.conn.Query(`SELECT `+taskCols+` FROM tasks
		WHERE kind = ? AND state = ? AND fail_reason = ''
		ORDER BY updated_at
		LIMIT ?`, KindVerify, TaskRejected, limit)
	if err != nil {
		return nil, fmt.Errorf("rejected verifications: %w", err)
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// FollowUpRejection opens the work a rejection asks for, once.
//
// The goal itself is not touched. It is completed, completed is terminal, and
// terminal is immutable here — so the tree gains a new open task instead, in
// the same context, which is exactly what makes ContextProgress stop reporting
// the tree as finished. The run budget applies to it like everything else in
// that context, so a fix-verify-fix cycle cannot run forever.
//
// Claimed with a compare-and-set on the verification's fail_reason before the
// task is created: three gateways run this sweep, and the loser must not open a
// second copy of the same work.
func (db *DB) FollowUpRejection(v Task, now time.Time) (*Task, error) {
	res, err := db.conn.Exec(`UPDATE tasks SET fail_reason = ?, updated_at = ?
		WHERE id = ? AND kind = ? AND state = ? AND fail_reason = ''`,
		VerifyFollowedUp, ts(now), v.ID, KindVerify, TaskRejected)
	if err != nil {
		return nil, fmt.Errorf("claim rejection %s: %w", v.ID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, nil // a peer got there first
	}

	goal, err := db.GetTask(v.ParentID)
	if err != nil {
		return nil, err
	}
	assigned := goal.ClaimedBy
	if assigned == "" {
		assigned = goal.AssignedTo
	}
	body := fmt.Sprintf("A peer read this goal against its criteria and found it short. "+
		"Its words:\n\n%s\n\nThe original goal is %s — its criteria are below, unchanged. "+
		"Fix what is missing; do not start the work over.\n\nAccepted when:\n%s",
		strings.TrimSpace(v.Result), goal.ID, goal.Acceptance)

	rounds, err := db.reworkRounds(goal)
	if err != nil {
		return nil, err
	}
	follow, err := db.CreateTask(NewTask{
		ContextID:  goal.ContextID,
		ChannelID:  goal.ChannelID,
		ParentID:   v.ID,
		CreatedBy:  "system",
		AssignedTo: assigned,
		Title:      "Rework: " + strings.TrimPrefix(goal.Title, "Rework: "),
		Body:       body,
		Acceptance: goal.Acceptance,
	})
	if err != nil || rounds < MaxReworkRounds {
		return follow, err
	}
	// Sent back MaxReworkRounds times and still short. Another lap would be
	// two agents arguing about what the criteria mean; the person who wrote
	// them decides. The follow-up is opened already waiting on that answer.
	question := fmt.Sprintf("“%s” đã sửa %d vòng mà kiểm tra vẫn chưa đạt: %s\n"+
		"Sửa tiếp theo hướng nào, chấp nhận như hiện tại, hay dừng?",
		strings.TrimPrefix(goal.Title, "Rework: "), rounds, truncateRunes(strings.Join(strings.Fields(v.Result), " "), 300))
	return db.parkOnPerson(follow.ID, body, question, now)
}

// parkOnPerson moves a task nobody has claimed yet straight to waiting on a
// person, with the one line they are asked. For work the system opens that it
// already knows an agent should not start alone.
func (db *DB) parkOnPerson(taskID, note, question string, now time.Time) (*Task, error) {
	res, err := db.conn.Exec(`UPDATE tasks SET state = ?, blocked_on = ?, checkpoint = ?, question = ?, updated_at = ?
		WHERE id = ? AND state = ? AND claimed_by = ''`,
		TaskBlocked, BlockedOnHuman, note, strings.TrimSpace(question), ts(now), taskID, TaskSubmitted)
	if err != nil {
		return nil, fmt.Errorf("park %s on a person: %w", taskID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, fmt.Errorf("coord: %s was claimed before it could be parked", taskID)
	}
	if err := db.appendEvent(taskID, "system", TaskSubmitted, TaskBlocked, "blocked on "+BlockedOnHuman+": "+truncateNote(question)); err != nil {
		return nil, err
	}
	return db.GetTask(taskID)
}

// SetAcceptance writes the bar a task is judged against, once.
//
// Criteria were meant to be written by whoever scoped the work, and for the
// first eighty-nine tasks nobody did — a field nobody is asked for is a field
// nobody fills. Asking at the entry point helped; this is the other half, for
// the goal that arrives without any: the agent about to do it writes what
// "done" means before it starts.
//
// Write-once on purpose. An agent that can rewrite the bar it is judged against
// while being judged is not being judged, and the rejection path exists exactly
// so that falling short is answered with more work rather than a lower bar.
func (db *DB) SetAcceptance(taskID, acceptance string) error {
	acceptance = strings.TrimSpace(acceptance)
	if acceptance == "" {
		return fmt.Errorf("coord: acceptance criteria are required")
	}
	res, err := db.conn.Exec(`UPDATE tasks SET acceptance = ?, updated_at = ?
		WHERE id = ? AND acceptance = ''`, acceptance, ts(time.Now()), taskID)
	if err != nil {
		return fmt.Errorf("set acceptance on %s: %w", taskID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		t, err := db.GetTask(taskID)
		if err != nil {
			return err
		}
		return fmt.Errorf("coord: %s already has criteria, and they are not yours to rewrite "+
			"while you are being judged against them:\n%s", taskID, t.Acceptance)
	}
	return nil
}
