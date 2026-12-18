package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/coord"
)

// errNoCoord explains the one reason every admin method can fail up front.
// Coordination is opt-out, so this only happens when it was turned off or the
// shared database could not be opened at startup.
func errNoCoord() error {
	return fmt.Errorf("coordination database is not available (coord.enabled=false, or it failed to open — see the gateway log)")
}

// --- overview --------------------------------------------------------------

// AdminOverview is everything the admin landing page needs in one round trip.
type AdminOverview struct {
	AgentID string        `json:"agent_id"` // the agent serving this request
	Agents  []coord.Agent `json:"agents"`
	Stats   *coord.Stats  `json:"stats"`
	DBPath  string        `json:"db_path"`
}

func handleAdminOverview(deps Deps) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	agents, err := deps.Coord.ListAgents()
	if err != nil {
		return nil, err
	}
	stats, err := deps.Coord.Stats()
	if err != nil {
		return nil, err
	}
	return json.Marshal(AdminOverview{
		AgentID: deps.AgentID,
		Agents:  agents,
		Stats:   stats,
		DBPath:  deps.Coord.Path(),
	})
}

// --- tasks -----------------------------------------------------------------

type tasksListParams struct {
	State   string `json:"state,omitempty"`
	AgentID string `json:"agent_id,omitempty"`
	// ChannelID scopes the board to one project; "-" asks for work belonging
	// to no project, which is where everything queued before projects existed
	// lives.
	ChannelID string `json:"channel_id,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

func handleTasksList(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p tasksListParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("invalid params: %w", err)
		}
	}
	f := coord.TaskFilter{State: p.State, AgentID: p.AgentID, ChannelID: p.ChannelID, Limit: p.Limit}
	// A workspace member's whole board is the rooms they can read
	// (Authorize has already checked a single room they named).
	if me := auth.IdentityFrom(ctx); me != nil && !me.PlatformAdmin && p.ChannelID == "" {
		tasks, err := memberTasks(deps.Coord, me, f)
		if err != nil {
			return nil, err
		}
		return json.Marshal(tasks)
	}
	tasks, err := deps.Coord.ListTasks(f)
	if err != nil {
		return nil, err
	}
	return json.Marshal(tasks)
}

// handleInboxList answers "what is waiting for me?": every task blocked on a
// person, longest-waiting first (coord/inbox.go).
//
// The operator sees all of it. A workspace member sees the questions of the
// rooms they can read — the same line tasks.get draws — and never a task
// filed under no room, which is the operator's own.
func handleInboxList(ctx context.Context, deps Deps) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	list, err := deps.Coord.WaitingOnPerson(100)
	if err != nil {
		return nil, err
	}
	if me := auth.IdentityFrom(ctx); me != nil && !me.PlatformAdmin {
		mine := list[:0:0]
		for _, w := range list {
			if w.Task.ChannelID == "" {
				continue
			}
			if ok, err := deps.Coord.CanReadChannel(w.Task.ChannelID, me.AccountID); err == nil && ok {
				mine = append(mine, w)
			}
		}
		list = mine
	}
	return json.Marshal(list)
}

// handleApprovalsList is the other half of what is waiting on a person: the
// commands an agent may not run until somebody says yes (coord/approvals.go).
// Operator only — approving a command is deciding what runs on this machine.
func handleApprovalsList(deps Deps) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	list, err := deps.Coord.PendingApprovals(100)
	if err != nil {
		return nil, err
	}
	return json.Marshal(list)
}

type approvalDecideParams struct {
	ID      string `json:"id"`
	Approve bool   `json:"approve"`
	Reason  string `json:"reason,omitempty"`
}

// handleApprovalDecide records the yes or the no, and wakes the task that
// was parked on it, if one was.
func handleApprovalDecide(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p approvalDecideParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	if p.ID == "" {
		return nil, fmt.Errorf("id is required")
	}
	by := coord.OwnerUserID
	if me := auth.IdentityFrom(ctx); me != nil && me.Username != "" {
		by = me.Username
	}
	a, task, wake, err := deps.Coord.ResolveApproval(p.ID, p.Approve, by, p.Reason, time.Now(), deps.ApprovalTTL)
	if err != nil {
		return nil, err
	}
	for _, who := range wake {
		deps.later(func() { NotifyAgents(deps.Coord, who, "", "about a decided approval") })
	}
	// carried says whether the answer reached the turn that asked. When it
	// did not — the ask came from the person's own chat with the agent — the
	// pane says so, and the person tells the agent there.
	return json.Marshal(map[string]any{"approval": a, "released_task": task, "carried": task != nil || len(wake) > 0})
}

type taskIDParams struct {
	ID string `json:"id"`
}

// TaskDetail is a task together with its audit trail and its run ledger: one
// row per claim, each saying how that bounded attempt ended.
type TaskDetail struct {
	Task     *coord.Task       `json:"task"`
	Events   []coord.TaskEvent `json:"events"`
	Runs     []coord.TaskRun   `json:"runs"`
	Children []coord.Task      `json:"children"` // the tasks it split off; empty for a leaf

	// How big this piece of work has grown, against the cap that refuses the
	// next child. Counted server-side: the board's own list is truncated by
	// its limit, so counting there would be quietly wrong on a large tree.
	ContextCount int `json:"context_count"`
	ContextCap   int `json:"context_cap"`
	// ContextOpen and ContextRuns are the tree, not this task: how much of the
	// goal is still moving and what it has cost so far. The board could show
	// one level of children and nothing else, so a goal three waves deep read
	// as "2/2 children finished" while half of it was still running.
	ContextOpen   int `json:"context_open"`
	ContextRuns   int `json:"context_runs"`
	ContextBudget int `json:"context_budget"`

	// The conversation this work came out of, when it came out of one, so the
	// board has a way back to the room instead of being a dead end.
	ThreadRoot string `json:"thread_root,omitempty"`

	// Artifacts is what this piece of work produced — this task's outputs and
	// its children's. Tree-wide rather than task-only because a parent that
	// split the job into three has produced nothing itself, and a pane that
	// says so is a pane nobody opens twice.
	Artifacts []coord.Artifact `json:"artifacts"`

	// Mail is what the agents deliberately filed against this task with
	// `bomclaw msg --task`. The exact link, and worth keeping separate from
	// what follows: a line an agent chose to file here means more than one that
	// merely happened at the same time.
	Mail []coord.Message `json:"mail"`

	// SideTalk is the conversation between this task's agents while it was
	// running, in their own DM rooms, that nobody filed against it. Inferred
	// from who is on the task and when it ran — which is why it is a separate
	// field and labelled as such on screen, not quietly mixed into Mail.
	//
	// It exists because that is where the real coordination has been happening:
	// agreeing a schema, naming a blocker, saying where the file landed.
	SideTalk []coord.Message `json:"side_talk"`

	// Project is the room this work belongs to, resolved so the screen can name
	// it and link to its folder. Empty when the task was filed under no project
	// — which is worth showing rather than hiding: it is why the run happened
	// in the agent's own directory instead of the project's.
	Project *coord.Channel `json:"project,omitempty"`

	// SessionID is the CLI conversation this task has been running in, across
	// all its runs. The board could see that a task had a session and offered
	// no way to open it — so "read what it actually did" meant finding the
	// session by name in another tab.
	SessionID string `json:"session_id,omitempty"`

	// Live is what the run is doing right now, when one is running HERE. The
	// task_runs row only says a run is open; a board that shows "running 0s"
	// for four minutes is telling you less than the log would.
	//
	// Empty when the run belongs to another gateway: this one can read the
	// shared row but not the other's session, and inventing an answer is worse
	// than admitting the board only sees its own work in this much detail.
	Live *LiveRun `json:"live,omitempty"`
}

// LiveRun is the part of a running turn a person wants while they wait.
type LiveRun struct {
	Agent     string `json:"agent"`
	LastTool  string `json:"last_tool,omitempty"`
	ToolCount int    `json:"tool_count"`
	StartedAt string `json:"started_at,omitempty"`
}

func handleTaskGet(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p taskIDParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	task, err := deps.Coord.GetTask(p.ID)
	if err != nil {
		return nil, err
	}
	events, err := deps.Coord.TaskEvents(p.ID)
	if err != nil {
		return nil, err
	}
	runs, err := deps.Coord.TaskRuns(p.ID)
	if err != nil {
		return nil, err
	}
	children, err := deps.Coord.Children(p.ID)
	if err != nil {
		return nil, err
	}
	inContext, err := deps.Coord.TasksInContext(task.ContextID)
	if err != nil {
		return nil, err
	}
	// Best effort: a detail pane that fails to open because a progress number
	// could not be read is worse than a detail pane without the number.
	contextOpen, contextRuns := 0, 0
	if prog, err := deps.Coord.ContextProgress(task.ContextID); err == nil {
		contextOpen, contextRuns = len(prog.Open), prog.Runs
	}
	// The conversation this task is part of: its own thread, its mention's,
	// or its parent's — a verify or a sub-task is discussed where the work
	// it belongs to was asked, and its private CLI session is not somewhere a
	// person can read the team's exchange.
	threadRoot, _, err := deps.Coord.ConversationThread(task)
	if err != nil {
		return nil, err
	}
	// A task recorded from a mention lives in its thread: that is where it was
	// asked, worked and answered, and there is no private session to open —
	// the CLI conversation is the thread's own. Until it is handed off to the
	// queue: from then its runs are the task runner's, under the task's id.
	sessionID := coord.TaskSessionID(task.ID)
	if task.Kind == coord.KindMention && !task.HandedOff() {
		sessionID = ""
	}
	var live *LiveRun
	if deps.Runs != nil {
		for _, r := range deps.Runs() {
			if r.TaskID == p.ID {
				live = &LiveRun{
					Agent: deps.AgentID, LastTool: r.LastTool,
					ToolCount: r.ToolCount, StartedAt: r.StartedAt,
				}
				break
			}
		}
	}
	// The whole tree's output, so a parent that only delegated still shows what
	// came back.
	artifacts, err := deps.Coord.ContextArtifacts(task.ContextID)
	if err != nil {
		return nil, err
	}
	mail, err := deps.Coord.TaskMail(p.ID)
	if err != nil {
		return nil, err
	}
	sideTalk, err := taskSideTalk(deps, task, children)
	if err != nil {
		return nil, err
	}
	var project *coord.Channel
	if task.ChannelID != "" {
		if c, err := deps.Coord.GetChannel(task.ChannelID); err == nil {
			project = c
		}
	}
	return json.Marshal(TaskDetail{
		Task: task, Events: events, Runs: runs, Children: children,
		Artifacts: artifacts, Mail: mail, SideTalk: sideTalk,
		Project: project, SessionID: sessionID,
		ContextCount: inContext, ContextCap: deps.Coord.MaxTasksPerContext(),
		ContextOpen: contextOpen, ContextRuns: contextRuns, ContextBudget: deps.Coord.RunsPerGoal(),
		ThreadRoot: threadRoot, Live: live,
	})
}

// SideTalkGrace is how far past a task's last movement its agents' conversation
// is still counted as being about it. A hand-off lands minutes after the run
// that produced it — cutting exactly at the task's clock would hide the reply
// that mattered.
const SideTalkGrace = 30 * time.Minute

// taskSideTalk finds what this task's agents said to each other while it ran.
//
// Participants come from the task and its children: the agent that asked, the
// ones that took it, and the ones a piece was handed to. Two agents
// coordinating have exactly one room, so the rooms are derivable — there is
// nothing to look up and nothing to keep in step.
func taskSideTalk(deps Deps, task *coord.Task, children []coord.Task) ([]coord.Message, error) {
	who := []string{task.CreatedBy, task.ClaimedBy, task.AssignedTo}
	for _, c := range children {
		who = append(who, c.CreatedBy, c.ClaimedBy, c.AssignedTo)
	}
	rooms := coord.DMRoomsAmong(who)
	if len(rooms) == 0 {
		return []coord.Message{}, nil
	}
	// Open work runs to now; finished work stops moving, and its window closes
	// with it plus the grace above.
	until := time.Time{}
	if task.State == coord.TaskCompleted || task.State == coord.TaskFailed ||
		task.State == coord.TaskCanceled || task.State == coord.TaskRejected {
		until = task.UpdatedAt.Add(SideTalkGrace)
	}
	return deps.Coord.MessagesIn(rooms, task.CreatedAt, until, 60)
}

type taskProjectParams struct {
	ID        string `json:"id"`
	ChannelID string `json:"channel_id"` // "" files it under no project
}

// handleTaskSetProject files a task under a project after the fact.
//
// The project is not a label. It is where the next run's working directory
// comes from, so a task in the wrong one produces its work in the wrong folder.
func handleTaskSetProject(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p taskProjectParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if p.ID == "" {
		return nil, fmt.Errorf("id is required")
	}
	if err := deps.Coord.SetTaskChannel(p.ID, p.ChannelID); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true})
}

type taskResumeParams struct {
	ID   string `json:"id"`
	More int    `json:"more,omitempty"`
}

// handleTaskResume reopens a task the system gave up on. A person's decision,
// from the dashboard, so it carries no fencing token.
func handleTaskResume(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p taskResumeParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	if err := deps.Coord.ResumeTask(p.ID, deps.AgentID, p.More); err != nil {
		return nil, err
	}
	deps.later(func() { NotifyAgents(deps.Coord, "", "", "about resumed "+p.ID) })
	return json.Marshal(map[string]bool{"resumed": true})
}

type taskUnblockParams struct {
	ID   string `json:"id"`
	Note string `json:"note,omitempty"`
}

// handleTaskUnblock answers a task the agent parked on a person and returns it
// to the queue.
//
// This is the admin page's half of `bomclaw task answer`. Until it existed the
// dashboard could only tell the operator to go and run that CLI command — a
// board full of "waiting on human" with nothing to click, which is most of what
// a control page is for.
//
// The note is the instruction, not a comment: UnblockTask appends it to the
// task's checkpoint, which taskPrompt feeds into the next run, so it is what
// the agent actually reads when it picks the work back up.
func handleTaskUnblock(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p taskUnblockParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	if p.ID == "" {
		return nil, fmt.Errorf("id is required")
	}

	// Read it before the unblock: afterwards assigned_to is what decides who to
	// ring, and the row has already moved on.
	task, err := deps.Coord.GetTask(p.ID)
	if err != nil {
		return nil, err
	}
	// The answer is recorded under the name of whoever gave it: with several
	// people in a workspace, "the owner said" is no longer always true.
	by := deps.AgentID
	if me := auth.IdentityFrom(ctx); me != nil && me.Username != "" {
		by = me.Username
	}
	// The operator answering a task that is waiting on an approval has
	// answered the approval: it is the same question, asked twice. Only the
	// operator — a member may answer the task, never the gate.
	if me := auth.IdentityFrom(ctx); me == nil || me.PlatformAdmin {
		if _, err := deps.Coord.AnswerApprovalsOf(p.ID, by, p.Note, time.Now(), deps.ApprovalTTL); err != nil {
			return nil, err
		}
	}
	if err := deps.Coord.UnblockTask(p.ID, by, p.Note); err != nil {
		return nil, err
	}

	// Ring whoever can take it: the agent it is addressed to, or everyone when
	// it is unassigned. Best effort — their poll finds it regardless.
	deps.later(func() { NotifyAgents(deps.Coord, task.AssignedTo, "", "about unblocked "+p.ID) })
	return json.Marshal(map[string]bool{"unblocked": true})
}

type taskCreateParams struct {
	Title      string `json:"title"`
	Body       string `json:"body,omitempty"`
	AssignedTo string `json:"assigned_to,omitempty"`
	Priority   int    `json:"priority,omitempty"`
	ParentID   string `json:"parent_id,omitempty"` // set: a child of that task, same rules as `bomclaw task sub`
	// ChannelID files the task under a project. A child ignores it and
	// inherits its parent's, because a piece of a task is the same work.
	ChannelID string `json:"channel_id,omitempty"`
	// Level is the ticket's size (epic | story | task); Backlog parks it
	// until tasks.start. See coord/ticket.go.
	Level   string `json:"level,omitempty"`
	Backlog bool   `json:"backlog,omitempty"`
}

func handleTaskCreate(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p taskCreateParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	n := coord.NewTask{
		CreatedBy:  deps.AgentID,
		AssignedTo: p.AssignedTo,
		Title:      p.Title,
		Body:       p.Body,
		Priority:   p.Priority,
		ChannelID:  p.ChannelID,
		Level:      p.Level,
		Backlog:    p.Backlog,
	}
	var task *coord.Task
	var err error
	if p.ParentID != "" {
		// A person adding a piece to a task in flight. It inherits the parent's
		// context and depth like a child the agent made, and counts against
		// the same open-children cap.
		task, err = deps.Coord.CreateSubTask(p.ParentID, deps.AgentID, n)
	} else {
		// Depth stays 0: a task created from the dashboard is a human starting
		// a chain, not an agent extending one.
		task, err = deps.Coord.CreateTask(n)
	}
	if err != nil {
		return nil, err
	}
	// Ring whoever can take it so the work starts now rather than at the next
	// poll. Best effort: the queue is the source of truth.
	deps.later(func() { NotifyTaskCreated(deps.Coord, task) })
	return json.Marshal(task)
}

// handleTaskStart moves a ticket out of the backlog into the queue — the
// dashboard's half of `bomclaw task start`, with the same gate: a refusal
// comes back as the error, naming what the ticket still lacks.
func handleTaskStart(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p taskIDParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	by := deps.AgentID
	if me := auth.IdentityFrom(ctx); me != nil && me.Username != "" {
		by = me.Username
	}
	task, err := deps.Coord.StartTask(p.ID, by)
	if err != nil {
		return nil, err
	}
	deps.later(func() { NotifyTaskCreated(deps.Coord, task) })
	return json.Marshal(task)
}

type taskReviewParams struct {
	ID string `json:"id"`
	// PR is the PR's link, https://github.com/<owner>/<repo>/pull/<n> — a
	// number alone is the CLI's convenience, not the API's. Clear takes the
	// task out of review instead; the two do not go together.
	PR    string `json:"pr,omitempty"`
	Clear bool   `json:"clear,omitempty"`
}

// handleTaskReview is the dashboard's half of `bomclaw task review`: the
// ticket's PR is waiting for a review (stage review), or — with clear — no
// longer is. The task's state is not touched; `task done` ends the review.
func handleTaskReview(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p taskReviewParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	by := deps.AgentID
	if me := auth.IdentityFrom(ctx); me != nil && me.Username != "" {
		by = me.Username
	}
	if p.Clear && strings.TrimSpace(p.PR) != "" {
		return nil, fmt.Errorf("invalid params: pr and clear do not go together — one marks a review, the other ends it")
	}
	var (
		task *coord.Task
		err  error
	)
	if p.Clear {
		task, err = deps.Coord.ClearTaskReview(p.ID, by)
	} else {
		task, err = deps.Coord.SetTaskReview(p.ID, by, p.PR)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(task)
}

// personOf names the person behind a dashboard call: their username, or
// "owner" for the operator's own session, which carries no account.
func personOf(ctx context.Context) string {
	if me := auth.IdentityFrom(ctx); me != nil && me.Username != "" {
		return me.Username
	}
	return "owner"
}

func handleTaskCancel(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p taskIDParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	// Cancelling a parent takes its unfinished children with it; the count
	// comes back so the dashboard can say what actually stopped.
	children, err := deps.Coord.CancelTaskByPerson(p.ID, personOf(ctx))
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"canceled": true, "children_canceled": len(children)})
}

// --- shared notes ----------------------------------------------------------

type notesListParams struct {
	Search          string `json:"search,omitempty"`
	Kind            string `json:"kind,omitempty"`
	IncludeReplaced bool   `json:"include_replaced,omitempty"`
	Limit           int    `json:"limit,omitempty"`
}

func handleNotesList(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p notesListParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("invalid params: %w", err)
		}
	}
	var (
		notes []coord.Note
		err   error
	)
	if p.Search != "" {
		notes, err = deps.Coord.SearchNotes(p.Search, deps.AgentID, p.Limit)
	} else {
		notes, err = deps.Coord.ListNotes(coord.NoteFilter{
			Scope: deps.AgentID, Kind: p.Kind,
			IncludeReplaced: p.IncludeReplaced, Limit: p.Limit,
		})
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(notes)
}

type noteAddParams struct {
	Title      string `json:"title"`
	Body       string `json:"body,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Tags       string `json:"tags,omitempty"`
	Supersedes string `json:"supersedes,omitempty"`
}

func handleNoteAdd(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p noteAddParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	note, err := deps.Coord.AddNote(coord.NewNote{
		Author: deps.AgentID, Kind: p.Kind, Title: p.Title,
		Body: p.Body, Tags: p.Tags, Supersedes: p.Supersedes,
	})
	if err != nil {
		return nil, err
	}
	// Keep the markdown copy agents read in step with the database. The note
	// is already committed, so a render failure is reported, not fatal.
	if err := deps.Coord.WriteNotesFile(deps.NotesFile); err != nil {
		log.Printf("gateway: note saved but NOTES.md not rewritten: %v", err)
	}
	return json.Marshal(note)
}

// --- inter-agent messages --------------------------------------------------

type messagesListParams struct {
	// Inbox restricts the listing to messages addressed to this agent;
	// otherwise the whole cross-agent conversation is returned.
	Inbox      bool `json:"inbox,omitempty"`
	UnreadOnly bool `json:"unread_only,omitempty"`
	Limit      int  `json:"limit,omitempty"`
}

func handleMessagesList(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p messagesListParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("invalid params: %w", err)
		}
	}
	var (
		msgs []coord.Message
		err  error
	)
	if p.Inbox {
		msgs, err = deps.Coord.Inbox(deps.AgentID, p.UnreadOnly, p.Limit)
	} else {
		msgs, err = deps.Coord.RecentMessages(p.Limit)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(msgs)
}

type messageSendParams struct {
	To     string `json:"to"`
	Body   string `json:"body"`
	TaskID string `json:"task_id,omitempty"`
}

func handleMessageSend(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p messageSendParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	if p.To == "" || p.Body == "" {
		return nil, fmt.Errorf("to and body are required")
	}
	msg, err := deps.Coord.SendMessage(deps.AgentID, p.To, p.TaskID, p.Body)
	if err != nil {
		return nil, err
	}
	return json.Marshal(msg)
}

// memberTasks is a workspace member's board: the tasks of every room of their
// workspace they can read, newest first, as the operator's board orders them.
func memberTasks(db *coord.DB, me *auth.Identity, f coord.TaskFilter) ([]coord.Task, error) {
	rooms, err := db.ListWorkspaceChannels(me.WorkspaceID, me.AccountID)
	if err != nil {
		return nil, err
	}
	out := []coord.Task{}
	for _, c := range rooms {
		if ok, err := db.CanReadChannel(c.ID, me.AccountID); err != nil || !ok {
			continue
		}
		f.ChannelID = c.ID
		ts, err := db.ListTasks(f)
		if err != nil {
			return nil, err
		}
		out = append(out, ts...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}
