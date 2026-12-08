package gateway

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

// The trace RPCs (trace v2, docs/design/trace-v2.md). Operator only, like the
// rest of the admin page: none of them is in memberMethods. The wire shapes
// are mirrored in dashboard/src/admin/trace/types.ts.

type tracesListParams struct {
	AgentID    string  `json:"agent_id,omitempty"`
	Kind       string  `json:"kind,omitempty"`
	Status     string  `json:"status,omitempty"`
	Level      string  `json:"level,omitempty"`
	ChannelID  string  `json:"channel_id,omitempty"`
	SessionID  string  `json:"session_id,omitempty"`
	Tag        string  `json:"tag,omitempty"`
	Search     string  `json:"search,omitempty"`
	Since      string  `json:"since,omitempty"`
	Until      string  `json:"until,omitempty"`
	MinDurMS   int64   `json:"min_duration_ms,omitempty"`
	MinCostUSD float64 `json:"min_cost_usd,omitempty"`
	Bookmarked bool    `json:"bookmarked,omitempty"`
	Sort       string  `json:"sort,omitempty"`
	Cursor     string  `json:"cursor,omitempty"`
	Limit      int     `json:"limit,omitempty"`
}

type tracesListResult struct {
	Traces     []coord.TraceSummary `json:"traces"`
	NextCursor string               `json:"next_cursor,omitempty"`
}

func parseParams(params json.RawMessage, into any) error {
	if len(params) == 0 {
		return nil
	}
	if err := json.Unmarshal(params, into); err != nil {
		return fmt.Errorf("invalid params: %w", err)
	}
	return nil
}

// parseWhen reads an RFC 3339 time; empty or unreadable is zero.
func parseWhen(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

func handleTracesList(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p tracesListParams
	if err := parseParams(params, &p); err != nil {
		return nil, err
	}
	limit := p.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	before, offset := coord.ParseCursor(p.Cursor)
	page, err := deps.Coord.ListTraces(coord.TraceFilter{
		AgentID: p.AgentID, Kind: p.Kind, Status: p.Status, Level: p.Level,
		ChannelID: p.ChannelID, SessionID: p.SessionID, Tag: p.Tag, Search: p.Search,
		Since: parseWhen(p.Since), Until: parseWhen(p.Until),
		MinDurMS: p.MinDurMS, MinCost: p.MinCostUSD, Bookmarked: p.Bookmarked,
		Sort: p.Sort, Before: before, Offset: offset, Limit: limit,
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(tracesListResult{Traces: page, NextCursor: coord.NextCursor(p.Sort, page, offset, limit)})
}

// runNode is one run as the trace view reads it: no payloads, and the numbers
// of the subtree it heads.
type runNode struct {
	coord.Run
	Tags           []string           `json:"tags"`
	TTFTMS         int64              `json:"ttft_ms,omitempty"`
	Usage          map[string]float64 `json:"usage,omitempty"`
	Cost           map[string]float64 `json:"cost,omitempty"`
	SubtreeCostUSD float64            `json:"subtree_cost_usd"`
	SubtreeWallMS  int64              `json:"subtree_wall_ms"`
	SubtreeErrors  int                `json:"subtree_errors"`
	ChildCount     int                `json:"child_count"`
}

// MarshalJSON flattens the embedded run but lets tags be a list.
func (n runNode) MarshalJSON() ([]byte, error) {
	type run coord.Run
	b, err := json.Marshal(run(n.Run))
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	m["tags"] = n.Tags
	if n.TTFTMS > 0 {
		m["ttft_ms"] = n.TTFTMS
	}
	if n.Usage != nil {
		m["usage"] = n.Usage
	}
	if n.Cost != nil {
		m["cost"] = n.Cost
	}
	if n.FirstTokenAt.IsZero() {
		delete(m, "first_token_at")
	}
	if n.EndedAt.IsZero() {
		delete(m, "ended_at")
	}
	m["subtree_cost_usd"] = n.SubtreeCostUSD
	m["subtree_wall_ms"] = n.SubtreeWallMS
	m["subtree_errors"] = n.SubtreeErrors
	m["child_count"] = n.ChildCount
	return json.Marshal(m)
}

// buildTree turns a trace's runs into nodes with subtree numbers.
//
// A subtree's cost is counted the way billing counts it: an llm or memory run
// carries the cost of everything it did (the CLI's own figure), and the
// generations under it are a breakdown of that figure, not more of it. So a
// node of those types contributes its own cost and nothing under it; any
// other node sums its children.
func buildTree(runs []coord.Run, now time.Time) []runNode {
	nodes := make([]runNode, len(runs))
	idx := map[string]int{}
	for i, r := range runs {
		nodes[i] = runNode{Run: r, Tags: coord.ParseTags(r.Tags)}
		idx[r.ID] = i
		if !r.FirstTokenAt.IsZero() {
			nodes[i].TTFTMS = r.FirstTokenAt.Sub(r.StartedAt).Milliseconds()
		}
		nodes[i].Usage = jsonNumbers(r.UsageJSON)
		nodes[i].Cost = jsonNumbers(r.CostJSON)
	}
	end := func(r coord.Run) time.Time {
		switch {
		case !r.EndedAt.IsZero():
			return r.EndedAt
		case r.Status == coord.StatusPending:
			return now
		}
		return r.StartedAt.Add(time.Duration(r.DurationMS) * time.Millisecond)
	}
	starts := make([]time.Time, len(runs))
	ends := make([]time.Time, len(runs))
	for i, r := range runs {
		starts[i], ends[i] = r.StartedAt, end(r)
		if r.Status == coord.StatusError {
			nodes[i].SubtreeErrors = 1
		}
	}
	// Children come after their parent in dotted order; walking backwards
	// folds every child into its parent before the parent is folded further.
	childCost := make([]float64, len(runs))
	for i := len(runs) - 1; i >= 0; i-- {
		n := &nodes[i]
		switch n.RunType {
		case coord.RunTypeLLM, coord.RunTypeMemory, coord.RunTypeGeneration:
			n.SubtreeCostUSD = n.CostUSD
			if n.CostUSD == 0 && n.RunType == coord.RunTypeLLM {
				n.SubtreeCostUSD = childCost[i] // a call still running: its requests so far
			}
		default:
			n.SubtreeCostUSD = childCost[i]
		}
		n.SubtreeWallMS = ends[i].Sub(starts[i]).Milliseconds()
		p, ok := idx[n.ParentRunID]
		if !ok || n.ParentRunID == "" {
			continue
		}
		nodes[p].ChildCount++
		childCost[p] += n.SubtreeCostUSD
		nodes[p].SubtreeErrors += n.SubtreeErrors
		if starts[i].Before(starts[p]) {
			starts[p] = starts[i]
		}
		if ends[i].After(ends[p]) {
			ends[p] = ends[i]
		}
	}
	return nodes
}

func jsonNumbers(s string) map[string]float64 {
	if s == "" {
		return nil
	}
	var m map[string]float64
	if json.Unmarshal([]byte(s), &m) != nil {
		return nil
	}
	return m
}

type traceGetParams struct {
	TraceID string `json:"trace_id"`
}

type traceGetResult struct {
	Root   *coord.TraceSummary `json:"root"`
	Runs   []runNode           `json:"runs"`
	Linked []coord.LinkedTrace `json:"linked"`
}

func handleTraceGet(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p traceGetParams
	if err := parseParams(params, &p); err != nil {
		return nil, err
	}
	if p.TraceID == "" {
		return nil, fmt.Errorf("trace_id is required")
	}
	root, err := deps.Coord.TraceRoot(p.TraceID)
	if err != nil {
		return nil, err
	}
	runs, err := deps.Coord.GetTraceTree(p.TraceID)
	if err != nil {
		return nil, err
	}
	linked, err := deps.Coord.LinkedTraces(p.TraceID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(traceGetResult{Root: root, Runs: buildTree(runs, time.Now()), Linked: linked})
}

type tracesIOParams struct {
	RunIDs []string `json:"run_ids"`
}

func handleTracesIO(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p tracesIOParams
	if err := parseParams(params, &p); err != nil {
		return nil, err
	}
	if len(p.RunIDs) > 20 {
		return nil, fmt.Errorf("at most 20 run_ids per call")
	}
	io, err := deps.Coord.GetRunIO(p.RunIDs)
	if err != nil {
		return nil, err
	}
	return json.Marshal(io)
}

type tracesSessionParams struct {
	SessionID string `json:"session_id,omitempty"`
	ChannelID string `json:"channel_id,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

func handleTracesSession(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p tracesSessionParams
	if err := parseParams(params, &p); err != nil {
		return nil, err
	}
	if p.SessionID == "" && p.ChannelID == "" {
		return nil, fmt.Errorf("session_id or channel_id is required")
	}
	turns, err := deps.Coord.TraceSession(p.SessionID, p.ChannelID, p.Limit)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"turns": turns})
}

type tracesStatsParams struct {
	Since   string `json:"since,omitempty"`
	AgentID string `json:"agent_id,omitempty"`
}

func handleTracesStats(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p tracesStatsParams
	if err := parseParams(params, &p); err != nil {
		return nil, err
	}
	since := parseWhen(p.Since)
	if since.IsZero() {
		since = time.Now().Add(-7 * 24 * time.Hour)
	}
	st, err := deps.Coord.TraceStatsSince(since, p.AgentID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(st)
}

func handleTracesInsights(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p traceGetParams
	if err := parseParams(params, &p); err != nil {
		return nil, err
	}
	if p.TraceID == "" {
		return nil, fmt.Errorf("trace_id is required")
	}
	in, err := deps.Coord.TraceInsights(p.TraceID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(in)
}

type tracesBookmarkParams struct {
	TraceID    string `json:"trace_id"`
	Bookmarked bool   `json:"bookmarked"`
	Note       string `json:"note"`
}

func handleTracesBookmark(deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p tracesBookmarkParams
	if err := parseParams(params, &p); err != nil {
		return nil, err
	}
	if p.TraceID == "" {
		return nil, fmt.Errorf("trace_id is required")
	}
	if err := deps.Coord.SetTraceBookmark(p.TraceID, p.Bookmarked, p.Note); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]bool{"ok": true})
}
