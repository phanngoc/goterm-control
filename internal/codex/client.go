// Package codex drives the OpenAI Codex CLI (`codex exec`) as a chat backend,
// mirroring internal/claude so the bot can run either one.
//
// Event contract: `codex exec --json` writes one JSON object per line. Top-level
// events are thread.started / turn.started / turn.completed / turn.failed /
// item.{started,updated,completed} / error; the item payload carries its own
// `type` (agent_message, reasoning, command_execution, file_change,
// mcp_tool_call, web_search, todo_list, error). Verified against codex-cli
// 0.153.4.
package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ngocp/goterm-control/internal/plugins"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/credentials"
	"github.com/ngocp/goterm-control/internal/execution"
	"github.com/ngocp/goterm-control/internal/fsguard"
	"github.com/ngocp/goterm-control/internal/models"
	"github.com/ngocp/goterm-control/internal/session"
	"github.com/ngocp/goterm-control/internal/tools"
)

// codexBin is the name of the Codex CLI binary.
const codexBin = "codex"

// ProviderName is the session-storage key for the Codex CLI provider.
const ProviderName = "codex"

// Client wraps the codex CLI subprocess.
type Client struct {
	systemPrompt string
	// systemExtra is re-read every turn; see chat.Deps.SystemExtra.
	systemExtra func(workspace string) string
	// plugins is re-read every turn too; see chat.Deps.Plugins.
	plugins   func(workspace string) *plugins.Kit
	pool      *credentials.Pool
	workspace string // working directory for the CLI subprocess
}

// New creates a Codex client backed by the codex CLI subprocess.
// The CLI manages its own auth (`codex login`) and its own tool loop.
// SetPool attaches the credential pool this client rotates sessions across.
// Nil, or an empty pool, keeps the previous behaviour: run on whatever
// credentials the process already has.
func (c *Client) SetPool(p *credentials.Pool) { c.pool = p }

// account resolves which credential this thread runs under, pinning one on the
// first turn. codex keeps its thread store inside CODEX_HOME alongside the
// login, so a thread can only ever be resumed from the account that created it.
func (c *Client) account(sess *session.Session) (credentials.Account, error) {
	if c.pool.Empty() {
		return credentials.Account{}, nil
	}
	pinned := sess.GetAccount()
	acct, err := c.pool.Pick(pinned)
	if err != nil {
		return credentials.Account{}, err
	}
	if pinned == "" && acct.Name != "" {
		// A session on the rotation pins to the rotation, not to whichever
		// account it happened to start on (see credentials.GroupPin).
		sess.SetAccount(c.pool.PinFor(acct))
		c.pool.MarkStarted(acct.Name)
		log.Printf("codex: session %s pinned to account %s", sess.ID, acct.Name)
	}
	return acct, nil
}

// recordOutcome feeds the pool this turn's result. Cancellation is the user
// stopping the agent, not the account failing.
func (c *Client) recordOutcome(acct credentials.Account, err error) {
	if c.pool.Empty() || acct.Name == "" {
		return
	}
	switch {
	case err == nil:
		c.pool.MarkSuccess(acct.Name)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
	default:
		c.pool.MarkFailure(acct.Name, err)
	}
}

func New(systemPrompt string) *Client {
	log.Printf("codex: subprocess client initialized")
	return &Client{systemPrompt: systemPrompt}
}

// SetWorkspace sets the working directory for spawned CLI processes.
func (c *Client) SetWorkspace(dir string) { c.workspace = dir }

// Name identifies this provider in session storage.
func (c *Client) Name() string { return ProviderName }

// SendMessage sends userText to the codex CLI and streams events via callbacks.
//
// Codex has no equivalent of claude's --append-system-prompt, so on a new thread
// the system prompt and memory are folded into the first user message; the
// thread carries them in its history from then on. (A future option is writing
// them to <workspace>/AGENTS.md, which codex loads automatically — that writes
// into the user's workspace, so it is deliberately not done here.)
func (c *Client) SendMessage(ctx context.Context, sess *session.Session, modelID string,
	userText string, memoryContext string, cb chat.StreamCallbacks) (err error) {

	if err := chat.RequireUnsandboxed(sess, "codex"); err != nil {
		return err
	}
	acct, err := c.account(sess)
	if err != nil {
		return err
	}
	defer func() { c.recordOutcome(acct, err) }()

	threadID := sess.GetSessionID()
	// A thread started by another CLI cannot be resumed by codex — a provider
	// switch must begin a fresh thread rather than fail every turn.
	isNewThread := threadID == "" || sess.GetProvider() != ProviderName

	prompt := userText
	if isNewThread {
		prompt = c.firstTurnPrompt(userText, memoryContext, chat.WorkspaceFor(sess, c.workspace))
	}

	kit := c.kit(chat.WorkspaceFor(sess, c.workspace))
	cb.TracePlugins(kit)
	// The thread's opening message holds the prompt; say what changed in the
	// plugins since (plugins/drift.go).
	pluginNote, rememberKit := chat.PluginNote(kit, threadID, isNewThread, userText)
	if pluginNote != "" {
		prompt += "\n\n" + pluginNote
	}
	defer func() {
		if err == nil && rememberKit {
			kit.Remember(sess.GetSessionID())
		}
	}()
	args := withConfig(buildArgs(modelID, threadID, isNewThread), append(kit.CodexArgs(), kit.CodexHookArgs()...))

	cmd := fsguard.CommandContext(ctx, codexBin, args...)
	execution.Detach(cmd)
	// codex has always inherited the ambient environment; the account layers
	// CODEX_HOME on top so each login keeps its own threads.
	cmd.Env = credentials.ApplyEnv(os.Environ(), acct)
	cmd.Env = kit.ApplyEnv(cmd.Env)
	// See claude/client.go: per-run variables, appended last so a session's
	// own value wins over the gateway's.
	cmd.Env = append(cmd.Env, sess.GetEnv()...)
	// The operator's own turn: a token for the connector gateway on this
	// gateway's proxy (docs/connections.md), as a claude turn has.
	hostEnv, hostDone := chat.HostTokenEnv(sess)
	cmd.Env = append(cmd.Env, hostEnv...)
	defer hostDone()
	// The session's directory wins when it has one: a turn answering a
	// project works in that project's folder, which is where the other
	// agents and the person will look for what it produced.
	if dir := chat.WorkspaceFor(sess, c.workspace); dir != "" {
		_ = os.MkdirAll(dir, 0755)
		cmd.Dir = dir
	}
	cmd.Stdin = strings.NewReader(prompt)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start codex: %w", err)
	}
	defer execution.Track(cmd)()
	// The stall watch reads the CPU of this process group (gateway/stall.go).
	sess.SetPID(cmd.Process.Pid)
	defer sess.SetPID(0)

	// Drain stderr to logs. Codex logs auth/model diagnostics here; the last
	// lines are the only clue when a turn dies before emitting any event.
	var lastErrLine string
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		s := bufio.NewScanner(stderr)
		for s.Scan() {
			line := s.Text()
			if line == "" {
				continue
			}
			lastErrLine = line
			log.Printf("codex stderr: %s", line)
		}
	}()

	// Every exit path must reap the child. Returning on a stream error without
	// waiting leaves a zombie codex process behind and the stderr goroutine
	// blocked on a pipe that never closes — one per failed turn, which on a
	// long-running gateway accumulates until something else breaks.
	var (
		waitOnce sync.Once
		waitErr  error
	)
	reap := func() error {
		waitOnce.Do(func() {
			waitErr = cmd.Wait()
			<-stderrDone
		})
		return waitErr
	}
	// kill first so Wait cannot block on a subprocess still producing output.
	abort := func(err error) error {
		if cmd.Process != nil {
			_ = execution.KillGroup(cmd.Process)
		}
		_ = reap()
		return err
	}
	defer reap()

	// command_execution items arrive as started → completed; keep the command
	// text so the completion can be reported (and screenshots detected).
	pending := map[string]string{}
	sawTurn := false

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4*1024*1024), 4*1024*1024)

	for scanner.Scan() {
		if ctx.Err() != nil {
			_ = execution.KillGroup(cmd.Process)
			break
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var ev event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}

		switch ev.Type {
		case "thread.started":
			if ev.ThreadID != "" && isNewThread {
				sess.SetSessionID(ev.ThreadID)
				sess.SetProvider(ProviderName)
				log.Printf("codex: thread_id=%s", ev.ThreadID)
			}

		case "item.started":
			if ev.Item == nil {
				continue
			}
			switch ev.Item.Type {
			case "command_execution":
				pending[ev.Item.ID] = ev.Item.Command
				cb.Trace(chat.TraceEvent{Kind: chat.TraceToolStart, ID: ev.Item.ID, Name: "Bash", Input: ev.Item.Command})
				if cb.OnToolCall != nil {
					cb.OnToolCall("Bash", ev.Item.Command)
				}
			case "mcp_tool_call":
				cb.Trace(chat.TraceEvent{Kind: chat.TraceToolStart, ID: ev.Item.ID, Name: mcpToolName(ev.Item),
					Input: formatInput(ev.Item.Arguments)})
				if cb.OnToolCall != nil {
					cb.OnToolCall(mcpToolName(ev.Item), formatInput(ev.Item.Arguments))
				}
			}

		case "item.completed":
			if ev.Item == nil {
				continue
			}
			c.handleCompletedItem(ev.Item, pending, cb)

		case "turn.completed":
			sawTurn = true
			sess.IncrementMessages()
			if ev.Usage != nil {
				sess.AddTokens(ev.Usage.InputTokens, ev.Usage.OutputTokens)
				// Codex's input count already includes its cached part; record
				// that part too so the report can say how much was a cache hit.
				sess.AddUsage(ev.Usage.CachedInputTokens, 0, 0)
				// Context size proxy for the threshold memory flush: what this
				// call actually carried, cached prompt tokens included.
				sess.SetLastContextTokens(ev.Usage.InputTokens + ev.Usage.CachedInputTokens)
			}

		case "turn.failed":
			msg := "turn failed"
			if ev.Error != nil && ev.Error.Message != "" {
				msg = ev.Error.Message
			}
			return abort(fmt.Errorf("codex error: %s", msg))

		case "error":
			if ev.Message != "" {
				return abort(fmt.Errorf("codex error: %s", ev.Message))
			}
			return abort(fmt.Errorf("codex error: unspecified stream error"))
		}
	}

	if err := scanner.Err(); err != nil {
		return abort(fmt.Errorf("scan: %w", err))
	}

	err = reap()

	// A non-zero exit with no turn.completed means codex died before doing any
	// work (bad auth, unknown model). Surface the stderr tail — without it the
	// user only sees "exit status 1" — but keep the exit status wrapped so
	// callers can still inspect it.
	if err != nil && !sawTurn {
		if lastErrLine != "" {
			return fmt.Errorf("codex error: %s (%w)", lastErrLine, err)
		}
		return fmt.Errorf("codex: %w", err)
	}
	return err
}

// handleCompletedItem maps one finished codex item onto the bot callbacks.
func (c *Client) handleCompletedItem(it *threadItem, pending map[string]string, cb chat.StreamCallbacks) {
	switch it.Type {
	case "agent_message", "assistant_message":
		// Codex emits the reply as one completed item rather than deltas, so
		// this fires once per turn with the full text.
		if it.Text != "" && cb.OnText != nil {
			cb.OnText(it.Text)
		}

	case "reasoning":
		// Codex's own summary of what it is thinking, one item per step.
		if it.Text != "" && cb.OnThinking != nil {
			cb.OnThinking(it.Text)
			cb.OnThinking("")
		}

	case "command_execution":
		command := pending[it.ID]
		if command == "" {
			command = it.Command
		}
		delete(pending, it.ID)

		result := tools.ToolResult{
			Output:  it.AggregatedOutput,
			IsError: it.Status == "failed" || (it.ExitCode != nil && *it.ExitCode != 0),
		}
		// Screenshot detection: a shell screencapture → send the file as a photo.
		if strings.Contains(command, "screencapture") {
			if path := chat.ExtractScreenshotPath(command); path != "" {
				result.IsImage = true
				result.ImagePath = path
				result.Output = "screenshot at " + path
			}
		}
		cb.Trace(chat.TraceEvent{Kind: chat.TraceToolEnd, ID: it.ID, Output: it.AggregatedOutput, IsError: result.IsError})
		if cb.OnToolResult != nil {
			cb.OnToolResult("Bash", result)
		}

	case "file_change":
		var b strings.Builder
		for _, ch := range it.Changes {
			fmt.Fprintf(&b, "%s %s\n", ch.Kind, ch.Path)
		}
		// Codex reports a file change once, already made.
		cb.Trace(chat.TraceEvent{Kind: chat.TraceToolStart, ID: it.ID, Name: "Edit", Input: strings.TrimRight(b.String(), "\n")})
		cb.Trace(chat.TraceEvent{Kind: chat.TraceToolEnd, ID: it.ID, Output: strings.TrimRight(b.String(), "\n"), IsError: it.Status == "failed"})
		if cb.OnToolResult == nil {
			return
		}
		cb.OnToolResult("Edit", tools.ToolResult{
			Output:  strings.TrimRight(b.String(), "\n"),
			IsError: it.Status == "failed",
		})

	case "mcp_tool_call":
		out := string(it.Result)
		if it.Error != "" {
			out = it.Error
		}
		cb.Trace(chat.TraceEvent{Kind: chat.TraceToolEnd, ID: it.ID, Output: out, IsError: it.Status == "failed" || it.Error != ""})
		if cb.OnToolResult == nil {
			return
		}
		cb.OnToolResult(mcpToolName(it), tools.ToolResult{
			Output:  out,
			IsError: it.Status == "failed" || it.Error != "",
		})

	case "web_search":
		cb.Trace(chat.TraceEvent{Kind: chat.TraceToolStart, ID: it.ID, Name: "WebSearch", Input: it.Query})
		cb.Trace(chat.TraceEvent{Kind: chat.TraceToolEnd, ID: it.ID})
		if cb.OnToolCall != nil {
			cb.OnToolCall("WebSearch", it.Query)
		}

	case "error":
		// Item-level errors are warnings (e.g. model metadata missing); the
		// turn continues, so log rather than abort. The hook-trust notice is
		// the one we asked for (plugins.CodexHookArgs) on every turn with
		// hooks — logging it would bury the warnings that mean something.
		if strings.Contains(it.Message, "--dangerously-bypass-hook-trust") {
			return
		}
		log.Printf("codex item error: %s", it.Message)
	}
}

// firstTurnPrompt folds the operating instructions and cross-session memory
// into the opening message of a new thread.
func (c *Client) firstTurnPrompt(userText, memoryContext, workspace string) string {
	var b strings.Builder
	if sp := c.prompt(workspace); sp != "" {
		b.WriteString("# Operating instructions\n\n")
		b.WriteString(sp)
		b.WriteString(fsGuardPrompt)
		if memoryContext != "" {
			b.WriteString("\n")
			b.WriteString(memoryContext)
		}
		b.WriteString("\n\n---\n\n# Message\n\n")
	}
	b.WriteString(userText)
	return b.String()
}

// buildArgs constructs the codex CLI argument list.
// The trailing "-" makes codex read the prompt from stdin, which is safe for
// arbitrary text (a prompt passed as argv would hit ARG_MAX and quoting bugs).
func buildArgs(model, threadID string, isNew bool) []string {
	args := []string{"exec"}
	if !isNew {
		args = append(args, "resume", threadID)
	}
	args = append(args,
		"--json",
		// The workspace is not necessarily a git repo; without this codex
		// refuses to run outside one.
		"--skip-git-repo-check",
		// Parity with the claude path's --permission-mode bypassPermissions:
		// this is a headless agent that is expected to drive the machine.
		"--dangerously-bypass-approvals-and-sandbox",
	)
	if model != "" {
		args = append(args, "-m", model)
	}
	return append(args, "-")
}

// fsGuardPrompt keeps the CLI's own file tools away from macOS TCC-protected
// folders. The gateway runs headless under launchd, so a stray recursive scan
// of $HOME pops permission dialogs the user cannot see the reason for.
const fsGuardPrompt = "\n\n## File access\n" +
	"- Never scan, list, or search ~/Music, ~/Pictures, ~/Movies, or ~/Downloads " +
	"unless the user explicitly asks for a file there.\n" +
	"- Avoid recursive searches rooted at the home directory (~); root them at the " +
	"workspace or a specific project directory instead.\n"

func mcpToolName(it *threadItem) string {
	if it.Server == "" {
		return it.Tool
	}
	return it.Server + "." + it.Tool
}

func formatInput(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var pretty map[string]any
	if err := json.Unmarshal(raw, &pretty); err != nil {
		return string(raw)
	}
	b, _ := json.MarshalIndent(pretty, "", "  ")
	return string(b)
}

// defaultWorkspace is used when no workspace is configured.
func defaultWorkspace() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "goterm-workspace")
}

// See the note in internal/claude: the provider knows how to build itself, and
// internal/bot no longer needs a branch per CLI.
func init() {
	chat.Register(models.APICodexCLI, func(d chat.Deps) chat.Client {
		c := New(d.SystemPrompt)
		c.SetWorkspace(d.Workspace)
		c.SetPool(d.Pool)
		c.SetSystemExtra(d.SystemExtra)
		c.plugins = d.Plugins
		return c
	})
}

// SetSystemExtra registers a function evaluated on every turn and appended to
// the system prompt. See chat.Deps.SystemExtra.
func (c *Client) SetSystemExtra(f func(workspace string) string) { c.systemExtra = f }

// prompt is the operating instructions for THIS turn: the fixed system prompt
// plus whatever systemExtra says right now.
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

// withConfig puts `-c` overrides before the trailing "-" that tells codex to
// read the prompt from stdin; anything after it would be taken as prompt.
func withConfig(args, overrides []string) []string {
	if len(overrides) == 0 {
		return args
	}
	last := len(args) - 1
	out := append(append(append([]string{}, args[:last]...), overrides...), args[last:]...)
	return out
}
