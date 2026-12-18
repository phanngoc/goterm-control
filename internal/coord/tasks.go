package coord

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Task states, following the A2A vocabulary.
const (
	TaskSubmitted     = "submitted"
	TaskWorking       = "working"
	TaskCompleted     = "completed"
	TaskFailed        = "failed"
	TaskCanceled      = "canceled"
	TaskRejected      = "rejected"
	TaskInputRequired = "input-required" // legacy; new code uses TaskBlocked + BlockedOn
	TaskBlocked       = "blocked"        // waiting on children or a human; not claimable
	// TaskBacklog is a ticket written down but not started: nothing claims it
	// (the claim query takes submitted and working only) and no sweeper moves
	// it. `task start` (StartTask) is the only way out, besides cancel/close.
	TaskBacklog = "backlog"
)

// Task kinds: how a task came to exist.
const (
	KindManual    = "manual"    // a person or an agent queued it
	KindScheduled = "scheduled" // materialised from a schedule
	KindHeartbeat = "heartbeat"
	KindSub       = "sub" // a child of another task
)

// What a task can be blocked on.
const (
	BlockedOnChildren = "children"
	BlockedOnHuman    = "human"
)

// Fail reasons: why the system, rather than the agent, gave up.
const (
	FailExhausted              = "exhausted"               // max_attempts of runtime failures
	FailContinuationsExhausted = "continuations-exhausted" // ran max_continuations times without finishing
	FailEmptyExhausted         = "empty-exhausted"         // kept returning nothing
	FailInterrupted            = "interrupted"             // a room turn cut off by a restart and never resumed
)

// DefaultMaxContinuations bounds how many "not done yet" runs a task may take.
// At the default 15-minute run cap this is roughly five hours of actual work.
const DefaultMaxContinuations = 20

// maxEmptyRuns is how many empty replies a task tolerates before it is failed:
// an agent that returns nothing twice is not going to return something.
const maxEmptyRuns = 2

// DefaultLease is how long a claim holds a task before other agents may take
// it. An agent that dies mid-task simply stops renewing and the work returns.
const DefaultLease = 10 * time.Minute

// TaskSessionID is the CLI conversation a task runs in, the same across every
// run — which is what lets run 2 remember run 1.
//
// Here rather than in the runner because two packages need it now: the runner
// to open it, and the gateway to offer a link to it. A shape spelled out in
// two places drifts the first time one of them changes.
func TaskSessionID(taskID string) string { return "task_" + taskID }

// MaxDepth caps how deep a chain of agent-created tasks may go. Two agents
// that can hand each other work will ping-pong forever without this.
const MaxDepth = 5

// ErrNoTask means nothing was claimable, not that anything went wrong.
var ErrNoTask = errors.New("coord: no claimable task")

// ErrLostLease means the task was reassigned while this agent was working on
// it; the agent must discard its result rather than overwrite the new owner's.
var ErrLostLease = errors.New("coord: lease lost, result discarded")

// Task is one unit of work, optionally handed from one agent to another.
type Task struct {
	ID          string    `json:"id"`
	ContextID   string    `json:"context_id"`
	CreatedBy   string    `json:"created_by"`
	AssignedTo  string    `json:"assigned_to,omitempty"`
	ClaimedBy   string    `json:"claimed_by,omitempty"`
	State       string    `json:"state"`
	Priority    int       `json:"priority"`
	Title       string    `json:"title"`
	Body        string    `json:"body,omitempty"`
	Result      string    `json:"result,omitempty"`
	TraceID     string    `json:"trace_id,omitempty"`
	LeaseUntil  time.Time `json:"lease_until"`
	Attempts    int       `json:"attempts"`
	MaxAttempts int       `json:"max_attempts"`
	Depth       int       `json:"depth"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`

	// A task is many runs; these survive between them.
	ParentID         string `json:"parent_id,omitempty"`
	Kind             string `json:"kind"`
	ScheduleID       string `json:"schedule_id,omitempty"`
	Checkpoint       string `json:"checkpoint,omitempty"`  // latest progress note, fed to the next run
	SessionRef       string `json:"session_ref,omitempty"` // JSON SessionRef; the CLI session to --resume
	Continuations    int    `json:"continuations"`
	MaxContinuations int    `json:"max_continuations"`
	BlockedOn        string `json:"blocked_on,omitempty"`
	FailReason       string `json:"fail_reason,omitempty"`

	// v5: set once this task's outcome has been delivered to whoever asked for
	// it. Empty on a terminal task means a report is still owed.
	ReportedAt string `json:"reported_at,omitempty"`
	// FruitlessWaves is how many consecutive fan-outs finished without a
	// single child completing. Any wave that produces one resets it.
	FruitlessWaves int `json:"fruitless_waves,omitempty"`
	// v13: what a task blocked on a person is asking them — one question,
	// shown to them as written. Empty unless blocked on human; cleared when the
	// task is unblocked. AttentionQuestion is how callers read it.
	Question string `json:"question,omitempty"`

	// v6: the bar this task is judged against, written by whoever scoped it.
	// Paperclip's rule — a piece of work a reviewer could call "half done" was
	// never scoped — so the bar travels with the work instead of staying in
	// the head of the agent that split it up.
	Acceptance string `json:"acceptance,omitempty"`

	// v8: the project this work belongs to. A board that shows every task on
	// the machine is a board nobody can read once there is more than one
	// project. Empty for work that belongs to no project.
	ChannelID string `json:"channel_id,omitempty"`

	// v39: the ticket's size in the workflow — epic, story or task — or ""
	// for work that is not a ticket. It decides what `task start` asks for;
	// claiming and finishing ignore it. See ticket.go.
	Level string `json:"level,omitempty"`
	// CanceledBy is the person who cancelled the task — "" when an agent or
	// the system did. CanceledWith is the task whose cancel took this one
	// down with it; "" for the one that was cancelled itself. See
	// RestartTask.
	CanceledBy   string `json:"canceled_by,omitempty"`
	CanceledWith string `json:"canceled_with,omitempty"`
	// CanceledFrom is the state the cancel took it out of, so a restart puts
	// a backlog ticket back in the backlog rather than into the queue.
	CanceledFrom string `json:"canceled_from,omitempty"`

	// v45: where the ticket stands in the workflow beyond its state — today
	// only StageReview, "a PR is waiting for review" — and the PR. Stage is
	// cleared when the task completes; PRURL stays, as the record of what
	// delivered it. See review.go.
	Stage string `json:"stage,omitempty"`
	PRURL string `json:"pr_url,omitempty"`
}

// SessionRef names the CLI session a task's work lives in. Both CLIs keep the
// session inside the account's config directory, so a continuation can only
// --resume it from the same agent and account — which is why all three are
// recorded, and why a task with a SessionRef is soft-pinned to its agent.
type SessionRef struct {
	Provider  string `json:"provider"`
	SessionID string `json:"session_id"`
	Account   string `json:"account,omitempty"`
}

// ParseSessionRef decodes tasks.session_ref; empty or malformed yields a zero ref.
func ParseSessionRef(raw string) SessionRef {
	var r SessionRef
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &r)
	}
	return r
}

// String encodes the ref for storage. An account-only ref keeps the credential
// pin when a missing conversation must be replaced on the next attempt.
func (r SessionRef) String() string {
	if r.SessionID == "" && r.Account == "" {
		return ""
	}
	b, _ := json.Marshal(r)
	return string(b)
}

// taskCols is every column of tasks in scanTask order. One list, so a column
// added in a migration cannot be read by one query and forgotten by another.
const taskCols = `id, context_id, created_by, assigned_to, claimed_by, state,
	priority, title, body, result, trace_id, lease_until, attempts,
	max_attempts, depth, created_at, updated_at,
	parent_id, kind, schedule_id, checkpoint, session_ref, continuations,
	max_continuations, blocked_on, fail_reason, reported_at, acceptance, channel_id,
	fruitless_waves, question, level, canceled_by, canceled_with, canceled_from,
	stage, pr_url`

// TaskEvent is an append-only record of one state transition.
type TaskEvent struct {
	ID        int64     `json:"id"`
	TaskID    string    `json:"task_id"`
	AgentID   string    `json:"agent_id"`
	FromState string    `json:"from_state,omitempty"`
	ToState   string    `json:"to_state"`
	Note      string    `json:"note,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// NewTask describes work to create.
type NewTask struct {
	CreatedBy  string
	AssignedTo string // "" = any agent may claim it
	Title      string
	Body       string
	Priority   int
	ContextID  string // "" starts a new chain
	Depth      int    // parent depth + 1 when an agent spawns follow-up work
	ParentID   string // set for a child task; see KindSub
	Kind       string // "" = KindManual
	ScheduleID string
	// MaxContinuations caps how many "not done yet" runs this task may take;
	// 0 = DefaultMaxContinuations. A heartbeat sets it low: one look, not a job.
	MaxContinuations int
	// Acceptance is how the claimer knows it is done. Required for a sub-task.
	Acceptance string
	// ChannelID is the project this work belongs to. Empty for work that
	// belongs to no project — a one-off from the CLI, or a schedule set up
	// before projects existed.
	ChannelID string
	// Inputs are artifact ids handed down with the work; CreateSubTask links
	// them with role=input so the child can read them without being told a path.
	Inputs []string
	// OriginTrace is the trace the task was created in. Empty takes
	// $BOMCLAW_TRACE_ID: a CLI the gateway spawned for a turn carries the
	// turn's trace there, and `bomclaw task create` run by that CLI is the
	// common way a turn hands work on. The gateway's own process never has it.
	OriginTrace string
	// Level is the ticket's size: "", epic, story or task (any case). Set, it
	// adds the matching title prefix when the title has none; empty, it is
	// read from the title prefix. See normalizeLevel.
	Level string
	// Backlog creates the task in TaskBacklog instead of the queue: written
	// down, not claimable until `task start`.
	Backlog bool
	// After are the tasks this one waits for: it is not claimed until every
	// one of them is completed. Unknown ids, closed tasks and cycles are
	// refused, and nothing is created. See deps.go.
	After []string
}

// CreateTask records new work. It refuses to go past MaxDepth so a pair of
// agents cannot drive each other in an endless loop.
func (db *DB) CreateTask(n NewTask) (*Task, error) {
	if strings.TrimSpace(n.Title) == "" {
		return nil, fmt.Errorf("coord: task title is required")
	}
	if n.Depth > MaxDepth {
		return nil, fmt.Errorf("coord: task depth %d exceeds max %d — refusing to extend the chain", n.Depth, MaxDepth)
	}
	level, title, err := normalizeLevel(n.Level, n.Title)
	if err != nil {
		return nil, err
	}
	state, note := TaskSubmitted, "created"
	if n.Backlog {
		state, note = TaskBacklog, "created in the backlog"
	}

	now := time.Now()
	t := &Task{
		ID:               "t_" + uuid.NewString(),
		ContextID:        n.ContextID,
		CreatedBy:        n.CreatedBy,
		AssignedTo:       n.AssignedTo,
		State:            state,
		Priority:         n.Priority,
		Title:            title,
		Body:             n.Body,
		LeaseUntil:       now, // already in the past ⇒ immediately claimable
		MaxAttempts:      3,
		Depth:            n.Depth,
		CreatedAt:        now,
		UpdatedAt:        now,
		ParentID:         n.ParentID,
		Kind:             n.Kind,
		ScheduleID:       n.ScheduleID,
		ChannelID:        n.ChannelID,
		MaxContinuations: DefaultMaxContinuations,
		Acceptance:       strings.TrimSpace(n.Acceptance),
		Level:            level,
	}
	if t.ContextID == "" {
		t.ContextID = "ctx_" + uuid.NewString()
	}
	if t.Kind == "" {
		t.Kind = KindManual
	}
	if n.MaxContinuations > 0 {
		t.MaxContinuations = n.MaxContinuations
	}

	origin := n.OriginTrace
	if origin == "" {
		origin = os.Getenv("BOMCLAW_TRACE_ID")
	}
	// A task with dependencies is written with them in one transaction: on
	// its own the row would be claimable for the moment before its
	// dependencies landed, and a refused dependency must leave no task behind.
	var ex interface {
		Exec(string, ...any) (sql.Result, error)
	} = db.conn
	after := CleanIDs(n.After)
	var tx *sql.Tx
	if len(after) > 0 {
		if tx, err = db.conn.Begin(); err != nil {
			return nil, fmt.Errorf("create task: %w", err)
		}
		defer tx.Rollback()
		ex = tx
	}
	_, err = ex.Exec(`INSERT INTO tasks
		(id, context_id, created_by, assigned_to, claimed_by, state, priority,
		 title, body, result, trace_id, lease_until, attempts, max_attempts, depth,
		 created_at, updated_at,
		 parent_id, kind, schedule_id, checkpoint, session_ref, continuations,
		 max_continuations, blocked_on, fail_reason, acceptance, channel_id, origin_trace, level)
		VALUES (?, ?, ?, ?, '', ?, ?, ?, ?, '', '', ?, 0, ?, ?, ?, ?,
		        ?, ?, ?, '', '', 0, ?, '', '', ?, ?, ?, ?)`,
		t.ID, t.ContextID, t.CreatedBy, t.AssignedTo, t.State, t.Priority,
		t.Title, t.Body, ts(t.LeaseUntil), t.MaxAttempts, t.Depth,
		ts(t.CreatedAt), ts(t.UpdatedAt),
		t.ParentID, t.Kind, t.ScheduleID, t.MaxContinuations, t.Acceptance, t.ChannelID, origin, t.Level)
	if err != nil {
		return nil, fmt.Errorf("create task: %w", err)
	}
	if tx != nil {
		if _, err := addDepsTx(tx, t.ID, n.CreatedBy, after); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("create task: %w", err)
		}
		note += "; after " + strings.Join(after, ", ")
	}
	_ = db.appendEvent(t.ID, n.CreatedBy, "", t.State, note)
	return t, nil
}

// ClaimTask atomically takes the next claimable task for agentID.
//
// The whole selection and claim is ONE statement on purpose: a SELECT followed
// by an UPDATE would let two agents pick the same row. SQLite's single-writer
// rule makes this statement the serialisation point.
//
// A task is claimable when its lease has expired — which covers both "never
// started" (lease set in the past at creation) and "the agent holding it died".
func (db *DB) ClaimTask(agentID string) (*Task, error) {
	return db.claimTask(agentID, nil)
}

// ClaimTaskOwn is ClaimTask for an agent whose backend cannot run a customer
// workspace's turn (chat.SandboxRunner): it never takes a customer's work
// nobody named it for — a sandboxed peer will — and still takes what was
// named for it, so the runner can say why it will not do it.
func (db *DB) ClaimTaskOwn(agentID string) (*Task, error) {
	return db.claimTaskWhere(agentID, nil, ` AND (assigned_to = ? OR NOT EXISTS (
				SELECT 1 FROM channels c WHERE c.id = tasks.channel_id AND c.workspace_id NOT IN ('', ?)))`,
		agentID, DefaultWorkspaceID)
}

// ClaimTaskHosted is ClaimTask for a workspace's own agent: what was named
// for it, and its own workspace's open work — never the operator's queue,
// which openToAgent would otherwise hand any agent.
func (db *DB) ClaimTaskHosted(agentID string) (*Task, error) {
	return db.claimTaskWhere(agentID, nil, ` AND (assigned_to = ? OR EXISTS (
				SELECT 1 FROM channels c JOIN agents a ON a.workspace_id = c.workspace_id
				WHERE c.id = tasks.channel_id AND a.id = ? AND a.kind = 'hosted' AND a.deleted_at = ''))`,
		agentID, agentID)
}

// ClaimTaskIn is ClaimTask limited to the tasks of the given rooms: a
// customer workspace's turn takes work from its own workspace's queue, never
// from the machine-wide one. No rooms means nothing to claim.
func (db *DB) ClaimTaskIn(agentID string, channelIDs []string) (*Task, error) {
	if len(channelIDs) == 0 {
		return nil, ErrNoTask
	}
	return db.claimTask(agentID, channelIDs)
}

// openToAgent is when work nobody was named for is an agent's to take: it
// belongs to no customer workspace (no room, a room that is gone, or the
// operator's own workspace), or to one the agent is a member of. A customer
// sees its own bots do its work, never a bot of the machine it never added.
// Work named for an agent (assigned_to) is that agent's either way: who may
// name whom is checked where the task is made.
const openToAgent = `NOT EXISTS (
				SELECT 1 FROM channels c
				WHERE c.id = tasks.channel_id AND c.workspace_id NOT IN ('', ?)
				  AND NOT EXISTS (SELECT 1 FROM workspace_members m
				                  WHERE m.workspace_id = c.workspace_id
				                    AND m.member_kind = ? AND m.member_id = ?))`

func (db *DB) claimTask(agentID string, channelIDs []string) (*Task, error) {
	return db.claimTaskWhere(agentID, channelIDs, "")
}

func (db *DB) claimTaskWhere(agentID string, channelIDs []string, extra string, extraArgs ...any) (*Task, error) {
	q, args := claimSQL(agentID, channelIDs, extra, extraArgs...)
	row := db.conn.QueryRow(q, args...)

	t, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoTask
	}
	if err != nil {
		return nil, fmt.Errorf("claim task: %w", err)
	}
	_ = db.appendEvent(t.ID, agentID, TaskSubmitted, TaskWorking,
		fmt.Sprintf("claimed (attempt %d)", t.Attempts))
	return t, nil
}

// claimSQL is the claim statement and its arguments, apart so a test can
// EXPLAIN it: it runs on every poll of every agent.
func claimSQL(agentID string, channelIDs []string, extra string, extraArgs ...any) (string, []any) {
	now := time.Now()
	in := ""
	args := []any{TaskWorking, agentID, ts(now.Add(DefaultLease)), ts(now),
		TaskSubmitted, TaskWorking, ts(now), agentID, DefaultWorkspaceID, MemberAgent, agentID}
	if channelIDs != nil {
		in = ` AND channel_id IN (?` + strings.Repeat(`, ?`, len(channelIDs)-1) + `)`
		for _, id := range channelIDs {
			args = append(args, id)
		}
	}
	args = append(args, extraArgs...)
	// depsReady has no arguments, so it sits after the caller's extra
	// without disturbing their order.
	return `UPDATE tasks SET
			state       = ?,
			claimed_by  = ?,
			lease_until = ?,
			attempts    = attempts + 1,
			updated_at  = ?
		WHERE id = (
			SELECT id FROM tasks
			WHERE state IN (?, ?)
			  AND lease_until <= ?
			  AND attempts < max_attempts
			  AND (assigned_to = ? OR (assigned_to = '' AND ` + openToAgent + `))
			  AND NOT (kind = 'mention' AND continuations = 0)` + in + extra + depsReady + notPaused + `
			ORDER BY priority DESC, created_at
			LIMIT 1
		)
		RETURNING ` + taskCols, args
}

// RenewLease pushes a held task's lease out. An agent running a long task must
// call this periodically or the work will be handed to someone else.
func (db *DB) RenewLease(taskID, agentID string) error {
	res, err := db.conn.Exec(`UPDATE tasks SET lease_until = ?, updated_at = ?
		WHERE id = ? AND claimed_by = ? AND state = ?`,
		ts(time.Now().Add(DefaultLease)), ts(time.Now()), taskID, agentID, TaskWorking)
	if err != nil {
		return fmt.Errorf("renew lease: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrLostLease
	}
	return nil
}

// FinishTask closes a task the agent holds. state must be a terminal state.
// attempts is the value seen at claim time and acts as a fencing token: if the
// task was reassigned meanwhile the update matches nothing and the caller is
// told to drop its result instead of overwriting the new owner's work.
//
// Completing a task whose children still hold it (ChildWait.Holding) is
// refused with an *OpenChildrenError: a parent is done when its children are.
// It alone reads their results, so finishing first leaves them working for
// nobody. Any task with children, not only an epic or a story. Children
// wedged behind a dependency that will not complete do not hold it — the
// sweep woke it counting them as finished — and are closed with it. Giving up
// (fail, reject) is still allowed: that is not a claim the work is finished.
//
// A terminal state also ends a review (stage); the trigger
// tasks_stage_ends_v1 does that for every path that finishes a task. See review.go.
func (db *DB) FinishTask(taskID, agentID, state, result string, attempts int) error {
	return db.finishTask(taskID, agentID, state, result, attempts, true)
}

func (db *DB) finishTask(taskID, agentID, state, result string, attempts int, waitForChildren bool) error {
	switch state {
	case TaskCompleted, TaskFailed, TaskCanceled, TaskRejected, TaskInputRequired:
	default:
		return fmt.Errorf("coord: %q is not a terminal state", state)
	}
	if waitForChildren && state == TaskCompleted {
		return db.completeParent(taskID, agentID, result, attempts)
	}

	res, err := db.conn.Exec(`UPDATE tasks SET state = ?, result = ?, updated_at = ?
		WHERE id = ? AND claimed_by = ? AND attempts = ?`,
		state, result, ts(time.Now()), taskID, agentID, attempts)
	if err != nil {
		return fmt.Errorf("finish task: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_ = db.appendEvent(taskID, agentID, TaskWorking, TaskWorking,
			"result discarded: lease was lost to another agent")
		return ErrLostLease
	}
	_ = db.appendEvent(taskID, agentID, TaskWorking, state, "")
	return nil
}

// completeParent is FinishTask(completed) for a task that may have children:
// the check, the fenced write and closing the wedged children in one
// transaction, so a child made meanwhile cannot be left behind (Begin is
// BEGIN IMMEDIATE: nothing else writes in between).
func (db *DB) completeParent(taskID, agentID, result string, attempts int) error {
	tx, err := db.conn.Begin()
	if err != nil {
		return fmt.Errorf("finish task: begin: %w", err)
	}
	defer tx.Rollback()
	w, err := db.childWaitQ(tx, taskID)
	if err != nil {
		return err
	}
	if hold := w.Holding(); len(hold) > 0 {
		return &OpenChildrenError{TaskID: taskID, Open: hold, Wait: w}
	}
	now := ts(time.Now())
	res, err := tx.Exec(`UPDATE tasks SET state = ?, result = ?, updated_at = ?
		WHERE id = ? AND claimed_by = ? AND attempts = ?`,
		TaskCompleted, result, now, taskID, agentID, attempts)
	if err != nil {
		return fmt.Errorf("finish task: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		tx.Rollback()
		_ = db.appendEvent(taskID, agentID, TaskWorking, TaskWorking,
			"result discarded: lease was lost to another agent")
		return ErrLostLease
	}
	if err := closeWedgedChildren(tx, taskID, agentID, w.Wedged, now); err != nil {
		return err
	}
	note := ""
	if len(w.Wedged) > 0 {
		note = fmt.Sprintf("closed %d child task(s) waiting on a dependency that will not complete", len(w.Wedged))
	}
	if _, err := tx.Exec(`INSERT INTO task_events (task_id, agent_id, from_state, to_state, note, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, taskID, agentID, TaskWorking, TaskCompleted, note, now); err != nil {
		return fmt.Errorf("finish task: event: %w", err)
	}
	return tx.Commit()
}

// AttachTrace links a task to the trace of the run that executed it, so the
// admin page can jump from a task straight to its waterfall.
func (db *DB) AttachTrace(taskID, traceID string) error {
	_, err := db.conn.Exec(`UPDATE tasks SET trace_id = ? WHERE id = ?`, traceID, taskID)
	return err
}

// CancelTask stops a task from any non-terminal state — and every unfinished
// descendant with it, see CancelTaskTree. Used by the dashboard and the CLI,
// which are not the claiming agent and so carry no fencing token.
func (db *DB) CancelTask(taskID, byAgent string) error {
	_, err := db.CancelTaskTree(taskID, byAgent)
	return err
}

// CancelTaskTree cancels a task and every unfinished descendant, and returns
// the descendants it canceled. A canceled parent is never coming back for its
// children's results, so work still queued or running for it would be spent
// on nobody. A child that already finished is left alone — its result is
// history, not waste. A running child's agent finds out at the end of its run:
// FinishRun sees the terminal state and records the run against it.
func (db *DB) CancelTaskTree(taskID, byAgent string) ([]string, error) {
	return db.cancelTree(taskID, byAgent, "")
}

// cancelTree is CancelTaskTree with the person who asked for it, if one did:
// person lands in canceled_by, which is what lets RestartTask bring the tree
// back. Every descendant it cancels carries canceled_with = taskID.
func (db *DB) cancelTree(taskID, byAgent, person string) ([]string, error) {
	now := ts(time.Now())
	res, err := db.conn.Exec(`UPDATE tasks SET state = ?, blocked_on = '', question = '', updated_at = ?,
			canceled_by = ?, canceled_with = '', canceled_from = state
		WHERE id = ? AND state IN (?, ?, ?, ?, ?)`,
		TaskCanceled, now, person, taskID, TaskSubmitted, TaskWorking, TaskInputRequired, TaskBlocked, TaskBacklog)
	if err != nil {
		return nil, fmt.Errorf("cancel task: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, fmt.Errorf("coord: task %s is already finished", taskID)
	}
	_ = db.appendEvent(taskID, byAgent, "", TaskCanceled, "canceled")

	// Breadth-first down the tree. RETURNING yields only the rows this
	// statement flipped, so each level is exactly the children still open.
	var canceled []string
	frontier := []string{taskID}
	for depth := 0; len(frontier) > 0 && depth < MaxDepth; depth++ {
		var next []string
		for _, parent := range frontier {
			ids, err := db.cancelOpenChildren(parent, taskID, person, now)
			if err != nil {
				return canceled, err
			}
			next = append(next, ids...)
		}
		for _, id := range next {
			_ = db.appendEvent(id, byAgent, "", TaskCanceled, "canceled with parent "+taskID)
		}
		canceled = append(canceled, next...)
		frontier = next
	}
	// A ticket closed on the board may be what a waiting ancestor was asked
	// about; see releaseBacklogWaits.
	db.releaseBacklogWaits(taskID, byAgent)
	return canceled, nil
}

func (db *DB) cancelOpenChildren(parentID, rootID, person, now string) ([]string, error) {
	rows, err := db.conn.Query(`UPDATE tasks SET state = ?, blocked_on = '', question = '', updated_at = ?,
			canceled_by = ?, canceled_with = ?, canceled_from = state
		WHERE parent_id = ? AND state IN (?, ?, ?, ?, ?) RETURNING id`,
		TaskCanceled, now, person, rootID, parentID, TaskSubmitted, TaskWorking, TaskInputRequired, TaskBlocked, TaskBacklog)
	if err != nil {
		return nil, fmt.Errorf("cancel children of %s: %w", parentID, err)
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

// TaskFilter narrows a task listing.
type TaskFilter struct {
	State   string
	AgentID string // matches either the creator or the claimer
	// ChannelID scopes the board to one project. The sentinel "-" asks for the
	// opposite: work that belongs to no project, which would otherwise have
	// nowhere to be seen once the board defaults to a project.
	ChannelID string
	// ContextID scopes the listing to one task tree — one goal and everything
	// split out of it. Without it a tree could only be read by walking
	// parent_id by hand, which is why nobody could answer "how far along is
	// this goal".
	ContextID string
	Limit     int
}

// NoChannel is the ChannelID that means "work belonging to no project".
const NoChannel = "-"

// ListTasks returns tasks newest first.
func (db *DB) ListTasks(f TaskFilter) ([]Task, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	where := []string{"1=1"}
	args := []any{}
	if f.State != "" {
		where = append(where, "state = ?")
		args = append(args, f.State)
	}
	if f.AgentID != "" {
		where = append(where, "(created_by = ? OR claimed_by = ? OR assigned_to = ?)")
		args = append(args, f.AgentID, f.AgentID, f.AgentID)
	}
	switch f.ChannelID {
	case "":
		// every project, which is what the board showed before projects existed
	case NoChannel:
		where = append(where, "channel_id = ''")
	default:
		where = append(where, "channel_id = ?")
		args = append(args, f.ChannelID)
	}
	if f.ContextID != "" {
		where = append(where, "context_id = ?")
		args = append(args, f.ContextID)
	}
	args = append(args, limit)

	rows, err := db.conn.Query(`SELECT `+taskCols+`
		FROM tasks WHERE `+strings.Join(where, " AND ")+`
		ORDER BY created_at DESC LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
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

// TaskEvents returns the audit trail for one task, oldest first.
func (db *DB) TaskEvents(taskID string) ([]TaskEvent, error) {
	rows, err := db.conn.Query(`SELECT id, task_id, agent_id, from_state, to_state, note, created_at
		FROM task_events WHERE task_id = ? ORDER BY id`, taskID)
	if err != nil {
		return nil, fmt.Errorf("task events: %w", err)
	}
	defer rows.Close()

	out := []TaskEvent{}
	for rows.Next() {
		var e TaskEvent
		var created string
		if err := rows.Scan(&e.ID, &e.TaskID, &e.AgentID, &e.FromState, &e.ToState, &e.Note, &created); err != nil {
			return nil, fmt.Errorf("scan task event: %w", err)
		}
		e.CreatedAt = parseTS(created)
		out = append(out, e)
	}
	return out, rows.Err()
}

// SetCheckpoint records progress on a task the agent currently holds. Fenced
// by attempts like FinishTask: a note from a lease that was lost must not land
// on the new owner's task.
func (db *DB) SetCheckpoint(taskID, agentID string, attempts int, note string) error {
	note = strings.TrimSpace(note)
	if note == "" {
		return fmt.Errorf("coord: checkpoint note is required")
	}
	res, err := db.conn.Exec(`UPDATE tasks SET checkpoint = ?, updated_at = ?
		WHERE id = ? AND claimed_by = ? AND attempts = ? AND state = ?`,
		note, ts(time.Now()), taskID, agentID, attempts, TaskWorking)
	if err != nil {
		return fmt.Errorf("set checkpoint: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrLostLease
	}
	return db.appendEvent(taskID, agentID, TaskWorking, TaskWorking, "checkpoint: "+truncateNote(note))
}

// SetSessionRef records which CLI session a task's work lives in, so a later
// run can --resume it. Fenced the same way.
func (db *DB) SetSessionRef(taskID, agentID string, attempts int, ref SessionRef) error {
	res, err := db.conn.Exec(`UPDATE tasks SET session_ref = ?, updated_at = ?
		WHERE id = ? AND claimed_by = ? AND attempts = ?`,
		ref.String(), ts(time.Now()), taskID, agentID, attempts)
	if err != nil {
		return fmt.Errorf("set session ref: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrLostLease
	}
	return nil
}

// BlockTask parks a task the agent holds until a person or its children free
// it. The agent types this from inside a run (`bomclaw task block`); the run
// then ends and FinishRun records it as blocked without touching the task
// again. Fenced like every other write from a holder.
func (db *DB) BlockTask(taskID, agentID string, attempts int, on, note string) error {
	return db.BlockTaskAsking(taskID, agentID, attempts, on, note, "")
}

// BlockTaskAsking is BlockTask with the question a person is being asked kept
// apart from the note. The note is evidence for the next run; the question is
// the one line the person is shown. Only a block on a human asks anything, so
// a question on any other block is dropped rather than shown to nobody.
func (db *DB) BlockTaskAsking(taskID, agentID string, attempts int, on, note, question string) error {
	switch on {
	case BlockedOnChildren, BlockedOnHuman:
	default:
		return fmt.Errorf("coord: blocked_on must be %q or %q", BlockedOnChildren, BlockedOnHuman)
	}
	question = strings.TrimSpace(question)
	if on != BlockedOnHuman {
		question = ""
	}
	now := time.Now()
	res, err := db.conn.Exec(`UPDATE tasks SET state = ?, blocked_on = ?, lease_until = ?,
			checkpoint = CASE WHEN ? != '' THEN ? ELSE checkpoint END, question = ?, updated_at = ?
		WHERE id = ? AND claimed_by = ? AND attempts = ? AND state = ?`,
		TaskBlocked, on, ts(now), note, note, question, ts(now), taskID, agentID, attempts, TaskWorking)
	if err != nil {
		return fmt.Errorf("block task: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrLostLease
	}
	return db.appendEvent(taskID, agentID, TaskWorking, TaskBlocked, "blocked on "+on+": "+truncateNote(note))
}

// UnblockTask returns a blocked task to the queue — a person answering, or the
// last child finishing. Not fenced: nobody holds a blocked task.
//
// A non-empty note is the answer to whatever the agent asked, and it is
// appended under the agent's own checkpoint rather than replacing it: the next
// run needs both the question it wrote down and the reply. checkpoint is what
// taskPrompt feeds back into the run, so this is the only path by which a
// person's instruction actually reaches the agent — recording it as an audit
// event alone would look right and change nothing.
//
// The merge happens in the same guarded statement as the unblock. Doing it
// beforehand, as the CLI used to, left the answer written onto a task that
// then turned out not to be blocked.
func (db *DB) UnblockTask(taskID, byAgent, note string) error {
	checkpoint, err := db.answeredCheckpoint(taskID, byAgent, note)
	if err != nil {
		return err
	}

	now := time.Now()
	res, err := db.conn.Exec(`UPDATE tasks SET state = ?, blocked_on = '', checkpoint = ?,
			question = '', reminded_at = '', lease_until = ?, updated_at = ?
		WHERE id = ? AND state = ?`,
		TaskSubmitted, checkpoint, ts(now), ts(now), taskID, TaskBlocked)
	if err != nil {
		return fmt.Errorf("unblock task: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("coord: task %s is not blocked", taskID)
	}
	return db.appendEvent(taskID, byAgent, TaskBlocked, TaskSubmitted, "unblocked: "+truncateNote(note))
}

// answeredCheckpoint returns the checkpoint the task should carry into its next
// run: unchanged when there is no answer, otherwise the agent's own note with
// the reply appended and attributed.
func (db *DB) answeredCheckpoint(taskID, byAgent, note string) (string, error) {
	t, err := db.GetTask(taskID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(note) == "" {
		return t.Checkpoint, nil
	}
	merged := strings.TrimSpace(t.Checkpoint)
	if merged != "" {
		merged += "\n\n"
	}
	// The question goes with its answer. It lives in its own column, which the
	// unblock clears, so this is the only place the next run can still read
	// what it was that the person was answering.
	if q := strings.TrimSpace(t.Question); q != "" {
		return merged + "Question: " + q + "\nAnswer from " + byAgent + ": " + note, nil
	}
	return merged + "Answer from " + byAgent + ": " + note, nil
}

// AttentionQuestion is what a task blocked on a person is asking them: the
// question it wrote with `task block --ask`, or — for a block that predates
// that flag or did not use it — the last paragraph of its note, which is where
// a note written evidence-first puts the ask.
func AttentionQuestion(t *Task) string {
	if t == nil {
		return ""
	}
	if q := strings.TrimSpace(t.Question); q != "" {
		return q
	}
	parts := strings.Split(strings.TrimSpace(t.Checkpoint), "\n\n")
	return strings.TrimSpace(parts[len(parts)-1])
}

// SetTaskChannel files a task under a project, or clears it with "".
//
// It exists because a task's project decides WHERE its next run happens: the
// runner opens the project's folder as the working directory. A task created
// from a DM has no project, so its work lands in the agent's own directory —
// and the person who then goes looking for the output in the project folder
// finds nothing. Filing it is the fix, and it has to be possible after the
// fact, because that is when anyone notices.
//
// A finished task can be filed too. Refusing it kept the record literal at the
// cost of the one thing filing is for: "where did that work go" gets asked
// after the run ends, not during, and a task nobody can file is a task nobody
// finds again. The honesty is kept a different way — the move is written into
// the event log, so the history still says the run happened somewhere else.
//
// A finished task's updated_at is left alone: finished work stops moving, and
// other code reads that timestamp as when it stopped (the dashboard closes a
// task's side-talk window with it).
func (db *DB) SetTaskChannel(taskID, channelID string) error {
	if channelID != "" {
		if _, err := db.GetChannel(channelID); err != nil {
			return err
		}
	}
	t, err := db.GetTask(taskID)
	if err != nil {
		return err
	}
	if t.ChannelID == channelID {
		return nil
	}
	q := `UPDATE tasks SET channel_id = ?, updated_at = ? WHERE id = ?`
	args := []any{channelID, ts(time.Now()), taskID}
	if isTerminal(t.State) {
		q = `UPDATE tasks SET channel_id = ? WHERE id = ?`
		args = []any{channelID, taskID}
	}
	if _, err := db.conn.Exec(q, args...); err != nil {
		return fmt.Errorf("file %s under %s: %w", taskID, channelID, err)
	}
	if isTerminal(t.State) {
		_ = db.appendEvent(taskID, "system", t.State, t.State, filedAfterTheFact(t.ChannelID, channelID))
	}
	return nil
}

// filedAfterTheFact says what changed and warns that the run predates it, so
// the event log does not read as if the work happened in the new project.
func filedAfterTheFact(from, to string) string {
	switch {
	case to == "":
		return "taken out of project " + from + " after it finished; the run itself happened under " + from
	case from == "":
		return "filed under project " + to + " after it finished; the run itself happened outside any project"
	default:
		return "moved to project " + to + " after it finished; the run itself happened under " + from
	}
}

// ReapExhausted moves tasks that have used every attempt into failed. Until
// now they sat in `working` with an expired lease: unclaimable (ClaimTask
// filters on attempts), yet counted as open and shown as "will be reclaimed".
// Returns the ids it failed.
func (db *DB) ReapExhausted() ([]string, error) {
	// A working task whose lease ran out with its attempts spent: the holder
	// died and nobody may retry it.
	ids, err := db.reapExhaustedIn(TaskWorking,
		"exhausted: every attempt ended without a result")
	if err != nil {
		return ids, err
	}

	// A submitted task with its attempts spent is not waiting, it is stranded.
	// ClaimTask requires attempts < max_attempts, so nothing will ever pick it
	// up; and while this sweep ignored it, no other path moved it either —
	// RelaxDeadAssignments only lifts the agent pin, and ResumeTask accepts a
	// failed task only. One such row held eight more tasks blocked behind it.
	//
	// Failing it is what makes it recoverable: `task resume` grants more
	// attempts to a failed task, so this hands a stuck queue back to a person
	// instead of leaving it invisible.
	stranded, err := db.reapExhaustedIn(TaskSubmitted,
		"stranded: requeued with no attempts left; nothing could claim it")
	return append(ids, stranded...), err
}

// reapExhaustedIn fails the tasks in one state whose attempts are spent.
func (db *DB) reapExhaustedIn(state, note string) ([]string, error) {
	now := ts(time.Now())
	rows, err := db.conn.Query(`UPDATE tasks SET state = ?, fail_reason = ?, updated_at = ?
		WHERE state = ? AND lease_until <= ? AND attempts >= max_attempts
		RETURNING id`,
		TaskFailed, FailExhausted, now, state, now)
	if err != nil {
		return nil, fmt.Errorf("reap exhausted (%s): %w", state, err)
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
	if err := rows.Err(); err != nil {
		return ids, err
	}
	for _, id := range ids {
		_ = db.appendEvent(id, "system", state, TaskFailed, note)
	}
	return ids, rows.Err()
}

// RelaxDeadAssignments frees tasks addressed to an agent that has stopped
// heartbeating: assigned_to goes back to "anyone", and the session ref is
// dropped because no other agent can resume a session that lives in the dead
// agent's config directory — the next run starts from the checkpoint instead.
// Returns the ids it relaxed.
func (db *DB) RelaxDeadAssignments(staleAfter time.Duration) ([]string, error) {
	cutoff := ts(time.Now().Add(-staleAfter))
	rows, err := db.conn.Query(`UPDATE tasks SET assigned_to = '', session_ref = '', updated_at = ?
		WHERE state = ? AND assigned_to != ''
		  AND assigned_to IN (SELECT id FROM agents WHERE last_seen_at < ?)
		RETURNING id, assigned_to`,
		ts(time.Now()), TaskSubmitted, cutoff)
	if err != nil {
		return nil, fmt.Errorf("relax dead assignments: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id, was string
		if err := rows.Scan(&id, &was); err != nil {
			return ids, err
		}
		ids = append(ids, id)
	}
	for _, id := range ids {
		_ = db.appendEvent(id, "system", TaskSubmitted, TaskSubmitted,
			"assignee stopped heartbeating; task opened to any agent, session dropped")
	}
	return ids, rows.Err()
}

// ResumeTask reopens a task the system gave up on, granting `more` further
// attempts or continuations depending on why it stopped. This is a person's
// decision, so it is not fenced.
func (db *DB) ResumeTask(taskID, byAgent string, more int) error {
	if more <= 0 {
		more = 5
	}
	t, err := db.GetTask(taskID)
	if err != nil {
		return err
	}
	// A submitted task with its attempts spent is accepted too. It is
	// unclaimable — ClaimTask needs attempts < max_attempts — so it is stuck in
	// exactly the way resume exists to fix, and refusing it sent people to a
	// command that could not help either. ReapExhausted now fails such a row on
	// its next sweep, but a person should not have to wait for one.
	stranded := t.State == TaskSubmitted && t.Attempts >= t.MaxAttempts
	if t.State != TaskFailed && !stranded {
		return fmt.Errorf("coord: task %s is %s with %d/%d attempts — resume takes a failed task, "+
			"or a submitted one that has run out of attempts", taskID, t.State, t.Attempts, t.MaxAttempts)
	}
	fromState := t.State
	set := "max_attempts = max_attempts + ?"
	switch t.FailReason {
	case FailContinuationsExhausted:
		set = "max_continuations = max_continuations + ?"
	case FailEmptyExhausted:
		// Empties are not counted on the task; just reopen and let the run
		// counter start over from this point.
		set = "max_continuations = max_continuations + ?"
	}
	// Guarded on the state we read, so two operators clicking Resume grant the
	// allowance once rather than twice.
	now := ts(time.Now())
	// A mention record brought back by a person is queued work from here on:
	// left at zero continuations it would be "submitted" and unclaimable.
	res, err := db.conn.Exec(`UPDATE tasks SET state = ?, fail_reason = '', lease_until = ?, updated_at = ?,
			continuations = CASE WHEN kind = 'mention' AND continuations = 0 THEN 1 ELSE continuations END, `+set+`
		WHERE id = ? AND state = ?`, TaskSubmitted, now, now, more, taskID, fromState)
	if err != nil {
		return fmt.Errorf("resume task: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("coord: task %s moved on before the resume applied — check its state and retry", taskID)
	}
	return db.appendEvent(taskID, byAgent, fromState, TaskSubmitted,
		fmt.Sprintf("resumed by %s (+%d)", byAgent, more))
}

func truncateNote(s string) string {
	if r := []rune(s); len(r) > 200 {
		return string(r[:199]) + "…"
	}
	return s
}

func (db *DB) appendEvent(taskID, agentID, from, to, note string) error {
	_, err := db.conn.Exec(`INSERT INTO task_events
		(task_id, agent_id, from_state, to_state, note, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		taskID, agentID, from, to, note, ts(time.Now()))
	return err
}

// scanner covers both *sql.Row and *sql.Rows.
type scanner interface{ Scan(dest ...any) error }

func scanTask(s scanner) (*Task, error) {
	var t Task
	var lease, created, updated string
	if err := s.Scan(&t.ID, &t.ContextID, &t.CreatedBy, &t.AssignedTo, &t.ClaimedBy,
		&t.State, &t.Priority, &t.Title, &t.Body, &t.Result, &t.TraceID,
		&lease, &t.Attempts, &t.MaxAttempts, &t.Depth, &created, &updated,
		&t.ParentID, &t.Kind, &t.ScheduleID, &t.Checkpoint, &t.SessionRef, &t.Continuations,
		&t.MaxContinuations, &t.BlockedOn, &t.FailReason, &t.ReportedAt, &t.Acceptance,
		&t.ChannelID, &t.FruitlessWaves, &t.Question, &t.Level, &t.CanceledBy, &t.CanceledWith, &t.CanceledFrom,
		&t.Stage, &t.PRURL); err != nil {
		return nil, err
	}
	t.LeaseUntil = parseTS(lease)
	t.CreatedAt = parseTS(created)
	t.UpdatedAt = parseTS(updated)
	return &t, nil
}

// TerminalTaskStates are the states a task never leaves. A task in one of these
// has an outcome worth reporting; anything else is still in play.
var TerminalTaskStates = []string{TaskCompleted, TaskFailed, TaskCanceled, TaskRejected}

// PendingReports lists tasks agentID delegated that have finished and whose
// outcome nobody has delivered yet — the requester's side of the queue, which
// until now had no query at all. Oldest first, so a backlog reports in order.
//
// Four clauses decide what counts as "delegated to someone else", and each one
// keeps a class of task out:
//
//   - claimed_by != created_by is the actual test. Whoever ran it was not me,
//     so I did not watch it happen. A task that died before anyone claimed it
//     has claimed_by = ” and still qualifies, which is right: a rejected or
//     cancelled hand-off is exactly the outcome worth hearing about.
//   - schedule_id = ” leaves scheduled work alone. The scheduler already
//     settles and reports its own runs (scheduler.settle), so matching them
//     here would deliver every scheduled result to Telegram twice.
//   - parent_id = ” reports root tasks only. A sub-task is a detail of its
//     parent's work; the parent's own outcome is the one that was asked for.
//   - reported_at = ” is the marker MarkReported sets, so a result is
//     delivered once even though every gateway runs this query.
func (db *DB) PendingReports(agentID string, limit int) ([]Task, error) {
	if agentID == "" {
		return nil, fmt.Errorf("pending reports: agent id is required")
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	states := make([]string, len(TerminalTaskStates))
	args := []any{agentID}
	for i, s := range TerminalTaskStates {
		states[i] = "?"
		args = append(args, s)
	}
	args = append(args, limit)

	rows, err := db.conn.Query(`SELECT `+taskCols+`
		FROM tasks
		WHERE created_by = ?
		  AND claimed_by != created_by
		  AND schedule_id = ''
		  AND parent_id = ''
		  AND state IN (`+strings.Join(states, ",")+`)
		  AND reported_at = ''
		ORDER BY updated_at, rowid LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("pending reports: %w", err)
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

// MarkReported claims the delivery of one task's outcome. It returns true for
// exactly one caller.
//
// Every gateway on the machine runs the same PendingReports query against the
// same file, so two of them can see the same finished task in the same tick.
// The compare-and-set on reported_at is what makes the second one a no-op —
// the same idiom as ClaimTask, ClaimSchedule and SettleScheduleRun, and for the
// same reason: the shared database is the only coordination primitive here, so
// there is no lock and no leader to lose.
func (db *DB) MarkReported(taskID string, now time.Time) (bool, error) {
	res, err := db.conn.Exec(
		`UPDATE tasks SET reported_at = ? WHERE id = ? AND reported_at = ''`,
		ts(now), taskID)
	if err != nil {
		return false, fmt.Errorf("mark reported %s: %w", taskID, err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// UnmarkReported gives a claimed delivery back, for a report that was won and
// then could not be sent.
//
// Winning before sending is what stops three gateways delivering the same
// result three times, so the claim has to come first. The cost of that order is
// that a failed send leaves a task marked delivered and never delivered — the
// marker makes the silence permanent. This is the compensation: put it back and
// let the next tick, on this gateway or another, try again.
//
// Guarded on the timestamp we wrote, so a release can never clear a claim that
// somebody else has since made.
func (db *DB) UnmarkReported(taskID string, claimedAt time.Time) error {
	_, err := db.conn.Exec(
		`UPDATE tasks SET reported_at = '' WHERE id = ? AND reported_at = ?`,
		taskID, ts(claimedAt))
	if err != nil {
		return fmt.Errorf("release report claim %s: %w", taskID, err)
	}
	return nil
}

// CloseTask is an agent ending a task that should not run: a duplicate, work
// already done another way, a plan that changed. Cancel was the only way to
// end an unclaimed task, and the skills reserve cancel for a person saying
// stop — so an agent that found a duplicate on the board had to ask the
// person to run a command for it (ch_arcade, 2026-11-04).
//
// The reason is required and lands on the task, so whoever reads the board
// sees why it ended. A task another agent is running right now is refused:
// that is their work to stop, and closing it under them would discard what
// the run is about to report.
func (db *DB) CloseTask(taskID, byAgent, reason string) ([]string, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, fmt.Errorf("coord: say why the task is being closed (--reason)")
	}
	t, err := db.GetTask(taskID)
	if err != nil {
		return nil, err
	}
	if t.State == TaskWorking && t.ClaimedBy != "" && t.ClaimedBy != byAgent && t.LeaseUntil.After(time.Now()) {
		return nil, fmt.Errorf("coord: %s is running on %s right now; ask it to stop (bomclaw msg --to %s) rather than closing it under it",
			taskID, t.ClaimedBy, t.ClaimedBy)
	}
	children, err := db.CancelTaskTree(taskID, byAgent)
	if err != nil {
		return nil, err
	}
	note := "closed by " + byAgent + ": " + reason
	if _, err := db.conn.Exec(`UPDATE tasks SET result = CASE WHEN result = '' THEN ? ELSE result || char(10) || ? END
		WHERE id = ?`, note, note, taskID); err != nil {
		return children, fmt.Errorf("close %s: %w", taskID, err)
	}
	_ = db.appendEvent(taskID, byAgent, "", TaskCanceled, note)
	return children, nil
}
