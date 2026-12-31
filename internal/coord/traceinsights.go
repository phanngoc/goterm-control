package coord

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

// What a trace says about where its time and money went, and the handful of
// patterns worth a person's attention: the part of the trace page that says
// what to optimise rather than only showing what happened.

// Percentiles of one measure over a window.
type Percentiles struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	N   int     `json:"n"`
}

func percentiles(v []float64) Percentiles {
	if len(v) == 0 {
		return Percentiles{}
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	at := func(q float64) float64 {
		i := int(math.Ceil(q*float64(len(s)))) - 1
		return s[max(0, min(i, len(s)-1))]
	}
	return Percentiles{P50: at(0.50), P95: at(0.95), N: len(s)}
}

// ToolStat is one tool's record over a window.
type ToolStat struct {
	Name    string  `json:"name"`
	Calls   int     `json:"calls"`
	TotalMS int64   `json:"total_ms"`
	AvgMS   float64 `json:"avg_ms"`
	P95MS   float64 `json:"p95_ms"`
	Errors  int     `json:"errors"`
}

// CacheStat is how much of what an agent's calls read came from cache.
type CacheStat struct {
	AgentID   string  `json:"agent_id"`
	HitRate   float64 `json:"hit_rate"`
	CacheRead int     `json:"cache_read"`
	Input     int     `json:"input"`
}

// CostDay is one day's spend on one model.
type CostDay struct {
	Day     string  `json:"day"`
	Model   string  `json:"model"`
	CostUSD float64 `json:"cost_usd"`
}

// FlaggedTrace is a recent trace the rules found something in.
type FlaggedTrace struct {
	TraceID   string    `json:"trace_id"`
	Name      string    `json:"name"`
	AgentID   string    `json:"agent_id"`
	StartedAt time.Time `json:"started_at"`
	Findings  int       `json:"findings"`
	Top       string    `json:"top"`
}

// TraceStats is the optimisation page: how the agents' turns behaved over a
// window.
type TraceStats struct {
	Since      time.Time   `json:"since"`
	Until      time.Time   `json:"until"`
	Turns      int         `json:"turns"`
	LatencyMS  Percentiles `json:"latency_ms"`
	TTFTMS     Percentiles `json:"ttft_ms"`
	CLIStartMS Percentiles `json:"cli_start_ms"`
	QueueMS    Percentiles `json:"queue_ms"`
	CostByDay  []CostDay   `json:"cost_by_day"`
	TopTools   []ToolStat  `json:"top_tools"`
	Cache      []CacheStat `json:"cache"`
	// CacheMisses is how often a conversation had to be written again, by why.
	CacheMisses []CacheMissStat `json:"cache_misses"`
	Flagged     []FlaggedTrace  `json:"flagged"`
}

// floats runs a one-column query of numbers.
func (db *DB) floats(q string, args ...any) ([]float64, error) {
	rows, err := db.conn.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []float64
	for rows.Next() {
		var v float64
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// agentCond narrows a query on runs aliased r to one agent, or none.
func agentCond(agentID string) (string, []any) {
	if agentID == "" {
		return "", nil
	}
	return " AND r.agent_id = ?", []any{agentID}
}

// TraceStatsSince measures the turns and tasks (not schedules) since since.
func (db *DB) TraceStatsSince(since time.Time, agentID string) (*TraceStats, error) {
	now := time.Now()
	out := &TraceStats{Since: since, Until: now, CostByDay: []CostDay{}, TopTools: []ToolStat{},
		Cache: []CacheStat{}, Flagged: []FlaggedTrace{}}
	ac, aa := agentCond(agentID)
	from := ts(since)
	arg := func(extra ...any) []any { return append(append([]any{from}, extra...), aa...) }

	lat, err := db.floats(`SELECT r.duration_ms FROM runs r WHERE r.parent_run_id = '' AND r.run_type IN ('chain', 'task')
		AND r.status != 'pending' AND r.started_at >= ?`+ac, arg()...)
	if err != nil {
		return nil, fmt.Errorf("trace stats: %w", err)
	}
	out.Turns, out.LatencyMS = len(lat), percentiles(lat)
	ttft, _ := db.floats(`SELECT r.agg_ttft_ms FROM runs r WHERE r.parent_run_id = '' AND r.run_type IN ('chain', 'task')
		AND r.agg_ttft_ms > 0 AND r.started_at >= ?`+ac, arg()...)
	out.TTFTMS = percentiles(ttft)
	cli, _ := db.floats(`SELECT r.duration_ms FROM runs r WHERE r.run_type = 'phase' AND r.name = 'cli-start'
		AND r.started_at >= ?`+ac, arg()...)
	out.CLIStartMS = percentiles(cli)
	q, _ := db.floats(`SELECT r.duration_ms FROM runs r WHERE r.run_type = 'phase' AND r.name = 'queue'
		AND r.started_at >= ?`+ac, arg()...)
	out.QueueMS = percentiles(q)

	rows, err := db.conn.Query(`SELECT substr(r.started_at, 1, 10), r.model, sum(r.cost_usd) FROM runs r
		WHERE r.run_type IN ('llm', 'memory') AND r.started_at >= ?`+ac+`
		GROUP BY 1, 2 HAVING sum(r.cost_usd) > 0 ORDER BY 1, 2`, arg()...)
	if err != nil {
		return nil, fmt.Errorf("trace stats: cost: %w", err)
	}
	for rows.Next() {
		var d CostDay
		if err := rows.Scan(&d.Day, &d.Model, &d.CostUSD); err != nil {
			rows.Close()
			return nil, err
		}
		out.CostByDay = append(out.CostByDay, d)
	}
	rows.Close()

	rows, err = db.conn.Query(`SELECT r.name, r.duration_ms, r.status FROM runs r
		WHERE r.run_type = 'tool' AND r.status != 'pending' AND r.started_at >= ?`+ac, arg()...)
	if err != nil {
		return nil, fmt.Errorf("trace stats: tools: %w", err)
	}
	byTool := map[string]*ToolStat{}
	durs := map[string][]float64{}
	for rows.Next() {
		var name, status string
		var d int64
		if err := rows.Scan(&name, &d, &status); err != nil {
			rows.Close()
			return nil, err
		}
		t := byTool[name]
		if t == nil {
			t = &ToolStat{Name: name}
			byTool[name] = t
		}
		t.Calls++
		t.TotalMS += d
		if status == StatusError {
			t.Errors++
		}
		durs[name] = append(durs[name], float64(d))
	}
	rows.Close()
	for name, t := range byTool {
		t.AvgMS = float64(t.TotalMS) / float64(t.Calls)
		t.P95MS = percentiles(durs[name]).P95
		out.TopTools = append(out.TopTools, *t)
	}
	sort.Slice(out.TopTools, func(i, j int) bool { return out.TopTools[i].TotalMS > out.TopTools[j].TotalMS })
	if len(out.TopTools) > 15 {
		out.TopTools = out.TopTools[:15]
	}

	rows, err = db.conn.Query(`SELECT r.agent_id, sum(r.cache_read_tokens), sum(r.input_tokens) FROM runs r
		WHERE r.run_type = 'llm' AND r.started_at >= ?`+ac+` GROUP BY 1 ORDER BY 1`, arg()...)
	if err != nil {
		return nil, fmt.Errorf("trace stats: cache: %w", err)
	}
	for rows.Next() {
		var c CacheStat
		if err := rows.Scan(&c.AgentID, &c.CacheRead, &c.Input); err != nil {
			rows.Close()
			return nil, err
		}
		if c.CacheRead+c.Input > 0 {
			c.HitRate = float64(c.CacheRead) / float64(c.CacheRead+c.Input)
		}
		out.Cache = append(out.Cache, c)
	}
	rows.Close()

	if out.CacheMisses, err = db.cacheMisses(since, agentID); err != nil {
		return nil, err
	}

	// The rules over the most recent turns: what a person should look at.
	recent, err := db.ListTraces(TraceFilter{AgentID: agentID, Since: since, Limit: 60})
	if err != nil {
		return nil, err
	}
	for _, t := range recent {
		if t.Status == StatusPending || t.Kind == TraceKindMemory {
			continue
		}
		in, err := db.TraceInsights(t.TraceID)
		if err != nil || len(in.Findings) == 0 {
			continue
		}
		top := in.Findings[0]
		out.Flagged = append(out.Flagged, FlaggedTrace{TraceID: t.TraceID, Name: t.Name, AgentID: t.AgentID,
			StartedAt: t.StartedAt, Findings: len(in.Findings), Top: top.Title})
	}
	sort.SliceStable(out.Flagged, func(i, j int) bool { return out.Flagged[i].Findings > out.Flagged[j].Findings })
	if len(out.Flagged) > 20 {
		out.Flagged = out.Flagged[:20]
	}
	return out, nil
}

// Breakdown is where a turn's wall-clock went.
type Breakdown struct {
	QueueMS    int64 `json:"queue_ms"`
	CLIStartMS int64 `json:"cli_start_ms"`
	ModelMS    int64 `json:"model_ms"`
	ToolMS     int64 `json:"tool_ms"`
	OtherMS    int64 `json:"other_ms"`
	TotalMS    int64 `json:"total_ms"`
}

// Finding is one thing worth a person's attention in a trace.
type Finding struct {
	Rule     string   `json:"rule"`
	Severity string   `json:"severity"` // info | warn | high
	Title    string   `json:"title"`
	Detail   string   `json:"detail"`
	RunIDs   []string `json:"run_ids"`
}

// TraceInsightsResult is a trace's breakdown and findings.
type TraceInsightsResult struct {
	Breakdown Breakdown `json:"breakdown"`
	Findings  []Finding `json:"findings"`
}

// baseline is what "slow" and "expensive" are measured against: the agent's
// and the model's own last week. Cached for a minute — every trace opened
// asks for it.
type baseline struct {
	at        time.Time
	cliStart  map[string]Percentiles // agent
	turnCost  map[string]Percentiles // agent
	genTTFT   map[string]Percentiles // model
	toolMedMS map[string]float64     // tool name
}

var (
	baselineMu    sync.Mutex
	baselineCache = map[*DB]*baseline{}
)

func (db *DB) baseline() *baseline {
	baselineMu.Lock()
	defer baselineMu.Unlock()
	if b := baselineCache[db]; b != nil && time.Since(b.at) < time.Minute {
		return b
	}
	b := &baseline{at: time.Now(), cliStart: map[string]Percentiles{}, turnCost: map[string]Percentiles{},
		genTTFT: map[string]Percentiles{}, toolMedMS: map[string]float64{}}
	since := ts(time.Now().Add(-7 * 24 * time.Hour))
	group := func(q string, into map[string]Percentiles) {
		rows, err := db.conn.Query(q, since)
		if err != nil {
			return
		}
		vals := map[string][]float64{}
		for rows.Next() {
			var k string
			var v float64
			if rows.Scan(&k, &v) == nil {
				vals[k] = append(vals[k], v)
			}
		}
		rows.Close()
		for k, v := range vals {
			into[k] = percentiles(v)
		}
	}
	group(`SELECT agent_id, duration_ms FROM runs WHERE run_type = 'phase' AND name = 'cli-start' AND started_at >= ?`, b.cliStart)
	group(`SELECT agent_id, agg_cost_usd FROM runs WHERE parent_run_id = '' AND run_type IN ('chain', 'task')
		AND status != 'pending' AND started_at >= ?`, b.turnCost)
	group(`SELECT model, (julianday(first_token_at) - julianday(started_at)) * 86400000 FROM runs
		WHERE run_type = 'generation' AND first_token_at != '' AND started_at >= ?`, b.genTTFT)
	tools := map[string]Percentiles{}
	group(`SELECT name, duration_ms FROM runs WHERE run_type = 'tool' AND status != 'pending' AND started_at >= ?`, tools)
	for k, p := range tools {
		b.toolMedMS[k] = p.P50
	}
	baselineCache[db] = b
	return b
}

// contextWindow is the prompt size a model's conversation is rotated near.
const contextWindow = 200_000

// TraceInsights breaks a trace's time down and runs the rules over it.
func (db *DB) TraceInsights(traceID string) (*TraceInsightsResult, error) {
	runs, err := db.GetTrace(traceID)
	if err != nil {
		return nil, err
	}
	out := &TraceInsightsResult{Findings: []Finding{}}
	if len(runs) == 0 {
		return out, nil
	}
	root := runs[0]
	byID := map[string]*Run{}
	kids := map[string][]*Run{}
	for i := range runs {
		r := &runs[i]
		byID[r.ID] = r
		kids[r.ParentRunID] = append(kids[r.ParentRunID], r)
	}
	end := func(r *Run) time.Time {
		if !r.EndedAt.IsZero() {
			return r.EndedAt
		}
		if r.Status == StatusPending {
			return time.Now()
		}
		return r.StartedAt.Add(time.Duration(r.DurationMS) * time.Millisecond)
	}
	dur := func(r *Run) int64 { return end(r).Sub(r.StartedAt).Milliseconds() }

	// --- breakdown ---
	b := &out.Breakdown
	var gens, tools []*Run
	var toolSpans [][2]time.Time
	first, last := root.StartedAt, end(&root)
	for i := range runs {
		r := &runs[i]
		if r.StartedAt.Before(first) {
			first = r.StartedAt
		}
		switch {
		case r.RunType == RunTypePhase && r.Name == "queue":
			b.QueueMS += dur(r)
		case r.RunType == RunTypePhase && r.Name == "cli-start":
			b.CLIStartMS += dur(r)
		case r.RunType == RunTypeGeneration:
			gens = append(gens, r)
			b.ModelMS += dur(r)
		case r.RunType == RunTypeTool:
			tools = append(tools, r)
			toolSpans = append(toolSpans, [2]time.Time{r.StartedAt, end(r)})
		}
	}
	b.ToolMS = unionMS(toolSpans)
	b.TotalMS = last.Sub(first).Milliseconds()
	if len(gens) == 0 {
		// A trace from before generations were recorded, or a backend that
		// reports none: the llm runs' time not spent in tools or starting up
		// is the model's.
		var llm int64
		for i := range runs {
			if runs[i].RunType == RunTypeLLM {
				llm += dur(&runs[i])
			}
		}
		b.ModelMS = max(0, llm-b.ToolMS-b.CLIStartMS)
	}
	b.OtherMS = max(0, b.TotalMS-b.QueueMS-b.CLIStartMS-b.ModelMS-b.ToolMS)

	add := func(f Finding) { out.Findings = append(out.Findings, f) }
	base := db.baseline()
	total := float64(max(b.TotalMS, 1))

	// --- errors that the run itself left behind ---
	var orphaned, failed []string
	for _, r := range tools {
		if r.Status == StatusError {
			if strings.Contains(r.StatusMessage, "still open") || strings.Contains(r.Error, "not closed") {
				orphaned = append(orphaned, r.ID)
			} else {
				failed = append(failed, r.ID)
			}
		}
	}
	if len(failed) > 0 {
		add(Finding{Rule: "tool_errors", Severity: "warn", Title: fmt.Sprintf("%d tool lỗi", len(failed)),
			Detail: "Tool trả về lỗi; model phải tìm cách khác hoặc gọi lại.", RunIDs: failed})
	}
	if len(orphaned) > 0 {
		add(Finding{Rule: "tool_unfinished", Severity: "high", Title: fmt.Sprintf("%d tool không có kết quả", len(orphaned)),
			Detail: "Tool bắt đầu nhưng không thấy kết quả trước khi lượt kết thúc: CLI bị ngắt, hoặc timeout.", RunIDs: orphaned})
	}

	// --- slow tool ---
	for _, r := range tools {
		d := dur(r)
		if d >= 5000 && float64(d)/total >= 0.4 {
			add(Finding{Rule: "slow_tool", Severity: "warn",
				Title:  fmt.Sprintf("%s chiếm %.0f%% thời gian lượt", r.Name, 100*float64(d)/total),
				Detail: fmt.Sprintf("Một lần %s chạy %s. Cân nhắc thu hẹp lệnh, chạy nền, hoặc cache kết quả.", r.Name, fmtMS(d)),
				RunIDs: []string{r.ID}})
		}
	}

	// --- repeated tool calls ---
	seen := map[string][]string{}
	for _, r := range tools {
		if r.Inputs == "" {
			continue
		}
		k := r.Name + "\x00" + r.Inputs
		seen[k] = append(seen[k], r.ID)
	}
	for k, ids := range seen {
		if len(ids) < 2 {
			continue
		}
		name := k[:strings.IndexByte(k, 0)]
		add(Finding{Rule: "repeated_tool", Severity: "warn",
			Title:  fmt.Sprintf("%s gọi %d lần với cùng input", name, len(ids)),
			Detail: "Model làm lại việc đã làm (đọc lại file, chạy lại lệnh) — thường do context bị nén hoặc output trước quá dài.",
			RunIDs: ids})
	}

	// --- retry after error ---
	sorted := append([]*Run(nil), tools...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].StartedAt.Before(sorted[j].StartedAt) })
	var retries []string
	for i := 0; i+1 < len(sorted); i++ {
		if sorted[i].Status == StatusError && sorted[i+1].Name == sorted[i].Name {
			retries = append(retries, sorted[i].ID, sorted[i+1].ID)
		}
	}
	if len(retries) > 0 {
		add(Finding{Rule: "retry_after_error", Severity: "info", Title: fmt.Sprintf("%d lần thử lại sau lỗi", len(retries)/2),
			Detail: "Tool lỗi rồi được gọi lại ngay. Nếu lặp lại thường xuyên, hướng dẫn cách dùng tool trong prompt.", RunIDs: retries})
	}

	// --- per call: cache, context, short-reply-on-a-big-model ---
	for i := range runs {
		call := &runs[i]
		if call.RunType != RunTypeLLM {
			continue
		}
		var cg []*Run
		for _, k := range kids[call.ID] {
			if k.RunType == RunTypeGeneration {
				cg = append(cg, k)
			}
		}
		var lowCache []string
		for j, g := range cg {
			if j == 0 {
				continue // the first request of a call writes the cache
			}
			read := g.CacheReadTokens
			if read+g.InputTokens > 2000 && float64(read)/float64(read+g.InputTokens) < 0.5 {
				lowCache = append(lowCache, g.ID)
			}
			prev := cg[j-1]
			if prev.ContextTokens > 20_000 && float64(g.ContextTokens) > 1.3*float64(prev.ContextTokens) {
				add(Finding{Rule: "context_jump", Severity: "info",
					Title:  fmt.Sprintf("Context tăng %s → %s trong một bước", fmtTok(prev.ContextTokens), fmtTok(g.ContextTokens)),
					Detail: "Một tool trả về output rất lớn. Giới hạn output (head, grep, offset/limit) giữ context nhỏ và rẻ.",
					RunIDs: []string{prev.ID, g.ID}})
			}
		}
		if len(lowCache) > 0 {
			add(Finding{Rule: "cache_low", Severity: "warn", Title: fmt.Sprintf("Cache hit thấp ở %d request", len(lowCache)),
				Detail: "Prompt đổi giữa các request nên cache không dùng lại được — kiểm tra phần system prompt hoặc memory chèn động.",
				RunIDs: lowCache})
		}
		if call.ContextTokens > contextWindow*7/10 {
			add(Finding{Rule: "context_near_full", Severity: "warn",
				Title:  fmt.Sprintf("Context %s — gần đầy cửa sổ", fmtTok(call.ContextTokens)),
				Detail: "Phiên sắp bị nén/xoay. Một phiên mới cho việc mới rẻ hơn và nhớ đúng hơn.", RunIDs: []string{call.ID}})
		}
		if len(cg) == 1 && len(kids[cg[0].ID]) == 0 && strings.Contains(strings.ToLower(cg[0].Model), "opus") &&
			cg[0].OutputTokens > 0 && cg[0].OutputTokens < 300 {
			add(Finding{Rule: "big_model_short_reply", Severity: "info", Title: "Model lớn cho một câu trả lời ngắn",
				Detail: "Một request Opus, không tool, trả lời dưới 300 token. Router có thể chọn model nhỏ hơn cho loại tin này.",
				RunIDs: []string{cg[0].ID}})
		}
		if call.Level == LevelWarning && strings.Contains(call.StatusMessage, "list price") {
			add(Finding{Rule: "price_drift", Severity: "info", Title: "Bảng giá lệch với cost CLI báo",
				Detail: call.StatusMessage + ". Cập nhật internal/models/pricing.go.", RunIDs: []string{call.ID}})
		}
	}

	// --- against the agent's and model's own week ---
	for i := range runs {
		r := &runs[i]
		if r.RunType == RunTypePhase && r.Name == "cli-start" {
			if p := base.cliStart[r.AgentID]; p.N >= 10 && float64(dur(r)) > p.P95 && dur(r) > 3000 {
				add(Finding{Rule: "slow_start", Severity: "info", Title: fmt.Sprintf("CLI khởi động chậm: %s", fmtMS(dur(r))),
					Detail: fmt.Sprintf("p95 của %s là %s. Thường do MCP server hoặc plugin khởi động chậm.", r.AgentID, fmtMS(int64(p.P95))),
					RunIDs: []string{r.ID}})
			}
		}
	}
	if b.QueueMS > 5000 {
		add(Finding{Rule: "queue_wait", Severity: "info", Title: fmt.Sprintf("Chờ lane %s", fmtMS(b.QueueMS)),
			Detail: "Lượt phải đợi lượt khác của cùng phiên xong.", RunIDs: nil})
	}
	for _, g := range gens {
		if g.FirstTokenAt.IsZero() {
			continue
		}
		ttft := g.FirstTokenAt.Sub(g.StartedAt).Milliseconds()
		if p := base.genTTFT[g.Model]; p.N >= 10 && float64(ttft) > p.P95 && ttft > 3000 {
			add(Finding{Rule: "ttft_high", Severity: "info", Title: fmt.Sprintf("Token đầu chậm: %s", fmtMS(ttft)),
				Detail: fmt.Sprintf("p95 của %s là %s. Prompt dài hoặc không trúng cache.", g.Model, fmtMS(int64(p.P95))),
				RunIDs: []string{g.ID}})
		}
	}
	if root.ParentRunID == "" && root.Status != StatusPending {
		var cost float64
		for i := range runs {
			if runs[i].RunType == RunTypeLLM || runs[i].RunType == RunTypeMemory {
				cost += runs[i].CostUSD
			}
		}
		if p := base.turnCost[root.AgentID]; p.N >= 10 && cost > p.P95 && cost > 0.05 {
			add(Finding{Rule: "expensive", Severity: "warn", Title: fmt.Sprintf("Lượt đắt: $%.2f", cost),
				Detail: fmt.Sprintf("Hơn p95 của %s ($%.2f). Xem request nào đọc nhiều context nhất.", root.AgentID, p.P95),
				RunIDs: []string{root.ID}})
		}
	}

	rank := map[string]int{"high": 0, "warn": 1, "info": 2}
	sort.SliceStable(out.Findings, func(i, j int) bool {
		return rank[out.Findings[i].Severity] < rank[out.Findings[j].Severity]
	})
	return out, nil
}

// unionMS is how long at least one of spans was running: parallel tools
// count once.
func unionMS(spans [][2]time.Time) int64 {
	if len(spans) == 0 {
		return 0
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i][0].Before(spans[j][0]) })
	var total time.Duration
	cur := spans[0]
	for _, s := range spans[1:] {
		if s[0].After(cur[1]) {
			total += cur[1].Sub(cur[0])
			cur = s
			continue
		}
		if s[1].After(cur[1]) {
			cur[1] = s[1]
		}
	}
	total += cur[1].Sub(cur[0])
	return total.Milliseconds()
}

func fmtMS(ms int64) string {
	switch {
	case ms >= 60_000:
		return fmt.Sprintf("%.1fm", float64(ms)/60_000)
	case ms >= 1000:
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	}
	return fmt.Sprintf("%dms", ms)
}

func fmtTok(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%.0fk", float64(n)/1000)
	}
	return fmt.Sprint(n)
}
