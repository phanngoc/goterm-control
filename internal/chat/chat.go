// Package chat holds the provider-agnostic contract between the bot layer and
// a CLI-backed chat client (claude, codex). It exists so internal/bot does not
// have to import a specific provider package just to name its callback type.
package chat

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/plugins"
	"github.com/ngocp/goterm-control/internal/session"
	"github.com/ngocp/goterm-control/internal/tools"
)

// ErrSessionNotFound means the provider explicitly rejected a saved resume ID.
var ErrSessionNotFound = errors.New("provider session not found")

// StreamCallbacks lets the bot layer react to provider events as they arrive.
type StreamCallbacks struct {
	OnText       func(chunk string)
	OnToolCall   func(name string, inputJSON string)
	OnToolResult func(name string, result tools.ToolResult)
	// OnThinking streams the model's thinking as the CLI reports it: Claude's
	// summarized thinking deltas, codex's reasoning items. An empty chunk
	// marks the end of one thinking block. Nil to ignore.
	OnThinking func(chunk string)
	// OnPhase reports a stretch of the turn that is not a tool and not text,
	// once it is over: the CLI starting up, the wait for the model's first
	// token. It is what lets a trace say where the seconds before the first
	// visible output went. note is free-form detail for the trace. Nil to
	// ignore; a provider that cannot tell simply never calls it.
	OnPhase func(name string, start, end time.Time, note string)
	// OnGoalVerdict reports the judge of a goal (see goal.go) sending the
	// agent back to work: the condition is not met yet, for reason. The turn
	// goes on in the same process. Nil to ignore.
	OnGoalVerdict func(reason string)
	// OnGoalUsage reports, once per CLI call, the tokens spent by the goal's
	// judge rather than by the agent: what the call's per-model usage adds up
	// to beyond the agent's own. in counts every prompt token, cached or
	// not. Nil to ignore.
	OnGoalUsage func(in, out int)
	// OnTrace reports the structure of the call for the trace (see
	// TraceEvent): each API request the CLI made and each tool, with the ids
	// that pair a start with its end. It is separate from OnToolCall and
	// OnToolResult, which carry no ids and are what the chat, room and task
	// log show; a tool's two kinds of callback may arrive in either order
	// relative to each other. Nil to ignore.
	OnTrace func(ev TraceEvent)
}

// Trace hands ev to OnTrace, stamping it now when it carries no time.
func (cb StreamCallbacks) Trace(ev TraceEvent) {
	if cb.OnTrace == nil {
		return
	}
	if ev.At.IsZero() {
		ev.At = time.Now()
	}
	cb.OnTrace(ev)
}

// TracePlugins tells OnTrace which plugins a call starts with. Nothing is
// sent for a nil kit (no toolkit wired). The kit itself is sent, not its
// Loadout: describing it reads the disk (fingerprints), which only a
// listener that records anything should pay for (trace.Turn).
func (cb StreamCallbacks) TracePlugins(kit *plugins.Kit) {
	if kit == nil {
		return
	}
	cb.Trace(TraceEvent{Kind: TracePlugins, Kit: kit})
}

// TraceKind names what a TraceEvent reports.
type TraceKind int

const (
	// TraceGenStart opens one API request of the CLI (a "generation").
	TraceGenStart TraceKind = iota + 1
	// TraceGenEnd closes it, with its usage and when its first token came.
	TraceGenEnd
	// TraceToolStart is a tool call the model made.
	TraceToolStart
	// TraceToolEnd is that call's result.
	TraceToolEnd
	// TracePlugins is the toolkit the call was started with (Kit), sent
	// once the kit is resolved, before the CLI starts.
	TracePlugins
	// TraceMCP is what the CLI said of that toolkit once it came up: each
	// MCP server's status (MCPStatus) and every tool it offers (Tools).
	TraceMCP
)

// TraceEvent is one structural event of a provider call.
//
// IDs are the provider's own (Claude's message id and tool_use_id, codex's
// item id); a provider that has none makes one up, so a start and its end
// always share an ID. ParentID is set on events that belong to a subagent: it
// is the id of the tool call that started the subagent, so the subagent's
// requests and tools hang under that call.
type TraceEvent struct {
	Kind     TraceKind
	ID       string
	ParentID string
	Name     string // tool name, or model for a generation
	Input    string
	Output   string
	IsError  bool
	// At is when the event happened: the start of a generation or tool for
	// a *Start, the end for an *End.
	At time.Time
	// FirstToken is when the request's first token arrived (TraceGenEnd).
	FirstToken time.Time
	Usage      GenUsage // TraceGenEnd
	// Thinking is the start of what the model thought during the request,
	// cut to a preview (TraceGenEnd).
	Thinking string
	// ThinkingLen is how long that thinking was before it was cut.
	ThinkingLen int
	// StopReason is why the request ended, when the provider says
	// (end_turn, tool_use, max_tokens).
	StopReason string

	// Kit is the call's toolkit (TracePlugins). Read it, never change it:
	// the call runs on it.
	Kit *plugins.Kit
	// MCPStatus maps an MCP server to the status the CLI reported for it,
	// and Tools lists the tools the CLI offers the model (TraceMCP).
	MCPStatus map[string]string
	Tools     []string
}

// GenUsage is one API request's token usage.
type GenUsage struct {
	Input, Output, CacheRead, CacheWrite int
	// Context is everything the request read: input plus cache.
	Context int
}

// Phase names a provider reports through StreamCallbacks.OnPhase.
const (
	// PhaseCLIStart is spawn to the CLI's first line: process start, sandbox,
	// settings, MCP servers.
	PhaseCLIStart = "cli-start"
	// PhaseFirstToken is from the CLI being ready to the model's first token
	// of the first call.
	PhaseFirstToken = "first-token"
)

// Compaction is what compacting a conversation did to its size, in tokens.
type Compaction = session.Compaction

// ErrSessionBusy: the conversation has a turn, or a compaction, under way.
var ErrSessionBusy = errors.New("the conversation is in use")

// Compacter is a Client that can compact a conversation on request, between
// turns. It refuses with ErrSessionBusy while a turn runs on it, and a turn
// that arrives meanwhile waits for it to finish.
type Compacter interface {
	Compact(ctx context.Context, sess *session.Session, modelID, memoryContext string, cb StreamCallbacks) (Compaction, error)
}

// SystemPromptRefresher is a Client whose system prompt can be rendered again
// after the first turn, so cross-session memory is worth handing to it on
// every turn rather than only the first.
//
// The Claude CLI records a conversation's system prompt on its first request
// and replays that record on every resume — until the conversation is
// compacted, when it renders the prompt afresh from whatever this launch was
// given. A launch that carries no memory then leaves the rest of a long
// session without it.
type SystemPromptRefresher interface {
	RefreshesSystemPrompt() bool
}

// Client is one turn of conversation against a CLI-backed model.
// Implementations own their own session/thread resume semantics; they read the
// provider session id from sess and write it back on the first turn.
type Client interface {
	// SendMessage sends userText and streams the reply through cb.
	// modelID is the already-resolved model. memoryContext is cross-session
	// memory, injected on new sessions only (a resumed session already carries
	// the history, so re-injecting it pollutes the context).
	SendMessage(ctx context.Context, sess *session.Session, modelID string,
		userText string, memoryContext string, cb StreamCallbacks) error

	// Name returns the provider key stored on the session ("claude", "codex").
	Name() string
}

// Steerer is a Client that can hand a message to a turn already in flight.
//
// Steer delivers text to the turn running on sess, to be read at the model's
// next step — after the tool calls it is waiting on, before it goes on — and
// answered together with what it was already doing. It reports false when
// there is no turn to hand it to: nothing is running on sess, or the turn has
// given its last answer. The caller then does what it did before there was
// steering, which is queue the message for a turn of its own.
type Steerer interface {
	Steer(sess *session.Session, text string) bool
}

// TurnSink is where a turn's output goes as it happens — the one part of a turn
// that knows which channel it is talking to. Telegram edits a message in place;
// the dashboard pushes WebSocket events. Everything else about a turn (trace,
// transcript, message store, memory, auto-continue) is channel-agnostic and
// lives once, in the bot's turn engine.
//
// It is declared here, in the neutral package, rather than in bot or gateway:
// Go compares method parameter types by identity, so two structurally equal
// interfaces in two packages would make the engine satisfy neither caller.
type TurnSink interface {
	// Write appends a chunk of the assistant's reply.
	Write(chunk string)
	// NoteTool reports a tool the model just invoked, as a short label.
	NoteTool(label string)
	// Flush forces any buffered output out before something else is sent.
	Flush()
	// SendPhoto delivers an image the turn produced (e.g. a screenshot).
	SendPhoto(path, caption string)
	// Finalize marks the reply complete.
	Finalize()
}

// ThinkingSink is a TurnSink that also shows what the model is thinking while
// it works. Optional: a sink without it simply does not show thinking.
type ThinkingSink interface {
	NoteThinking(chunk string)
}

// MessageBreaker is a TurnSink that can end the message it is writing and go
// on in a new one, so a turn of many rounds — a /goal — reads as rounds.
// Optional.
type MessageBreaker interface {
	Break()
}

// SteerSink is a TurnSink that shows a message handed to the turn while it was
// running — what was said, in the place the turn is being watched — so the
// record reads in the order things happened. Optional.
type SteerSink interface {
	NoteSteer(text string)
}

// Todo is one line of the model's own plan, as its TodoWrite tool states it.
type Todo struct {
	Content    string `json:"content"`
	Status     string `json:"status"` // pending | in_progress | completed
	ActiveForm string `json:"activeForm,omitempty"`
}

// ToolInputSink is a TurnSink that also wants each tool call in full — the
// command, the path — not only its short label. The room a turn reports to
// uses it to tell which project the work was in. Optional.
type ToolInputSink interface {
	NoteToolInput(name, inputJSON string)
}

// ToolResultSink is a TurnSink that also wants what each tool call returned —
// the session log shows it under the call, as Claude Code does. Optional.
type ToolResultSink interface {
	NoteToolResult(name, output string, isErr bool)
}

// TodoSink is a TurnSink that shows the model's plan: what is done, what it
// is on now, what is left. Called with the whole list each time it changes.
type TodoSink interface {
	NoteTodos(todos []Todo)
}

// ExtractScreenshotPath finds the .png/.jpg path in a screencapture command so
// the bot can send the file as a photo instead of echoing the shell output.
// Handles quoted paths like screencapture -x "/tmp/foo.png".
func ExtractScreenshotPath(cmd string) string {
	for _, p := range strings.Fields(cmd) {
		if strings.HasPrefix(p, "-") {
			continue
		}
		if p == "screencapture" {
			continue
		}
		if strings.Contains(p, ".png") || strings.Contains(p, ".jpg") {
			// Strip surrounding quotes the model sometimes adds.
			p = strings.Trim(p, `"'`)
			return p
		}
	}
	return ""
}

// WorkspaceFor picks the directory a turn runs in: the session's when it has
// one, the agent's own otherwise.
//
// A chat has no project and runs where the agent lives. A turn answering a
// project's room runs in that project's folder — otherwise the work lands in
// whichever agent happened to take the turn, and the next person to look for
// it has three places to search and no way to know which.
func WorkspaceFor(sess *session.Session, fallback string) string {
	if sess != nil {
		if dir := sess.GetWorkspace(); dir != "" {
			return dir
		}
	}
	return fallback
}
