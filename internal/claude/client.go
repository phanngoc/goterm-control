package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ngocp/goterm-control/internal/egress"
	"github.com/ngocp/goterm-control/internal/sandbox"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ngocp/goterm-control/internal/plugins"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/credentials"
	"github.com/ngocp/goterm-control/internal/execution"
	"github.com/ngocp/goterm-control/internal/fsguard"
	"github.com/ngocp/goterm-control/internal/models"
	"github.com/ngocp/goterm-control/internal/session"
	"github.com/ngocp/goterm-control/internal/tools"
)

// claudeBin is the name of the Claude Code CLI binary.
const claudeBin = "claude"

// envVarsToRemove are cleared before spawning so the CLI uses its own
// OAuth subscription instead of the API key (matches openclaw CLAUDE_CLI_CLEAR_ENV).
var envVarsToRemove = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_API_KEY_OLD"}

// emptyMCPConfig prevents the CLI from loading user MCP servers (Serena, etc.)
// which would cause browser popups and unnecessary overhead.
const emptyMCPConfig = `{"mcpServers":{}}`

// StreamCallbacks lets the bot layer react to Claude events.
// Aliased to the shared type so the bot can hold any chat.Client.
type StreamCallbacks = chat.StreamCallbacks

// Client wraps the claude CLI subprocess.
type Client struct {
	systemPrompt string
	// systemExtra is re-read every turn; see chat.Deps.SystemExtra.
	systemExtra func(workspace string) string
	// plugins is re-read every turn too; see chat.Deps.Plugins.
	plugins   func(workspace string) *plugins.Kit
	workspace string // working directory for the CLI subprocess
	pool      *credentials.Pool
	// settingSources and effort become --setting-sources and --effort; see
	// isolationArgs.
	settingSources string
	effort         string
	// disallowed and bashOutputMax: see SetEconomy.
	disallowed    []string
	exploreModel  string // see SetExploreModel
	bashOutputMax int
	// live maps a session id to its turn in flight, for Steer (steer.go).
	live sync.Map
}

// New creates a Claude client backed by the claude CLI subprocess.
// The CLI manages its own auth and tools; we only need the system prompt.
// workspace sets the CLI's working directory so created files land in the
// right place instead of the bot's own source directory.
func New(systemPrompt string, executor *tools.Executor) *Client {
	log.Printf("claude: subprocess client initialized")
	return &Client{
		systemPrompt: systemPrompt,
	}
}

// SetPool attaches the credential pool this client rotates sessions across.
// Nil, or an empty pool, keeps the previous behaviour exactly: run on whatever
// credentials the process already has.
func (c *Client) SetPool(p *credentials.Pool) { c.pool = p }

// account resolves which credential this session runs under, pinning one on
// the first turn. The pin is permanent for the session because the CLI stores
// the conversation inside the account's own config directory — resuming it
// from a different account would silently start a new one.
func (c *Client) account(sess *session.Session) (credentials.Account, error) {
	if c.pool.Empty() {
		return credentials.Account{}, nil
	}
	pinned := sess.GetAccount()
	acct, err := c.pool.PickFor(pinned, sess.GetSessionID())
	if err != nil {
		return credentials.Account{}, err
	}
	if pinned == "" && acct.Name != "" {
		// A session on the rotation pins to the rotation, not to whichever
		// account it happened to start on (see credentials.GroupPin).
		sess.SetAccount(c.pool.PinFor(acct))
		c.pool.MarkStarted(acct.Name)
		log.Printf("claude: session %s pinned to account %s", sess.ID, acct.Name)
	}
	return acct, nil
}

// recordOutcome feeds the pool this turn's result. Cancellation is the user
// stopping the agent, not the account failing, so it is not held against it.
func (c *Client) recordOutcome(acct credentials.Account, err error) {
	if c.pool.Empty() || acct.Name == "" {
		return
	}
	switch {
	case err == nil:
		c.pool.MarkSuccess(acct.Name)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		// not the account's fault
	default:
		c.pool.MarkFailure(acct.Name, err)
	}
}

// SetIsolation sets which settings files a turn loads and the effort it runs
// at. Empty values leave the CLI's own defaults.
func (c *Client) SetIsolation(settingSources, effort string) {
	c.settingSources = strings.TrimSpace(settingSources)
	c.effort = strings.TrimSpace(effort)
}

// SetEconomy sets what keeps a turn's context small: the CLI's own tools an
// agent here has no use for, and how much of a command's output goes into the
// conversation (0 or less leaves the CLI's default for either).
func (c *Client) SetEconomy(disallowedTools []string, bashOutputMaxChars int) {
	c.disallowed = disallowedTools
	c.bashOutputMax = bashOutputMaxChars
}

// SetExploreModel sets the model the Explore subagent reads on (explore.go);
// "" or "inherit" leaves the CLI's own Explore.
func (c *Client) SetExploreModel(model string) { c.exploreModel = strings.TrimSpace(model) }

// economyArgs leaves the disallowed tools out of the request altogether: a
// denied tool's description is not sent. Measured against CLI 2.1.357, the
// five in config.DefaultDisallowedTools are 5k of the 19k tokens every
// conversation begins with.
//
// One comma-separated value in the "=" form: the flag takes any number of
// values and would swallow whatever came after it.
func economyArgs(disallowed []string) []string {
	if len(disallowed) == 0 {
		return nil
	}
	return []string{"--disallowedTools=" + strings.Join(disallowed, ",")}
}

// cliSettings is the one --settings value: the plugins' hooks, when there are
// any, and the cap on command output. The CLI writes a longer output to a file
// and gives the model its beginning and the file's path.
func cliSettings(hooks string, bashOutputMax int) string {
	if bashOutputMax <= 0 {
		return hooks
	}
	m := map[string]any{}
	if hooks != "" {
		if err := json.Unmarshal([]byte(hooks), &m); err != nil {
			return hooks // never trade a plugin's hook for a smaller context
		}
	}
	m["bashOutputMaxChars"] = bashOutputMax
	b, err := json.Marshal(m)
	if err != nil {
		return hooks
	}
	return string(b)
}

// RefreshesSystemPrompt tells the turn engine to hand this client memory on
// every turn; see chat.SystemPromptRefresher.
func (c *Client) RefreshesSystemPrompt() bool { return true }

// RunsSandboxed: claude runs a customer workspace's turn in its sandbox
// whenever the gateway has one (chat.SandboxRunner).
func (c *Client) RunsSandboxed() bool { return activeSandbox.Load() != nil }

// isolationArgs keeps the operator's own Claude Code setup out of the agent's
// turns.
//
// Without --setting-sources the CLI loads the user settings of whoever runs
// the gateway: their ~/.claude/CLAUDE.md and everything it imports, their
// hooks, their plugins, their effort level. Measured on the machine this was
// written on (CLI 2.1.327): one empty prompt carried 59,191 prompt tokens with
// the default sources and 22,727 with "project,local" — 36k tokens of a
// personal coding framework in front of every agent turn, re-cached with
// every new session, and a Stop hook of the operator's firing after each one.
// The project and local files stay: a workspace's deny rules and a project's
// own CLAUDE.md are the agent's business.
//
// Effort is the other thing the user settings were silently supplying, so it
// has a setting of its own.
func isolationArgs(settingSources, effort string) []string {
	var args []string
	if settingSources != "" {
		args = append(args, "--setting-sources", settingSources)
	}
	if effort != "" {
		args = append(args, "--effort", effort)
	}
	return args
}

// activeSandbox runs customer workspaces' turns isolated (internal/sandbox);
// nil = off. Process-wide, like fsguard: set once at startup.
var activeSandbox atomic.Pointer[sandbox.Manager]

// UseSandbox turns the customer-turn sandbox on (nil turns it off).
func UseSandbox(m *sandbox.Manager) { activeSandbox.Store(m) }

// SetWorkspace sets the working directory for spawned CLI processes.
func (c *Client) SetWorkspace(dir string) {
	c.workspace = dir
}

// Name identifies this provider in session storage.
func (c *Client) Name() string { return ProviderName }

// ProviderName is the session-storage key for the Claude CLI provider.
const ProviderName = "claude"

// --- stream-json event types from claude CLI ---

type streamEvent struct {
	// TotalCostUSD is the CLI's own figure for the call, on the result line.
	TotalCostUSD float64 `json:"total_cost_usd,omitempty"`

	Type      string      `json:"type"`
	Message   *cliMessage `json:"message,omitempty"`
	SessionID string      `json:"session_id,omitempty"`
	Result    string      `json:"result,omitempty"`
	IsError   bool        `json:"is_error,omitempty"`
	Errors    []string    `json:"errors,omitempty"`
	Usage     *cliUsage   `json:"usage,omitempty"`
	// Event is set on "stream_event" lines (--include-partial-messages).
	Event *cliStreamEvent `json:"event,omitempty"`
	// ParentToolUseID is set on lines that belong to a subagent the model
	// started, and empty on the conversation's own.
	ParentToolUseID string `json:"parent_tool_use_id,omitempty"`
	// TTFTMs is the CLI's own time-to-first-token for the call, on the
	// message_start stream event.
	TTFTMs int `json:"ttft_ms,omitempty"`
	// UserMessageUUIDs, on a result line, are the input messages that result
	// answers (steer.go).
	UserMessageUUIDs []string `json:"user_message_uuids,omitempty"`
	// ModelUsage, on a result line, is the call's usage per model — the
	// agent's and every other model the CLI called, a goal's judge among
	// them. Usage covers the agent's own calls only.
	ModelUsage map[string]cliModelUsage `json:"modelUsage,omitempty"`

	// Subtype tells "system" lines apart: init, background_tasks_changed,
	// task_notification… (steer.go reads the last three). On "init", Tools
	// and MCPServers say what the CLI came up with. Raw, decoded only there:
	// a field of the wrong shape on some other line must not cost that line.
	Subtype    string          `json:"subtype,omitempty"`
	Tools      json.RawMessage `json:"tools,omitempty"`
	MCPServers json.RawMessage `json:"mcp_servers,omitempty"`
	// ClaudeCodeVersion is on the init line.
	ClaudeCodeVersion string `json:"claude_code_version,omitempty"`
	// Tasks, on a background_tasks_changed line, is every background task
	// still running.
	Tasks []struct {
		TaskType string `json:"task_type"`
	} `json:"tasks,omitempty"`
	// CompactMetadata, on a compact_boundary line, is the conversation's
	// size before and after the CLI compacted it.
	CompactMetadata *struct {
		PreTokens  int `json:"pre_tokens"`
		PostTokens int `json:"post_tokens"`
	} `json:"compact_metadata,omitempty"`
}

// mcpReport is the "init" line's account of the call's MCP servers and
// tools, as a chat.TraceMCP event; ok is false when it carries none.
func (ev *streamEvent) mcpReport() (chat.TraceEvent, bool) {
	if ev.Subtype != "init" || (len(ev.Tools) == 0 && len(ev.MCPServers) == 0) {
		return chat.TraceEvent{}, false
	}
	out := chat.TraceEvent{Kind: chat.TraceMCP, MCPStatus: map[string]string{}}
	_ = json.Unmarshal(ev.Tools, &out.Tools)
	var servers []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	_ = json.Unmarshal(ev.MCPServers, &servers)
	for _, s := range servers {
		out.MCPStatus[s.Name] = s.Status
	}
	return out, true
}

// cliModelUsage is one model's share of a call, on the result line.
type cliModelUsage struct {
	InputTokens              int `json:"inputTokens"`
	OutputTokens             int `json:"outputTokens"`
	CacheReadInputTokens     int `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int `json:"cacheCreationInputTokens"`
}

// cliStreamEvent is the raw API event the CLI forwards with
// --include-partial-messages: thinking and text deltas as the model writes
// them. The whole block still arrives afterwards on an "assistant" line.
type cliStreamEvent struct {
	Type  string `json:"type"`
	Delta *struct {
		Type     string `json:"type"`
		Thinking string `json:"thinking,omitempty"`
		Text     string `json:"text,omitempty"`
	} `json:"delta,omitempty"`
	ContentBlock *struct {
		Type string `json:"type"`
	} `json:"content_block,omitempty"`
	// Usage, on message_delta, is the response's final count. The one on the
	// "assistant" lines was taken when the response began, so its output is
	// next to nothing.
	Usage *cliUsage `json:"usage,omitempty"`
}

// cliUsage is a usage object: on an "assistant" line it is that one API
// call's, on the final "result" line it is the sum over every call of the
// turn.
type cliUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}

type cliMessage struct {
	ID      string     `json:"id,omitempty"`
	Model   string     `json:"model,omitempty"`
	Role    string     `json:"role"`
	Content []cliBlock `json:"content"`
	Usage   *cliUsage  `json:"usage,omitempty"`
	// StopReason is why the response ended (end_turn, tool_use, ...), when
	// the line carries it.
	StopReason string `json:"stop_reason,omitempty"`
}

// contextTokens is how much prompt one API call carried: everything the model
// read, cached or not.
func (u *cliUsage) contextTokens() int {
	if u == nil {
		return 0
	}
	return u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
}

type cliBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Name      string          `json:"name,omitempty"`
	ID        string          `json:"id,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

type pendingCall struct {
	name    string
	command string // bash command text (for screenshot detection)
}

// SendMessage sends userText to the claude CLI and streams events via callbacks.
// modelID is the resolved model to use for this call.
// memoryContext is appended to the system prompt (new sessions) or prepended to
// the user message (resumed sessions) to inject cross-session memory.
func (c *Client) SendMessage(ctx context.Context, sess *session.Session, modelID string, userText string, memoryContext string, cb StreamCallbacks) error {
	// Resolve the credential before spawning: a pin that no longer names a
	// configured account must fail the turn, not start a blank conversation
	// under someone else's login.
	acct, err := c.account(sess)
	if err != nil {
		return err
	}
	// Not while the conversation is being compacted (gate.go).
	leave, waited, err := gate.enter(ctx, sess.GetSessionID())
	if err != nil {
		return err
	}
	defer leave()
	if waited {
		// The prompt was written for the conversation as it was before: what
		// it leaves out as already said may not have survived the summary.
		if p := sess.FreshPrompt(); p != "" {
			userText = p
		}
	}
	prompt := userText
	retriedCrash := false
	for attempt := 0; ; attempt++ {
		var emitted bool
		// What was steered into this attempt and never answered by it.
		var unread []string
		err = c.sendOnce(ctx, sess, modelID, prompt, memoryContext, markEmitted(cb, &emitted), acct, &unread, false)
		if err == nil || ctx.Err() != nil || attempt >= maxTokenFailovers {
			c.recordOutcome(acct, err)
			return err
		}
		// A capped or refused token benches itself (until the reset the
		// error names) and hands the turn to the next token: the session
		// store is shared, so the conversation continues there. A CLI that
		// was killed from outside — exit 143/137, no fault of the account —
		// is run once more on the same one.
		from := acct.Name
		if next, ok := c.pool.Failover(acct, err); ok {
			acct = next
		} else if !retriedCrash && IsInterrupted(err) {
			retriedCrash = true
		} else {
			c.recordOutcome(acct, err)
			return err
		}
		log.Printf("claude: turn failed on %s (%v); retrying on %s", from, firstLine(err), acct.Name)
		if emitted {
			// Part of the answer already reached the person, and the session
			// holds what was done. Sending the question again would answer it
			// twice; ask the session to carry on instead, and say so.
			if cb.OnText != nil {
				cb.OnText(fmt.Sprintf("\n\n↻ _lượt bị ngắt (%s), chạy tiếp trên %s_\n\n", shortReason(err), acct.Name))
			}
			prompt = continuePrompt(err)
		}
		// What the person added while the dead attempt was running, and that
		// attempt never got to: they were told it had been handed over, so
		// the attempt that replaces it has to carry it.
		// Not onto a /goal line, though: the whole line is the condition
		// the judge reads, and notes appended to it would become part of it.
		if gc, ok := chat.ParseGoal(prompt); len(unread) > 0 && !(ok && gc.Kind == chat.GoalSet) {
			prompt += "\n\n[While that was running, the person also wrote:]\n- " + strings.Join(unread, "\n- ")
		}
	}
}

// IsInterrupted reports a CLI that was killed rather than one that failed:
// SIGTERM (143) or SIGKILL (137) from outside the turn. Worth one more try;
// nothing about the account is at fault.
func IsInterrupted(err error) bool {
	if err == nil {
		return false
	}
	m := err.Error()
	return strings.Contains(m, "exit status 143") || strings.Contains(m, "exit status 137") ||
		strings.Contains(m, "signal: terminated") || strings.Contains(m, "signal: killed")
}

// continuePrompt resumes a turn that was cut off after it had started
// answering. The session already holds the half-done work.
func continuePrompt(err error) string {
	return "[system] This turn was cut off part-way (" + shortReason(err) + ") and has been resumed, " +
		"possibly on another account. Continue the same request from where it stopped. Do not redo steps " +
		"that already finished and do not repeat what you already said; if the work was already complete, " +
		"just give the result."
}

func shortReason(err error) string {
	s := firstLine(err)
	s = strings.TrimPrefix(s, "claude error: ")
	if len(s) > 80 {
		s = s[:80] + "…"
	}
	return s
}

// maxTokenFailovers bounds how many tokens one turn may try after the first.
const maxTokenFailovers = 3

// markEmitted wraps cb so *emitted turns true the moment anything reaches the
// person — the line after which a turn can no longer be silently retried.
func markEmitted(cb StreamCallbacks, emitted *bool) StreamCallbacks {
	out := cb
	if f := cb.OnText; f != nil {
		out.OnText = func(s string) { *emitted = true; f(s) }
	} else {
		out.OnText = func(string) { *emitted = true }
	}
	if f := cb.OnToolCall; f != nil {
		out.OnToolCall = func(n, in string) { *emitted = true; f(n, in) }
	} else {
		out.OnToolCall = func(string, string) { *emitted = true }
	}
	if f := cb.OnThinking; f != nil {
		out.OnThinking = func(s string) { *emitted = true; f(s) }
	}
	return out
}

func firstLine(err error) string {
	s := err.Error()
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

// sendOnce runs one attempt of a turn under acct.
//
// unread receives what was steered into the attempt and not answered by it,
// which is only ever something when the attempt failed.
//
// compacting is for Compact alone: userText is the CLI's own command. The same
// text typed by a person is a message like any other.
func (c *Client) sendOnce(ctx context.Context, sess *session.Session, modelID string, userText string, memoryContext string, cb StreamCallbacks, acct credentials.Account, unread *[]string, compacting bool) (err error) {
	sessionID := sess.GetSessionID()
	isNewSession := sessionID == ""

	// Memory rides in the system prompt, never in the conversation: put in
	// front of a later message it reads as something the person just said,
	// and old topics start overriding what they are asking now.
	//
	// On a resumed session the CLI replays the system prompt it recorded on
	// the first request, whatever is passed here, so memory handed over again
	// changes nothing — until the conversation is compacted, when the prompt
	// is rendered afresh from this launch. Carrying memory then is what keeps
	// a long session from losing it at exactly the point it lost its history.
	sandboxed, err := mustSandbox(sess)
	if err != nil {
		return err
	}
	kit := c.kit(chat.WorkspaceFor(sess, c.workspace))
	if sandboxed {
		kit = kit.ForGuest()
	}
	var systemPrompt string
	if !sandboxed {
		systemPrompt = c.prompt(chat.WorkspaceFor(sess, c.workspace)) + fsGuardPrompt + toolOutputPrompt
		if exploreCheaper(c.exploreModel, modelID) {
			systemPrompt += delegatePrompt
		}
	} else {
		// The operator's system_prompt is about his machine; a customer's
		// turn gets its own (chat.CustomerSystemPrompt) and the skills.
		systemPrompt = chat.CustomerSystemPrompt + kit.Prompt() + fsguard.PromptNote() +
			activeSandbox.Load().PromptNote(sess.SandboxWorkspace())
		// A workspace's own agent: who it is, and what its admins asked of it.
		systemPrompt += chat.PersonaPrompt(sess.Persona())
		systemPrompt += toolOutputPrompt
	}
	if memoryContext != "" {
		systemPrompt += memoryContext
	}

	cb.TracePlugins(kit)
	// A resumed conversation keeps the prompt it began with, while the kit's
	// MCP servers below are this turn's: say what changed (plugins/drift.go).
	pluginNote, rememberKit := chat.PluginNote(kit, sessionID, isNewSession, userText)
	if pluginNote != "" {
		userText += "\n\n" + pluginNote
	}
	defer func() {
		if err == nil && rememberKit {
			kit.Remember(sess.GetSessionID())
		}
	}()
	args := withMCPConfig(buildArgs(modelID, sessionID, isNewSession, systemPrompt), kit.ClaudeMCPConfig())
	effort := c.effort
	if e := sess.Effort(); e != "" {
		effort = e // the router's choice for this turn
	}
	args = append(args, isolationArgs(c.settingSources, effort)...)
	args = append(args, economyArgs(c.disallowed)...)
	if !sandboxed {
		args = append(args, exploreArgs(c.exploreModel, modelID)...)
	}
	// A turn that sets a goal is the one turn the CLI's slash commands are
	// let through (goal.go). A goal already set keeps running on later turns
	// with the flag back on: the Stop hook lives in the session, not in the
	// command line.
	goalSet := false
	if gc, ok := chat.ParseGoal(userText); ok && gc.Kind == chat.GoalSet {
		args = allowSlashCommands(args)
		goalSet = true
	}
	if compacting {
		args = allowSlashCommands(args)
	}
	// Plugin hooks, when any plugin has them: claude runs `bomclaw hook`
	// around each tool call.
	if s := cliSettings(kit.ClaudeSettings(), c.bashOutputMax); s != "" {
		args = append(args, "--settings", s)
	}

	cmd := fsguard.CommandContext(ctx, claudeBin, args...)
	// Its own process group, so cancelling this turn — or shutting the
	// gateway down — reaches whatever the CLI went on to spawn as well.
	execution.Detach(cmd)

	// Set working directory so Claude creates files in the workspace,
	// not in the bot's own source directory.
	// The session's directory wins when it has one: a turn answering a
	// project works in that project's folder, which is where the other
	// agents and the person will look for what it produced.
	if dir := chat.WorkspaceFor(sess, c.workspace); dir != "" {
		if !sandboxed {
			// A sandboxed turn's folder is in its workspace's tree, made by
			// whoever chose it; creating it here on the host would plant a
			// folder wherever a wrong path pointed.
			_ = os.MkdirAll(dir, 0755)
		}
		cmd.Dir = dir
	}

	// The prompt goes in on stdin, as a stream-json message, and stdin stays
	// open for as long as the turn can still be told something (steer.go).
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("stdin pipe: %w", err)
	}

	// Remove ANTHROPIC_API_KEY so the CLI uses its own OAuth subscription,
	// then let the chosen account override that: an API-key account puts one
	// back, an OAuth account points CLAUDE_CONFIG_DIR at its own login.
	cmd.Env = credentials.ApplyEnv(filteredEnv(envVarsToRemove), acct)
	// Where this conversation's prompt cache is: noted before the turn, for one
	// that a restart cuts off, and after it, since the hour runs from there.
	c.pool.Served(sessionID, acct)
	defer func() { c.pool.Served(sess.GetSessionID(), acct) }()
	// Whatever this particular run needs the CLI to know — the task it is
	// inside, and the project that task belongs to. Appended last so a
	// session's own value wins over the gateway's.
	// The plan tools. Print mode offers none by default — no TodoWrite, no
	// TaskCreate — so an agent had no way to say what is left, and a room had
	// nothing to show between "started" and "done". This turns on the task
	// tools; the turn engine reads them into the progress line.
	if os.Getenv("CLAUDE_CODE_ENABLE_TODO_TOOLS") == "" {
		cmd.Env = append(cmd.Env, "CLAUDE_CODE_ENABLE_TODO_TOOLS=1")
	}
	cmd.Env = append(cmd.Env, foregroundOnlyEnv()...)
	// Plugins before the session's own variables, so a run's value still wins.
	cmd.Env = kit.ApplyEnv(cmd.Env)
	cmd.Env = append(cmd.Env, sess.GetEnv()...)

	// A customer workspace's turn: the same command, inside its sandbox, with
	// the credential handed to the egress proxy instead of the CLI.
	if sandboxed {
		done, serr := intoSandbox(sess, cmd, args)
		if serr != nil {
			return serr
		}
		defer done()
	} else {
		// The operator's own turn: a token for the connector gateway on
		// this machine's proxy, the same rules as a customer's.
		env, done := chat.HostTokenEnv(sess)
		cmd.Env = append(cmd.Env, env...)
		defer done()
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start claude: %w", err)
	}
	defer execution.Track(cmd)()
	// The stall watch reads the CPU of this process group (gateway/stall.go).
	sess.SetPID(cmd.Process.Pid)
	defer sess.SetPID(0)
	spawned := time.Now()

	turn := &liveTurn{stdin: stdin, pending: map[string]bool{}}
	defer func() {
		turn.abort()
		if unread != nil {
			*unread = turn.unanswered()
		}
	}()
	if !turn.send(userText) {
		// The CLI went away before reading its prompt. Whatever it has to
		// say about why is on stderr and in its exit status, below.
		log.Printf("claude: could not hand the prompt to the CLI")
	}
	c.live.Store(sess.ID, turn)
	defer c.live.Delete(sess.ID)
	// finished is set once the last result is in and stdin is closed: from
	// there the process only has to exit, and how it exits no longer matters.
	finished := false

	// A turn held open for the model's background agents (steer.go) is let
	// go by this watch when they overstay, or when the CLI has gone quiet.
	var lastLine atomic.Int64
	lastLine.Store(time.Now().UnixNano())
	watchDone := make(chan struct{})
	defer close(watchDone)
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-watchDone:
				return
			case now := <-tick.C:
				if turn.overstayed(now, time.Unix(0, lastLine.Load())) {
					log.Printf("claude: session %s: letting go of a turn held for background work", sess.ID)
					turn.abort()
					time.AfterFunc(exitGrace, func() { _ = execution.KillGroup(cmd.Process) })
					return
				}
			}
		}
	}()

	// Drain stderr concurrently; join it before examining diagnostics or returning.
	waited := false
	var stderrText bytes.Buffer
	stderrDone := make(chan struct{})
	defer func() {
		_ = execution.KillGroup(cmd.Process)
		<-stderrDone
		if !waited {
			_ = cmd.Wait()
		}
	}()
	// Drain stderr to logs, each line marked with whose turn it was: the
	// gateway's log holds every workspace's, and a customer's must be
	// findable to hand over or erase (docs/design/byo-agents.md, N1).
	logWS := sess.SandboxWorkspace()
	if logWS == "" {
		logWS = "operator"
	}
	go func() {
		defer close(stderrDone)
		s := bufio.NewScanner(stderr)
		for s.Scan() {
			log.Printf("claude stderr ws=%s: %s", logWS, s.Text())
			if stderrText.Len() < 64*1024 {
				stderrText.WriteString(s.Text() + "\n")
			}
		}
	}()

	pending := map[string]pendingCall{}
	// The structure of the call for the trace: requests, tools, subagents.
	gens := newGenTracker(cb.OnTrace)
	defer gens.finish()

	// Where the time before the first visible output went: the CLI coming up,
	// then the model's first token. Reported once per invocation.
	var readyAt time.Time
	firstToken := false
	phase := func(name string, start, end time.Time, note string) {
		if cb.OnPhase != nil {
			cb.OnPhase(name, start, end, note)
		}
	}

	// streamed is what has already been handed on of the text block being
	// written, delta by delta. The block arrives whole on an "assistant" line
	// once it is finished; blockDone marks it consumed so a late delta of the
	// same block is not said twice.
	var streamed strings.Builder
	blockDone := false
	// breakNext puts a paragraph break before the next text said: a result
	// came in and the turn goes on (a message steered in late, or the report
	// of an agent the turn waited for), so what follows is a new answer.
	breakNext := false

	// lastContext is the prompt size of the conversation's latest API call —
	// the real size of its context. The result line's usage cannot stand in
	// for it: that one is summed over every call of the turn, so a turn of
	// ten tool calls on a 60k context reads as 600k.
	lastContext := 0
	metered := map[string]bool{}
	// own response being received: its model and the output already metered.
	meterModel, meterOut := "", 0
	var subagents subagentMeter
	booked := false // a result of this process is in the ledger
	compactRead := 0.0
	// judged is set once a goal's judge has spoken in this call.
	judged := false
	// mcpReported: the CLI's init line has been passed to the trace.
	mcpReported := false

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4*1024*1024), 4*1024*1024)

	for scanner.Scan() {
		if ctx.Err() != nil {
			_ = execution.KillGroup(cmd.Process)
			break
		}
		line := scanner.Text()
		if line == "" {
			continue
		}
		lastLine.Store(time.Now().UnixNano())

		var ev streamEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		// A subagent's lines carry the id of the tool call that started it.
		own := ev.ParentToolUseID == ""

		switch ev.Type {
		case "control_request":
			// The CLI asking its host for a decision. Nothing here answers
			// those, so one that still arrives is the reason a turn stalls —
			// worth a line in the log to find it by.
			log.Printf("claude: unanswered control request from the CLI: %.300s", line)

		case "stream_event":
			if ev.Event == nil {
				continue
			}
			switch ev.Event.Type {
			case "message_start":
				gens.messageStart(ev.ParentToolUseID, time.Now())
				if own && !firstToken && !readyAt.IsZero() {
					firstToken = true
					phase(chat.PhaseFirstToken, readyAt, time.Now(), fmt.Sprintf("ttft_ms=%d", ev.TTFTMs))
				}
			case "message_delta":
				gens.messageDelta(ev.ParentToolUseID, ev.Event.Usage)
				if u := ev.Event.Usage; own && u != nil && meterModel != "" && u.OutputTokens > meterOut {
					sess.Meter(meterModel, 0, u.OutputTokens-meterOut, 0, 0, lastContext)
					meterOut = u.OutputTokens
				}
			case "content_block_start":
				if own && ev.Event.ContentBlock != nil && ev.Event.ContentBlock.Type == "text" {
					streamed.Reset()
					blockDone = false
				}
			case "content_block_delta":
				d := ev.Event.Delta
				if d == nil {
					continue
				}
				switch d.Type {
				case "thinking_delta":
					gens.think(ev.ParentToolUseID, d.Thinking)
					if d.Thinking != "" && cb.OnThinking != nil {
						cb.OnThinking(d.Thinking)
					}
				case "text_delta":
					// The answer as it is written, rather than a paragraph at
					// a time once each block closes.
					if own && !blockDone && d.Text != "" && cb.OnText != nil {
						if breakNext {
							breakNext = false
							cb.OnText("\n\n")
						}
						streamed.WriteString(d.Text)
						cb.OnText(d.Text)
					}
				}
			case "content_block_stop":
				// A thinking block ended: break the paragraph so the next
				// block does not run on from the last word of this one.
				if cb.OnThinking != nil {
					cb.OnThinking("")
				}
			}

		case "system":
			if own && !mcpReported {
				if mcp, ok := ev.mcpReport(); ok {
					mcpReported = true
					cb.Trace(mcp)
				}
			}
			if readyAt.IsZero() {
				readyAt = time.Now()
				phase(chat.PhaseCLIStart, spawned, readyAt, "")
				gens.ready(readyAt)
			}
			if ev.SessionID != "" && isNewSession && sess.GetSessionID() != ev.SessionID {
				sess.SetSessionID(ev.SessionID)
				log.Printf("claude: session_id=%s", ev.SessionID)
			}
			switch ev.Subtype {
			case "init":
				turn.noteInit(ev.ClaudeCodeVersion)
			case "background_tasks_changed":
				agents := 0
				for _, task := range ev.Tasks {
					if task.TaskType == "local_agent" {
						agents++
					}
				}
				turn.noteAgents(agents)
			case "task_notification":
				turn.noteNotification()
			case "compact_boundary":
				if m := ev.CompactMetadata; own && m != nil {
					sess.NoteCompaction(m.PreTokens, m.PostTokens)
					log.Printf("claude: session %s compacted: %d → %d tokens", sess.ID, m.PreTokens, m.PostTokens)
					if m.PostTokens > 0 {
						lastContext = m.PostTokens
					}
					// Summarising reads the whole conversation and writes
					// the summary; no usage line says so.
					compactRead += priceOf(modelID, &cliUsage{CacheReadInputTokens: m.PreTokens, OutputTokens: m.PostTokens})
				}
			}

		case "assistant":
			if ev.Message == nil {
				continue
			}
			lineAt := time.Now()
			gens.assistant(ev.ParentToolUseID, ev.Message, modelID, lineAt)
			if !own {
				m := ev.Message.Model
				if m == "" {
					m = modelID
				}
				subagents.add(ev.Message.ID, m, ev.Message.Usage)
			}
			if own {
				if n := ev.Message.Usage.contextTokens(); n > 0 {
					lastContext = n
				}
				// Each API call's usage as it lands, for the turn's credit cap.
				// The CLI writes one "assistant" line per content block, each
				// carrying its call's usage: count a message id once.
				if u := ev.Message.Usage; u != nil && (ev.Message.ID == "" || !metered[ev.Message.ID]) {
					if ev.Message.ID != "" {
						metered[ev.Message.ID] = true
					}
					m := ev.Message.Model
					if m == "" {
						m = modelID
					}
					meterModel, meterOut = m, u.OutputTokens
					sess.Meter(m, u.InputTokens, u.OutputTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens, u.contextTokens())
				}
			}
			for _, b := range ev.Message.Content {
				switch b.Type {
				case "text":
					if !own {
						// A subagent's words are its report to the model, not
						// the answer; its deltas are already left out above.
						// A background agent's last line used to land in the
						// reply next to the model's own retelling of it.
						continue
					}
					text := b.Text
					if streamed.Len() > 0 {
						// Already said through its deltas; say only what the
						// deltas missed, which is normally nothing.
						if rest, ok := strings.CutPrefix(text, streamed.String()); ok {
							text = rest
						} else {
							// The finished block is not what was streamed —
							// the CLI fell back to a whole response after a
							// stream broke. The block is the answer; what was
							// streamed stays above it as the false start it
							// was. Losing the answer would be worse.
							text = "\n\n" + text
						}
						streamed.Reset()
						blockDone = true
					}
					if text != "" && cb.OnText != nil {
						if breakNext {
							breakNext = false
							cb.OnText("\n\n")
						}
						cb.OnText(text)
					}
				case "tool_use":
					p := pendingCall{name: b.Name}
					if b.Name == "Bash" {
						var inp struct {
							Command string `json:"command"`
						}
						if json.Unmarshal(b.Input, &inp) == nil {
							p.command = inp.Command
						}
					}
					pending[b.ID] = p
					gens.toolStart(ev.ParentToolUseID, b.ID, b.Name, formatInput(b.Input), lineAt)
					if cb.OnToolCall != nil {
						cb.OnToolCall(b.Name, formatInput(b.Input))
					}
				}
			}

		case "user":
			if ev.Message == nil {
				continue
			}
			for _, b := range ev.Message.Content {
				if b.Type == "text" && own {
					// A goal's judge sending the agent back: the CLI feeds
					// its verdict to the model as a user message.
					if reason, ok := goalFeedback(b.Text); ok {
						judged = true
						if cb.OnGoalVerdict != nil {
							cb.OnGoalVerdict(reason)
						}
					}
					continue
				}
				if b.Type != "tool_result" {
					continue
				}
				p, _ := pending[b.ToolUseID]
				delete(pending, b.ToolUseID)
				gens.toolEnd(ev.ParentToolUseID, b.ToolUseID, b.Content, b.IsError, time.Now())

				result := tools.ToolResult{
					Output:  b.Content,
					IsError: b.IsError,
				}
				// Screenshot detection: bash ran screencapture → send as photo.
				if strings.Contains(p.command, "screencapture") {
					if path := chat.ExtractScreenshotPath(p.command); path != "" {
						result.IsImage = true
						result.ImagePath = path
						result.Output = "screenshot at " + path
					}
				}
				if cb.OnToolResult != nil {
					cb.OnToolResult(p.name, result)
				}
			}

		case "result":
			gens.finish()
			sess.IncrementMessages()
			// This result's own share of the conversation's totals (ledger.go).
			cost, perModel := ledger.book(sess.GetSessionID(), isNewSession && !booked, ev.TotalCostUSD, ev.ModelUsage,
				priceOf(modelID, ev.Usage)+subagents.take()+compactRead)
			booked, compactRead = true, 0
			if (goalSet || judged) && cb.OnGoalUsage != nil {
				if in, out := judgeUsage(perModel, ev.Usage); in+out > 0 {
					cb.OnGoalUsage(in, out)
				}
			}
			if ev.Usage != nil {
				sess.AddTokens(ev.Usage.InputTokens, ev.Usage.OutputTokens)
				sess.AddUsage(ev.Usage.CacheReadInputTokens, ev.Usage.CacheCreationInputTokens, cost)
			}
			// Context size, for the threshold memory flush and for rotation:
			// what the last call actually carried. A CLI too old to report
			// usage per call leaves only the turn's sum, which overstates it.
			if lastContext > 0 {
				sess.SetLastContextTokens(lastContext)
			} else if ev.Usage != nil {
				sess.SetLastContextTokens(ev.Usage.contextTokens())
			}
			if ev.IsError {
				// Error results are terminal. Kill/wait even if the CLI leaves pipes open.
				_ = execution.KillGroup(cmd.Process)
				<-stderrDone
				return cliError(sessionID, ev.Result, ev.Errors, stderrText.String())
			}
			// A command is answered by a result that names no message.
			if compacting {
				turn.abort()
			}
			if compacting || turn.settle(ev.UserMessageUUIDs) {
				finished = true
				// Closing stdin is what tells the CLI to exit, and it does,
				// within a second. One that does not must not hold the lane.
				stuck := time.AfterFunc(exitGrace, func() { _ = execution.KillGroup(cmd.Process) })
				defer stuck.Stop()
			} else {
				// The turn goes on in this same process: a message arrived too
				// late to be part of that answer, or an agent the model started
				// has yet to report. Whatever comes next is a new paragraph.
				breakNext = true
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return fmt.Errorf("scan: %w", err)
	}

	<-stderrDone
	waitErr := cmd.Wait()
	waited = true
	if waitErr != nil && !finished && !turn.ended() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return cliError(sessionID, waitErr.Error(), nil, stderrText.String())
	}
	return nil
}

// exitGrace is how long the CLI has to exit once its last answer is in and
// its stdin is closed.
var exitGrace = 15 * time.Second

// fsGuardPrompt keeps the CLI's own file tools (Glob, Grep, Bash find …)
// away from macOS TCC-protected folders. The gateway runs headless under
// launchd, so a stray recursive scan of $HOME pops permission dialogs the
// user cannot see the reason for.
const fsGuardPrompt = "\n\n## File access\n" +
	"- Never scan, list, or search ~/Music, ~/Pictures, ~/Movies, or ~/Downloads " +
	"unless the user explicitly asks for a file there.\n" +
	"- Avoid recursive searches rooted at the home directory (~); root them at the " +
	"workspace or a specific project directory instead.\n"

// toolOutputPrompt is about what stays in the conversation: every line a tool
// prints is read again by each request after it.
const toolOutputPrompt = "\n\n## Tool output\n" +
	"- What a tool prints stays in this conversation and is read again at every later step. Ask for what you " +
	"need: search first, then read the lines that matter (`sed -n 120,180p`), not several whole files in one command.\n" +
	"- A command's long output is cut: you get its beginning and the path of a file holding all of it. " +
	"Search or read a range of that file rather than printing it.\n"

// thinkingDisplay is the CLI's --thinking-display value. BOMCLAW_THINKING_DISPLAY
// overrides it; "off" leaves the flag out, for a CLI too old to know it.
func thinkingDisplay() string {
	switch v := strings.TrimSpace(os.Getenv("BOMCLAW_THINKING_DISPLAY")); v {
	case "":
		return "summarized"
	case "off", "none":
		return ""
	default:
		return v
	}
}

// buildArgs constructs the claude CLI argument list.
func buildArgs(model, sessionID string, isNew bool, systemPrompt string) []string {
	args := []string{
		"-p",
		// Input as a stream too, so stdin can stay open and a turn in flight
		// can be told something (steer.go).
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		"--permission-mode", "bypassPermissions",
		// Nobody is on the other end to answer a permission prompt. With
		// stream-json input the CLI would otherwise address one to its host
		// — this process — and wait on stdin for an answer that never comes.
		// Bypass mode decides everything else exactly as before.
		"--permission-prompts", "none",
		"--model", model,
		// Disable user MCP servers to prevent Serena/etc. startup browser popups.
		"--mcp-config", emptyMCPConfig,
		"--strict-mcp-config",
		// Same isolation, for skills. The CLI otherwise loads whatever is in
		// ~/.claude/skills, which is the operator's own interactive toolkit —
		// and some of it competes for this agent's work. A headless-browser
		// skill advertising "open in browser" and "take a screenshot" wins
		// those requests over `bomclaw browser`, so the agent quietly drives
		// a logged-out browser and reports the site as inaccessible. Scoped to
		// the subprocess: the operator's own sessions keep every skill.
		"--disable-slash-commands",
	}
	// Thinking text: without this the CLI streams thinking blocks with an empty
	// body (a signature only), so the room saw nothing until the answer. With
	// "summarized" each thinking_delta carries a readable summary of the
	// reasoning, which is what lets a person watch the turn think.
	if d := thinkingDisplay(); d != "" {
		args = append(args, "--thinking-display", d)
	}

	if !isNew {
		args = append(args, "--resume", sessionID)
	}

	// Every turn, resumed ones included. --append-system-prompt applies to the
	// invocation, not to the stored session: measured against the CLI, a
	// session created with an appended prompt and then resumed WITHOUT the flag
	// no longer follows it at all. Sending it only on the first message meant
	// the agent had its operating instructions — workspace rules, the
	// coordination commands, the browser guide — for exactly one message per
	// session and ran bare from the second onwards.
	//
	// It does not accumulate: passing it again replaces the invocation's
	// appended prompt rather than stacking, and the prefix is cached, so the
	// repeat costs a cache read.
	//
	// (The codex path needs no equivalent: it folds the instructions into the
	// opening message, so they live in the thread history and survive resume.)
	if systemPrompt != "" {
		args = append(args, "--append-system-prompt", systemPrompt)
	}

	return args
}

// filteredEnv returns the current process env minus the given keys.
func filteredEnv(remove []string) []string {
	skip := make(map[string]bool, len(remove))
	for _, k := range remove {
		skip[k] = true
	}
	var env []string
	for _, kv := range os.Environ() {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if !skip[key] {
			env = append(env, kv)
		}
	}
	return env
}

func formatInput(raw json.RawMessage) string {
	var pretty map[string]any
	if err := json.Unmarshal(raw, &pretty); err != nil {
		return string(raw)
	}
	b, _ := json.MarshalIndent(pretty, "", "  ")
	return string(b)
}

// Only the exact requested resume ID can invalidate a session. Generic API,
// authentication and network failures must retain the conversation.
func cliError(resumeID, result string, details []string, stderr string) error {
	parts := []string{}
	for _, part := range append(append([]string{result}, details...), stderr) {
		if part = strings.TrimSpace(part); part != "" {
			parts = append(parts, part)
		}
	}
	message := strings.Join(parts, "; ")
	if message == "" {
		message = "CLI returned an error without diagnostics"
	}
	if resumeID != "" {
		for _, part := range parts {
			for _, line := range strings.Split(part, "\n") {
				if strings.TrimSpace(line) == "No conversation found with session ID: "+resumeID {
					return fmt.Errorf("%w: %s", chat.ErrSessionNotFound, message)
				}
			}
		}
	}
	return fmt.Errorf("claude error: %s", message)
}

// Registering here rather than in internal/bot is what keeps bot from having to
// know this package exists. The blank import in cmd/bomclaw is what runs it.
func init() {
	chat.Register(models.APIClaudeCLI, func(d chat.Deps) chat.Client {
		c := New(d.SystemPrompt, d.Executor)
		c.SetWorkspace(d.Workspace)
		c.SetPool(d.Pool)
		c.SetSystemExtra(d.SystemExtra)
		c.SetIsolation(d.SettingSources, d.Effort)
		c.SetEconomy(d.DisallowedTools, d.BashOutputMaxChars)
		c.SetExploreModel(d.ExploreModel)
		c.plugins = d.Plugins
		return c
	})
}

// SetSystemExtra registers a function evaluated on every turn and appended to
// the system prompt. See chat.Deps.SystemExtra.
func (c *Client) SetSystemExtra(f func(workspace string) string) { c.systemExtra = f }

// prompt is the operating instructions for THIS turn: the fixed system prompt
// plus whatever systemExtra says right now.
// mustSandbox reports whether sess's turn runs in its workspace's sandbox,
// and refuses one that must and cannot: a customer workspace's turn with the
// sandbox off. Running it on the host instead would hand a customer the
// operator's disk (docs/workspace-folders.md).
func mustSandbox(sess *session.Session) (bool, error) {
	ws := sess.SandboxWorkspace()
	if ws == "" {
		return false, nil
	}
	m := activeSandbox.Load()
	if m == nil || !m.Active(ws) {
		return false, fmt.Errorf("sandbox: workspace %s must run sandboxed and the sandbox is off on this gateway (sandbox.enabled)", ws)
	}
	return true, nil
}

// intoSandbox turns cmd — the CLI with args, its Dir and Env already set as
// for the host — into the same command inside the turn's sandbox. The
// returned func ends the turn's network access; call it after the CLI exits.
func intoSandbox(sess *session.Session, cmd *exec.Cmd, args []string) (func(), error) {
	bin, err := exec.LookPath(claudeBin)
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	ss := sess.SandboxScope()
	sc := egress.Scope{Workspace: ss.Workspace, Channel: ss.Channel,
		Requester: ss.Requester, Task: ss.Task, Agent: os.Getenv("BOMCLAW_AGENT_ID")}
	if p := sess.Persona(); p.AgentID != "" {
		// The gateway only carries this turn: the tools it reaches act as the
		// workspace's agent, and its home is that agent's own folder.
		sc.Agent, sc.Hosted = p.AgentID, true
	}
	prep, err := activeSandbox.Load().Prepare(sc, bin, args, cmd.Dir, cmd.Env)
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	cmd.Path, cmd.Args, cmd.Dir, cmd.Env = prep.Path, prep.Args, prep.Dir, prep.Env
	return prep.Close, nil
}

func (c *Client) prompt(workspace string) string {
	if c.systemExtra == nil {
		return c.systemPrompt
	}
	return c.systemPrompt + c.systemExtra(workspace)
}

// kit is this turn's plugin toolkit, or nil when the agent has none wired.
// Every Kit method accepts nil, so callers need no check.
func (c *Client) kit(workspace string) *plugins.Kit {
	if c.plugins == nil {
		return nil
	}
	return c.plugins(workspace)
}

// withMCPConfig swaps the empty --mcp-config for the plugins' servers. The
// --strict-mcp-config beside it stays: only plugin servers ever reach the
// agent, never the operator's own.
func withMCPConfig(args []string, config string) []string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--mcp-config" {
			args[i+1] = config
		}
	}
	return args
}
