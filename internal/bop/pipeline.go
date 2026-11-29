package bop

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Pipeline Engine — CI/CD on the business model, after GitHub Actions.
//
// A workflow says what may happen to a record; a pipeline does the work on
// real infrastructure when it does. A transition (or a state, or a new
// record) triggers a pipeline; its jobs form a DAG and each calls a runner —
// deploy, infra, http — and when the run ends, its outputs are written back
// onto the record and a success or failure transition moves the record on.
// So a Release record's status is always what the infrastructure did.
//
// Runs are queued inside the transaction that triggered them (an outbox:
// a trigger is never lost) and executed outside any transaction by Work,
// because a deploy takes minutes and must not hold the database.

func init() {
	register("pipeline", []string{
		// v6 — Pipeline Engine.
		`CREATE TABLE pipelines (
			id         TEXT PRIMARY KEY,
			workspace  TEXT NOT NULL,
			slug       TEXT NOT NULL,
			object_id  TEXT NOT NULL REFERENCES objects(id) ON DELETE CASCADE,
			definition TEXT NOT NULL,
			UNIQUE(workspace, slug)
		) STRICT`,
		`CREATE TABLE pipeline_runs (
			id          TEXT PRIMARY KEY,
			workspace   TEXT NOT NULL,
			pipeline    TEXT NOT NULL,
			record_id   TEXT NOT NULL,
			trigger     TEXT NOT NULL,
			definition  TEXT NOT NULL,             -- snapshot: editing a pipeline never changes a run
			status      TEXT NOT NULL,             -- queued | running | success | failure | cancelled
			worker      TEXT NOT NULL DEFAULT '',
			outputs     TEXT NOT NULL DEFAULT '{}',
			error       TEXT NOT NULL DEFAULT '',
			created_by  TEXT NOT NULL,
			created_at  TEXT NOT NULL,
			started_at  TEXT NOT NULL DEFAULT '',
			finished_at TEXT NOT NULL DEFAULT ''
		) STRICT`,
		`CREATE INDEX pipeline_runs_status ON pipeline_runs(status, created_at)`,
		`CREATE INDEX pipeline_runs_record ON pipeline_runs(record_id, created_at)`,
		`CREATE TABLE pipeline_jobs (
			run_id      TEXT NOT NULL REFERENCES pipeline_runs(id) ON DELETE CASCADE,
			job         TEXT NOT NULL,
			uses        TEXT NOT NULL,
			status      TEXT NOT NULL,             -- pending | running | success | failure | skipped
			inputs      TEXT NOT NULL DEFAULT '{}',
			outputs     TEXT NOT NULL DEFAULT '{}',
			log         TEXT NOT NULL DEFAULT '',
			error       TEXT NOT NULL DEFAULT '',
			started_at  TEXT NOT NULL DEFAULT '',
			finished_at TEXT NOT NULL DEFAULT '',
			PRIMARY KEY(run_id, job)
		) STRICT`,
	})
}

// Run and job statuses.
const (
	RunQueued    = "queued"
	RunRunning   = "running"
	RunSuccess   = "success"
	RunFailure   = "failure"
	RunCancelled = "cancelled"
	JobPending   = "pending"
	JobSkipped   = "skipped"
)

// Trigger is one `on:` entry. Exactly one field is set.
type Trigger struct {
	Transition string `json:"transition,omitempty"` // a transition key ran
	State      string `json:"state,omitempty"`      // the record entered this state
	Event      string `json:"event,omitempty"`      // record.created
}

// Job is one node of the DAG.
type Job struct {
	Needs []string       `json:"needs,omitempty"`
	Uses  string         `json:"uses"`
	With  map[string]any `json:"with,omitempty"`
	// Timeout is a Go duration (default 20m).
	Timeout string `json:"timeout,omitempty"`
	// If is a template; when it resolves to nothing, false or 0 the job is
	// skipped — without failing the run, and its dependents still run.
	If string `json:"if,omitempty"`
}

// condSkipped marks, during a run, a job its `if` skipped: unlike a job
// skipped because a need failed, it satisfies its dependents.
const condSkipped = "skipped:if"

func truthyValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != "" && x != "false" && x != "0"
	case float64:
		return x != 0
	}
	return true
}

// Then names the transition a finished run fires.
type Then struct {
	Transition string `json:"transition"`
}

// Pipeline is a CI/CD definition attached to an object.
type Pipeline struct {
	Slug   string         `json:"slug"`
	Object string         `json:"object"`
	On     []Trigger      `json:"on"`
	Jobs   map[string]Job `json:"jobs"`
	// Outputs are written onto the record when the run succeeds:
	// attribute → template, e.g. "url": "$jobs.deploy.url".
	Outputs   map[string]string `json:"outputs,omitempty"`
	OnSuccess *Then             `json:"on_success,omitempty"`
	OnFailure *Then             `json:"on_failure,omitempty"`
}

// --- runners ------------------------------------------------------------------

// RunnerCall is what a runner is given.
type RunnerCall struct {
	Workspace string
	Pipeline  string
	Run       string
	Job       string
	Record    string
	// Actor is who triggered the run.
	Actor string
	// Store is the store running the job, for runners that act on records.
	Store *Store
	With  map[string]any
	// Log receives the job's output; it is stored with the job.
	Log io.Writer
	// By is who runs the call: the pipeline or rule, carrying its place in a
	// rule cascade. Links the runner makes are made as By.
	By Actor
}

// Link connects the call's record to a room, task or message the runner just
// touched, so the record shows it. Made as the call's actor: a rule's link
// is the rule's own change and cannot wake that rule again.
func (c RunnerCall) Link(kind, ref, title string) error {
	if c.Store == nil || c.Record == "" {
		return nil
	}
	by := c.By
	if by.Workspace == "" {
		by = Actor{Workspace: c.Workspace, Kind: "system", ID: "runner"}
	}
	return c.Store.AddLink(by, c.Record, kind, ref, title)
}

// Runner performs one job on real infrastructure and returns its outputs.
type Runner func(ctx context.Context, call RunnerCall) (map[string]any, error)

var (
	runnersMu sync.RWMutex
	runners   = map[string]Runner{}
)

// RegisterRunner makes a runner available to every store in the process.
// The host (the gateway) registers the ones that reach its infrastructure.
func RegisterRunner(name string, r Runner) {
	runnersMu.Lock()
	defer runnersMu.Unlock()
	runners[name] = r
}

func runner(name string) Runner {
	runnersMu.RLock()
	defer runnersMu.RUnlock()
	return runners[name]
}

// Runners lists the registered runner names.
func Runners() []string {
	runnersMu.RLock()
	defer runnersMu.RUnlock()
	out := make([]string, 0, len(runners))
	for k := range runners {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// --- definition ---------------------------------------------------------------

func (p *Pipeline) validate(obj *Object, wfs []Workflow) error {
	if err := checkSlug("pipeline", p.Slug); err != nil {
		return err
	}
	if len(p.On) == 0 {
		return invalid("pipeline %s has no trigger (on)", p.Slug)
	}
	transitions, states := map[string]bool{}, map[string]bool{}
	for _, w := range wfs {
		for _, t := range w.Transitions {
			transitions[t.Key] = true
		}
		for _, s := range w.States {
			states[s.Key] = true
		}
	}
	for _, tr := range p.On {
		switch {
		case tr.Transition != "" && tr.State == "" && tr.Event == "":
			if !transitions[tr.Transition] {
				return invalid("on: %s has no transition %q", obj.Slug, tr.Transition)
			}
		case tr.State != "" && tr.Transition == "" && tr.Event == "":
			if !states[tr.State] {
				return invalid("on: %s has no state %q", obj.Slug, tr.State)
			}
		case tr.Event == "record.created" && tr.Transition == "" && tr.State == "":
		default:
			return invalid("each on: entry names one transition, state, or event record.created")
		}
	}
	for _, then := range []*Then{p.OnSuccess, p.OnFailure} {
		if then != nil && !transitions[then.Transition] {
			return invalid("%s has no transition %q to fire", obj.Slug, then.Transition)
		}
	}
	if len(p.Jobs) == 0 {
		return invalid("pipeline %s has no jobs", p.Slug)
	}
	for name, j := range p.Jobs {
		if err := checkSlug("job", name); err != nil {
			return err
		}
		if !slugRe.MatchString(strings.ReplaceAll(j.Uses, ".", "_")) {
			return invalid("job %s: uses %q", name, j.Uses)
		}
		if j.Timeout != "" {
			if d, err := time.ParseDuration(j.Timeout); err != nil || d <= 0 || d > 2*time.Hour {
				return invalid("job %s: timeout %q (a duration up to 2h)", name, j.Timeout)
			}
		}
		for _, n := range j.Needs {
			if _, ok := p.Jobs[n]; !ok {
				return invalid("job %s needs unknown job %q", name, n)
			}
		}
	}
	if _, err := p.order(); err != nil {
		return err
	}
	for attr := range p.Outputs {
		at := obj.Attr(attr)
		if at == nil || at.Config.Workflow != "" {
			return invalid("output %q is not an attribute a pipeline may write", attr)
		}
	}
	return nil
}

// order is a topological order of the jobs, or an error naming a cycle.
func (p *Pipeline) order() ([]string, error) {
	names := make([]string, 0, len(p.Jobs))
	for n := range p.Jobs {
		names = append(names, n)
	}
	sort.Strings(names)
	state := map[string]int{} // 1 visiting, 2 done
	var out []string
	var visit func(string) error
	visit = func(n string) error {
		switch state[n] {
		case 1:
			return invalid("jobs form a cycle through %s", n)
		case 2:
			return nil
		}
		state[n] = 1
		for _, d := range p.Jobs[n].Needs {
			if err := visit(d); err != nil {
				return err
			}
		}
		state[n] = 2
		out = append(out, n)
		return nil
	}
	for _, n := range names {
		if err := visit(n); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// DefinePipeline creates or replaces a pipeline.
func (s *Store) DefinePipeline(a Actor, p Pipeline) (*Pipeline, error) {
	if err := a.requireSchema(); err != nil {
		return nil, err
	}
	err := s.tx(func(t *sql.Tx) error {
		obj, err := loadObject(t, a.Workspace, p.Object)
		if err != nil {
			return err
		}
		wfs, err := workflowsOf(t, obj)
		if err != nil {
			return err
		}
		if err := p.validate(obj, wfs); err != nil {
			return err
		}
		def, _ := json.Marshal(p)
		if _, err := t.Exec(`INSERT INTO pipelines(id, workspace, slug, object_id, definition) VALUES(?,?,?,?,?)
			ON CONFLICT(workspace, slug) DO UPDATE SET object_id=excluded.object_id, definition=excluded.definition`,
			newID("pipe"), a.Workspace, p.Slug, obj.ID, string(def)); err != nil {
			return err
		}
		return s.emit(t, a, "", p.Object, "schema.pipeline", map[string]any{"slug": p.Slug})
	})
	if err != nil {
		return nil, err
	}
	return s.Pipeline(a, p.Slug)
}

// Pipeline loads a pipeline definition.
func (s *Store) Pipeline(a Actor, slug string) (*Pipeline, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	var def string
	err := s.conn.QueryRow(`SELECT definition FROM pipelines WHERE workspace=? AND slug=?`, a.Workspace, slug).Scan(&def)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: pipeline %q", ErrNotFound, slug)
	}
	if err != nil {
		return nil, err
	}
	p := &Pipeline{}
	return p, json.Unmarshal([]byte(def), p)
}

// Pipelines lists the workspace's pipelines.
func (s *Store) Pipelines(a Actor) ([]Pipeline, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	rows, err := s.conn.Query(`SELECT definition FROM pipelines WHERE workspace=? ORDER BY slug`, a.Workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Pipeline
	for rows.Next() {
		var def string
		rows.Scan(&def)
		var p Pipeline
		if err := json.Unmarshal([]byte(def), &p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeletePipeline removes a pipeline; its past runs stay.
func (s *Store) DeletePipeline(a Actor, slug string) error {
	if err := a.requireSchema(); err != nil {
		return err
	}
	res, err := s.conn.Exec(`DELETE FROM pipelines WHERE workspace=? AND slug=?`, a.Workspace, slug)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: pipeline %q", ErrNotFound, slug)
	}
	return nil
}

// --- triggering ---------------------------------------------------------------

// fire queues every pipeline of obj that `match` selects, inside the
// triggering transaction.
func (s *Store) fire(t *sql.Tx, a Actor, obj *Object, recordID, trigger string, match func(Trigger) bool) error {
	rows, err := t.Query(`SELECT slug, definition FROM pipelines WHERE object_id=? ORDER BY slug`, obj.ID)
	if err != nil {
		return err
	}
	type hit struct{ slug, def string }
	var hits []hit
	for rows.Next() {
		var h hit
		rows.Scan(&h.slug, &h.def)
		var p Pipeline
		if json.Unmarshal([]byte(h.def), &p) != nil {
			continue
		}
		for _, tr := range p.On {
			if match(tr) {
				hits = append(hits, h)
				break
			}
		}
	}
	rows.Close()
	for _, h := range hits {
		if _, err := s.queue(t, a, h.slug, h.def, recordID, trigger); err != nil {
			return err
		}
	}
	if len(hits) > 0 {
		s.wakeLater()
	}
	return nil
}

func (s *Store) queue(t *sql.Tx, a Actor, slug, def, recordID, trigger string) (string, error) {
	id := newID("run")
	if _, err := t.Exec(`INSERT INTO pipeline_runs(id, workspace, pipeline, record_id, trigger, definition, status, created_by, created_at, chain)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, id, a.Workspace, slug, recordID, trigger, def, RunQueued, a.String(), s.stamp(), a.chain); err != nil {
		return "", err
	}
	var p Pipeline
	_ = json.Unmarshal([]byte(def), &p)
	for name, j := range p.Jobs {
		if _, err := t.Exec(`INSERT INTO pipeline_jobs(run_id, job, uses, status) VALUES(?,?,?,?)`, id, name, j.Uses, JobPending); err != nil {
			return "", err
		}
	}
	return id, s.emit(t, a, recordID, p.Object, "pipeline.queued", map[string]any{"pipeline": slug, "run": id, "trigger": trigger})
}

// Dispatch queues a pipeline by hand for one record (workflow_dispatch).
// It bypasses the workflow's guards, so it needs a schema manager.
func (s *Store) Dispatch(a Actor, pipeline, recordID string) (string, error) {
	if err := a.requireSchema(); err != nil {
		return "", err
	}
	var id string
	err := s.tx(func(t *sql.Tx) error {
		var def, objectID string
		err := t.QueryRow(`SELECT definition, object_id FROM pipelines WHERE workspace=? AND slug=?`, a.Workspace, pipeline).Scan(&def, &objectID)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: pipeline %q", ErrNotFound, pipeline)
		}
		if err != nil {
			return err
		}
		var n int
		t.QueryRow(`SELECT COUNT(*) FROM records WHERE id=? AND object_id=? AND workspace=?`, recordID, objectID, a.Workspace).Scan(&n)
		if n == 0 {
			return fmt.Errorf("%w: record %s for pipeline %s", ErrNotFound, recordID, pipeline)
		}
		id, err = s.queue(t, a, pipeline, def, recordID, "dispatch")
		return err
	})
	if err == nil {
		s.wakeLater()
	}
	return id, err
}

// --- runs ---------------------------------------------------------------------

// JobRun is one job of a run.
type JobRun struct {
	Job        string         `json:"job"`
	Uses       string         `json:"uses"`
	Status     string         `json:"status"`
	Inputs     map[string]any `json:"inputs,omitempty"`
	Outputs    map[string]any `json:"outputs,omitempty"`
	Log        string         `json:"log,omitempty"`
	Error      string         `json:"error,omitempty"`
	StartedAt  string         `json:"started_at,omitempty"`
	FinishedAt string         `json:"finished_at,omitempty"`
}

// PipelineRun is one execution.
type PipelineRun struct {
	ID         string         `json:"id"`
	Pipeline   string         `json:"pipeline"`
	Record     string         `json:"record"`
	Trigger    string         `json:"trigger"`
	Status     string         `json:"status"`
	Outputs    map[string]any `json:"outputs,omitempty"`
	Error      string         `json:"error,omitempty"`
	CreatedBy  string         `json:"created_by"`
	CreatedAt  string         `json:"created_at"`
	StartedAt  string         `json:"started_at,omitempty"`
	FinishedAt string         `json:"finished_at,omitempty"`
	Jobs       []JobRun       `json:"jobs,omitempty"`
}

func (s *Store) scanRuns(tail string, args ...any) ([]PipelineRun, error) {
	rows, err := s.conn.Query(`SELECT id, pipeline, record_id, trigger, status, outputs, error, created_by, created_at, started_at, finished_at
		FROM pipeline_runs `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PipelineRun
	for rows.Next() {
		var r PipelineRun
		var outputs string
		if err := rows.Scan(&r.ID, &r.Pipeline, &r.Record, &r.Trigger, &r.Status, &outputs, &r.Error,
			&r.CreatedBy, &r.CreatedAt, &r.StartedAt, &r.FinishedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(outputs), &r.Outputs)
		out = append(out, r)
	}
	return out, rows.Err()
}

// Run loads one run with its jobs.
func (s *Store) Run(a Actor, id string) (*PipelineRun, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	p, pargs := runVis(a)
	rs, err := s.scanRuns(`WHERE id=? AND workspace=? AND `+p, append([]any{id, a.Workspace}, pargs...)...)
	if err != nil {
		return nil, err
	}
	if len(rs) == 0 {
		return nil, fmt.Errorf("%w: run %s", ErrNotFound, id)
	}
	r := &rs[0]
	rows, err := s.conn.Query(`SELECT job, uses, status, inputs, outputs, log, error, started_at, finished_at
		FROM pipeline_jobs WHERE run_id=? ORDER BY started_at='' , started_at, job`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var j JobRun
		var in, out string
		if err := rows.Scan(&j.Job, &j.Uses, &j.Status, &in, &out, &j.Log, &j.Error, &j.StartedAt, &j.FinishedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(in), &j.Inputs)
		_ = json.Unmarshal([]byte(out), &j.Outputs)
		r.Jobs = append(r.Jobs, j)
	}
	return r, rows.Err()
}

// Runs lists runs, newest first, of one record or (recordID "") the workspace.
func (s *Store) Runs(a Actor, recordID string, limit int) ([]PipelineRun, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	p, pargs := runVis(a)
	if recordID != "" {
		return s.scanRuns(`WHERE workspace=? AND record_id=? AND `+p+` ORDER BY created_at DESC, rowid DESC LIMIT ?`,
			append(append([]any{a.Workspace, recordID}, pargs...), limit)...)
	}
	return s.scanRuns(`WHERE workspace=? AND `+p+` ORDER BY created_at DESC, rowid DESC LIMIT ?`,
		append(append([]any{a.Workspace}, pargs...), limit)...)
}

// runVis: a run is visible when its record is.
func runVis(a Actor) (string, []any) {
	if a.ManagesSchema() {
		return "1", nil
	}
	p, args := vis(a, "r", "read")
	return `EXISTS (SELECT 1 FROM records r WHERE r.id=pipeline_runs.record_id AND ` + p + `)`, args
}

// CancelRun cancels a queued run, or a running one this process executes.
func (s *Store) CancelRun(a Actor, id string) error {
	if err := a.check(); err != nil {
		return err
	}
	res, err := s.conn.Exec(`UPDATE pipeline_runs SET status=?, finished_at=?, error='cancelled before it started'
		WHERE id=? AND workspace=? AND status=?`, RunCancelled, s.stamp(), id, a.Workspace, RunQueued)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.conn.Exec(`UPDATE pipeline_jobs SET status=? WHERE run_id=? AND status=?`, JobSkipped, id, JobPending)
		return nil
	}
	s.runMu.Lock()
	cancel := s.running[id]
	s.runMu.Unlock()
	if cancel == nil {
		return fmt.Errorf("%w: run %s is not queued or running here", ErrConflict, id)
	}
	cancel()
	return nil
}

// --- execution ----------------------------------------------------------------

func (s *Store) wakeLater() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// maxConcurrentRuns bounds how many runs one process executes at once.
const maxConcurrentRuns = 4

// Work executes queued runs until ctx ends. worker names this process
// (the agent id) so a restart can tell its own interrupted runs from those
// another gateway on the same database is still executing.
func (s *Store) Work(ctx context.Context, worker string) {
	s.recoverInterrupted(worker)
	s.recoverRules(worker)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	slots := make(chan struct{}, maxConcurrentRuns)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		for {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			job, err := s.next(worker)
			if err != nil || job == nil {
				<-slots
				if err != nil {
					log.Printf("bop: claim run: %v", err)
				}
				break
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-slots }()
				job(ctx)
			}()
		}
		s.sweepSchedules()
		s.pollTasks()
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-tick.C:
		}
	}
}

// RunPending executes every queued run now and returns how many ran. For
// tests and one-shot CLI use; a gateway runs Work.
func (s *Store) RunPending(ctx context.Context, worker string) int {
	n := 0
	s.sweepSchedules()
	for {
		job, err := s.next(worker)
		if err != nil || job == nil {
			return n
		}
		job(ctx)
		n++
	}
}

// next claims the oldest queued work — a pipeline run, else a rule run — and
// returns the function that executes it.
func (s *Store) next(worker string) (func(context.Context), error) {
	if id, err := s.claim(worker); err != nil || id != "" {
		return func(ctx context.Context) { s.execute(ctx, id) }, err
	}
	if id, err := s.claimRule(worker); err != nil || id != "" {
		return func(ctx context.Context) { s.executeRule(ctx, id) }, err
	}
	return nil, nil
}

// claim takes the oldest queued run. One statement, so two gateways on the
// same database never both take it. Oldest is insertion order (rowid): two
// runs queued within one clock tick — routine on Windows — tie on
// created_at, and a random id must not decide which goes first.
func (s *Store) claim(worker string) (string, error) {
	var id string
	err := s.conn.QueryRow(`UPDATE pipeline_runs SET status=?, worker=?, started_at=?
		WHERE id=(SELECT id FROM pipeline_runs WHERE status=? ORDER BY rowid LIMIT 1) AND status=?
		RETURNING id`, RunRunning, worker, s.stamp(), RunQueued, RunQueued).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// recoverInterrupted fails the runs this worker left running when it died.
// A half-finished deploy is not re-run blindly: someone decides.
func (s *Store) recoverInterrupted(worker string) {
	rows, err := s.conn.Query(`SELECT id FROM pipeline_runs WHERE status=? AND worker=?`, RunRunning, worker)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		s.conn.Exec(`UPDATE pipeline_jobs SET status=?, error='interrupted: the gateway stopped' WHERE run_id=? AND status=?`, RunFailure, id, RunRunning)
		s.conn.Exec(`UPDATE pipeline_jobs SET status=? WHERE run_id=? AND status=?`, JobSkipped, id, JobPending)
		s.finish(id, RunFailure, nil, "interrupted: the gateway stopped while this run was executing")
	}
}

type runRow struct {
	id, workspace, record, createdBy string
	chain                            int
	p                                Pipeline
}

func (s *Store) loadRun(id string) (*runRow, error) {
	r := &runRow{id: id}
	var def string
	if err := s.conn.QueryRow(`SELECT workspace, record_id, created_by, definition, chain FROM pipeline_runs WHERE id=?`, id).
		Scan(&r.workspace, &r.record, &r.createdBy, &def, &r.chain); err != nil {
		return nil, err
	}
	return r, json.Unmarshal([]byte(def), &r.p)
}

// execute runs one claimed run's DAG: independent jobs run in parallel, a
// job whose need failed is skipped.
func (s *Store) execute(parent context.Context, id string) {
	run, err := s.loadRun(id)
	if err != nil {
		s.finish(id, RunFailure, nil, err.Error())
		return
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	s.runMu.Lock()
	s.running[id] = cancel
	s.runMu.Unlock()
	defer func() {
		s.runMu.Lock()
		delete(s.running, id)
		s.runMu.Unlock()
	}()

	sys := Actor{Workspace: run.workspace, Kind: "system", ID: "pipeline:" + run.p.Slug}
	rec, err := s.GetRecord(sys, run.record)
	if err != nil {
		s.finish(id, RunFailure, nil, "record: "+err.Error())
		return
	}

	type done struct {
		job     string
		outputs map[string]any
		err     error
	}
	status := map[string]string{}
	outputs := map[string]map[string]any{}
	for n := range run.p.Jobs {
		status[n] = JobPending
	}
	results := make(chan done)
	inflight := 0
	for {
		// Start every job whose needs are settled. A job its `if` skips
		// settles at once, so scan again until nothing changes.
		for changed := true; changed; {
			changed = false
			for _, n := range sortedKeys(run.p.Jobs) {
				if status[n] != JobPending {
					continue
				}
				j := run.p.Jobs[n]
				ready, skip := true, false
				for _, d := range j.Needs {
					switch status[d] {
					case RunSuccess, condSkipped:
					case RunFailure, JobSkipped:
						skip = true
					default:
						ready = false
					}
				}
				if skip || ctx.Err() != nil {
					status[n], changed = JobSkipped, true
					s.conn.Exec(`UPDATE pipeline_jobs SET status=? WHERE run_id=? AND job=?`, JobSkipped, id, n)
					continue
				}
				if !ready {
					continue
				}
				env := pipeEnv{record: rec, jobs: outputs, run: id, now: s.stamp()}
				if j.If != "" && !truthyValue(env.resolve(j.If)) {
					status[n], changed = condSkipped, true
					s.conn.Exec(`UPDATE pipeline_jobs SET status=?, error=? WHERE run_id=? AND job=?`,
						JobSkipped, "if: "+j.If+" was empty", id, n)
					continue
				}
				status[n] = RunRunning
				inputs, _ := env.resolve(j.With).(map[string]any)
				inflight++
				go func(n string, j Job, inputs map[string]any) {
					out, err := s.runJob(ctx, run, n, j, inputs)
					results <- done{n, out, err}
				}(n, j, inputs)
			}
		}
		if inflight == 0 {
			break
		}
		d := <-results
		inflight--
		if d.err != nil {
			status[d.job] = RunFailure
		} else {
			status[d.job] = RunSuccess
			outputs[d.job] = d.outputs
		}
	}

	final, msg := RunSuccess, ""
	for _, n := range sortedKeys(run.p.Jobs) {
		if status[n] != RunSuccess && status[n] != condSkipped {
			final = RunFailure
			if msg == "" && status[n] == RunFailure {
				msg = "job " + n + " failed"
			}
		}
	}
	if ctx.Err() != nil && parent.Err() == nil {
		final, msg = RunCancelled, "cancelled"
	}
	var runOut map[string]any
	if final == RunSuccess && len(run.p.Outputs) > 0 {
		env := pipeEnv{record: rec, jobs: outputs, run: id, now: s.stamp()}
		runOut = map[string]any{}
		for attr, tmpl := range run.p.Outputs {
			if v := env.resolve(tmpl); v != nil && v != "" {
				runOut[attr] = v
			}
		}
	}
	s.finish(id, final, runOut, msg)
}

func sortedKeys(m map[string]Job) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// capWriter keeps the last max bytes written; a deploy log can be long.
type capWriter struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (w *capWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	if len(w.buf) > w.max {
		w.buf = w.buf[len(w.buf)-w.max:]
	}
	return len(p), nil
}

func (s *Store) runJob(ctx context.Context, run *runRow, name string, j Job, inputs map[string]any) (map[string]any, error) {
	in, _ := json.Marshal(inputs)
	s.conn.Exec(`UPDATE pipeline_jobs SET status=?, inputs=?, started_at=? WHERE run_id=? AND job=?`,
		RunRunning, string(in), s.stamp(), run.id, name)
	timeout := 20 * time.Minute
	if d, err := time.ParseDuration(j.Timeout); err == nil && d > 0 {
		timeout = d
	}
	jctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	logw := &capWriter{max: 64 << 10}
	var out map[string]any
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("runner %s panicked: %v", j.Uses, p)
			}
		}()
		r := runner(j.Uses)
		if r == nil {
			return fmt.Errorf("no runner %q on this gateway (have: %s)", j.Uses, strings.Join(Runners(), ", "))
		}
		out, err = r(jctx, RunnerCall{Workspace: run.workspace, Pipeline: run.p.Slug, Run: run.id, Job: name,
			Record: run.record, Actor: run.createdBy, Store: s, With: inputs, Log: logw,
			By: Actor{Workspace: run.workspace, Kind: "system", ID: "pipeline:" + run.p.Slug, chain: run.chain}})
		if err == nil && jctx.Err() != nil {
			err = jctx.Err()
		}
		return err
	}()
	status, msg := RunSuccess, ""
	if err != nil {
		status, msg = RunFailure, err.Error()
		fmt.Fprintf(logw, "✗ %v\n", err)
	}
	ob, _ := json.Marshal(out)
	s.conn.Exec(`UPDATE pipeline_jobs SET status=?, outputs=?, log=?, error=?, finished_at=? WHERE run_id=? AND job=?`,
		status, string(ob), string(logw.buf), msg, s.stamp(), run.id, name)
	return out, err
}

// finish records a run's end, writes its outputs onto the record and fires
// the success or failure transition. Failures after the run (a transition a
// guard refuses) are recorded on the run, not lost.
func (s *Store) finish(id, status string, outputs map[string]any, msg string) {
	run, err := s.loadRun(id)
	if err != nil {
		log.Printf("bop: finish run %s: %v", id, err)
		return
	}
	sys := Actor{Workspace: run.workspace, Kind: "system", ID: "pipeline:" + run.p.Slug, chain: run.chain}
	var follow []string
	if len(outputs) > 0 {
		if _, err := s.UpdateRecord(sys, run.record, outputs); err != nil {
			follow = append(follow, "writing outputs: "+err.Error())
			status = RunFailure
		}
	}
	then := run.p.OnFailure
	if status == RunSuccess {
		then = run.p.OnSuccess
	}
	if then != nil && status != RunCancelled {
		if _, err := s.Transition(sys, TransitionRequest{Record: run.record, Transition: then.Transition}); err != nil {
			follow = append(follow, "firing "+then.Transition+": "+err.Error())
		}
	}
	if len(follow) > 0 {
		if msg != "" {
			msg += "; "
		}
		msg += strings.Join(follow, "; ")
	}
	ob, _ := json.Marshal(outputs)
	s.conn.Exec(`UPDATE pipeline_runs SET status=?, outputs=?, error=?, finished_at=? WHERE id=?`, status, string(ob), msg, s.stamp(), id)
	kind := map[string]string{RunSuccess: "pipeline.succeeded", RunFailure: "pipeline.failed", RunCancelled: "pipeline.cancelled"}[status]
	s.tx(func(t *sql.Tx) error {
		return s.emit(t, sys, run.record, run.p.Object, kind, map[string]any{"pipeline": run.p.Slug, "run": id, "error": msg, "outputs": outputs})
	})
}

// --- templates ----------------------------------------------------------------

type pipeEnv struct {
	record *Record
	jobs   map[string]map[string]any
	run    string
	now    string
	// event is what started an automation rule; nil in a pipeline.
	event map[string]any
}

var (
	interp = regexp.MustCompile(`\$\{([a-z0-9_.]+)\}`)
	whole  = regexp.MustCompile(`^\$([a-z0-9_.]+)$`)
)

func (e pipeEnv) lookup(path string) any {
	parts := strings.Split(path, ".")
	switch {
	case path == "run":
		return e.run
	case path == "now":
		return e.now[:19] + "Z"
	case path == "today":
		return e.now[:10]
	case parts[0] == "record" && len(parts) == 2:
		switch parts[1] {
		case "id":
			return e.record.ID
		case "object":
			return e.record.Object
		}
		if v, ok := e.record.Data[parts[1]]; ok || parts[1] != "title" {
			return v
		}
		return e.record.Title
	case parts[0] == "jobs" && len(parts) == 3:
		return e.jobs[parts[1]][parts[2]]
	case parts[0] == "event" && len(parts) >= 2:
		var v any = e.event
		for _, p := range parts[1:] {
			m, ok := v.(map[string]any)
			if !ok {
				return nil
			}
			v = m[p]
		}
		return v
	}
	return nil
}

// resolve fills templates: a string that is exactly "$path" becomes the
// value (keeping its type); "${path}" inside a string is interpolated.
func (e pipeEnv) resolve(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, vv := range x {
			out[k] = e.resolve(vv)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, vv := range x {
			out[i] = e.resolve(vv)
		}
		return out
	case string:
		if m := whole.FindStringSubmatch(x); m != nil {
			return e.lookup(m[1])
		}
		return interp.ReplaceAllStringFunc(x, func(m string) string {
			v := e.lookup(m[2 : len(m)-1])
			if v == nil {
				return ""
			}
			return fmt.Sprint(v)
		})
	}
	return v
}
