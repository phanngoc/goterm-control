package claude

import (
	"fmt"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
)

// previewCap bounds the text and thinking a generation keeps for the trace:
// enough to see what the request said, not a second copy of the transcript.
const previewCap = 2048

// genTracker turns the CLI's stream into the trace's structure: one
// generation per API request (a new message id), the tools each request
// called paired by tool_use_id, and a subagent's requests under the tool call
// that started it.
//
// The stream says when a response arrived, not when its request was sent. A
// request is taken to start where the step before it in the same scope ended:
// the CLI coming up for the first one, the last tool result handed back for
// the rest. That is when the CLI sends the next request, so the gap between
// the two is the model's own time.
type genTracker struct {
	emit func(chat.TraceEvent)
	n    int

	open     map[string]*openGen  // scope → the request being received
	boundary map[string]time.Time // scope → when its last step ended
	firstTok map[string]time.Time // scope → message_start not yet claimed
	thinking map[string]*strings.Builder
	thinkLen map[string]int
}

type openGen struct {
	id, scope, model string
	start, firstTok  time.Time
	lastSeen         time.Time
	usage            chat.GenUsage
	text             strings.Builder
	thinking         string
	thinkLen         int
	stop             string
	// streamed: the response's stream events are coming too, so its end is
	// its message_delta and nothing before it.
	streamed bool
}

func newGenTracker(emit func(chat.TraceEvent)) *genTracker {
	if emit == nil {
		return nil
	}
	return &genTracker{
		emit:     emit,
		open:     map[string]*openGen{},
		boundary: map[string]time.Time{},
		firstTok: map[string]time.Time{},
		thinking: map[string]*strings.Builder{},
		thinkLen: map[string]int{},
	}
}

// ready marks the CLI up: the first request of the conversation starts here.
func (g *genTracker) ready(at time.Time) {
	if g == nil {
		return
	}
	if _, ok := g.boundary[""]; !ok {
		g.boundary[""] = at
	}
}

// messageStart is the first byte of a response in scope.
func (g *genTracker) messageStart(scope string, at time.Time) {
	if g == nil {
		return
	}
	g.firstTok[scope] = at
}

// think collects streamed thinking of scope until its request is known.
func (g *genTracker) think(scope, chunk string) {
	if g == nil || chunk == "" {
		return
	}
	b := g.thinking[scope]
	if b == nil {
		b = &strings.Builder{}
		g.thinking[scope] = b
	}
	g.thinkLen[scope] += len(chunk)
	if b.Len() < previewCap {
		b.WriteString(chunk)
	}
}

// assistant is one "assistant" line: a content block of a response.
func (g *genTracker) assistant(scope string, msg *cliMessage, fallbackModel string, at time.Time) {
	if g == nil || msg == nil {
		return
	}
	cur := g.open[scope]
	if cur != nil && msg.ID != "" && cur.id != msg.ID {
		g.close(scope)
		cur = nil
	}
	if cur == nil {
		g.n++
		id := msg.ID
		if id == "" {
			id = fmt.Sprintf("gen-%d", g.n)
		}
		start := g.boundary[scope]
		if start.IsZero() || start.After(at) {
			start = at
		}
		model := msg.Model
		if model == "" {
			model = fallbackModel
		}
		cur = &openGen{id: id, scope: scope, model: model, start: start}
		_, cur.streamed = g.firstTok[scope]
		if ft, ok := g.firstTok[scope]; ok && !ft.Before(start) && !ft.After(at) {
			cur.firstTok = ft
		} else {
			cur.firstTok = at
		}
		delete(g.firstTok, scope)
		if b := g.thinking[scope]; b != nil {
			cur.thinking = b.String()
			cur.thinkLen = g.thinkLen[scope]
			delete(g.thinking, scope)
			delete(g.thinkLen, scope)
		}
		g.open[scope] = cur
		g.emit(chat.TraceEvent{Kind: chat.TraceGenStart, ID: id, ParentID: scope, Name: model, At: start})
	}
	cur.lastSeen = at
	if u := msg.Usage; u != nil {
		// Every block of a response repeats the response's usage; the last
		// one is the most complete (output grows as blocks are written).
		cur.usage = chat.GenUsage{Input: u.InputTokens, Output: u.OutputTokens,
			CacheRead: u.CacheReadInputTokens, CacheWrite: u.CacheCreationInputTokens, Context: u.contextTokens()}
	}
	if msg.StopReason != "" {
		cur.stop = msg.StopReason
	}
	for _, b := range msg.Content {
		if b.Type == "text" && cur.text.Len() < previewCap {
			cur.text.WriteString(b.Text)
		}
	}
}

// messageDelta is the end of the response in scope, with its final usage. It
// comes after the response's last "assistant" line, whose output count was
// taken when the response began.
func (g *genTracker) messageDelta(scope string, u *cliUsage) {
	if g == nil || u == nil {
		return
	}
	cur := g.open[scope]
	if cur == nil {
		return
	}
	if u.OutputTokens > cur.usage.Output {
		cur.usage.Output = u.OutputTokens
	}
	g.close(scope)
}

// toolStart is a tool_use block of the current response in scope.
func (g *genTracker) toolStart(scope, id, name, input string, at time.Time) {
	if g == nil {
		return
	}
	g.emit(chat.TraceEvent{Kind: chat.TraceToolStart, ID: id, ParentID: scope, Name: name, Input: input, At: at})
}

// toolEnd is a tool_result handed back to the model in scope. The response
// that asked for the tool is not always complete by then: the CLI starts a tool
// as soon as its block is written, and a quick one can finish while the
// response goes on to ask for the next. Closing it here recorded that one
// request twice. Without stream events there is no better sign of its end.
func (g *genTracker) toolEnd(scope, id, output string, isErr bool, at time.Time) {
	if g == nil {
		return
	}
	if cur := g.open[scope]; cur != nil && !cur.streamed {
		g.close(scope)
	}
	g.emit(chat.TraceEvent{Kind: chat.TraceToolEnd, ID: id, ParentID: scope, Output: output, IsError: isErr, At: at})
	if at.After(g.boundary[scope]) {
		g.boundary[scope] = at
	}
}

// close ends the request being received in scope, if any.
func (g *genTracker) close(scope string) {
	cur := g.open[scope]
	if cur == nil {
		return
	}
	delete(g.open, scope)
	end := cur.lastSeen
	if end.IsZero() {
		end = cur.start
	}
	out := cur.text.String()
	if len(out) > previewCap {
		out = out[:previewCap]
	}
	thinking := cur.thinking
	if len(thinking) > previewCap {
		thinking = thinking[:previewCap]
	}
	g.emit(chat.TraceEvent{Kind: chat.TraceGenEnd, ID: cur.id, ParentID: scope, Name: cur.model,
		Output: out, At: end, FirstToken: cur.firstTok, Usage: cur.usage,
		Thinking: thinking, ThinkingLen: cur.thinkLen, StopReason: cur.stop})
	if end.After(g.boundary[scope]) {
		g.boundary[scope] = end
	}
}

// finish ends every open request: the call is over.
func (g *genTracker) finish() {
	if g == nil {
		return
	}
	for scope := range g.open {
		g.close(scope)
	}
}
