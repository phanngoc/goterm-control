package coord

import (
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Run types, mirroring LangSmith's vocabulary where it fits this system.
const (
	RunTypeChain  = "chain"  // one agent turn end-to-end
	RunTypeLLM    = "llm"    // one run of the claude/codex/opencode CLI
	RunTypeTool   = "tool"   // a tool the model invoked
	RunTypeMemory = "memory" // a memory flush / injection
	RunTypeTask   = "task"   // execution of a handed-off task
	// RunTypePhase is a stretch of a turn that is neither a tool nor a model
	// call but takes time all the same: waiting for a free lane, the CLI
	// starting up, the wait for the first token. Recorded so the seconds
	// before a turn's first visible output have names.
	RunTypePhase = "phase"
	// RunTypeCommand is a shell command a schedule fired. It is its own type
	// because it has no model in it at all: nothing to filter by provider,
	// nothing to count tokens for, and a waterfall of exactly one bar. Folding
	// it into "task" would put work with no agent behind it on the same list as
	// work an agent did.
	RunTypeCommand = "command"
	// RunTypeGeneration (v31) is one API request inside an llm run: the CLI
	// makes several per turn, one per step between tools. Its tokens and cost
	// are a breakdown of its llm run's, never added to them — billing, burn
	// and economics read llm and memory runs only, so a generation is never
	// counted twice.
	RunTypeGeneration = "generation"
	// RunTypeEvent (v31) is an instant: a goal's verdict, a steer. It has no
	// duration of its own.
	RunTypeEvent = "event"
)

// Run statuses: where a run is in its life.
const (
	StatusPending = "pending"
	StatusSuccess = "success"
	StatusError   = "error"
)

// Levels (v31): how much a run matters to someone reading the trace,
// separate from whether it finished. A retry that worked is a success at
// WARNING; a phase is DEBUG and hidden unless asked for.
const (
	LevelDebug   = "DEBUG"
	LevelDefault = "DEFAULT"
	LevelWarning = "WARNING"
	LevelError   = "ERROR"
)

// LevelRank orders levels; an unknown one counts as DEFAULT.
func LevelRank(l string) int {
	switch l {
	case LevelDebug:
		return 0
	case LevelWarning:
		return 2
	case LevelError:
		return 3
	}
	return 1
}

// levelOfRank is LevelRank's inverse.
func levelOfRank(r int) string {
	switch r {
	case 0:
		return LevelDebug
	case 2:
		return LevelWarning
	case 3:
		return LevelError
	}
	return LevelDefault
}

// Trace kinds: what a root run was, in the words the dashboard filters on.
const (
	TraceKindTurn     = "turn"
	TraceKindTask     = "task"
	TraceKindSchedule = "schedule"
	TraceKindMemory   = "memory"
	TraceKindOther    = "other"
)

// TraceKindOf names the kind of trace a root of runType starts.
func TraceKindOf(runType string) string {
	switch runType {
	case RunTypeChain:
		return TraceKindTurn
	case RunTypeTask:
		return TraceKindTask
	case RunTypeCommand:
		return TraceKindSchedule
	case RunTypeMemory:
		return TraceKindMemory
	}
	return TraceKindOther
}

// rootTypesOf is TraceKindOf's inverse.
func rootTypesOf(kind string) []string {
	switch kind {
	case TraceKindTurn:
		return []string{RunTypeChain}
	case TraceKindTask:
		return []string{RunTypeTask}
	case TraceKindSchedule:
		return []string{RunTypeCommand}
	case TraceKindMemory:
		return []string{RunTypeMemory}
	}
	return nil
}

// Run is one node of a trace. A trace is every run sharing a trace_id; the
// tree is rebuilt by sorting on DottedOrder, which embeds the whole ancestry.
type Run struct {
	ID           string    `json:"id"`
	TraceID      string    `json:"trace_id"`
	ParentRunID  string    `json:"parent_run_id,omitempty"`
	DottedOrder  string    `json:"dotted_order"`
	AgentID      string    `json:"agent_id"`
	SessionID    string    `json:"session_id,omitempty"`
	ChatID       int64     `json:"chat_id,omitempty"`
	Name         string    `json:"name"`
	RunType      string    `json:"run_type"`
	Status       string    `json:"status"`
	StartedAt    time.Time `json:"started_at"`
	EndedAt      time.Time `json:"ended_at,omitempty"`
	DurationMS   int64     `json:"duration_ms"`
	Inputs       string    `json:"inputs,omitempty"`
	Outputs      string    `json:"outputs,omitempty"`
	Error        string    `json:"error,omitempty"`
	InputTokens  int       `json:"input_tokens"`
	OutputTokens int       `json:"output_tokens"`
	Model        string    `json:"model,omitempty"`
	Provider     string    `json:"provider,omitempty"`
	Tags         string    `json:"tags,omitempty"`
	// ContextTokens is the size of the conversation at an llm run's last
	// request; 0 when the backend did not say.
	ContextTokens int `json:"context_tokens,omitempty"`

	// v31.
	CacheReadTokens  int       `json:"cache_read_tokens"`
	CacheWriteTokens int       `json:"cache_write_tokens"`
	CostUSD          float64   `json:"cost_usd"`
	Level            string    `json:"level"`
	StatusMessage    string    `json:"status_message,omitempty"`
	FirstTokenAt     time.Time `json:"first_token_at,omitempty"`
	UsageJSON        string    `json:"-"`
	CostJSON         string    `json:"-"`
	InputPreview     string    `json:"input_preview,omitempty"`
	OutputPreview    string    `json:"output_preview,omitempty"`
	InputLen         int       `json:"input_len"`
	OutputLen        int       `json:"output_len"`
	WorkspaceID      string    `json:"workspace_id,omitempty"`
	ChannelID        string    `json:"channel_id,omitempty"`
	TraceName        string    `json:"trace_name,omitempty"`
	ExternalID       string    `json:"external_id,omitempty"`

	// Depth is derived from DottedOrder on read so a client can indent the
	// waterfall without parsing the key itself.
	Depth int `json:"depth"`
}

// v31RunColumns: what a trace needs to be read without its payloads, and the
// rolled-up numbers its root carries once it is over.
var v31RunColumns = []struct{ name, decl string }{
	{"level", "TEXT NOT NULL DEFAULT 'DEFAULT'"},
	{"status_message", "TEXT NOT NULL DEFAULT ''"},
	{"first_token_at", "TEXT NOT NULL DEFAULT ''"},
	{"usage_json", "TEXT NOT NULL DEFAULT ''"},
	{"cost_json", "TEXT NOT NULL DEFAULT ''"},
	{"input_preview", "TEXT NOT NULL DEFAULT ''"},
	{"output_preview", "TEXT NOT NULL DEFAULT ''"},
	{"input_len", "INTEGER NOT NULL DEFAULT 0"},
	{"output_len", "INTEGER NOT NULL DEFAULT 0"},
	{"workspace_id", "TEXT NOT NULL DEFAULT ''"},
	{"channel_id", "TEXT NOT NULL DEFAULT ''"},
	{"trace_name", "TEXT NOT NULL DEFAULT ''"},
	{"external_id", "TEXT NOT NULL DEFAULT ''"},
	// Root only, written in the transaction that ends the root.
	{"agg_cost_usd", "REAL NOT NULL DEFAULT 0"},
	{"agg_tokens", "INTEGER NOT NULL DEFAULT 0"},
	{"agg_spans", "INTEGER NOT NULL DEFAULT 0"},
	{"agg_tools", "INTEGER NOT NULL DEFAULT 0"},
	{"agg_errors", "INTEGER NOT NULL DEFAULT 0"},
	{"agg_worst_level", "TEXT NOT NULL DEFAULT ''"},
	{"agg_ttft_ms", "INTEGER NOT NULL DEFAULT 0"},
	{"bookmarked", "INTEGER NOT NULL DEFAULT 0"},
	{"note", "TEXT NOT NULL DEFAULT ''"},
}

// runIOSchema keeps a run's payloads out of its row. SQLite stores a row's
// columns in order and follows a value's overflow pages to reach the columns
// after it, so a 200 KB tool output in the row made every scan of the
// list or a tree pay for it. The previews and lengths in runs are what those
// read instead.
const runIOSchema = `CREATE TABLE IF NOT EXISTS run_io (
	run_id    TEXT PRIMARY KEY,
	inputs    TEXT NOT NULL DEFAULT '',
	outputs   TEXT NOT NULL DEFAULT '',
	truncated INTEGER NOT NULL DEFAULT 0
) STRICT`

var v31RunIndexes = []string{
	`CREATE INDEX IF NOT EXISTS idx_runs_roots_type ON runs(parent_run_id, run_type, started_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_runs_channel ON runs(channel_id, started_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_runs_session ON runs(session_id, started_at)`,
}

const traceRollupKey = "trace_v31_rollup"

// migrateTraceV2 adds v31 and, once, rolls up the roots written before it, so
// a list sorted or filtered by cost reaches old traces too.
func (db *DB) migrateTraceV2() error {
	for _, c := range v31RunColumns {
		if err := db.ensureColumn("runs", c.name, c.decl); err != nil {
			return err
		}
	}
	// The trace a task was created in: a turn that hands work on can show
	// the trace of that work under its own.
	if err := db.ensureColumn("tasks", "origin_trace", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if _, err := db.conn.Exec(runIOSchema); err != nil {
		return fmt.Errorf("run_io: %w", err)
	}
	for _, stmt := range v31RunIndexes {
		if _, err := db.conn.Exec(stmt); err != nil {
			return fmt.Errorf("%s: %w", firstLine(stmt), err)
		}
	}
	var done string
	_ = db.conn.QueryRow(`SELECT value FROM meta WHERE key = ?`, traceRollupKey).Scan(&done)
	if done != "" {
		return nil
	}
	err := db.Batch(func(ex Execer) error {
		if _, err := ex.Exec(`UPDATE runs SET
				level = CASE WHEN status = 'error' THEN 'ERROR' WHEN run_type = 'phase' THEN 'DEBUG' ELSE level END,
				input_preview = substr(inputs, 1, ?), output_preview = substr(outputs, 1, ?),
				input_len = length(inputs), output_len = length(outputs)
			WHERE input_len = 0 AND output_len = 0`, PreviewChars, PreviewChars); err != nil {
			return err
		}
		if _, err := ex.Exec(`UPDATE runs SET trace_name = (SELECT r.name FROM runs r WHERE r.id = runs.trace_id)
			WHERE trace_name = ''`); err != nil {
			return err
		}
		_, err := ex.Exec(`UPDATE runs SET ` + rollupSet + ` WHERE parent_run_id = '' AND status != 'pending'`)
		if err != nil {
			return err
		}
		_, err = ex.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO NOTHING`,
			traceRollupKey, ts(time.Now()))
		return err
	})
	if err != nil {
		return fmt.Errorf("trace v31 rollup: %w", err)
	}
	return nil
}

// Execer is what a write needs: the database itself or one transaction.
type Execer interface {
	Exec(query string, args ...any) (sql.Result, error)
	QueryRow(query string, args ...any) *sql.Row
}

// Batch runs fn in one transaction. The trace writer flushes its queue
// through this: one commit for a burst of spans instead of one each.
func (db *DB) Batch(fn func(Execer) error) error {
	tx, err := db.conn.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// DottedOrderSegment builds one path segment: a sortable timestamp joined to
// the run id. Concatenating a parent's dotted_order with a child's segment
// yields a key that sorts children under their parent, in start order.
//
// The timestamp layout deliberately carries no "." — the dot is the segment
// separator, so a fractional-second dot inside a segment would corrupt both
// the depth count and any path-prefix matching.
func DottedOrderSegment(start time.Time, id string) string {
	return start.UTC().Format("20060102T150405") +
		fmt.Sprintf("%09d", start.UTC().Nanosecond()) + "Z" + id
}

// PreviewChars is how much of a payload the list and the tree carry.
const PreviewChars = 300

// IOCap is the most of one payload a run keeps. A tool that printed a
// megabyte is recorded with its first quarter megabyte and a flag.
const IOCap = 256 * 1024

func preview(s string) string {
	if len(s) <= PreviewChars {
		return s
	}
	cut := s[:PreviewChars]
	for !utf8.ValidString(cut) && len(cut) > 0 {
		cut = cut[:len(cut)-1]
	}
	return cut
}

func capIO(s string) (string, bool) {
	if len(s) <= IOCap {
		return s, false
	}
	cut := s[:IOCap]
	for !utf8.ValidString(cut) && len(cut) > 0 {
		cut = cut[:len(cut)-1]
	}
	return cut, true
}

// InsertRun writes a run at start time, with status pending.
func (db *DB) InsertRun(r *Run) error { return InsertRunEx(db.conn, r) }

// InsertRunEx is InsertRun through ex. Trace-level fields (channel,
// workspace, trace name) are copied from the root when the run does not carry
// them, so any span can be filtered without a join back to its root.
func InsertRunEx(ex Execer, r *Run) error {
	level := r.Level
	if level == "" {
		level = LevelDefault
		if r.RunType == RunTypePhase {
			level = LevelDebug
		}
	}
	traceName := r.TraceName
	if traceName == "" && r.ParentRunID == "" {
		traceName = r.Name
	}
	_, err := ex.Exec(`INSERT INTO runs
		(id, trace_id, parent_run_id, dotted_order, agent_id, session_id, chat_id,
		 name, run_type, status, started_at, ended_at, duration_ms,
		 inputs, outputs, error, input_tokens, output_tokens, model, provider, tags,
		 level, first_token_at, workspace_id, channel_id, trace_name, external_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', 0, '', '', '', 0, 0, ?, ?, ?, ?, ?,
		 COALESCE(NULLIF(?, ''), (SELECT p.workspace_id FROM runs p WHERE p.id = ?),
		          (SELECT c.workspace_id FROM channels c WHERE c.id = ?), ''),
		 COALESCE(NULLIF(?, ''), (SELECT p.channel_id FROM runs p WHERE p.id = ?), ''),
		 COALESCE(NULLIF(?, ''), (SELECT p.trace_name FROM runs p WHERE p.id = ?), ''),
		 ?)`,
		r.ID, r.TraceID, r.ParentRunID, r.DottedOrder, r.AgentID, r.SessionID, r.ChatID,
		r.Name, r.RunType, StatusPending, ts(r.StartedAt),
		r.Model, r.Provider, r.Tags,
		level, tsOrEmpty(r.FirstTokenAt),
		r.WorkspaceID, r.TraceID, r.ChannelID,
		r.ChannelID, r.TraceID,
		traceName, r.TraceID,
		r.ExternalID)
	if err != nil {
		return fmt.Errorf("insert run %s: %w", r.ID, err)
	}
	if r.Inputs != "" {
		return PutRunIO(ex, r.ID, &r.Inputs, nil)
	}
	return nil
}

func tsOrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return ts(t)
}

// PutRunIO stores a run's inputs and/or outputs (nil leaves one as it is),
// and the preview and length the list and tree read instead.
func PutRunIO(ex Execer, id string, inputs, outputs *string) error {
	setIn, setOut := inputs != nil, outputs != nil
	in, out := "", ""
	truncated := false
	if setIn {
		var t bool
		in, t = capIO(*inputs)
		truncated = truncated || t
	}
	if setOut {
		var t bool
		out, t = capIO(*outputs)
		truncated = truncated || t
	}
	if _, err := ex.Exec(`INSERT INTO run_io (run_id, inputs, outputs, truncated) VALUES (?, ?, ?, ?)
		ON CONFLICT(run_id) DO UPDATE SET
			inputs = CASE WHEN ? THEN excluded.inputs ELSE run_io.inputs END,
			outputs = CASE WHEN ? THEN excluded.outputs ELSE run_io.outputs END,
			truncated = MAX(run_io.truncated, excluded.truncated)`,
		id, in, out, truncated, setIn, setOut); err != nil {
		return fmt.Errorf("run io %s: %w", id, err)
	}
	if setIn {
		if _, err := ex.Exec(`UPDATE runs SET input_preview = ?, input_len = ? WHERE id = ?`,
			preview(*inputs), len(*inputs), id); err != nil {
			return fmt.Errorf("run io %s: %w", id, err)
		}
	}
	if setOut {
		if _, err := ex.Exec(`UPDATE runs SET output_preview = ?, output_len = ? WHERE id = ?`,
			preview(*outputs), len(*outputs), id); err != nil {
			return fmt.Errorf("run io %s: %w", id, err)
		}
	}
	return nil
}

// EndRun closes a run out. An empty errMsg means success.
func (db *DB) EndRun(id string, end time.Time, outputs, errMsg string, inTok, outTok int) error {
	return EndRunEx(db.conn, RunEnd{ID: id, End: end, Outputs: outputs, Err: errMsg,
		InTok: inTok, OutTok: outTok, KeepOutputs: false})
}

// RunEnd is how a run finished.
type RunEnd struct {
	ID      string
	End     time.Time
	Outputs string
	Err     string
	// Level overrides the level the run had; empty keeps it, except that a
	// failed run becomes ERROR.
	Level         string
	StatusMessage string
	InTok, OutTok int
	// KeepTokens leaves the token columns as they are (a generation writes
	// its usage when it starts receiving, not here).
	KeepTokens bool
	// KeepOutputs leaves the payload as it is when Outputs is empty.
	KeepOutputs bool
	// Root rolls the trace up onto this run: it is the trace's root.
	Root bool
}

// EndRunEx is EndRun through ex.
func EndRunEx(ex Execer, e RunEnd) error {
	status := StatusSuccess
	if e.Err != "" {
		status = StatusError
	}
	end := ts(e.End)
	tokens := `input_tokens = ?, output_tokens = ?`
	if e.KeepTokens {
		tokens = `input_tokens = input_tokens + 0*?, output_tokens = output_tokens + 0*?`
	}
	_, err := ex.Exec(`UPDATE runs SET
			status = ?,
			ended_at = CASE WHEN ? < started_at THEN started_at ELSE ? END,
			duration_ms = MAX(0, CAST((julianday(?) - julianday(started_at)) * 86400000 AS INTEGER)),
			error = ?, `+tokens+`,
			level = CASE WHEN ? != '' THEN ? WHEN ? = 'error' AND level != 'ERROR' THEN 'ERROR' ELSE level END,
			status_message = CASE WHEN ? != '' THEN ? ELSE status_message END
		WHERE id = ?`,
		status, end, end, end, e.Err, e.InTok, e.OutTok,
		e.Level, e.Level, status,
		e.StatusMessage, e.StatusMessage, e.ID)
	if err != nil {
		return fmt.Errorf("end run %s: %w", e.ID, err)
	}
	if e.Outputs != "" || !e.KeepOutputs {
		if err := PutRunIO(ex, e.ID, nil, &e.Outputs); err != nil {
			return err
		}
	}
	if e.Root {
		if _, err := ex.Exec(`UPDATE runs SET `+rollupSet+` WHERE id = ?`, e.ID); err != nil {
			return fmt.Errorf("roll up %s: %w", e.ID, err)
		}
	}
	return nil
}

// rollupSet computes a root's aggregates from its trace (runs.trace_id of the
// row being updated). Tokens and cost come from llm and memory runs only —
// the same rows billing reads; a generation's numbers are a breakdown of its
// llm run's, not more of them.
const rollupSet = `
	agg_spans  = (SELECT count(*) FROM runs s WHERE s.trace_id = runs.trace_id),
	agg_tools  = (SELECT count(*) FROM runs s WHERE s.trace_id = runs.trace_id AND s.run_type = 'tool'),
	agg_errors = (SELECT count(*) FROM runs s WHERE s.trace_id = runs.trace_id AND s.status = 'error'),
	agg_tokens = (SELECT coalesce(sum(s.input_tokens + s.output_tokens + s.cache_read_tokens + s.cache_write_tokens), 0) FROM runs s
	              WHERE s.trace_id = runs.trace_id AND s.run_type IN ('llm', 'memory')),
	agg_cost_usd = (SELECT coalesce(sum(s.cost_usd), 0) FROM runs s
	              WHERE s.trace_id = runs.trace_id AND s.run_type IN ('llm', 'memory')),
	agg_worst_level = (SELECT CASE max(CASE WHEN s.status = 'error' OR s.level = 'ERROR' THEN 3
	                                        WHEN s.level = 'WARNING' THEN 2 ELSE 1 END)
	                          WHEN 3 THEN 'ERROR' WHEN 2 THEN 'WARNING' ELSE 'DEFAULT' END
	                   FROM runs s WHERE s.trace_id = runs.trace_id),
	agg_ttft_ms = coalesce((SELECT MAX(0, CAST((julianday(min(t)) - julianday(runs.started_at)) * 86400000 AS INTEGER)) FROM (
	                 SELECT s.first_token_at AS t FROM runs s WHERE s.trace_id = runs.trace_id AND s.first_token_at != ''
	                 UNION ALL
	                 SELECT s.ended_at FROM runs s WHERE s.trace_id = runs.trace_id AND s.run_type = 'phase'
	                   AND s.name = 'first-token' AND s.ended_at != '')), 0)`

// Usage is what one LLM call cost beyond its plain token counts.
type Usage struct {
	CacheRead  int
	CacheWrite int
	CostUSD    float64
	// Context is the prompt size of the call's last request — how big the
	// conversation actually is, where the cache figures are sums.
	Context int
}

// SetRunUsage records cache tokens and the CLI's cost for a run. Separate from
// EndRun so the many callers that only know input/output stay as they are.
func (db *DB) SetRunUsage(id string, u Usage) error { return SetRunUsageEx(db.conn, id, u) }

// SetRunUsageEx is SetRunUsage through ex.
func SetRunUsageEx(ex Execer, id string, u Usage) error {
	if u == (Usage{}) {
		return nil
	}
	_, err := ex.Exec(`UPDATE runs SET cache_read_tokens = ?, cache_write_tokens = ?, cost_usd = ?,
			context_tokens = ?
		WHERE id = ?`, u.CacheRead, u.CacheWrite, u.CostUSD, u.Context, id)
	if err != nil {
		return fmt.Errorf("run usage %s: %w", id, err)
	}
	return nil
}

// RunDetail is what a run learns while it runs, beyond its start and end.
// Empty fields leave the column as it is.
type RunDetail struct {
	Level         string
	StatusMessage string
	FirstTokenAt  time.Time
	UsageJSON     string
	CostJSON      string
	Model         string
	ExternalID    string
	// Tokens, set when HasTokens: a generation's own usage. Cost and cache
	// on a generation are its breakdown and never summed by billing.
	HasTokens                           bool
	In, Out, CacheRead, CacheWrite, Ctx int
	CostUSD                             float64
}

// SetRunDetailEx records d on run id.
func SetRunDetailEx(ex Execer, id string, d RunDetail) error {
	_, err := ex.Exec(`UPDATE runs SET
			level = CASE WHEN ? != '' THEN ? ELSE level END,
			status_message = CASE WHEN ? != '' THEN ? ELSE status_message END,
			first_token_at = CASE WHEN ? != '' THEN ? ELSE first_token_at END,
			usage_json = CASE WHEN ? != '' THEN ? ELSE usage_json END,
			cost_json = CASE WHEN ? != '' THEN ? ELSE cost_json END,
			model = CASE WHEN ? != '' THEN ? ELSE model END,
			external_id = CASE WHEN ? != '' THEN ? ELSE external_id END
		WHERE id = ?`,
		d.Level, d.Level, d.StatusMessage, d.StatusMessage,
		tsOrEmpty(d.FirstTokenAt), tsOrEmpty(d.FirstTokenAt),
		d.UsageJSON, d.UsageJSON, d.CostJSON, d.CostJSON, d.Model, d.Model,
		d.ExternalID, d.ExternalID, id)
	if err != nil {
		return fmt.Errorf("run detail %s: %w", id, err)
	}
	if d.HasTokens {
		if _, err := ex.Exec(`UPDATE runs SET input_tokens = ?, output_tokens = ?, cache_read_tokens = ?,
				cache_write_tokens = ?, context_tokens = ?, cost_usd = ? WHERE id = ?`,
			d.In, d.Out, d.CacheRead, d.CacheWrite, d.Ctx, d.CostUSD, id); err != nil {
			return fmt.Errorf("run tokens %s: %w", id, err)
		}
	}
	return nil
}

// MarkLostRuns closes what agentID left running when its gateway went away:
// nothing of this process can still be writing them, so pending only means
// nobody will. Called once at startup, before any turn of this agent runs.
func (db *DB) MarkLostRuns(agentID string, at time.Time) (int64, error) {
	res, err := db.conn.Exec(`UPDATE runs SET status = 'error', level = 'WARNING',
			status_message = 'gateway restarted before this run ended',
			ended_at = CASE WHEN ? < started_at THEN started_at ELSE ? END,
			duration_ms = MAX(0, CAST((julianday(?) - julianday(started_at)) * 86400000 AS INTEGER))
		WHERE agent_id = ? AND status = 'pending' AND started_at < ?`,
		ts(at), ts(at), ts(at), agentID, ts(at))
	if err != nil {
		return 0, fmt.Errorf("mark lost runs: %w", err)
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		// Roots that just ended need their numbers.
		_, _ = db.conn.Exec(`UPDATE runs SET `+rollupSet+`
			WHERE parent_run_id = '' AND agent_id = ? AND status_message = 'gateway restarted before this run ended'
			  AND agg_spans = 0`, agentID)
	}
	return n, nil
}

// --- reading ---------------------------------------------------------------

// TraceFilter narrows a trace listing.
type TraceFilter struct {
	AgentID string
	// Kind is a TraceKind*; "" lists every kind except schedules, which
	// outnumber the turns people come here for by ten to one.
	Kind   string
	Status string // "", "success", "error", "pending"
	// Level keeps traces whose worst run is at least this.
	Level     string
	ChannelID string
	SessionID string
	Tag       string
	Search    string // root name, input, tags
	Since     time.Time
	Until     time.Time
	MinDurMS  int64
	MinCost   float64
	// Bookmarked keeps only bookmarked traces.
	Bookmarked bool
	// Sort: "recent" (default), "slowest", "costliest".
	Sort string
	// Before pages a "recent" listing: roots that started before it.
	Before time.Time
	// Offset pages the other sorts.
	Offset int
	Limit  int
}

// TraceSummary is a root run with its trace's rolled-up numbers.
type TraceSummary struct {
	TraceID    string    `json:"trace_id"`
	Name       string    `json:"name"`
	RunType    string    `json:"run_type"`
	Kind       string    `json:"kind"`
	AgentID    string    `json:"agent_id"`
	Status     string    `json:"status"`
	WorstLevel string    `json:"worst_level"`
	StartedAt  time.Time `json:"started_at"`
	EndedAt    time.Time `json:"ended_at,omitempty"`
	DurationMS int64     `json:"duration_ms"`
	TTFTMS     int64     `json:"ttft_ms"`
	CostUSD    float64   `json:"cost_usd"`
	// Tokens is everything the trace's calls sent and received, cache reads
	// and writes included: what the cost is the price of.
	Tokens        int      `json:"tokens"`
	Spans         int      `json:"spans"`
	Tools         int      `json:"tools"`
	Errors        int      `json:"errors"`
	InputPreview  string   `json:"input_preview,omitempty"`
	OutputPreview string   `json:"output_preview,omitempty"`
	ChannelID     string   `json:"channel_id,omitempty"`
	SessionID     string   `json:"session_id,omitempty"`
	Tags          []string `json:"tags"`
	Bookmarked    bool     `json:"bookmarked"`
	Note          string   `json:"note,omitempty"`
	Model         string   `json:"model,omitempty"`
	Provider      string   `json:"provider,omitempty"`
}

const summaryCols = `r.trace_id, r.name, r.run_type, r.agent_id, r.status, r.agg_worst_level,
	r.started_at, r.ended_at, r.duration_ms, r.agg_ttft_ms, r.agg_cost_usd, r.agg_tokens,
	r.agg_spans, r.agg_tools, r.agg_errors, r.input_preview, r.output_preview,
	r.channel_id, r.session_id, r.tags, r.bookmarked, r.note, r.model, r.provider`

func scanSummary(sc interface{ Scan(...any) error }) (TraceSummary, error) {
	var t TraceSummary
	var started, ended, tags string
	var bm int
	err := sc.Scan(&t.TraceID, &t.Name, &t.RunType, &t.AgentID, &t.Status, &t.WorstLevel,
		&started, &ended, &t.DurationMS, &t.TTFTMS, &t.CostUSD, &t.Tokens,
		&t.Spans, &t.Tools, &t.Errors, &t.InputPreview, &t.OutputPreview,
		&t.ChannelID, &t.SessionID, &tags, &bm, &t.Note, &t.Model, &t.Provider)
	if err != nil {
		return t, err
	}
	t.StartedAt, t.EndedAt = parseTS(started), parseTS(ended)
	t.Kind = TraceKindOf(t.RunType)
	t.Tags = ParseTags(tags)
	t.Bookmarked = bm != 0
	if t.WorstLevel == "" {
		t.WorstLevel = LevelDefault
		if t.Status == StatusError {
			t.WorstLevel = LevelError
		}
	}
	return t, nil
}

// ParseTags reads runs.tags, a JSON array of strings.
func ParseTags(s string) []string {
	out := []string{}
	s = strings.TrimSpace(s)
	if len(s) < 2 || s[0] != '[' {
		return out
	}
	for _, part := range splitJSONStrings(s) {
		out = append(out, part)
	}
	return out
}

// splitJSONStrings reads ["a","b"] without reflection; tags never hold
// anything but plain strings.
func splitJSONStrings(s string) []string {
	var out []string
	for i := 0; i < len(s); i++ {
		if s[i] != '"' {
			continue
		}
		j := i + 1
		var b strings.Builder
		for ; j < len(s) && s[j] != '"'; j++ {
			if s[j] == '\\' && j+1 < len(s) {
				j++
			}
			b.WriteByte(s[j])
		}
		out = append(out, b.String())
		i = j
	}
	return out
}

// ListTraces returns root runs with their trace's numbers, newest first unless
// f.Sort says otherwise. Roots still running are rolled up as they are read.
func (db *DB) ListTraces(f TraceFilter) ([]TraceSummary, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	where := []string{"r.parent_run_id = ''"}
	args := []any{}
	add := func(cond string, a ...any) { where = append(where, cond); args = append(args, a...) }

	if types := rootTypesOf(f.Kind); types != nil {
		add("r.run_type = ?", types[0])
	} else if f.Kind == "" {
		add("r.run_type != ?", RunTypeCommand)
	}
	if f.AgentID != "" {
		add("r.agent_id = ?", f.AgentID)
	}
	if f.Status != "" {
		add("r.status = ?", f.Status)
	}
	if f.Level != "" && LevelRank(f.Level) > LevelRank(LevelDefault) {
		// A root still running has no rollup yet; its own status stands in.
		if LevelRank(f.Level) >= LevelRank(LevelError) {
			add("(r.agg_worst_level = 'ERROR' OR r.status = 'error')")
		} else {
			add("(r.agg_worst_level IN ('WARNING', 'ERROR') OR r.status = 'error')")
		}
	}
	if f.ChannelID != "" {
		add("r.channel_id = ?", f.ChannelID)
	}
	if f.SessionID != "" {
		add("r.session_id = ?", f.SessionID)
	}
	if f.Tag != "" {
		add("r.tags LIKE ?", `%"`+f.Tag+`%`)
	}
	if f.Search != "" {
		// Tags are searched too, which is what makes them worth writing: a
		// channel turn is tagged with its room and the line that summoned it,
		// so typing that id here is how you get from a message in a room to
		// the trace it produced.
		like := "%" + f.Search + "%"
		add(`(r.name LIKE ? OR r.input_preview LIKE ? OR r.tags LIKE ? OR r.trace_id = ? OR r.inputs LIKE ?
			OR EXISTS (SELECT 1 FROM run_io io WHERE io.run_id = r.id AND io.inputs LIKE ?))`,
			like, like, like, f.Search, like, like)
	}
	if !f.Since.IsZero() {
		add("r.started_at >= ?", ts(f.Since))
	}
	if !f.Until.IsZero() {
		add("r.started_at < ?", ts(f.Until))
	}
	if f.MinDurMS > 0 {
		add("r.duration_ms >= ?", f.MinDurMS)
	}
	if f.MinCost > 0 {
		add("r.agg_cost_usd >= ?", f.MinCost)
	}
	if f.Bookmarked {
		add("r.bookmarked = 1")
	}
	order := "r.started_at DESC"
	switch f.Sort {
	case "slowest":
		order = "r.duration_ms DESC, r.started_at DESC"
	case "costliest":
		order = "r.agg_cost_usd DESC, r.started_at DESC"
	default:
		if !f.Before.IsZero() {
			add("r.started_at < ?", ts(f.Before))
		}
	}
	q := `SELECT ` + summaryCols + ` FROM runs r WHERE ` + strings.Join(where, " AND ") +
		` ORDER BY ` + order + ` LIMIT ? OFFSET ?`
	args = append(args, limit, max(0, f.Offset))
	rows, err := db.conn.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("list traces: %w", err)
	}
	out := []TraceSummary{}
	for rows.Next() {
		t, err := scanSummary(rows)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan trace: %w", err)
		}
		out = append(out, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, db.rollLive(out)
}

// rollLive fills the numbers of roots that have none yet — still running —
// from their trace as it stands.
func (db *DB) rollLive(list []TraceSummary) error {
	idx := map[string]int{}
	var ids []any
	for i, t := range list {
		if t.Status == StatusPending || t.Spans == 0 {
			idx[t.TraceID] = i
			ids = append(ids, t.TraceID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := db.conn.Query(`SELECT trace_id, count(*),
			sum(CASE WHEN run_type = 'tool' THEN 1 ELSE 0 END),
			sum(CASE WHEN status = 'error' THEN 1 ELSE 0 END),
			coalesce(sum(CASE WHEN run_type IN ('llm', 'memory') THEN input_tokens + output_tokens + cache_read_tokens + cache_write_tokens ELSE 0 END), 0),
			coalesce(sum(CASE WHEN run_type IN ('llm', 'memory') THEN cost_usd ELSE 0 END), 0),
			coalesce(sum(CASE WHEN run_type = 'generation' THEN cost_usd ELSE 0 END), 0),
			max(CASE WHEN status = 'error' OR level = 'ERROR' THEN 3 WHEN level = 'WARNING' THEN 2 ELSE 1 END)
		FROM runs WHERE trace_id IN (?`+strings.Repeat(",?", len(ids)-1)+`) GROUP BY trace_id`, ids...)
	if err != nil {
		return fmt.Errorf("roll up live traces: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var spans, tools, errs, tokens, worst int
		var cost, genCost float64
		if err := rows.Scan(&id, &spans, &tools, &errs, &tokens, &cost, &genCost, &worst); err != nil {
			return err
		}
		t := &list[idx[id]]
		t.Spans, t.Tools, t.Errors, t.Tokens = spans, tools, errs, tokens
		// A CLI call writes its cost when it ends; until then the requests
		// it has made so far are the best figure there is.
		t.CostUSD = cost
		if cost == 0 {
			t.CostUSD = genCost
		}
		t.WorstLevel = levelOfRank(worst)
	}
	return rows.Err()
}

// TraceRoot returns the summary of one trace.
func (db *DB) TraceRoot(traceID string) (*TraceSummary, error) {
	row := db.conn.QueryRow(`SELECT `+summaryCols+` FROM runs r WHERE r.id = ?`, traceID)
	t, err := scanSummary(row)
	if err != nil {
		return nil, fmt.Errorf("trace %s: %w", traceID, err)
	}
	one := []TraceSummary{t}
	if err := db.rollLive(one); err != nil {
		return nil, err
	}
	return &one[0], nil
}

const runCols = `r.id, r.trace_id, r.parent_run_id, r.dotted_order, r.agent_id, r.session_id, r.chat_id,
	r.name, r.run_type, r.status, r.started_at, r.ended_at, r.duration_ms,
	r.error, r.input_tokens, r.output_tokens, r.model, r.provider, r.tags,
	r.context_tokens, r.cache_read_tokens, r.cache_write_tokens, r.cost_usd,
	r.level, r.status_message, r.first_token_at, r.usage_json, r.cost_json,
	r.input_preview, r.output_preview, r.input_len, r.output_len,
	r.workspace_id, r.channel_id, r.trace_name, r.external_id`

func scanRun(sc interface{ Scan(...any) error }, extra ...any) (Run, error) {
	var r Run
	var started, ended, ft string
	dst := []any{
		&r.ID, &r.TraceID, &r.ParentRunID, &r.DottedOrder, &r.AgentID, &r.SessionID, &r.ChatID,
		&r.Name, &r.RunType, &r.Status, &started, &ended, &r.DurationMS,
		&r.Error, &r.InputTokens, &r.OutputTokens, &r.Model, &r.Provider, &r.Tags,
		&r.ContextTokens, &r.CacheReadTokens, &r.CacheWriteTokens, &r.CostUSD,
		&r.Level, &r.StatusMessage, &ft, &r.UsageJSON, &r.CostJSON,
		&r.InputPreview, &r.OutputPreview, &r.InputLen, &r.OutputLen,
		&r.WorkspaceID, &r.ChannelID, &r.TraceName, &r.ExternalID,
	}
	if err := sc.Scan(append(dst, extra...)...); err != nil {
		return r, err
	}
	r.StartedAt, r.EndedAt, r.FirstTokenAt = parseTS(started), parseTS(ended), parseTS(ft)
	r.Depth = strings.Count(r.DottedOrder, ".")
	if r.Level == "" {
		r.Level = LevelDefault
	}
	return r, nil
}

// GetTraceTree returns every run in a trace, ordered so a client can render
// the tree by walking the slice and indenting by Depth — without payloads,
// which GetRunIO serves one node at a time.
func (db *DB) GetTraceTree(traceID string) ([]Run, error) {
	rows, err := db.conn.Query(`SELECT `+runCols+` FROM runs r WHERE r.trace_id = ? ORDER BY r.dotted_order`, traceID)
	if err != nil {
		return nil, fmt.Errorf("get trace %s: %w", traceID, err)
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, fmt.Errorf("scan run: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetTrace is GetTraceTree with every run's payloads — for the few readers
// that rebuild a conversation from a trace (the task session view).
func (db *DB) GetTrace(traceID string) ([]Run, error) {
	rows, err := db.conn.Query(`SELECT `+runCols+`,
			COALESCE(NULLIF(io.inputs, ''), r.inputs), COALESCE(NULLIF(io.outputs, ''), r.outputs)
		FROM runs r LEFT JOIN run_io io ON io.run_id = r.id
		WHERE r.trace_id = ? ORDER BY r.dotted_order`, traceID)
	if err != nil {
		return nil, fmt.Errorf("get trace %s: %w", traceID, err)
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		var in, outp string
		r, err := scanRun(rows, &in, &outp)
		if err != nil {
			return nil, fmt.Errorf("scan run: %w", err)
		}
		r.Inputs, r.Outputs = in, outp
		out = append(out, r)
	}
	return out, rows.Err()
}

// RunIO is one run's payloads.
type RunIO struct {
	Inputs    string `json:"inputs"`
	Outputs   string `json:"outputs"`
	InputLen  int    `json:"input_len"`
	OutputLen int    `json:"output_len"`
	Truncated bool   `json:"truncated"`
}

// GetRunIO returns the payloads of the given runs, keyed by run id. Runs
// written before v31 keep theirs in the row; both are read.
func (db *DB) GetRunIO(ids []string) (map[string]RunIO, error) {
	out := map[string]RunIO{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := db.conn.Query(`SELECT r.id,
			COALESCE(NULLIF(io.inputs, ''), r.inputs), COALESCE(NULLIF(io.outputs, ''), r.outputs),
			r.input_len, r.output_len, COALESCE(io.truncated, 0)
		FROM runs r LEFT JOIN run_io io ON io.run_id = r.id
		WHERE r.id IN (?`+strings.Repeat(",?", len(ids)-1)+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("run io: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var io RunIO
		var tr int
		if err := rows.Scan(&id, &io.Inputs, &io.Outputs, &io.InputLen, &io.OutputLen, &tr); err != nil {
			return nil, err
		}
		io.Truncated = tr != 0
		if io.InputLen == 0 {
			io.InputLen = len(io.Inputs)
		}
		if io.OutputLen == 0 {
			io.OutputLen = len(io.Outputs)
		}
		out[id] = io
	}
	return out, rows.Err()
}

// TraceSession returns the turns of one conversation, oldest first: by
// session id, or every turn in a room.
func (db *DB) TraceSession(sessionID, channelID string, limit int) ([]TraceSummary, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	var where string
	var arg string
	switch {
	case sessionID != "":
		where, arg = "r.session_id = ?", sessionID
	case channelID != "":
		where, arg = "r.channel_id = ?", channelID
	default:
		return []TraceSummary{}, nil
	}
	rows, err := db.conn.Query(`SELECT `+summaryCols+` FROM (
			SELECT * FROM runs r WHERE r.parent_run_id = '' AND `+where+`
			ORDER BY r.started_at DESC LIMIT ?) r ORDER BY r.started_at`, arg, limit)
	if err != nil {
		return nil, fmt.Errorf("trace session: %w", err)
	}
	out := []TraceSummary{}
	for rows.Next() {
		t, err := scanSummary(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, db.rollLive(out)
}

// LinkedTrace is a trace one trace led to: a task created during it, run as
// its own trace, often by another agent.
type LinkedTrace struct {
	TraceID    string    `json:"trace_id"`
	TaskID     string    `json:"task_id"`
	Title      string    `json:"title"`
	AgentID    string    `json:"agent_id"`
	Status     string    `json:"status"`
	StartedAt  time.Time `json:"started_at"`
	DurationMS int64     `json:"duration_ms"`
}

// LinkedTraces returns the runs of tasks created inside traceID (tasks
// remember the trace that created them, origin_trace).
func (db *DB) LinkedTraces(traceID string) ([]LinkedTrace, error) {
	rows, err := db.conn.Query(`SELECT tr.trace_id, t.id, t.title, tr.agent_id, r.status, r.started_at, r.duration_ms
		FROM tasks t JOIN task_runs tr ON tr.task_id = t.id AND tr.trace_id != ''
		JOIN runs r ON r.id = tr.trace_id
		WHERE t.origin_trace = ? AND t.origin_trace != ''
		ORDER BY r.started_at LIMIT 100`, traceID)
	if err != nil {
		return nil, fmt.Errorf("linked traces: %w", err)
	}
	defer rows.Close()
	out := []LinkedTrace{}
	for rows.Next() {
		var l LinkedTrace
		var started string
		if err := rows.Scan(&l.TraceID, &l.TaskID, &l.Title, &l.AgentID, &l.Status, &started, &l.DurationMS); err != nil {
			return nil, err
		}
		l.StartedAt = parseTS(started)
		out = append(out, l)
	}
	return out, rows.Err()
}

// SetTraceBookmark marks a trace to keep, with a note. A bookmarked trace is
// never purged.
func (db *DB) SetTraceBookmark(traceID string, on bool, note string) error {
	res, err := db.conn.Exec(`UPDATE runs SET bookmarked = ?, note = ? WHERE id = ? AND parent_run_id = ''`,
		on, note, traceID)
	if err != nil {
		return fmt.Errorf("bookmark %s: %w", traceID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("no trace %s", traceID)
	}
	return nil
}

// ParseCursor reads a listing cursor: "t:<started_at>" or "o:<offset>".
func ParseCursor(c string) (before time.Time, offset int) {
	switch {
	case strings.HasPrefix(c, "t:"):
		return parseTS(c[2:]), 0
	case strings.HasPrefix(c, "o:"):
		n, _ := strconv.Atoi(c[2:])
		return time.Time{}, n
	}
	return time.Time{}, 0
}

// NextCursor is the cursor after a page of a listing sorted by sort.
func NextCursor(sort string, page []TraceSummary, offset, limit int) string {
	if len(page) < limit || len(page) == 0 {
		return ""
	}
	if sort == "" || sort == "recent" {
		return "t:" + ts(page[len(page)-1].StartedAt)
	}
	return "o:" + strconv.Itoa(offset+len(page))
}

// FailureTraceRetention is how long the trace of work that went wrong is kept.
// Ordinary traces are debug data and go after a week; these are the record of
// what the agents get wrong, which is the one thing worth studying later.
const FailureTraceRetention = 90 * 24 * time.Hour

// PurgeRunsBefore drops traces older than cutoff. Traces are debug data, not
// the conversation record — without a trim the file grows without bound.
//
// The traces of work that went wrong are kept longer, up to
// FailureTraceRetention: a task that failed or was rejected, a run that
// failed, timed out, was interrupted or lost, a turn that ended in an error.
// A week was long enough to debug yesterday and too short to ever look at a
// pattern — the failures a replay suite is built from (bench.Harvest) had
// usually lost their traces by the time anybody asked what happened.
//
// A bookmarked trace is kept for good: someone said it was worth keeping.
func (db *DB) PurgeRunsBefore(cutoff time.Time) (int64, error) {
	hard := time.Now().Add(-FailureTraceRetention)
	if hard.After(cutoff) {
		hard = cutoff
	}
	res, err := db.conn.Exec(`DELETE FROM runs
		WHERE started_at < ?
		  AND trace_id NOT IN (SELECT id FROM runs WHERE parent_run_id = '' AND bookmarked = 1)
		  AND (started_at < ? OR trace_id NOT IN (
		        SELECT trace_id FROM tasks
		          WHERE trace_id <> '' AND state IN (?, ?)
		        UNION
		        SELECT trace_id FROM task_runs
		          WHERE trace_id <> '' AND liveness IN (?, ?, ?, ?)
		        UNION
		        SELECT trace_id FROM runs
		          WHERE parent_run_id = '' AND status = ?))`,
		ts(cutoff), ts(hard),
		TaskFailed, TaskRejected,
		RunFailed, RunTimedOut, RunInterrupted, RunLost,
		StatusError)
	if err != nil {
		return 0, fmt.Errorf("purge runs: %w", err)
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		if _, err := db.conn.Exec(`DELETE FROM run_io WHERE run_id NOT IN (SELECT id FROM runs)`); err != nil {
			return n, fmt.Errorf("purge run io: %w", err)
		}
	}
	return n, nil
}
