// Package opencode runs a turn through the opencode CLI
// (https://github.com/anomalyco/opencode) as a subprocess, the way the claude
// and codex packages do.
//
// opencode also has a `serve` mode with an HTTP API, and it is deliberately not
// used. A subprocess is the shape the other two already have, so it inherits
// the process-group cleanup that keeps a CLI from outliving the gateway; a
// server is a second lifetime to supervise, and nothing here needs one yet.
package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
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

// opencodeBin is the name of the opencode CLI binary.
const opencodeBin = "opencode"

// ProviderName is the session-storage key for this provider.
const ProviderName = "opencode"

// Client wraps the opencode CLI subprocess.
type Client struct {
	systemPrompt string
	// systemExtra is re-read every turn; see chat.Deps.SystemExtra.
	systemExtra func(workspace string) string
	// plugins is re-read every turn too; see chat.Deps.Plugins.
	plugins   func(workspace string) *plugins.Kit
	pool      *credentials.Pool
	workspace string
}

// VendorKeys, when set (at gateway start), returns the vendor API keys to add
// to a turn's environment given what it already has (credentials.VendorEnv).
var VendorKeys func(base []string) []string

// New creates an opencode client. The CLI owns its own auth and its own tool
// loop, exactly as codex does.
func New(systemPrompt string) *Client {
	log.Printf("opencode: subprocess client initialized")
	return &Client{systemPrompt: systemPrompt}
}

// SetPool attaches the credential pool this client rotates sessions across.
func (c *Client) SetPool(p *credentials.Pool) { c.pool = p }

// SetWorkspace sets the working directory for spawned CLI processes.
func (c *Client) SetWorkspace(dir string) { c.workspace = dir }

// Name identifies this provider in session storage.
func (c *Client) Name() string { return ProviderName }

func (c *Client) account(sess *session.Session) (credentials.Account, error) {
	if c.pool == nil || c.pool.Empty() {
		return credentials.Account{}, nil
	}
	acct, err := c.pool.Pick(sess.GetAccount())
	if err != nil {
		return credentials.Account{}, err
	}
	sess.SetAccount(acct.Name)
	c.pool.MarkStarted(acct.Name)
	return acct, nil
}

func (c *Client) recordOutcome(acct credentials.Account, err error) {
	if c.pool == nil || acct.Name == "" {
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

// SendMessage runs one turn and streams its events through cb.
//
// opencode has no flag for an extra system prompt, so like codex the prompt and
// memory are folded into the first message of a session; the session carries
// them from then on.
func (c *Client) SendMessage(ctx context.Context, sess *session.Session, modelID string,
	userText string, memoryContext string, cb chat.StreamCallbacks) (err error) {

	if err := chat.RequireUnsandboxed(sess, "opencode"); err != nil {
		return err
	}
	acct, err := c.account(sess)
	if err != nil {
		return err
	}
	defer func() { c.recordOutcome(acct, err) }()

	sessionID := sess.GetSessionID()
	// A session belonging to another CLI cannot be resumed here. Starting a
	// fresh one is the only option that does not fail every turn after a
	// provider switch.
	isNew := sessionID == "" || sess.GetProvider() != ProviderName

	prompt := userText
	if isNew {
		prompt = c.firstTurnPrompt(userText, memoryContext, chat.WorkspaceFor(sess, c.workspace))
	}

	cmd := fsguard.CommandContext(ctx, opencodeBin, buildArgs(modelID, sessionID, isNew)...)
	execution.Detach(cmd)
	cmd.Env = credentials.ApplyEnv(os.Environ(), acct)
	// API keys for the model vendors opencode can reach (OpenAI, DeepSeek,
	// Kimi, GLM, Qwen…), from the dashboard's credential store; an explicit
	// variable in the gateway's own environment wins.
	if fn := VendorKeys; fn != nil {
		cmd.Env = append(cmd.Env, fn(cmd.Env)...)
	}
	kit := c.kit(chat.WorkspaceFor(sess, c.workspace))
	cb.TracePlugins(kit)
	// The session's opening message holds the prompt; say what changed in
	// the plugins since (plugins/drift.go).
	pluginNote, rememberKit := chat.PluginNote(kit, sessionID, isNew, userText)
	if pluginNote != "" {
		prompt += "\n\n" + pluginNote
	}
	defer func() {
		if err == nil && rememberKit {
			kit.Remember(sess.GetSessionID())
		}
	}()
	cmd.Env = kit.ApplyEnv(cmd.Env)
	// opencode takes extra config only as a whole document in this variable.
	// An operator who already set it keeps theirs: merging two JSON configs
	// here would be guessing at which of them they meant.
	if cfg := kit.OpencodeConfig(); cfg != "" {
		if os.Getenv("OPENCODE_CONFIG_CONTENT") == "" {
			cmd.Env = append(cmd.Env, "OPENCODE_CONFIG_CONTENT="+cfg)
		} else {
			log.Printf("opencode: OPENCODE_CONFIG_CONTENT is already set; plugin MCP servers and hooks left out")
		}
	}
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
	// The message goes on stdin rather than argv: a prompt with a newline, a
	// quote or a leading dash is ordinary here and would be a quoting bug there.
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
		return fmt.Errorf("start opencode: %w", err)
	}
	defer execution.Track(cmd)()
	// The stall watch reads the CPU of this process group (gateway/stall.go).
	sess.SetPID(cmd.Process.Pid)
	defer sess.SetPID(0)

	var lastErrLine string
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		s := bufio.NewScanner(stderr)
		for s.Scan() {
			if line := s.Text(); line != "" {
				lastErrLine = line
				log.Printf("opencode stderr: %s", line)
			}
		}
	}()

	// Every exit path reaps the child: returning on a stream error without
	// waiting leaves a zombie and a goroutine blocked on a pipe that never
	// closes, one per failed turn.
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
	abort := func(err error) error {
		if cmd.Process != nil {
			_ = execution.KillGroup(cmd.Process)
		}
		_ = reap()
		return err
	}
	defer reap()

	sawText := false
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
			continue // the CLI also prints non-JSON diagnostics on stdout
		}

		// Every event carries the session id, so the first one is enough — and
		// taking it from any event rather than a dedicated "started" type means
		// a turn whose opening event we do not handle still records where to
		// resume from.
		if isNew && ev.SessionID != "" && sess.GetSessionID() == "" {
			sess.SetSessionID(ev.SessionID)
			sess.SetProvider(ProviderName)
			log.Printf("opencode: session_id=%s", ev.SessionID)
		}

		switch ev.Type {
		case "text":
			if ev.Part == nil || ev.Part.Text == "" {
				continue
			}
			sawText = true
			if cb.OnText != nil {
				cb.OnText(ev.Part.Text)
			}

		case "tool_use":
			if ev.Part == nil || ev.Part.State == nil {
				continue
			}
			name := ev.Part.Tool
			if name == "" {
				name = "tool"
			}
			// opencode reports a tool once, already finished — there is no
			// started event to pair with. So the call and its result are
			// announced together rather than the sink being told about a call
			// that, as far as it knows, never came back.
			traceTool(cb, ev.Part, name)
			if cb.OnToolCall != nil {
				cb.OnToolCall(name, ev.Part.State.inputJSON())
			}
			if cb.OnToolResult != nil {
				cb.OnToolResult(name, toolResult(ev.Part.State))
			}

		case "step_finish":
			// Not bookkeeping: the threshold memory flush reads what the turn
			// actually carried, so a backend that stays silent here never
			// flushes. Cached input counts — it is context the model saw.
			if ev.Part != nil && ev.Part.Tokens != nil {
				u := ev.Part.Tokens
				sess.AddTokens(u.Input, u.Output)
				sess.AddUsage(u.Cache.Read, u.Cache.Write, ev.Part.Cost)
				sess.SetLastContextTokens(u.Input + u.Cache.Read)
			}

		case "error":
			return abort(fmt.Errorf("opencode error: %s", errorText(ev.Error, lastErrLine)))
		}
	}
	if err := scanner.Err(); err != nil {
		return abort(fmt.Errorf("read opencode output: %w", err))
	}

	if err := reap(); err != nil {
		// A named session the CLI does not know is the one failure the bot
		// layer handles rather than surfaces: it starts a fresh session instead
		// of leaving the conversation permanently broken.
		if !isNew && sessionNotFound(lastErrLine) {
			return chat.ErrSessionNotFound
		}
		if lastErrLine != "" {
			return fmt.Errorf("opencode: %w (%s)", err, lastErrLine)
		}
		return fmt.Errorf("opencode: %w", err)
	}
	if !sawText {
		log.Printf("opencode: turn produced no text (stderr: %s)", lastErrLine)
	}
	sess.IncrementMessages()
	return nil
}

// buildArgs assembles the CLI invocation. The message itself is not here: it
// arrives on stdin.
func buildArgs(modelID, sessionID string, isNew bool) []string {
	args := []string{"run", "--format", "json"}
	if modelID != "" {
		args = append(args, "--model", modelID)
	}
	if !isNew && sessionID != "" {
		args = append(args, "--session", sessionID)
	}
	return args
}

// firstTurnPrompt folds the system prompt and memory into the opening message,
// because opencode has no flag that carries them separately. Later turns resume
// a session that already holds them.
func (c *Client) firstTurnPrompt(userText, memoryContext, workspace string) string {
	var b strings.Builder
	if p := strings.TrimSpace(c.prompt(workspace)); p != "" {
		b.WriteString(p)
		b.WriteString("\n\n")
	}
	if m := strings.TrimSpace(memoryContext); m != "" {
		b.WriteString(m)
		b.WriteString("\n\n")
	}
	b.WriteString(userText)
	return b.String()
}

func toolResult(s *toolState) tools.ToolResult {
	if s.Status == "error" || s.Error != "" {
		msg := s.Error
		if msg == "" {
			msg = "tool failed"
		}
		return tools.ToolResult{Output: msg, IsError: true}
	}
	return tools.ToolResult{Output: s.Output}
}

func errorText(raw json.RawMessage, fallback string) string {
	if len(raw) > 0 {
		var msg struct {
			Message string `json:"message"`
			Name    string `json:"name"`
		}
		if err := json.Unmarshal(raw, &msg); err == nil {
			if msg.Message != "" {
				return msg.Message
			}
			if msg.Name != "" {
				return msg.Name
			}
		}
		return string(raw)
	}
	if fallback != "" {
		return fallback
	}
	return "unknown error"
}

// sessionNotFound recognises the CLI's own words for a session id it cannot
// resume. Matched loosely on purpose: the alternative is treating a stale id as
// a hard failure, which breaks a conversation permanently rather than for one
// turn.
func sessionNotFound(stderr string) bool {
	s := strings.ToLower(stderr)
	return strings.Contains(s, "session not found") || strings.Contains(s, "no such session")
}

// Registering here is what lets internal/bot stay ignorant of this package;
// config imports it for the side effect.
func init() {
	chat.Register(models.APIOpenCodeCLI, func(d chat.Deps) chat.Client {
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

// traceTool reports a finished tool to the trace: opencode announces a tool
// once, already done, so its start and end go out together, at the times the
// tool says it ran when it says.
func traceTool(cb chat.StreamCallbacks, p *part, name string) {
	if cb.OnTrace == nil {
		return
	}
	id := p.CallID
	if id == "" {
		id = p.ID
	}
	if id == "" {
		id = fmt.Sprintf("oc-%d", time.Now().UnixNano())
	}
	start, end := time.Now(), time.Now()
	if t := p.State.Time; t != nil && t.Start > 0 {
		start = time.UnixMilli(t.Start)
		if t.End >= t.Start {
			end = time.UnixMilli(t.End)
		}
	}
	res := toolResult(p.State)
	cb.Trace(chat.TraceEvent{Kind: chat.TraceToolStart, ID: id, Name: name, Input: p.State.inputJSON(), At: start})
	cb.Trace(chat.TraceEvent{Kind: chat.TraceToolEnd, ID: id, Output: res.Output, IsError: res.IsError, At: end})
}
