package session

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// Session holds per-chat conversation state for the claude CLI subprocess.
type Session struct {
	ID              string    `json:"id"`
	ChatID          int64     `json:"chat_id"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	ClaudeSessionID string    `json:"claude_session_id,omitempty"`
	Provider        string    `json:"provider,omitempty"` // CLI that owns ClaudeSessionID ("claude", "codex")
	Account         string    `json:"account,omitempty"`  // credential pool entry this session is pinned to
	// Workspace is where this conversation's CLI runs. Empty means the agent's
	// own workspace — which is right for a chat and wrong for a project: work
	// on a project belongs in the project's folder, where the other agents and
	// the person will look for it.
	//
	// Not persisted: it is derived from the room the turn is answering, and a
	// stale value would silently run a project's work somewhere else.
	Workspace string `json:"-"`
	// Env is what the CLI this turn spawns should see beyond the gateway's own
	// environment. A task run puts the task and its project here, so a
	// `bomclaw task new` the agent runs inside that turn can default to the
	// project the work already belongs to.
	//
	// Per session rather than os.Setenv because a gateway runs several turns at
	// once — a chat, a mention, one or more tasks — and a process-wide variable
	// would hand one turn's task id to another turn's CLI.
	//
	// Not persisted, for the same reason as Workspace: it describes this run.
	Env map[string]string `json:"-"`
	// TraceTags is what this conversation IS, for the trace of every turn it
	// runs. A channel turn carries its room and the line that summoned it, so a
	// message in the room can be opened as the trace it produced; a chat turn
	// carries nothing and the field stays empty.
	//
	// Not persisted: it describes where the session came from this run, and a
	// session adopted by another lane would otherwise wear the old lane's tags.
	TraceTags    []string `json:"-"`
	MessageCount int      `json:"message_count"`
	InputTokens  int      `json:"input_tokens"`
	OutputTokens int      `json:"output_tokens"`
	// Prompt-cache traffic and the CLI's own cost figure, summed like the
	// token counts. Not persisted: a trace span reads the delta across one
	// call, which is all anything here needs.
	CacheReadTokens  int     `json:"-"`
	CacheWriteTokens int     `json:"-"`
	CostUSD          float64 `json:"-"`
	CompactSummary   string  `json:"compact_summary,omitempty"`
	Label            string  `json:"label,omitempty"`
	Seq              int     `json:"seq"`
	MemoryFlushed    bool    `json:"memory_flushed,omitempty"` // threshold flush already ran this session

	mu           sync.Mutex `json:"-"`
	currentTrace string

	// onSessionID is told the CLI session id the moment the CLI names one
	// (OnSessionID). Not persisted: it belongs to the turn in flight.
	onSessionID func(id string)
	// pid is the CLI process of the turn in flight, 0 between turns. It is
	// also its process group (execution.Detach).
	pid int

	// effort overrides the CLI's --effort for this session's next turns: the
	// router's choice (internal/router). meter is told every API call's
	// usage as it happens, so a turn can be stopped at its credit cap. Both
	// describe this run and are not persisted.
	effort string
	meter  func(model string, input, output, cacheRead, cacheWrite, context int)
	// sandbox is who this session's turns are when they run in a customer
	// workspace's sandbox; zero = not sandboxed (the operator's own).
	sandbox SandboxScope
	host    SandboxScope
	// persona is the workspace agent this session's turns speak as, when
	// it is one (gateway/hosted.go); zero = the gateway's own agent.
	persona  Persona
	cancelFn func() `json:"-"`

	// lastContextTokens is the context size of the most recent CLI call
	// (input + cache tokens). In-memory only — after a restart the threshold
	// flush simply re-arms on the next turn.
	lastContextTokens int `json:"-"`

	// compactions counts how often the CLI compacted this conversation while
	// this process watched, and lastCompaction is the latest. In-memory only:
	// a caller compares the count before and after its turn.
	compactions    int
	lastCompaction Compaction

	// freshPrompt: see SetFreshPrompt.
	freshPrompt string

	// Live run state (not persisted) — populated while a request is executing
	// so /status can report what the agent is currently doing.
	runningSince time.Time `json:"-"`
	currentTask  string    `json:"-"`
	lastTool     string    `json:"-"`
	lastToolAt   time.Time `json:"-"`
	runToolCount int       `json:"-"`
}

// RunInfo is a snapshot of the live execution state for status reporting.
type RunInfo struct {
	Running     bool
	StartedAt   time.Time
	CurrentTask string
	LastTool    string
	LastToolAt  time.Time
	ToolCount   int
}

// SessionSnapshot is a mutex-free copy of session fields for persistence.
type SessionSnapshot struct {
	ID              string
	ChatID          int64
	CreatedAt       time.Time
	UpdatedAt       time.Time
	ClaudeSessionID string
	Provider        string
	Account         string
	MessageCount    int
	InputTokens     int
	OutputTokens    int
	CompactSummary  string
	Label           string
	Seq             int
	MemoryFlushed   bool
	// Workspace is the customer workspace the session's turns ran for, ""
	// for the operator's own (the sandbox scope of its latest turn).
	Workspace string
}

// ChannelChatID is the chat every room thread's session is filed under. It
// namespaces those sessions away from real Telegram chats (any int64, group
// chats negative) and from task sessions (-1).
const ChannelChatID int64 = -2

// TaskChatID is the chat task sessions are filed under.
const TaskChatID int64 = -1

// LaneKey names the conversation this session belongs to: the turn engine
// runs one turn at a time per lane, and lanes side by side.
//
// A room thread is a conversation of its own, so its lane is its session
// ("th:ch_<thread>", with a hosted agent's id when one speaks there). Every
// other session is its chat's: the owner's Direct room runs on the session of
// their Telegram chat, and the two are one conversation, one lane.
func (s *Session) LaneKey() string {
	if s.ChatID == ChannelChatID {
		return "th:" + s.ID
	}
	return fmt.Sprintf("tg:%d", s.ChatID)
}

func New(chatID int64) *Session {
	now := time.Now()
	return &Session{
		ID:        fmt.Sprintf("chat_%d", chatID),
		ChatID:    chatID,
		CreatedAt: now,
		UpdatedAt: now,
	}
}

// NewWithSeq creates a session with a sequence number.
// ID format: chat_<chatID>_<seq> (e.g. chat_123_1).
func NewWithSeq(chatID int64, seq int) *Session {
	now := time.Now()
	return &Session{
		ID:        fmt.Sprintf("chat_%d_%d", chatID, seq),
		ChatID:    chatID,
		Seq:       seq,
		CreatedAt: now,
		UpdatedAt: now,
	}
}

// GetSessionID returns the claude CLI session ID, or "" if not started yet.
func (s *Session) GetSessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ClaudeSessionID
}

// SetSessionID stores the CLI session/thread ID returned on the first message.
func (s *Session) SetSessionID(id string) {
	s.mu.Lock()
	changed := id != "" && id != s.ClaudeSessionID
	s.ClaudeSessionID = id
	s.UpdatedAt = time.Now()
	fn := s.onSessionID
	s.mu.Unlock()
	if changed && fn != nil {
		fn(id)
	}
}

// SetPID records the CLI process of the turn now running; 0 when it ends.
func (s *Session) SetPID(pid int) {
	if s == nil {
		return // a bare call with no session
	}
	s.mu.Lock()
	s.pid = pid
	s.mu.Unlock()
}

// PID is the CLI process of the turn running on this session, 0 if none.
func (s *Session) PID() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pid
}

// OnSessionID asks to be told when the CLI names a new session id for this
// session, while a turn runs; nil stops it. A room turn writes the id down at
// once, so a turn cut off by a restart — the first of its thread included —
// resumes the same conversation rather than starting over.
func (s *Session) OnSessionID(fn func(id string)) {
	s.mu.Lock()
	s.onSessionID = fn
	s.mu.Unlock()
}

// GetProvider returns the CLI that owns the stored session ID. Empty means the
// session predates provider tracking — callers treat that as "claude".
func (s *Session) GetProvider() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Provider == "" {
		return "claude"
	}
	return s.Provider
}

// SetProvider records which CLI produced the stored session ID. A session
// started by one CLI cannot be resumed by another, so the chat client compares
// this against its own name and starts fresh on a mismatch.
func (s *Session) SetProvider(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Provider = name
	s.UpdatedAt = time.Now()
}

// SetWorkspace points this conversation's CLI at a directory. Call it before
// the turn; the clients read it when they spawn.
func (s *Session) SetWorkspace(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Workspace = dir
}

// SetTraceTags records what this conversation is, for its turns' traces.
func (s *Session) SetTraceTags(tags ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.TraceTags = tags
}

// AddTraceTags appends tags to the ones the session already has.
func (s *Session) AddTraceTags(tags ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.TraceTags = append(append([]string(nil), s.TraceTags...), tags...)
}

// SetEffort sets the CLI effort for this session's turns ("" = the agent's).
func (s *Session) SetEffort(e string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.effort = e
}

// Effort is the session's CLI effort override, "" when none.
func (s *Session) Effort() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.effort
}

// SandboxScope is who a sandboxed turn is: the gateway scopes its tools and
// connectors by it.
type SandboxScope struct {
	Workspace string
	Channel   string
	Requester string // account that asked; "" for schedules and agents
	Task      string
}

// SetSandboxScope marks the session's turns as a customer workspace's, to be
// run in its sandbox (zero = the operator's own, unsandboxed).
func (s *Session) SetSandboxScope(sc SandboxScope) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sandbox = sc
}

// SetHostScope is who an unsandboxed turn (the operator's own, w_default)
// is, for its connector gateway token (sandbox.Manager.HostToken).
func (s *Session) SetHostScope(sc SandboxScope) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.host = sc
}

// HostScope is an unsandboxed turn's scope; Workspace "" = none.
func (s *Session) HostScope() SandboxScope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.host
}

// SandboxScope is who the turn is in its sandbox; Workspace "" = not sandboxed.
func (s *Session) SandboxScope() SandboxScope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sandbox
}

// Persona is a workspace's own agent (coord.HostedAgent) a turn speaks as.
// The gateway running the turn is only its carrier: the trace, the sandbox's
// home and the instructions are the agent's.
type Persona struct {
	AgentID string
	Handle  string
	Name    string
	// Prompt is the instructions the workspace's admins wrote for it.
	Prompt string
	// Transcripts is where its turns' transcripts go (agents/<id>/transcripts).
	Transcripts string
}

// SetPersona makes this session's turns the hosted agent p's.
func (s *Session) SetPersona(p Persona) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.persona = p
}

// Persona is the hosted agent this session speaks as; AgentID "" = none.
func (s *Session) Persona() Persona {
	if s == nil {
		return Persona{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.persona
}

// SandboxWorkspace is the workspace whose sandbox the turn runs in, or "".
func (s *Session) SandboxWorkspace() string { return s.SandboxScope().Workspace }

// SetMeter sets what is told each API call's usage during a turn (nil = no one).
func (s *Session) SetMeter(fn func(model string, input, output, cacheRead, cacheWrite, context int)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.meter = fn
}

// Meter reports one API call's usage to the session's meter, if it has one.
func (s *Session) Meter(model string, input, output, cacheRead, cacheWrite, context int) {
	s.mu.Lock()
	fn := s.meter
	s.mu.Unlock()
	if fn != nil {
		fn(model, input, output, cacheRead, cacheWrite, context)
	}
}

// GetTraceTags returns the tags every turn on this session is recorded with.
func (s *Session) GetTraceTags() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.TraceTags...)
}

// SetEnv adds one variable to what this conversation's CLI is spawned with.
// Call it before the turn; the clients read it when they spawn.
func (s *Session) SetEnv(key, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Env == nil {
		s.Env = map[string]string{}
	}
	s.Env[key] = value
}

// GetEnv returns this conversation's extra environment as KEY=VALUE lines,
// ready to append to a command's own environment. Nil when there is none.
func (s *Session) GetEnv() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.Env) == 0 {
		return nil
	}
	out := make([]string, 0, len(s.Env))
	for k, v := range s.Env {
		out = append(out, k+"="+v)
	}
	sort.Strings(out) // deterministic, so a test can read it
	return out
}

// GetWorkspace returns the directory this conversation runs in, or "" for the
// agent's own.
func (s *Session) GetWorkspace() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Workspace
}

// GetAccount returns the credential pool entry this session is pinned to.
// Empty means it was started before a pool existed, or with none configured —
// the ambient credentials.
func (s *Session) GetAccount() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Account
}

// SetAccount pins the session to a pool entry. Called once, when the CLI
// session is created: both backends store the conversation inside the
// account's own directory, so this is the only place it can ever be read from.
func (s *Session) SetAccount(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Account = name
	s.UpdatedAt = time.Now()
}

// IncrementMessages increments the turn counter after each exchange.
func (s *Session) IncrementMessages() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.MessageCount++
	s.UpdatedAt = time.Now()
}

// GetMessageCount returns the number of turns exchanged.
func (s *Session) GetMessageCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.MessageCount
}

// AddTokens records token usage from a run.
func (s *Session) AddTokens(input, output int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.InputTokens += input
	s.OutputTokens += output
	s.UpdatedAt = time.Now()
}

// SetCurrentTrace records the trace of the turn now running, so whatever the
// turn spawns (a task record of a mention) can point at it.
//
// The id also goes into the CLI's environment as BOMCLAW_TRACE_ID, so a task
// the turn creates with `bomclaw task create` records where it came from.
func (s *Session) SetCurrentTrace(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.currentTrace = id
	if id != "" {
		if s.Env == nil {
			s.Env = map[string]string{}
		}
		s.Env["BOMCLAW_TRACE_ID"] = id
	}
}

// CurrentTrace is the trace of the turn now running, or "".
func (s *Session) CurrentTrace() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.currentTrace
}

// AddUsage records prompt-cache tokens and cost from a run.
func (s *Session) AddUsage(cacheRead, cacheWrite int, costUSD float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.CacheReadTokens += cacheRead
	s.CacheWriteTokens += cacheWrite
	s.CostUSD += costUSD
}

// Usage returns the running cache and cost totals for this session.
func (s *Session) Usage() (cacheRead, cacheWrite int, costUSD float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.CacheReadTokens, s.CacheWriteTokens, s.CostUSD
}

// Tokens returns the running input/output totals for this session.
func (s *Session) Tokens() (input, output int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.InputTokens, s.OutputTokens
}

// GetLabel returns the human-readable session label.
func (s *Session) GetLabel() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Label
}

// SetLabel sets the human-readable session label.
func (s *Session) SetLabel(label string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Label = label
	s.UpdatedAt = time.Now()
}

// Reset clears conversation history by forgetting the CLI session ID.
// The next message will start a fresh claude session.
func (s *Session) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ClaudeSessionID = ""
	s.Provider = ""
	// The CLI session is gone, so the pin that pointed at where it lived must
	// go too: the next turn picks an account fresh.
	s.Account = ""
	s.MessageCount = 0
	s.MemoryFlushed = false
	s.lastContextTokens = 0
	s.UpdatedAt = time.Now()
}

// LastActivity returns when the session last saw a turn or state change.
func (s *Session) LastActivity() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.UpdatedAt
}

// SetLastContextTokens records the context size of the most recent CLI call.
func (s *Session) SetLastContextTokens(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastContextTokens = n
}

// LastContextTokens returns the context size of the most recent CLI call.
func (s *Session) LastContextTokens() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastContextTokens
}

// Compaction is one compaction of a conversation: its size before and after,
// in tokens.
type Compaction struct{ Before, After int }

// NoteCompaction records that the CLI compacted this conversation, by itself or
// asked to. What earlier turns said is now only what its summary kept.
func (s *Session) NoteCompaction(before, after int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.compactions++
	s.lastCompaction = Compaction{Before: before, After: after}
}

// Compactions is how many compactions this session has seen.
func (s *Session) Compactions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.compactions
}

// LastCompaction is the latest of them.
func (s *Session) LastCompaction() Compaction {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastCompaction
}

// SetFreshPrompt leaves the prompt a turn needs should its conversation turn
// out to be gone and a new one start: the turn's own prompt may lean on what
// the old conversation held. "" when it does not. Also sent when the turn had to
// wait for a compaction, whose summary may have dropped it.
func (s *Session) SetFreshPrompt(p string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.freshPrompt = p
}

// FreshPrompt is what SetFreshPrompt left.
func (s *Session) FreshPrompt() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.freshPrompt
}

// MarkMemoryFlushed records that the threshold-triggered memory flush ran,
// so it fires at most once per session. Cleared by Reset.
func (s *Session) MarkMemoryFlushed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.MemoryFlushed = true
}

// IsMemoryFlushed reports whether the threshold flush already ran.
func (s *Session) IsMemoryFlushed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.MemoryFlushed
}

// MarkRunning records that a request has started executing for this session.
// task is a short label describing the current user prompt.
func (s *Session) MarkRunning(task string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runningSince = time.Now()
	s.currentTask = task
	s.lastTool = ""
	s.lastToolAt = time.Time{}
	s.runToolCount = 0
}

// MarkIdle clears the live run state when a request finishes.
func (s *Session) MarkIdle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runningSince = time.Time{}
	s.currentTask = ""
	s.lastTool = ""
	s.lastToolAt = time.Time{}
	s.runToolCount = 0
}

// IsRunning reports whether a request is currently executing.
func (s *Session) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.runningSince.IsZero()
}

// NoteTool records the most recent tool invocation during the live run.
func (s *Session) NoteTool(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runningSince.IsZero() {
		return
	}
	s.lastTool = name
	s.lastToolAt = time.Now()
	s.runToolCount++
}

// RunInfo returns a snapshot of the live execution state.
func (s *Session) RunInfo() RunInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return RunInfo{
		Running:     !s.runningSince.IsZero(),
		StartedAt:   s.runningSince,
		CurrentTask: s.currentTask,
		LastTool:    s.lastTool,
		LastToolAt:  s.lastToolAt,
		ToolCount:   s.runToolCount,
	}
}

// SetCancel stores a cancel function for the current in-flight request.
func (s *Session) SetCancel(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancelFn = fn
}

// Cancel cancels the current in-flight request if any.
func (s *Session) Cancel() {
	s.mu.Lock()
	fn := s.cancelFn
	s.cancelFn = nil
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// Snapshot returns a mutex-free copy of all session fields for safe persistence.
func (s *Session) Snapshot() SessionSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return SessionSnapshot{
		ID:              s.ID,
		ChatID:          s.ChatID,
		CreatedAt:       s.CreatedAt,
		UpdatedAt:       s.UpdatedAt,
		ClaudeSessionID: s.ClaudeSessionID,
		Provider:        s.Provider,
		Account:         s.Account,
		MessageCount:    s.MessageCount,
		InputTokens:     s.InputTokens,
		OutputTokens:    s.OutputTokens,
		CompactSummary:  s.CompactSummary,
		Label:           s.Label,
		Seq:             s.Seq,
		MemoryFlushed:   s.MemoryFlushed,
		Workspace:       s.sandbox.Workspace,
	}
}

// NewFromDB creates a Session from database fields (used by SQLite store).
func NewFromDB(id string, chatID int64, created, updated time.Time, claudeSessionID string, msgCount, inTok, outTok int, compactSummary, label string, seq int, memoryFlushed bool) *Session {
	return &Session{
		ID:              id,
		ChatID:          chatID,
		CreatedAt:       created,
		UpdatedAt:       updated,
		ClaudeSessionID: claudeSessionID,
		MessageCount:    msgCount,
		InputTokens:     inTok,
		OutputTokens:    outTok,
		CompactSummary:  compactSummary,
		Label:           label,
		Seq:             seq,
		MemoryFlushed:   memoryFlushed,
	}
}

// GetCompactSummary returns the persisted compaction summary.
func (s *Session) GetCompactSummary() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.CompactSummary
}

// SetCompactSummary stores a compaction summary for persistence.
func (s *Session) SetCompactSummary(summary string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.CompactSummary = summary
	s.UpdatedAt = time.Now()
}
