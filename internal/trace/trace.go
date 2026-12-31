// Package trace records what an agent actually did, as a tree of runs in the
// shared coordination database.
//
// The model is LangSmith's and Langfuse's: one turn is a root run, each run of
// an agent CLI is a child (llm), each API request that CLI made is a child of
// that (generation), and every tool the model invoked hangs under the request
// that asked for it. A trace is everything sharing a trace id; dotted_order
// carries the ancestry so the tree comes back nested from one ordered query.
//
// Recording is fire-and-forget on a background writer that commits in
// batches. Tracing is diagnostics: it must never slow a turn down and must
// never be the reason a turn fails, so a full queue drops spans and says so in
// the log rather than blocking.
package trace

import (
	"encoding/json"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ngocp/goterm-control/internal/coord"
)

const (
	// queueSize is generous enough for a burst of tool calls inside one turn.
	queueSize = 2048
	// flushEvery and flushAt bound how long a write waits and how many go
	// into one transaction. Half a second is below what a person watching a
	// trace notices; a transaction per span was the writer's whole cost.
	flushEvery = 500 * time.Millisecond
	flushAt    = 200
)

type op func(coord.Execer) error

// Recorder writes runs for one agent. A nil *Recorder is valid and does
// nothing, so callers never need to check before starting a span.
type Recorder struct {
	db      *coord.DB
	agentID string

	ch     chan op
	closed chan struct{}
	once   sync.Once

	mu      sync.Mutex
	dropped int
}

// New starts a recorder backed by db. Passing a nil db returns nil, which
// disables tracing without any call site having to care.
func New(db *coord.DB, agentID string) *Recorder {
	if db == nil {
		return nil
	}
	r := &Recorder{
		db:      db,
		agentID: agentID,
		ch:      make(chan op, queueSize),
		closed:  make(chan struct{}),
	}
	go r.loop()
	return r
}

func (r *Recorder) loop() {
	defer close(r.closed)
	tick := time.NewTicker(flushEvery)
	defer tick.Stop()
	var buf []op
	for {
		select {
		case fn, ok := <-r.ch:
			if !ok {
				r.flush(buf)
				return
			}
			buf = append(buf, fn)
			if len(buf) >= flushAt {
				r.flush(buf)
				buf = nil
			}
		case <-tick.C:
			if len(buf) > 0 {
				r.flush(buf)
				buf = nil
			}
		}
	}
}

// flush commits ops in one transaction. One op failing is logged and the rest
// still go in; the transaction itself is retried a few times, because the
// database is shared with two other gateways and can be busy.
func (r *Recorder) flush(ops []op) {
	if len(ops) == 0 {
		return
	}
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		err = r.db.Batch(func(ex coord.Execer) error {
			for _, fn := range ops {
				if e := fn(ex); e != nil {
					log.Printf("trace: %v", e)
				}
			}
			return nil
		})
		if err == nil {
			return
		}
		time.Sleep(time.Duration(attempt+1) * 100 * time.Millisecond)
	}
	log.Printf("trace: dropped %d writes: %v", len(ops), err)
}

// Close drains outstanding writes. Safe to call more than once.
func (r *Recorder) Close() {
	if r == nil {
		return
	}
	r.once.Do(func() {
		close(r.ch)
		<-r.closed
		if n := r.droppedCount(); n > 0 {
			log.Printf("trace: dropped %d spans (writer could not keep up)", n)
		}
	})
}

// submit queues a write, dropping it if the writer is behind.
func (r *Recorder) submit(fn op) {
	defer func() {
		// A span ending after Close (a turn outliving shutdown) has nowhere
		// to go; that is not worth a panic.
		_ = recover()
	}()
	select {
	case r.ch <- fn:
	default:
		r.mu.Lock()
		r.dropped++
		n := r.dropped
		r.mu.Unlock()
		if n == 1 || n%100 == 0 {
			log.Printf("trace: span queue full, dropping (total dropped=%d)", n)
		}
	}
}

func (r *Recorder) droppedCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dropped
}

// LastCall is the latest finished model call of a session, "" meaning this
// recorder's own agent. nil when there is none or it cannot be read.
func (r *Recorder) LastCall(agentID, sessionID string) *coord.LastCall {
	if r == nil {
		return nil
	}
	if agentID == "" {
		agentID = r.agentID
	}
	c, err := r.db.LastCallOf(agentID, sessionID)
	if err != nil {
		log.Printf("trace: %v", err)
	}
	return c
}

// Meta is the context a trace is opened with.
type Meta struct {
	SessionID string
	ChatID    int64
	Model     string
	Provider  string
	Tags      string // JSON array
	// ChannelID is the room the trace belongs to, when it does; every run of
	// the trace carries it (and the room's workspace) for filtering.
	ChannelID string
	// AgentID, when set, is whose trace it is instead of the recorder's own:
	// a workspace's agent whose turn this gateway runs.
	AgentID string
}

// Tags builds the JSON array runs.tags stores.
//
// A helper rather than each caller hand-writing JSON: the column is queried by
// the dashboard's filters, so a single malformed value is not a cosmetic
// problem — it is a run that cannot be found. Empty tags are dropped, and no
// tags at all yields "" rather than "[]", which keeps a row that was never
// tagged distinguishable from one tagged with nothing.
func Tags(tags ...string) string {
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return ""
	}
	b, err := json.Marshal(out)
	if err != nil {
		return ""
	}
	return string(b)
}

// ChannelOf finds the room in a trace's tags ("channel:<id>"), for callers
// that know their tags but not their room.
func ChannelOf(tags []string) string {
	for _, t := range tags {
		if id, ok := strings.CutPrefix(t, "channel:"); ok {
			return id
		}
	}
	return ""
}

// Span is one open run. Every method tolerates a nil receiver.
type Span struct {
	rec         *Recorder
	id          string
	traceID     string
	parentID    string
	dottedOrder string
	meta        Meta
	startedAt   time.Time

	mu       sync.Mutex
	ended    bool
	children []*Span
}

// StartTrace opens a root run — one whole agent turn.
func (r *Recorder) StartTrace(name, runType string, meta Meta) *Span {
	if r == nil {
		return nil
	}
	now := time.Now()
	id := uuid.NewString()
	s := &Span{
		rec: r, id: id, traceID: id,
		dottedOrder: coord.DottedOrderSegment(now, id),
		meta:        meta, startedAt: now,
	}
	r.insert(s, name, runType, SpanOpts{})
	return s
}

// SpanOpts describes a child beyond its name and type.
type SpanOpts struct {
	// Start is when it began; zero means now.
	Start time.Time
	// ExternalID is the provider's id for it (tool_use_id, message id).
	ExternalID string
	// Model overrides the trace's model, for a request to another one.
	Model string
	// Level overrides the default level (phases are DEBUG).
	Level string
}

// Child opens a nested run under s, starting now.
func (s *Span) Child(name, runType string) *Span {
	return s.ChildWith(name, runType, SpanOpts{})
}

// ChildWith opens a nested run under s as o describes.
func (s *Span) ChildWith(name, runType string, o SpanOpts) *Span {
	if s == nil || s.rec == nil {
		return nil
	}
	start := o.Start
	if start.IsZero() {
		start = time.Now()
	}
	id := uuid.NewString()
	c := &Span{
		rec: s.rec, id: id, traceID: s.traceID, parentID: s.id,
		dottedOrder: s.dottedOrder + "." + coord.DottedOrderSegment(start, id),
		meta:        s.meta, startedAt: start,
	}
	s.mu.Lock()
	s.children = append(s.children, c)
	s.mu.Unlock()
	s.rec.insert(c, name, runType, o)
	return c
}

func (r *Recorder) insert(s *Span, name, runType string, o SpanOpts) {
	model := s.meta.Model
	if o.Model != "" {
		model = o.Model
	}
	agent := r.agentID
	if s.meta.AgentID != "" {
		agent = s.meta.AgentID
	}
	run := &coord.Run{
		ID: s.id, TraceID: s.traceID, ParentRunID: s.parentID,
		DottedOrder: s.dottedOrder, AgentID: agent,
		SessionID: s.meta.SessionID, ChatID: s.meta.ChatID,
		Name: name, RunType: runType, StartedAt: s.startedAt,
		Model: model, Provider: s.meta.Provider, Tags: s.meta.Tags,
		ChannelID: s.meta.ChannelID, ExternalID: o.ExternalID, Level: o.Level,
	}
	r.submit(func(ex coord.Execer) error { return coord.InsertRunEx(ex, run) })
}

// Mark records a finished stretch of s that had no call to wrap: time spent
// waiting for a lane, the CLI starting, the wait for a first token. start and
// end are when it happened, which may be before s itself was opened — a turn's
// queue wait is over by the time there is a turn to hang it on.
func (s *Span) Mark(name string, start, end time.Time, note string) {
	s.instant(name, coord.RunTypePhase, start, end, note)
}

// Event records an instant under s: a goal's verdict, a steer, the plugins
// a call loaded. The span it returns is already ended; SetOutputs may still
// replace what it says.
func (s *Span) Event(name string, at time.Time, note string) *Span {
	return s.instant(name, coord.RunTypeEvent, at, at, note)
}

func (s *Span) instant(name, runType string, start, end time.Time, note string) *Span {
	if s == nil || s.rec == nil || end.Before(start) {
		return nil
	}
	id := uuid.NewString()
	c := &Span{
		rec: s.rec, id: id, traceID: s.traceID, parentID: s.id,
		dottedOrder: s.dottedOrder + "." + coord.DottedOrderSegment(start, id),
		meta:        s.meta, startedAt: start, ended: true,
	}
	level := ""
	if runType == coord.RunTypePhase {
		level = coord.LevelDebug
	}
	s.rec.insert(c, name, runType, SpanOpts{Level: level})
	s.rec.submit(func(ex coord.Execer) error {
		return coord.EndRunEx(ex, coord.RunEnd{ID: id, End: end, Outputs: note})
	})
	return c
}

// SetUsage records the call's cache tokens and cost on its run. Written when
// the span ends, after the run's token counts.
func (s *Span) SetUsage(u coord.Usage) {
	if s == nil || s.rec == nil || u == (coord.Usage{}) {
		return
	}
	id := s.id
	s.rec.submit(func(ex coord.Execer) error { return coord.SetRunUsageEx(ex, id, u) })
}

// SetDetail records what the run learned while it ran: a generation's
// usage, cost and first token, a level and why.
func (s *Span) SetDetail(d coord.RunDetail) {
	if s == nil || s.rec == nil {
		return
	}
	id := s.id
	s.rec.submit(func(ex coord.Execer) error { return coord.SetRunDetailEx(ex, id, d) })
}

// Warn marks the run WARNING, with why. It does not end it.
func (s *Span) Warn(msg string) {
	s.SetDetail(coord.RunDetail{Level: coord.LevelWarning, StatusMessage: msg})
}

// SetInputs attaches the run's input payload.
func (s *Span) SetInputs(inputs string) {
	if s == nil || s.rec == nil {
		return
	}
	id := s.id
	s.rec.submit(func(ex coord.Execer) error { return coord.PutRunIO(ex, id, &inputs, nil) })
}

// SetOutputs replaces the run's output payload, ended or not: an event
// that learns more after it happened (the MCP servers of a call's plugins).
func (s *Span) SetOutputs(outputs string) {
	if s == nil || s.rec == nil {
		return
	}
	id := s.id
	s.rec.submit(func(ex coord.Execer) error { return coord.PutRunIO(ex, id, nil, &outputs) })
}

// TraceID identifies the trace this span belongs to — the handle a task or a
// dashboard row uses to link back to the waterfall.
func (s *Span) TraceID() string {
	if s == nil {
		return ""
	}
	return s.traceID
}

// ID is this run's id.
func (s *Span) ID() string {
	if s == nil {
		return ""
	}
	return s.id
}

// End closes the run. A non-nil err marks it failed.
func (s *Span) End(outputs string, err error) {
	s.EndWithTokens(outputs, err, 0, 0)
}

// EndWithTokens closes the run and records token usage. Whatever under it is
// still open is closed first, as not closed by whoever opened it: a tool
// whose result never came back, a request cut off. Nothing in a finished
// trace stays "running".
func (s *Span) EndWithTokens(outputs string, err error, inTok, outTok int) {
	if s == nil || s.rec == nil {
		return
	}
	now := time.Now()
	s.closeOpen(now)
	s.end(coord.RunEnd{End: now, Outputs: outputs, Err: errText(err), InTok: inTok, OutTok: outTok})
}

// EndOpts says how EndAt closes a run.
type EndOpts struct {
	Level         string
	StatusMessage string
	// KeepTokens leaves tokens written by SetDetail alone.
	KeepTokens bool
}

// EndAt closes the run as of end, without touching what is under it: a
// request is over when its response is, while the tools it asked for go on.
func (s *Span) EndAt(end time.Time, outputs string, err error, o EndOpts) {
	if s == nil || s.rec == nil {
		return
	}
	s.end(coord.RunEnd{End: end, Outputs: outputs, Err: errText(err), Level: o.Level,
		StatusMessage: o.StatusMessage, KeepTokens: o.KeepTokens})
}

func (s *Span) end(e coord.RunEnd) bool {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return false // double End is a caller bug, not a reason to write twice
	}
	s.ended = true
	s.mu.Unlock()
	e.ID = s.id
	e.Root = s.parentID == ""
	s.rec.submit(func(ex coord.Execer) error { return coord.EndRunEx(ex, e) })
	return true
}

// closeOpen ends every descendant still open, deepest first.
func (s *Span) closeOpen(at time.Time) {
	s.mu.Lock()
	kids := append([]*Span(nil), s.children...)
	s.mu.Unlock()
	for _, c := range kids {
		c.closeOpen(at)
		c.end(coord.RunEnd{End: at, Err: "not closed by provider", Level: coord.LevelWarning,
			StatusMessage: "still open when its parent ended", KeepOutputs: true, KeepTokens: true})
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
