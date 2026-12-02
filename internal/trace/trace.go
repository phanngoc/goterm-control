// Package trace records what an agent actually did, as a tree of runs in the
// shared coordination database.
//
// The model is LangSmith's: one turn is a root run, the model call is a child,
// and every tool the model invoked is a child of that. A trace is everything
// sharing a trace id; dotted_order carries the ancestry so the tree comes back
// nested from one ordered query.
//
// Recording is fire-and-forget on a background writer. Tracing is diagnostics:
// it must never slow a turn down and must never be the reason a turn fails, so
// a full queue drops spans and says so in the log rather than blocking.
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

// queueSize is generous enough for a burst of tool calls inside one turn.
const queueSize = 512

// Recorder writes runs for one agent. A nil *Recorder is valid and does
// nothing, so callers never need to check before starting a span.
type Recorder struct {
	db      *coord.DB
	agentID string

	ch     chan func()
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
		ch:      make(chan func(), queueSize),
		closed:  make(chan struct{}),
	}
	go r.loop()
	return r
}

func (r *Recorder) loop() {
	defer close(r.closed)
	for fn := range r.ch {
		fn()
	}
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
func (r *Recorder) submit(fn func()) {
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

// Meta is the context a trace is opened with.
type Meta struct {
	SessionID string
	ChatID    int64
	Model     string
	Provider  string
	Tags      string // JSON array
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

// Span is one open run. Every method tolerates a nil receiver.
type Span struct {
	rec         *Recorder
	id          string
	traceID     string
	dottedOrder string
	meta        Meta
	startedAt   time.Time

	mu     sync.Mutex
	ended  bool
	inputs string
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
	r.insert(s, "", name, runType)
	return s
}

// Child opens a nested run under s.
func (s *Span) Child(name, runType string) *Span {
	if s == nil || s.rec == nil {
		return nil
	}
	now := time.Now()
	id := uuid.NewString()
	c := &Span{
		rec: s.rec, id: id, traceID: s.traceID,
		dottedOrder: s.dottedOrder + "." + coord.DottedOrderSegment(now, id),
		meta:        s.meta, startedAt: now,
	}
	s.rec.insert(c, s.id, name, runType)
	return c
}

func (r *Recorder) insert(s *Span, parentID, name, runType string) {
	run := &coord.Run{
		ID: s.id, TraceID: s.traceID, ParentRunID: parentID,
		DottedOrder: s.dottedOrder, AgentID: r.agentID,
		SessionID: s.meta.SessionID, ChatID: s.meta.ChatID,
		Name: name, RunType: runType, StartedAt: s.startedAt,
		Model: s.meta.Model, Provider: s.meta.Provider, Tags: s.meta.Tags,
	}
	r.submit(func() {
		if err := r.db.InsertRun(run); err != nil {
			log.Printf("trace: insert run: %v", err)
		}
	})
}

// Mark records a finished stretch of s that had no call to wrap: time spent
// waiting for a lane, the CLI starting, the wait for a first token. start and
// end are when it happened, which may be before s itself was opened — a turn's
// queue wait is over by the time there is a turn to hang it on.
func (s *Span) Mark(name string, start, end time.Time, note string) {
	if s == nil || s.rec == nil || end.Before(start) {
		return
	}
	id := uuid.NewString()
	c := &Span{
		rec: s.rec, id: id, traceID: s.traceID,
		dottedOrder: s.dottedOrder + "." + coord.DottedOrderSegment(start, id),
		meta:        s.meta, startedAt: start,
	}
	s.rec.insert(c, s.id, name, coord.RunTypePhase)
	rec := s.rec
	rec.submit(func() {
		if err := rec.db.EndRun(id, end, note, "", 0, 0); err != nil {
			log.Printf("trace: end phase: %v", err)
		}
	})
}

// SetUsage records the call's cache tokens and cost on its run. Written when
// the span ends, after the run's token counts.
func (s *Span) SetUsage(u coord.Usage) {
	if s == nil || s.rec == nil || u == (coord.Usage{}) {
		return
	}
	rec, id := s.rec, s.id
	rec.submit(func() {
		if err := rec.db.SetRunUsage(id, u); err != nil {
			log.Printf("trace: run usage: %v", err)
		}
	})
}

// SetInputs attaches the run's input payload. Recorded on End so a single
// UPDATE carries both, and so a caller may refine inputs mid-run.
func (s *Span) SetInputs(inputs string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.inputs = inputs
	s.mu.Unlock()
	rec, id := s.rec, s.id
	rec.submit(func() {
		if _, err := rec.db.Conn().Exec(`UPDATE runs SET inputs = ? WHERE id = ?`, inputs, id); err != nil {
			log.Printf("trace: set inputs: %v", err)
		}
	})
}

// TraceID identifies the trace this span belongs to — the handle a task or a
// dashboard row uses to link back to the waterfall.
func (s *Span) TraceID() string {
	if s == nil {
		return ""
	}
	return s.traceID
}

// End closes the run. A non-nil err marks it failed.
func (s *Span) End(outputs string, err error) {
	s.EndWithTokens(outputs, err, 0, 0)
}

// EndWithTokens closes the run and records token usage.
func (s *Span) EndWithTokens(outputs string, err error, inTok, outTok int) {
	if s == nil || s.rec == nil {
		return
	}
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return // double End is a caller bug, not a reason to write twice
	}
	s.ended = true
	s.mu.Unlock()

	msg := ""
	if err != nil {
		msg = err.Error()
	}
	rec, id, now := s.rec, s.id, time.Now()
	rec.submit(func() {
		if err := rec.db.EndRun(id, now, outputs, msg, inTok, outTok); err != nil {
			log.Printf("trace: end run: %v", err)
		}
	})
}
