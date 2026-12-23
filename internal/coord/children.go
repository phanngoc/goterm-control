package coord

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Parent/child tasks (design §5.2). A parent does not manage its children: it
// creates them, parks itself with `task block --on children`, and is called
// back — with every child's result in its prompt — once the last child reaches
// a terminal state. Any agent may run the parent's next run; soft affinity
// (assigned_to = the last holder) just makes `--resume` likely.

// MaxOpenChildren caps how many unfinished children one parent may have at a
// time. OpenClaw's maxChildrenPerAgent, for the same reason: a parent that
// fans out without bound is a loop with extra steps.
const MaxOpenChildren = 8

// DefaultMaxTasksPerContext caps a whole task tree, which MaxOpenChildren and
// MaxDepth together do not: eight open children five levels deep is 32768 tasks
// on paper, and handing a child to another agent made that easier to reach, not
// harder. The two existing caps are local — how wide one parent may fan out,
// how deep the tree may go — and neither can see the size of what they are
// building between them.
//
// It counts finished tasks too. The cap is about how big one piece of work was
// allowed to become, and a tree that produced fifty tasks has answered that
// whether or not they are still open.
const DefaultMaxTasksPerContext = 50

// MaxTasksPerContext is the cap in force, from config or the default.
func (db *DB) MaxTasksPerContext() int {
	if db.maxTasksPerContext <= 0 {
		return DefaultMaxTasksPerContext
	}
	return db.maxTasksPerContext
}

// SetMaxTasksPerContext overrides the cap. Config calls it at startup.
func (db *DB) SetMaxTasksPerContext(n int) { db.maxTasksPerContext = n }

// TasksInContext counts every task in one tree, finished ones included.
func (db *DB) TasksInContext(contextID string) (int, error) {
	var n int
	if err := db.conn.QueryRow(
		`SELECT count(*) FROM tasks WHERE context_id = ?`, contextID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count tasks in %s: %w", contextID, err)
	}
	return n, nil
}

// ChildrenDoneEvent is the task_events note that marks a parent waking.
const ChildrenDoneEvent = "children-done"

// MinSubTaskBody is how much description a child must carry.
//
// Paperclip's rule for splitting work: "a child must be checkout-able by the
// owner from its title and description alone — reviewers should not have to
// re-read the parent plan to understand a child." That matters more here than
// it does there, because any agent may claim a child, on a different harness,
// with none of the parent's conversation. A title and "làm tiếp phần 2" is a
// task only its author can run.
//
// The bar is deliberately low. It rejects the reflex one-liner without
// turning a legitimate small child into a writing exercise.
const MinSubTaskBody = 40

// CreateSubTask creates a child of parentID. The child inherits the parent's
// context and sits one level deeper (MaxDepth applies, and now bites: the
// prompt tells the agent its depth). Only an open parent may have children —
// a finished task spawning work would be a task nobody is waiting on.
//
// n.Inputs are artifact ids the parent is handing down; they are linked to the
// child with role=input, so the child reads them by id instead of being told a
// path in prose.
func (db *DB) CreateSubTask(parentID, byAgent string, n NewTask) (*Task, error) {
	parent, err := db.GetTask(parentID)
	if err != nil {
		return nil, err
	}
	switch parent.State {
	// A backlog parent too: an epic or story is split before it is started —
	// `task start` asks for a child.
	case TaskWorking, TaskBlocked, TaskSubmitted, TaskBacklog:
	default:
		return nil, fmt.Errorf("coord: task %s is %s — a finished task cannot have children", parentID, parent.State)
	}
	open, err := db.openChildren(parentID)
	if err != nil {
		return nil, err
	}
	if open >= MaxOpenChildren {
		return nil, fmt.Errorf("coord: task %s already has %d unfinished children (max %d) — wait for some to finish", parentID, open, MaxOpenChildren)
	}
	// The tree-wide cap. The error says the number because the agent reading it
	// is the one who has to decide what to drop or merge — "too many tasks" it
	// cannot act on, "47 of 50" it can.
	inContext, err := db.TasksInContext(parent.ContextID)
	if err != nil {
		return nil, err
	}
	if cap := db.MaxTasksPerContext(); inContext >= cap {
		return nil, fmt.Errorf("coord: context %s already holds %d tasks (max %d) — "+
			"this piece of work has grown past what one tree should carry: finish or merge "+
			"some of it, or start a separate task rather than another child", parent.ContextID, inContext, cap)
	}
	// The tree's run budget. The caps above bound the SHAPE of a tree — how
	// wide, how deep, how many rows. None of them bound what it costs, and a
	// goal that keeps splitting with every split legal is exactly the thing
	// they cannot see. Refused here rather than silently: the agent reading
	// this is the one deciding whether to split again.
	if spent, runs, err := db.GoalBudgetSpent(parent.ContextID); err != nil {
		return nil, err
	} else if spent {
		return nil, fmt.Errorf("coord: this goal has already cost %d runs (max %d) — "+
			"it has spent its budget, so finish with what you have or block on a person "+
			"rather than splitting again", runs, goalLimitOf(db, parent.ContextID))
	}
	if utf8.RuneCountInString(strings.TrimSpace(n.Body)) < MinSubTaskBody {
		return nil, fmt.Errorf("coord: a child needs a brief of its own (at least %d characters). "+
			"Whoever claims it may be a different agent on a different harness with none of your "+
			"conversation: say what to do, where, and what done looks like", MinSubTaskBody)
	}
	n.ParentID = parentID
	n.ContextID = parent.ContextID
	// A child belongs to the same project as its parent. It is the same piece
	// of work, split up; landing half of it on a different board would be a
	// filing error nobody would think to look for.
	n.ChannelID = parent.ChannelID
	n.Depth = parent.Depth + 1
	n.Kind = KindSub
	if n.CreatedBy == "" {
		n.CreatedBy = byAgent
	}
	child, err := db.CreateTask(n)
	if err != nil {
		return nil, err
	}
	for _, id := range n.Inputs {
		if err := db.LinkArtifact(id, child.ID, RoleInput); err != nil {
			return nil, fmt.Errorf("hand %s down to %s: %w", id, child.ID, err)
		}
	}
	_ = db.appendEvent(parentID, byAgent, parent.State, parent.State, "child created: "+child.ID+" "+truncateNote(child.Title))
	db.parkOnChildren(parent, byAgent, child.ID)
	return child, nil
}

// parkOnChildren moves an epic or story that nobody holds onto its children
// the moment it has one. Epics and stories do not do the work themselves:
// they wait for their pieces and are woken when the last one finishes. Left
// in the queue, the first agent to claim one spent a whole run typing
// `task block --on children` — the only thing it could do.
//
// Only when nobody holds it: submitted or backlog. A working parent's holder
// blocks it themselves, and doing it under them would fail their fenced
// writes; a blocked one is already waiting. A task, or work with no level,
// is left alone — it may well do work of its own alongside its children.
//
// Called after the child exists, never before: a parent blocked on no
// children is one the next WakeParents sweep wakes straight back up. Best
// effort, because the child is already made — an error here must not read as
// "the child was not created" and be retried into a duplicate. The UPDATE is
// guarded on the state read, so a claim that won the race keeps the task and
// its holder blocks it the old way.
func (db *DB) parkOnChildren(parent *Task, byAgent, childID string) {
	if parent.Level != LevelEpic && parent.Level != LevelStory {
		return
	}
	if parent.State != TaskSubmitted && parent.State != TaskBacklog {
		return
	}
	now := ts(time.Now())
	res, err := db.conn.Exec(`UPDATE tasks SET state = ?, blocked_on = ?, lease_until = ?, updated_at = ?
		WHERE id = ? AND state = ?`,
		TaskBlocked, BlockedOnChildren, now, now, parent.ID, parent.State)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	_ = db.appendEvent(parent.ID, byAgent, parent.State, TaskBlocked,
		"blocked on children: "+article(parent.Level)+" "+parent.Level+" waits for its children (first: "+childID+"); the last one to finish wakes it")
}

// article is "an" before epic, "a" before story.
func article(word string) string {
	if word != "" && strings.ContainsRune("aeiou", rune(word[0])) {
		return "an"
	}
	return "a"
}

// Children lists a task's children, oldest first.
func (db *DB) Children(parentID string) ([]Task, error) {
	rows, err := db.conn.Query(`SELECT `+taskCols+` FROM tasks WHERE parent_id = ? ORDER BY created_at`, parentID)
	if err != nil {
		return nil, fmt.Errorf("children of %s: %w", parentID, err)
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

// OpenChildrenError is a parent refused `task done` while children of it are
// still open. Their results are only ever read by the parent — a sub-task is
// never reported on its own (PendingReports takes root tasks) — so a parent
// that finishes first leaves that work running for nobody.
//
// Open lists the children that hold it (ChildWait.Holding). A child wedged
// behind a dependency that will not complete is not among them — see
// ChildWait. Wait says which of them move by themselves, which only says
// what the ways out are.
type OpenChildrenError struct {
	TaskID string
	Open   []Task
	Wait   ChildWait
}

func (e *OpenChildrenError) Error() string {
	var items []string
	for i, c := range e.Open {
		if i == 5 {
			items = append(items, fmt.Sprintf("… và %d con nữa", len(e.Open)-i))
			break
		}
		items = append(items, fmt.Sprintf("%s [%s] %s", c.ID, c.State, truncateRunes(c.Title, 60)))
	}
	// Only the ways out that lead somewhere. Waiting on children that all
	// wait for the backlog waits for nothing: no sweep starts a backlog
	// ticket.
	var ways []string
	if len(e.Wait.Moving) > 0 {
		ways = append(ways, fmt.Sprintf("chờ chúng (bomclaw task block --id %s --on children)", e.TaskID))
	}
	if len(e.Wait.Backlog)+len(e.Wait.Parked) > 0 {
		ways = append(ways, "start ticket đang ở backlog (bomclaw task start --id <ticket>)")
	}
	ways = append(ways, "đóng con không cần nữa (bomclaw task close --id <con> --reason …)")
	return fmt.Sprintf("coord: %s còn %d con chưa xong: %s — %s",
		e.TaskID, len(e.Open), strings.Join(items, "; "), strings.Join(ways, ", hoặc "))
}

// ChildWait sorts a parent's open children by what they leave the parent to
// do. One definition, read by everything that asks "is this parent waiting on
// something?" — `task done` (FinishTask), a run that ends on a reply
// (FinishRun) and the sweep that wakes a parent (WakeParents) — because three
// answers to that question are how a parent loops or stalls: done refused for
// a child the sweep counts as finished, or a wait no sweep will ever end.
type ChildWait struct {
	// Moving will reach an end by themselves: queued, running, or waiting on
	// their own children (that move) or on a person who is asked.
	Moving []Task
	// Backlog is parked until someone starts it. It holds the parent — the
	// work is not done — but no sweep moves it, so waiting on it alone waits
	// for nothing unless a person knows.
	Backlog []Task
	// Parked is not in the backlog itself but waits on it: queued --after a
	// ticket that is (gatedCTE), or waiting on children of its own that are
	// all backlog or parked. It holds the parent the way Backlog does.
	Parked []Task
	// Wedged is queued behind a dependency that failed, was closed or is gone
	// (wedgedCTE). It will never run, so it does not hold the parent:
	// WakeParents counts it as finished, and a parent that then finishes
	// closes it rather than leave it queued for a result nobody reads.
	Wedged []Task
}

// Holding is every child that keeps the parent from being done.
func (w ChildWait) Holding() []Task {
	out := make([]Task, 0, len(w.Moving)+len(w.Backlog)+len(w.Parked))
	out = append(out, w.Moving...)
	out = append(out, w.Backlog...)
	return append(out, w.Parked...)
}

// Stuck is true when children hold the parent and none of them moves: only a
// person starting (or closing) a backlog ticket ends the wait.
func (w ChildWait) Stuck() bool {
	return len(w.Moving) == 0 && len(w.Backlog)+len(w.Parked) > 0
}

// BacklogQuestionPrefix opens the question FinishRun asks a person when all
// that holds a task waits on the backlog. Starting or closing one of those
// tickets on the board is an answer too (releaseBacklogWaits), and this is
// how that question is told from any other.
const BacklogQuestionPrefix = "Chờ ticket backlog:"

// backlogQuestion is what a person is asked when all that holds taskID waits
// on the backlog (w.Stuck): which tickets, and that starting them on the
// board is answer enough.
func backlogQuestion(taskID string, w ChildWait) string {
	stuck := append(append([]Task{}, w.Backlog...), w.Parked...)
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
	return fmt.Sprintf("%s còn %d con không tự chạy được: %s. Start ticket ở backlog thì %s tự chạy tiếp "+
		"khi chúng xong; đóng chúng thì nó xong được. Hay trả lời ở đây.",
		BacklogQuestionPrefix, len(stuck), strings.Join(ids, ", "), taskID)
}

// releaseBacklogWaits runs when a ticket leaves the backlog or is closed.
// Every ancestor of it that was asked about its backlog (BacklogQuestionPrefix)
// and is no longer stuck goes back to waiting on its children, question
// cleared: WakeParents ends that wait like any other, rather than the task
// waiting for a reply to a question the board has already answered. Best
// effort — the start or close itself has happened.
func (db *DB) releaseBacklogWaits(taskID, byAgent string) {
	id := taskID
	for depth := 0; depth <= MaxDepth; depth++ {
		var parent string
		if err := db.conn.QueryRow(`SELECT parent_id FROM tasks WHERE id = ?`, id).Scan(&parent); err != nil || parent == "" {
			return
		}
		id = parent
		p, err := db.GetTask(parent)
		if err != nil {
			return
		}
		if p.State != TaskBlocked || p.BlockedOn != BlockedOnHuman || !strings.HasPrefix(p.Question, BacklogQuestionPrefix) {
			continue
		}
		w, err := db.WaitOnChildren(parent)
		if err != nil || w.Stuck() {
			continue
		}
		res, err := db.conn.Exec(`UPDATE tasks SET blocked_on = ?, question = '', reminded_at = '', updated_at = ?
			WHERE id = ? AND state = ? AND blocked_on = ? AND question = ?`,
			BlockedOnChildren, ts(time.Now()), parent, TaskBlocked, BlockedOnHuman, p.Question)
		if err != nil {
			return
		}
		if n, _ := res.RowsAffected(); n > 0 {
			_ = db.appendEvent(parent, byAgent, TaskBlocked, TaskBlocked,
				"blocked on children: "+taskID+" moved the backlog it was asked about; it waits for its children again")
		}
	}
}

// gatedCTE names every queued ticket that waits — directly or along a chain
// of --after — on a ticket in the backlog. Unlike wedgedCTE it will run, but
// only once a person starts that ticket; nothing else moves it.
const gatedCTE = `WITH RECURSIVE gated(id) AS (
		SELECT d.task_id FROM task_deps d
		  JOIN tasks t ON t.id = d.task_id AND t.state = '` + TaskSubmitted + `'
		  JOIN tasks n ON n.id = d.needs_id AND n.state = '` + TaskBacklog + `'
		UNION
		SELECT d.task_id FROM gated g
		  JOIN task_deps d ON d.needs_id = g.id
		  JOIN tasks t ON t.id = d.task_id AND t.state = '` + TaskSubmitted + `'
	) `

// queryer is a connection or a transaction.
type queryer interface {
	Query(string, ...any) (*sql.Rows, error)
}

// OpenChildren lists a task's children that have not finished, oldest first.
func (db *DB) OpenChildren(parentID string) ([]Task, error) {
	return db.openChildrenQ(db.conn, parentID)
}

// WaitOnChildren is ChildWait for parentID.
func (db *DB) WaitOnChildren(parentID string) (ChildWait, error) {
	return db.childWaitQ(db.conn, parentID)
}

// childWaitQ is WaitOnChildren on a connection or a transaction.
func (db *DB) childWaitQ(q queryer, parentID string) (ChildWait, error) {
	return db.childWaitDepth(q, parentID, 0)
}

// childIDs is which of parentID's children the recursive CTE cte names in
// its table name (wedgedCTE → "wedged", gatedCTE → "gated").
func childIDs(q queryer, cte, name, parentID string) (map[string]bool, error) {
	rows, err := q.Query(cte+`SELECT x.id FROM tasks x WHERE x.parent_id = ? AND x.id IN (SELECT id FROM `+name+`)`, parentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids[id] = true
	}
	return ids, rows.Err()
}

func (db *DB) childWaitDepth(q queryer, parentID string, depth int) (ChildWait, error) {
	var w ChildWait
	open, err := db.openChildrenQ(q, parentID)
	if err != nil || len(open) == 0 {
		return w, err
	}
	wedged, err := childIDs(q, wedgedCTE, "wedged", parentID)
	if err != nil {
		return w, fmt.Errorf("wedged children of %s: %w", parentID, err)
	}
	gated, err := childIDs(q, gatedCTE, "gated", parentID)
	if err != nil {
		return w, fmt.Errorf("gated children of %s: %w", parentID, err)
	}
	for _, c := range open {
		switch {
		case wedged[c.ID]:
			w.Wedged = append(w.Wedged, c)
		case c.State == TaskBacklog:
			w.Backlog = append(w.Backlog, c)
		case gated[c.ID]:
			w.Parked = append(w.Parked, c)
		case c.State == TaskBlocked && c.BlockedOn == BlockedOnChildren && depth < MaxDepth:
			// A story waiting on children that themselves only wait for the
			// backlog moves no more than they do.
			sub, err := db.childWaitDepth(q, c.ID, depth+1)
			if err != nil {
				return w, err
			}
			if sub.Stuck() {
				w.Parked = append(w.Parked, c)
			} else {
				w.Moving = append(w.Moving, c)
			}
		default:
			w.Moving = append(w.Moving, c)
		}
	}
	return w, nil
}

// openChildrenQ is OpenChildren on a connection or a transaction.
func (db *DB) openChildrenQ(q queryer, parentID string) ([]Task, error) {
	rows, err := q.Query(`SELECT `+taskCols+` FROM tasks WHERE parent_id = ? AND state NOT IN (?, ?, ?, ?)
		ORDER BY created_at`, parentID, TaskCompleted, TaskFailed, TaskCanceled, TaskRejected)
	if err != nil {
		return nil, fmt.Errorf("open children of %s: %w", parentID, err)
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

// closeWedgedChildren closes the children a finishing parent leaves wedged,
// inside the transaction that finishes it. They were waiting on a dependency
// that will not complete, for a parent that no longer reads them; left queued,
// resuming that dependency later would run them for nobody. Guarded on
// submitted, the only state wedgedCTE names.
func closeWedgedChildren(tx *sql.Tx, parentID, byAgent string, wedged []Task, now string) error {
	note := "closed: parent " + parentID + " finished while this waited on a dependency that will not complete"
	for _, c := range wedged {
		res, err := tx.Exec(`UPDATE tasks SET state = ?, blocked_on = '', question = '',
				result = CASE WHEN result = '' THEN ? ELSE result || char(10) || ? END, updated_at = ?
			WHERE id = ? AND state = ?`,
			TaskCanceled, note, note, now, c.ID, TaskSubmitted)
		if err != nil {
			return fmt.Errorf("close wedged child %s: %w", c.ID, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO task_events (task_id, agent_id, from_state, to_state, note, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`, c.ID, byAgent, TaskSubmitted, TaskCanceled, note, now); err != nil {
			return fmt.Errorf("close wedged child %s: event: %w", c.ID, err)
		}
	}
	return nil
}

func (db *DB) openChildren(parentID string) (int, error) {
	var n int
	err := db.conn.QueryRow(`SELECT count(*) FROM tasks WHERE parent_id = ? AND state NOT IN (?, ?, ?, ?)`,
		parentID, TaskCompleted, TaskFailed, TaskCanceled, TaskRejected).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("open children of %s: %w", parentID, err)
	}
	return n, nil
}

// WokenParent is a parent WakeParents put back in the queue, with the agent
// its doorbell should ring.
type WokenParent struct {
	TaskID     string
	AssignedTo string // "" = anyone
}

// WakeParents returns every parent that is blocked on its children and whose
// children have all reached a terminal state to the queue, with the children's
// results appended to its checkpoint so the next run can gather them.
//
// A child queued behind a dependency that will never complete (wedgedCTE) —
// B --after its sibling A, and A failed — counts as done for this wave. It
// would otherwise hold the parent forever, since B does not run by itself;
// the summary says what B waits for, so the parent decides: resume A, drop
// the dependency, or close B.
//
// It is a sweep rather than a hook inside each child's finish, because children
// end by many paths — FinishRun, CancelTask, ReapExhausted, a person on the
// dashboard — and one query that asks "is anything still open?" covers them
// all. Every gateway runs it; the unblock is guarded on state = blocked, so two
// sweeps seeing the same parent wake it once. The parent is pinned to whoever
// held it last (soft affinity, §5.4) so that agent's --resume finds the
// conversation that created the children.
func (db *DB) WakeParents(now time.Time) (woken []WokenParent, stalled []Task, err error) {
	rows, err := db.conn.Query(wedgedCTE+`SELECT `+taskCols+` FROM tasks p
		WHERE p.state = ? AND p.blocked_on = ?
		  AND NOT EXISTS (SELECT 1 FROM tasks c WHERE c.parent_id = p.id AND c.state NOT IN (?, ?, ?, ?)
		                  AND c.id NOT IN (SELECT id FROM wedged))`,
		TaskBlocked, BlockedOnChildren, TaskCompleted, TaskFailed, TaskCanceled, TaskRejected)
	if err != nil {
		return nil, nil, fmt.Errorf("wake parents: %w", err)
	}
	var parents []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, nil, err
		}
		parents = append(parents, *t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	for _, p := range parents {
		children, err := db.Children(p.ID)
		if err != nil {
			return woken, stalled, err
		}
		checkpoint := strings.TrimSpace(p.Checkpoint)
		if checkpoint != "" {
			checkpoint += "\n\n"
		}
		checkpoint += db.childrenSummary(children)
		// And what is still open in the tree. Without it the parent sees only
		// the wave it just gathered and has to guess whether that was all of
		// it — which is how a goal ends one wave early.
		if left, err := db.ContextProgress(p.ContextID); err == nil {
			checkpoint += "\n\n" + remainingLine(left, p.ID)
		}

		// Did this wave produce anything? A wave where not one child reached
		// `completed` moved nothing forward, whatever it cost. Two of those in
		// a row is a goal circling rather than closing, and it stops to ask
		// instead of splitting a third time.
		//
		// Measured on completions rather than on "did the frontier shrink":
		// the frontier is empty at every wake by definition — that is what
		// being woken means — so it can tell you nothing here.
		fruitless := p.FruitlessWaves
		if completedChildren(children) > 0 {
			fruitless = 0
		} else {
			fruitless++
		}
		if fruitless >= MaxFruitlessWaves {
			checkpoint += fmt.Sprintf("\n\nStopped: %d waves in a row finished without a single "+
				"child completing. Something here is not working — say what you have, or ask for "+
				"what you need, rather than splitting again.", fruitless)
			res, err := db.conn.Exec(`UPDATE tasks SET state = ?, blocked_on = ?, checkpoint = ?,
					fruitless_waves = ?, lease_until = ?, updated_at = ?
				WHERE id = ? AND state = ? AND blocked_on = ?`,
				TaskBlocked, BlockedOnHuman, checkpoint, fruitless, ts(now), ts(now),
				p.ID, TaskBlocked, BlockedOnChildren)
			if err != nil {
				return woken, stalled, fmt.Errorf("stall parent %s: %w", p.ID, err)
			}
			if n, _ := res.RowsAffected(); n == 0 {
				continue
			}
			_ = db.appendEvent(p.ID, "system", TaskBlocked, TaskBlocked,
				fmt.Sprintf("%d waves produced nothing; waiting on a person", fruitless))
			// Returned, not just logged: a goal that has stopped and told
			// nobody is a goal that waits until somebody happens to look at a
			// board. The guarded UPDATE above is what makes this fire once.
			p.Checkpoint = checkpoint
			stalled = append(stalled, p)
			continue
		}
		// Pin to the last holder so its --resume picks the conversation up;
		// RelaxDeadAssignments lifts the pin if that agent is gone.
		assigned := p.AssignedTo
		if p.ClaimedBy != "" {
			assigned = p.ClaimedBy
		}
		res, err := db.conn.Exec(`UPDATE tasks SET state = ?, blocked_on = '', checkpoint = ?, assigned_to = ?,
				fruitless_waves = ?, lease_until = ?, updated_at = ?
			WHERE id = ? AND state = ? AND blocked_on = ?`,
			TaskSubmitted, checkpoint, assigned, fruitless, ts(now), ts(now), p.ID, TaskBlocked, BlockedOnChildren)
		if err != nil {
			return woken, stalled, fmt.Errorf("wake parent %s: %w", p.ID, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue // another sweep got there first
		}
		note := fmt.Sprintf("%s: %d child task(s) finished", ChildrenDoneEvent, len(children))
		if n := queuedChildren(children); n > 0 {
			note = fmt.Sprintf("%s: %d child task(s) finished, %d waiting on one that will not complete",
				ChildrenDoneEvent, len(children)-n, n)
		}
		_ = db.appendEvent(p.ID, "system", TaskBlocked, TaskSubmitted, note)
		woken = append(woken, WokenParent{TaskID: p.ID, AssignedTo: assigned})
	}
	asked, err := db.askStuckParents(now)
	return woken, append(stalled, asked...), err
}

// askStuckParents finds the parents a wait on their children has left
// waiting on the backlog alone: they waited on children that moved, those
// finished, and what is left only waits for someone to start a ticket. No
// sweep would wake them and nobody was asked. They are asked now — once, the
// guarded UPDATE sees to that — as a reply in that state is (FinishRun), and
// returned with the stalled so the person hears of it.
//
// Only after a child finished since the parent began to wait (updated_at): an
// epic or story parked on the backlog it was just given (parkOnChildren) is a
// tree being built, and asking then would interrupt whoever is building it.
func (db *DB) askStuckParents(now time.Time) ([]Task, error) {
	rows, err := db.conn.Query(`SELECT `+taskCols+` FROM tasks p
		WHERE p.state = ? AND p.blocked_on = ?
		  AND EXISTS (SELECT 1 FROM tasks c WHERE c.parent_id = p.id AND c.state IN (?, ?, ?, ?)
		              AND c.updated_at > p.updated_at
		              AND NOT (c.state = '`+TaskCanceled+`' AND c.canceled_from = '`+TaskBacklog+`'))
		  AND EXISTS (SELECT 1 FROM tasks c WHERE c.parent_id = p.id AND c.state NOT IN (?, ?, ?, ?))
		ORDER BY p.depth DESC`,
		TaskBlocked, BlockedOnChildren, TaskCompleted, TaskFailed, TaskCanceled, TaskRejected,
		TaskCompleted, TaskFailed, TaskCanceled, TaskRejected)
	if err != nil {
		return nil, fmt.Errorf("stuck parents: %w", err)
	}
	var parents []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		parents = append(parents, *t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var asked []Task
	for _, p := range parents {
		w, err := db.WaitOnChildren(p.ID)
		if err != nil {
			return asked, err
		}
		if !w.Stuck() {
			continue
		}
		q := backlogQuestion(p.ID, w)
		checkpoint := appendNote(p.Checkpoint, fmt.Sprintf("The children that were moving have finished; the "+
			"%d left wait on the backlog, which nothing starts by itself, so a person is asked.",
			len(w.Backlog)+len(w.Parked)))
		res, err := db.conn.Exec(`UPDATE tasks SET blocked_on = ?, question = ?, reminded_at = '', checkpoint = ?, updated_at = ?
			WHERE id = ? AND state = ? AND blocked_on = ?`,
			BlockedOnHuman, q, checkpoint, ts(now), p.ID, TaskBlocked, BlockedOnChildren)
		if err != nil {
			return asked, fmt.Errorf("ask about %s's backlog: %w", p.ID, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue // another sweep asked first
		}
		_ = db.appendEvent(p.ID, "system", TaskBlocked, TaskBlocked,
			"blocked on human: what is left of its children waits on the backlog")
		p.BlockedOn, p.Question, p.Checkpoint, p.UpdatedAt = BlockedOnHuman, q, checkpoint, now
		asked = append(asked, p)
	}
	return asked, nil
}

// remainingLine says what is left in the tree, for the parent that has just
// been woken. It excludes the parent itself: it is being woken precisely
// because it is open, and counting itself as outstanding work would read as
// "one thing left" forever.
func remainingLine(p *ContextProgress, parentID string) string {
	var open []string
	for _, o := range p.Open {
		if o.ID == parentID {
			continue
		}
		open = append(open, fmt.Sprintf("  %s [%s] %s", o.ID, o.State, o.Title))
	}
	if len(open) == 0 {
		return fmt.Sprintf("Still open in this goal: nothing. %d tasks have run, costing %d runs. "+
			"Everything split off so far is finished — decide against the criteria whether the goal "+
			"is met, and either finish it or split what is missing.", p.Total, p.Runs)
	}
	return fmt.Sprintf("Still open in this goal (%d of %d tasks, %d runs so far):\n%s",
		len(open), p.Total, p.Runs, strings.Join(open, "\n"))
}

// MaxFruitlessWaves is how many consecutive waves may finish without a single
// child completing before the goal stops and asks a person. Two: one is an
// ordinary bad round, two in a row is a pattern.
const MaxFruitlessWaves = 2

// queuedChildren counts the children still in the queue at a wake — which,
// at a wake, are only the wedged ones (see WakeParents).
func queuedChildren(children []Task) int {
	n := 0
	for _, c := range children {
		if c.State == TaskSubmitted {
			n++
		}
	}
	return n
}

// completedChildren counts the children that actually finished their work, as
// opposed to failing, being cancelled or being rejected.
func completedChildren(children []Task) int {
	n := 0
	for _, c := range children {
		if c.State == TaskCompleted {
			n++
		}
	}
	return n
}

// ChildResultRunes caps the result text quoted per child. It used to be 1500
// and was still not enough, because the result was carrying things a result
// should never carry — a whole patch, a whole report. Those are artifacts now,
// so the quote can go back to being a summary line and the substance is read
// by id, in full, only when the parent actually wants it.
const ChildResultRunes = 400

// childrenSummary is what the parent reads on its next run: one entry per
// child, in creation order, with its outcome and an index of what it produced.
//
// The index is the point. Before, eight children meant eight truncated result
// blobs competing with the parent's own brief for room in the prompt; now the
// parent sees ids, kinds and sizes, and spends context only on the artifacts
// it decides to open.
func (db *DB) childrenSummary(children []Task) string {
	var b strings.Builder
	if len(children) == 0 {
		b.WriteString("Children finished: none were created — you blocked on children without any. Do the work yourself or finish the task.")
		return b.String()
	}
	fmt.Fprintf(&b, "Children finished (%d):\n", len(children))
	anyArtifact := false
	for i, c := range children {
		fmt.Fprintf(&b, "\n%d. [%s] %s (%s", i+1, c.State, c.Title, c.ID)
		if c.ClaimedBy != "" {
			fmt.Fprintf(&b, ", by %s", c.ClaimedBy)
		}
		b.WriteString(")")
		if c.FailReason != "" {
			fmt.Fprintf(&b, " — %s", c.FailReason)
		}
		b.WriteString("\n")
		if c.State == TaskSubmitted {
			b.WriteString(db.wedgedLine(c.ID))
		}
		if r := strings.TrimSpace(c.Result); r != "" {
			fmt.Fprintf(&b, "   → %s\n", strings.ReplaceAll(truncateRunes(r, ChildResultRunes), "\n", "\n     "))
		}
		if a := strings.TrimSpace(c.Acceptance); a != "" {
			fmt.Fprintf(&b, "   accepted-if: %s\n", truncateRunes(a, 200))
		}
		// A failure to read artifacts must not cost the parent its wake-up:
		// the outcome above is still worth delivering.
		arts, err := db.TaskArtifacts(c.ID)
		if err != nil {
			fmt.Fprintf(&b, "   (artifact index unavailable: %v)\n", err)
			continue
		}
		var produced []Artifact
		for _, a := range arts {
			if a.TaskID == c.ID {
				produced = append(produced, a)
			}
		}
		if len(produced) == 0 {
			continue
		}
		anyArtifact = true
		b.WriteString("   artifacts:\n")
		for _, a := range produced {
			fmt.Fprintf(&b, "     %s  %-8s %s", a.ID, a.Kind, a.Title)
			if a.Kind == ArtifactLink {
				fmt.Fprintf(&b, "  %s", a.URL)
			} else {
				fmt.Fprintf(&b, "  (%s)", HumanBytes(a.Bytes))
			}
			b.WriteString("\n")
		}
	}
	if anyArtifact {
		b.WriteString("\nRead one in full with `bomclaw artifact get <id>`; " +
			"`bomclaw task show <id>` has a child's untruncated result.")
	}
	return strings.TrimRight(b.String(), "\n")
}

// HumanBytes renders a byte count for an index a person or an agent reads.
func HumanBytes(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// wedgedLine tells the parent why a child is still queued at a wake: what it
// waits for that has not completed, and the ways out. Only wedged children
// are queued at a wake (WakeParents), so every dependency listed here either
// will not complete or waits on one that will not.
func (db *DB) wedgedLine(childID string) string {
	deps, err := db.TaskDeps(childID)
	if err != nil {
		return fmt.Sprintf("   (dependencies unavailable: %v)\n", err)
	}
	var waits []string
	for _, d := range deps {
		if d.State == TaskCompleted {
			continue
		}
		state := d.State
		if state == "" {
			state = "missing"
		}
		waits = append(waits, fmt.Sprintf("%s (%s)", d.NeedsID, state))
	}
	if len(waits) == 0 {
		return ""
	}
	return fmt.Sprintf("   ⏸ not run: waits for %s, which will not complete by itself — "+
		"resume it (bomclaw task resume), drop it (bomclaw task after --id %s --drop <id>), or close this one\n",
		strings.Join(waits, ", "), childID)
}
