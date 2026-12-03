// Package chat holds the provider-agnostic contract between the bot layer and
// a CLI-backed chat client (claude, codex). It exists so internal/bot does not
// have to import a specific provider package just to name its callback type.
package chat

import (
	"context"
	"errors"
	"strings"
	"time"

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
