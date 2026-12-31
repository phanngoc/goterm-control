package trace

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/models"
	"github.com/ngocp/goterm-control/internal/plugins"
)

// Turn records one provider call's structure under its llm span, from the
// provider's chat.TraceEvent stream: a generation per API request, each tool
// under the request that asked for it, paired with its result by id, and a
// subagent's requests and tools under the tool call that started it.
//
// It replaces pairing a tool's result with its call by tool name, first in
// first out — which the CLI's parallel tool calls broke: two Reads in flight
// closed in the wrong order and the second never closed at all.
type Turn struct {
	call *Span

	mu      sync.Mutex
	gens    map[string]*Span // message id → generation
	models  map[string]string
	curGen  map[string]*Span // scope (parent tool id, "" for the agent) → its latest generation
	tools   map[string]*Span // tool_use_id → tool
	genN    map[string]int
	genCost float64
	// prev is the conversation's last call before this one, until the first
	// request has been compared with it (Follows).
	prev *coord.LastCall

	// The plugins the call loaded: the event that records them, what it
	// says (JSON, to skip a retry that loaded the same kit) and which plugin
	// each MCP server came from, for when the CLI reports its tools.
	plugins     *Span
	loadout     *plugins.Loadout
	loadoutJSON string
	mcpOwner    map[string]string
}

// PluginsEvent names the event under a call that lists the plugins it
// loaded; its output is a plugins.Loadout as JSON. The dashboard finds it by
// this name.
const PluginsEvent = "plugins"

// NewTurn records under call, the llm span of one provider call. A nil call
// gives a Turn that does nothing.
func NewTurn(call *Span) *Turn {
	return &Turn{call: call, gens: map[string]*Span{}, models: map[string]string{},
		curGen: map[string]*Span{}, tools: map[string]*Span{}, genN: map[string]int{}}
}

// Follows tells the call which one came before it in the same conversation, so
// that a first request which finds the cache gone says why. nil is no call.
func (t *Turn) Follows(prev *coord.LastCall) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prev = prev
}

// Handle is a chat.StreamCallbacks.OnTrace.
func (t *Turn) Handle(ev chat.TraceEvent) {
	if t == nil || t.call == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch ev.Kind {
	case chat.TraceGenStart:
		parent := t.scopeParent(ev.ParentID)
		t.genN[ev.ParentID]++
		sp := parent.ChildWith(fmt.Sprintf("%s #%d", shortModel(ev.Name), t.genN[ev.ParentID]),
			coord.RunTypeGeneration, SpanOpts{Start: ev.At, ExternalID: ev.ID, Model: ev.Name})
		t.gens[ev.ID] = sp
		t.models[ev.ID] = ev.Name
		t.curGen[ev.ParentID] = sp

	case chat.TraceGenEnd:
		sp := t.gens[ev.ID]
		if sp == nil {
			return
		}
		model := ev.Name
		if model == "" {
			model = t.models[ev.ID]
		}
		d, cost := generationDetail(model, ev)
		t.genCost += cost
		sp.SetDetail(d)
		var level, msg string
		if ev.StopReason == "max_tokens" {
			level, msg = coord.LevelWarning, "response cut off at max_tokens"
		}
		if ev.ParentID == "" {
			if miss := coord.CacheMiss(t.prev, model, t.call.startedAt, ev.Usage.CacheRead, ev.Usage.CacheWrite); miss != "" && msg == "" {
				msg = miss
			}
			t.prev = nil
		}
		sp.EndAt(ev.At, generationOutput(ev), nil, EndOpts{KeepTokens: true, Level: level, StatusMessage: msg})

	case chat.TraceToolStart:
		parent := t.curGen[ev.ParentID]
		if parent == nil {
			parent = t.scopeParent(ev.ParentID)
		}
		sp := parent.ChildWith(ev.Name, coord.RunTypeTool, SpanOpts{Start: ev.At, ExternalID: ev.ID})
		sp.SetInputs(ev.Input)
		if ev.ID != "" {
			t.tools[ev.ID] = sp
		}

	case chat.TracePlugins:
		t.recordPlugins(ev)

	case chat.TraceMCP:
		if t.loadout == nil || t.plugins == nil {
			return // a backend that sent no kit: nothing to add it to
		}
		t.loadout.SetMCP(ev.MCPStatus, ev.Tools, t.mcpOwner)
		if b, err := json.Marshal(t.loadout); err == nil {
			t.plugins.SetOutputs(string(b))
		}

	case chat.TraceToolEnd:
		sp := t.tools[ev.ID]
		if sp == nil {
			return // a result with no call we saw: nothing to close
		}
		var err error
		if ev.IsError {
			err = fmt.Errorf("tool reported an error")
		}
		sp.EndAt(ev.At, ev.Output, err, EndOpts{})
	}
}

// recordPlugins writes the call's plugins as an event under it. The kit is
// described here, so a call nobody traces (a nil call: Handle returned
// already) never reads the disk for it. A retry inside the same call that
// loaded the same kit is not written again; one that loaded a different kit
// is, and the MCP report that follows is added to it.
func (t *Turn) recordPlugins(ev chat.TraceEvent) {
	if ev.Kit == nil {
		return
	}
	l := ev.Kit.Loadout()
	b, err := json.Marshal(l)
	if err != nil || string(b) == t.loadoutJSON {
		return
	}
	at := ev.At
	if at.IsZero() {
		at = time.Now()
	}
	owner := map[string]string{}
	for server, plugin := range ev.Kit.Owner {
		owner[server] = plugin
	}
	t.loadout, t.loadoutJSON, t.mcpOwner = l, string(b), owner
	t.plugins = t.call.Event(PluginsEvent, at, string(b))
}

// scopeParent is where a scope's work hangs: the agent's under the call, a
// subagent's under the tool call that started it.
func (t *Turn) scopeParent(scope string) *Span {
	if scope != "" {
		if sp := t.tools[scope]; sp != nil {
			return sp
		}
	}
	return t.call
}

// GenCost is what the call's requests cost at list price, summed.
func (t *Turn) GenCost() float64 {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.genCost
}

// CheckCost compares the requests' cost with the provider's own figure for
// the call. More than 5% apart means the price table is out of date, or a
// request went unseen: worth a WARNING on the call, not an error.
func (t *Turn) CheckCost(provided float64) {
	if t == nil || t.call == nil {
		return
	}
	gen := t.GenCost()
	if gen <= 0 || provided <= 0 {
		return
	}
	if math.Abs(gen-provided)/provided > 0.05 {
		t.call.Warn(fmt.Sprintf("requests add up to $%.4f at list price, the CLI says $%.4f", gen, provided))
	}
}

// generationDetail is a request's usage and its cost at list price, with the
// breakdown the dashboard's cost tooltip shows.
func generationDetail(model string, ev chat.TraceEvent) (coord.RunDetail, float64) {
	u := ev.Usage
	usage, _ := json.Marshal(map[string]int{
		"input": u.Input, "output": u.Output, "cache_read": u.CacheRead, "cache_write": u.CacheWrite,
		"total": u.Input + u.Output + u.CacheRead + u.CacheWrite,
	})
	d := coord.RunDetail{FirstTokenAt: ev.FirstToken, UsageJSON: string(usage), Model: model,
		HasTokens: true, In: u.Input, Out: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite, Ctx: u.Context}
	total := 0.0
	if p, ok := models.PriceFor(model); ok {
		if u.Context > 100_000 && strings.Contains(strings.ToLower(model), "haiku-5-5") {
			if c, ok := models.CostUSD(model, u.Input, u.Output, u.CacheRead, u.CacheWrite, u.Context); ok {
				// The long-prompt tier: CostUSD knows it; split by share.
				total = c
			}
		}
		parts := map[string]float64{
			"input":       float64(u.Input) * p.Input / 1e6,
			"output":      float64(u.Output) * p.Output / 1e6,
			"cache_read":  float64(u.CacheRead) * p.CacheRead / 1e6,
			"cache_write": float64(u.CacheWrite) * p.CacheWrite / 1e6,
		}
		sum := parts["input"] + parts["output"] + parts["cache_read"] + parts["cache_write"]
		if total == 0 {
			total = sum
		}
		parts["total"] = total
		b, _ := json.Marshal(parts)
		d.CostJSON = string(b)
	}
	d.CostUSD = total
	return d, total
}

// generationOutput is what a request said, for the trace: the start of its
// text and of its thinking.
func generationOutput(ev chat.TraceEvent) string {
	out := map[string]any{"text": ev.Output}
	if ev.Thinking != "" {
		out["thinking"] = ev.Thinking
		out["thinking_len"] = ev.ThinkingLen
	}
	if ev.StopReason != "" {
		out["stop_reason"] = ev.StopReason
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// shortModel drops the vendor prefix and date suffix: "claude-opus-5-5".
func shortModel(m string) string {
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	if m == "" {
		return "request"
	}
	return m
}
