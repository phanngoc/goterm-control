package bop

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
)

// Automation rules: when something happens to a record, if it matches, do
// these things — Jira Automation's shape, on the BOP change log.
//
// Workflows already act on their own transitions (actions, on_enter) and
// pipelines already run on them. A rule is for everything else: reacting to
// any event of the log (a field changed, a note was added, a pipeline
// failed), on a schedule (every hour, find tickets past their SLA), and
// reaching out of the platform — a message in a project room, a task for an
// agent — through the same runners pipelines use.
//
// A rule is matched inside the transaction that wrote the event, and a run is
// queued there (an outbox, like pipelines: an event is never lost to a crash
// between the write and the rule). The worker executes it later, outside any
// transaction, because an action may call out to a room or a URL.

func init() {
	register("automation", []string{
		// v10 — automation rules.
		`CREATE TABLE rules (
			id         TEXT PRIMARY KEY,
			workspace  TEXT NOT NULL,
			slug       TEXT NOT NULL,
			object_id  TEXT NOT NULL REFERENCES objects(id) ON DELETE CASCADE,
			definition TEXT NOT NULL,
			enabled    INTEGER NOT NULL DEFAULT 1,
			next_at    TEXT NOT NULL DEFAULT '',  -- scheduled rules: when the next sweep is due
			UNIQUE(workspace, slug)
		) STRICT`,
		`CREATE INDEX rules_object ON rules(object_id, enabled)`,
		`CREATE TABLE rule_runs (
			id          TEXT PRIMARY KEY,
			workspace   TEXT NOT NULL,
			rule        TEXT NOT NULL,
			record_id   TEXT NOT NULL,
			event_id    INTEGER NOT NULL DEFAULT 0,
			trigger     TEXT NOT NULL,             -- the event kind, "schedule" or "manual"
			event       TEXT NOT NULL DEFAULT '{}',
			definition  TEXT NOT NULL,             -- snapshot: editing a rule never changes a run
			chain       INTEGER NOT NULL DEFAULT 1,
			status      TEXT NOT NULL,             -- queued | running | success | failure | skipped
			worker      TEXT NOT NULL DEFAULT '',
			log         TEXT NOT NULL DEFAULT '',
			error       TEXT NOT NULL DEFAULT '',
			created_by  TEXT NOT NULL,
			created_at  TEXT NOT NULL,
			started_at  TEXT NOT NULL DEFAULT '',
			finished_at TEXT NOT NULL DEFAULT ''
		) STRICT`,
		`CREATE INDEX rule_runs_status ON rule_runs(status)`,
		`CREATE INDEX rule_runs_rule ON rule_runs(workspace, rule, created_at)`,
		`CREATE INDEX rule_runs_record ON rule_runs(record_id, created_at)`,
		// A pipeline a rule queued carries the rule chain on, so a rule that
		// reacts to that pipeline's end is still inside the loop limit.
		`ALTER TABLE pipeline_runs ADD COLUMN chain INTEGER NOT NULL DEFAULT 0`,
	})
}

// RuleSkipped is a run whose `if` did not hold, or that the loop limit
// stopped. It did nothing.
const RuleSkipped = "skipped"

// maxRuleChain is how many rules deep one change may cascade: a rule's action
// can trigger another rule, whose action can trigger a third — and no more.
const maxRuleChain = 3

// ruleEvents are the change-log kinds a rule may react to.
var ruleEvents = []string{
	"record.created", "record.updated", "record.deleted", "transition",
	"relation.linked", "relation.unlinked",
	"note.added", "note.updated",
	"list.added", "list.updated", "list.removed",
	"pipeline.succeeded", "pipeline.failed",
	"link.added", "task.finished",
}

// When says what starts a rule: one event (narrowed by the fields that apply
// to it), or a schedule. Exactly one of Event and Every is set.
type When struct {
	Event string `json:"event,omitempty"`
	// transition: only this transition key, and/or only into this state.
	Transition string `json:"transition,omitempty"`
	State      string `json:"state,omitempty"`
	// record.updated: only when this attribute changed.
	Attribute string `json:"attribute,omitempty"`
	// list.*: only entries of this list.
	List string `json:"list,omitempty"`
	// pipeline.*: only this pipeline.
	Pipeline string `json:"pipeline,omitempty"`
	// Every is a schedule (a Go duration, 1m or more): each time, the rule
	// runs once for every record its `if` matches.
	Every string `json:"every,omitempty"`
}

// RuleAction is one step of `do`.
//
//	set, clear     attribute (+ value)       change the record
//	transition     transition (+ values)     run a workflow transition
//	create         object, values            create a record
//	pipeline       pipeline                  queue a pipeline for the record
//	uses           uses, with                call a runner: http, post, task…
//
// Values and with are templates: "$record.amount", "${record.title} won",
// "$event.to", "$jobs.<id>.<output>" (an earlier step with an id).
type RuleAction struct {
	Type       string         `json:"type"`
	ID         string         `json:"id,omitempty"`
	Attribute  string         `json:"attribute,omitempty"`
	Value      any            `json:"value,omitempty"`
	Transition string         `json:"transition,omitempty"`
	Object     string         `json:"object,omitempty"`
	Values     map[string]any `json:"values,omitempty"`
	Pipeline   string         `json:"pipeline,omitempty"`
	Uses       string         `json:"uses,omitempty"`
	With       map[string]any `json:"with,omitempty"`
}

// Rule is an automation rule attached to an object.
type Rule struct {
	Slug        string       `json:"slug"`
	Name        string       `json:"name,omitempty"`
	Description string       `json:"description,omitempty"`
	Object      string       `json:"object"`
	Disabled    bool         `json:"disabled,omitempty"`
	When        When         `json:"when"`
	If          *Filter      `json:"if,omitempty"`
	Do          []RuleAction `json:"do"`
}

// infraRunners are reached through pipelines only. A pipeline is triggered
// by a transition, and that transition's guard is the approval before
// anything touches infrastructure; a rule fires on anything, so letting it
// deploy would walk around the gate.
var infraRunners = []string{"deploy", "infra"}

func (r *Rule) validate(s *Store, q querier, a Actor, obj *Object, wfs []Workflow) error {
	if err := checkSlug("rule", r.Slug); err != nil {
		return err
	}
	transitions, states := map[string]bool{}, map[string]bool{}
	for _, w := range wfs {
		for _, t := range w.Transitions {
			transitions[t.Key] = true
		}
		for _, st := range w.States {
			states[st.Key] = true
		}
	}
	w := r.When
	switch {
	case w.Event != "" && w.Every != "":
		return invalid("when: an event or a schedule (every), not both")
	case w.Every != "":
		d, err := time.ParseDuration(w.Every)
		if err != nil || d < time.Minute {
			return invalid("when.every %q: a duration of at least 1m", w.Every)
		}
		if w.Transition != "" || w.State != "" || w.Attribute != "" || w.List != "" || w.Pipeline != "" {
			return invalid("when: a schedule takes no event filters")
		}
	case w.Event == "":
		return invalid("when: needs an event or every")
	case !slices.Contains(ruleEvents, w.Event):
		return invalid("when.event %q: one of %s", w.Event, strings.Join(ruleEvents, ", "))
	}
	if w.Transition != "" && (w.Event != "transition" || !transitions[w.Transition]) {
		return invalid("when.transition %q: needs event transition and a transition of %s", w.Transition, obj.Slug)
	}
	if w.State != "" && (w.Event != "transition" || !states[w.State]) {
		return invalid("when.state %q: needs event transition and a state of %s", w.State, obj.Slug)
	}
	if w.Attribute != "" && (w.Event != "record.updated" || obj.Attr(w.Attribute) == nil) {
		return invalid("when.attribute %q: needs event record.updated and an attribute of %s", w.Attribute, obj.Slug)
	}
	if w.List != "" {
		if !strings.HasPrefix(w.Event, "list.") {
			return invalid("when.list needs a list.* event")
		}
		l, _, err := loadList(q, a.Workspace, w.List)
		if err != nil {
			return err
		}
		if l.Object != obj.Slug {
			return invalid("list %s holds %s, not %s", l.Slug, l.Object, obj.Slug)
		}
	}
	if w.Pipeline != "" {
		if !strings.HasPrefix(w.Event, "pipeline.") {
			return invalid("when.pipeline needs a pipeline.* event")
		}
		if err := pipelineOf(q, a.Workspace, w.Pipeline, obj); err != nil {
			return err
		}
	}
	if r.If != nil {
		if w.Event == "record.deleted" {
			return invalid("if: a deleted record has nothing left to match")
		}
		// Compile it now so a typo fails here, not on every event later.
		c := &compiler{s: s, a: a, alias: "r", obj: obj, wfs: wfs, db: q}
		if _, err := c.cond(r.If); err != nil {
			return fmt.Errorf("if: %w", err)
		}
	}
	if len(r.Do) == 0 {
		return invalid("rule %s does nothing (do is empty)", r.Slug)
	}
	ids := map[string]bool{}
	for i, ac := range r.Do {
		at := fmt.Sprintf("do[%d]", i)
		if ac.ID != "" {
			if err := checkSlug("step id", ac.ID); err != nil {
				return err
			}
			if ids[ac.ID] {
				return invalid("%s: id %q is used twice", at, ac.ID)
			}
			ids[ac.ID] = true
		}
		switch ac.Type {
		case "set", "clear":
			attr := obj.Attr(ac.Attribute)
			if attr == nil {
				return invalid("%s: %s has no attribute %q", at, obj.Slug, ac.Attribute)
			}
			if attr.Config.Workflow != "" {
				return invalid("%s: %s belongs to a workflow; use a transition", at, ac.Attribute)
			}
		case "transition":
			if !transitions[ac.Transition] {
				return invalid("%s: %s has no transition %q", at, obj.Slug, ac.Transition)
			}
		case "create":
			if _, err := loadObject(q, a.Workspace, ac.Object); err != nil {
				return fmt.Errorf("%s: %w", at, err)
			}
		case "pipeline":
			if err := pipelineOf(q, a.Workspace, ac.Pipeline, obj); err != nil {
				return fmt.Errorf("%s: %w", at, err)
			}
		case "uses":
			if !slugRe.MatchString(strings.ReplaceAll(ac.Uses, ".", "_")) {
				return invalid("%s: uses %q", at, ac.Uses)
			}
			if slices.Contains(infraRunners, ac.Uses) {
				return invalid("%s: %s runs through a pipeline, whose transition guard is the approval — use a pipeline step", at, ac.Uses)
			}
		default:
			return invalid("%s: type %q (set, clear, transition, create, pipeline or uses)", at, ac.Type)
		}
	}
	return nil
}

func pipelineOf(q querier, workspace, slug string, obj *Object) error {
	var objectID string
	err := q.QueryRow(`SELECT object_id FROM pipelines WHERE workspace=? AND slug=?`, workspace, slug).Scan(&objectID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: pipeline %q", ErrNotFound, slug)
	}
	if err != nil {
		return err
	}
	if objectID != obj.ID {
		return invalid("pipeline %s is not a pipeline of %s", slug, obj.Slug)
	}
	return nil
}

// --- definitions ----------------------------------------------------------------

// DefineRule creates or replaces a rule.
func (s *Store) DefineRule(a Actor, r Rule) (*Rule, error) {
	if err := a.requireSchema(); err != nil {
		return nil, err
	}
	err := s.tx(func(t *sql.Tx) error {
		obj, err := loadObject(t, a.Workspace, r.Object)
		if err != nil {
			return err
		}
		wfs, err := workflowsOf(t, obj)
		if err != nil {
			return err
		}
		if err := r.validate(s, t, a, obj, wfs); err != nil {
			return err
		}
		next := ""
		if d, err := time.ParseDuration(r.When.Every); err == nil && !r.Disabled {
			next = s.now().Add(d).UTC().Format(time.RFC3339Nano)
		}
		def, _ := json.Marshal(r)
		if _, err := t.Exec(`INSERT INTO rules(id, workspace, slug, object_id, definition, enabled, next_at) VALUES(?,?,?,?,?,?,?)
			ON CONFLICT(workspace, slug) DO UPDATE SET object_id=excluded.object_id, definition=excluded.definition,
				enabled=excluded.enabled, next_at=excluded.next_at`,
			newID("rule"), a.Workspace, r.Slug, obj.ID, string(def), !r.Disabled, next); err != nil {
			return err
		}
		return s.emit(t, a, "", r.Object, "schema.rule", map[string]any{"slug": r.Slug})
	})
	if err != nil {
		return nil, err
	}
	return s.Rule(a, r.Slug)
}

// Rule loads a rule.
func (s *Store) Rule(a Actor, slug string) (*Rule, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	var def string
	err := s.conn.QueryRow(`SELECT definition FROM rules WHERE workspace=? AND slug=?`, a.Workspace, slug).Scan(&def)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: rule %q", ErrNotFound, slug)
	}
	if err != nil {
		return nil, err
	}
	r := &Rule{}
	return r, json.Unmarshal([]byte(def), r)
}

// Rules lists the workspace's rules.
func (s *Store) Rules(a Actor) ([]Rule, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	rows, err := s.conn.Query(`SELECT definition FROM rules WHERE workspace=? ORDER BY slug`, a.Workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rule
	for rows.Next() {
		var def string
		rows.Scan(&def)
		var r Rule
		if err := json.Unmarshal([]byte(def), &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteRule removes a rule; its past runs stay.
func (s *Store) DeleteRule(a Actor, slug string) error {
	if err := a.requireSchema(); err != nil {
		return err
	}
	res, err := s.conn.Exec(`DELETE FROM rules WHERE workspace=? AND slug=?`, a.Workspace, slug)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: rule %q", ErrNotFound, slug)
	}
	return nil
}

// --- matching -------------------------------------------------------------------

// matchRules queues a run of every enabled rule the event starts. Called by
// emit, inside the transaction that wrote the event.
func (s *Store) matchRules(t *sql.Tx, a Actor, eventID int64, recordID, object, kind string, data []byte) error {
	if !slices.Contains(ruleEvents, kind) {
		return nil
	}
	if object == "" {
		// Notes name the record, not its object.
		t.QueryRow(`SELECT o.slug FROM records r JOIN objects o ON o.id=r.object_id WHERE r.id=?`, recordID).Scan(&object)
		if object == "" {
			return nil
		}
	}
	rows, err := t.Query(`SELECT r.slug, r.definition FROM rules r JOIN objects o ON o.id=r.object_id
		WHERE r.workspace=? AND o.workspace=? AND o.slug=? AND r.enabled=1 ORDER BY r.slug`, a.Workspace, a.Workspace, object)
	if err != nil {
		return err
	}
	type hit struct{ slug, def string }
	var hits []hit
	var ev map[string]any
	_ = json.Unmarshal(data, &ev)
	for rows.Next() {
		var h hit
		rows.Scan(&h.slug, &h.def)
		var r Rule
		if json.Unmarshal([]byte(h.def), &r) != nil || !r.When.matches(kind, ev) {
			continue
		}
		hits = append(hits, h)
	}
	rows.Close()
	for _, h := range hits {
		if a.Kind == "system" && a.ID == "rule:"+h.slug {
			// A rule never wakes itself: "when amount changes, set amount"
			// would otherwise run until the chain limit every time.
			continue
		}
		status, msg := RunQueued, ""
		var r Rule
		json.Unmarshal([]byte(h.def), &r)
		if a.chain >= maxRuleChain {
			status, msg = RuleSkipped, fmt.Sprintf("loop limit: already %d rules deep (%s)", a.chain, a)
		} else if r.If != nil && kind != "record.deleted" {
			// `if` is judged here, on the record as this very change left
			// it. Judged later, two quick edits would both be judged on the
			// last one.
			ok, err := s.holds(t, a.Workspace, object, r.If, recordID)
			if err != nil {
				status, msg = RunFailure, "if: "+err.Error()
			} else if !ok {
				status, msg = RuleSkipped, "if: the record did not match"
			}
		}
		evJSON, _ := json.Marshal(eventEnv(kind, a.String(), ev))
		if _, err := t.Exec(`INSERT INTO rule_runs(id, workspace, rule, record_id, event_id, trigger, event, definition, chain, status, error, created_by, created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, newID("rrun"), a.Workspace, h.slug, recordID, eventID, kind, string(evJSON), h.def,
			a.chain+1, status, msg, a.String(), s.stamp()); err != nil {
			return err
		}
	}
	if len(hits) > 0 {
		s.wakeLater()
	}
	return nil
}

func (w When) matches(kind string, ev map[string]any) bool {
	if w.Event != kind {
		return false
	}
	str := func(k string) string { v, _ := ev[k].(string); return v }
	switch {
	case w.Transition != "" && str("transition") != w.Transition:
		return false
	case w.State != "" && (str("to") != w.State || str("from") == w.State):
		return false
	case w.List != "" && str("list") != w.List:
		return false
	case w.Pipeline != "" && str("pipeline") != w.Pipeline:
		return false
	}
	if w.Attribute != "" {
		if _, changed := ev[w.Attribute]; !changed {
			return false
		}
	}
	return true
}

// eventEnv is what $event.… reads: the event's data, plus its kind and who
// caused it. For record.updated the data is the change set, so
// $event.amount.from and $event.amount.to work.
func eventEnv(kind, actor string, data map[string]any) map[string]any {
	out := make(map[string]any, len(data)+2)
	for k, v := range data {
		out[k] = v
	}
	out["kind"], out["actor"] = kind, actor
	return out
}

// holds reports whether record id of object matches f, read through q — the
// triggering transaction, which already sees the change.
func (s *Store) holds(q querier, workspace, object string, f *Filter, id string) (bool, error) {
	obj, err := loadObject(q, workspace, object)
	if err != nil {
		return false, err
	}
	wfs, err := workflowsOf(q, obj)
	if err != nil {
		return false, err
	}
	c := &compiler{s: s, a: Actor{Workspace: workspace, Kind: "system"}, alias: "r", obj: obj, wfs: wfs, db: q}
	cond, err := c.cond(f)
	if err != nil {
		return false, err
	}
	var n int
	err = q.QueryRow(`SELECT COUNT(*) FROM records r WHERE r.id=? AND r.workspace=? AND `+cond,
		append([]any{id, workspace}, c.args...)...).Scan(&n)
	return n > 0, err
}

// TriggerRule queues a rule for one record by hand, whatever its trigger and
// its if —
// to try a rule out. Needs a schema manager, like dispatching a pipeline.
func (s *Store) TriggerRule(a Actor, slug, recordID string) (string, error) {
	if err := a.requireSchema(); err != nil {
		return "", err
	}
	id := newID("rrun")
	err := s.tx(func(t *sql.Tx) error {
		var def, objectID string
		err := t.QueryRow(`SELECT definition, object_id FROM rules WHERE workspace=? AND slug=?`, a.Workspace, slug).Scan(&def, &objectID)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: rule %q", ErrNotFound, slug)
		}
		if err != nil {
			return err
		}
		var n int
		t.QueryRow(`SELECT COUNT(*) FROM records WHERE id=? AND object_id=? AND workspace=?`, recordID, objectID, a.Workspace).Scan(&n)
		if n == 0 {
			return fmt.Errorf("%w: record %s for rule %s", ErrNotFound, recordID, slug)
		}
		evJSON, _ := json.Marshal(eventEnv("manual", a.String(), nil))
		_, err = t.Exec(`INSERT INTO rule_runs(id, workspace, rule, record_id, trigger, event, definition, chain, status, created_by, created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, a.Workspace, slug, recordID, "manual", string(evJSON), def, 1, RunQueued, a.String(), s.stamp())
		return err
	})
	if err != nil {
		return "", err
	}
	s.wakeLater()
	return id, nil
}

// --- schedules ------------------------------------------------------------------

// maxScheduledRecords bounds one sweep of a scheduled rule.
const maxScheduledRecords = 200

// sweepSchedules queues the scheduled rules that are due, one run per record
// their `if` matches, and books each rule's next sweep. Taking a rule is a
// compare-and-set on next_at, so two processes never sweep it twice.
func (s *Store) sweepSchedules() {
	now := s.now().UTC()
	rows, err := s.conn.Query(`SELECT workspace, slug, definition, next_at FROM rules
		WHERE enabled=1 AND next_at!='' AND next_at<=?`, now.Format(time.RFC3339Nano))
	if err != nil {
		return
	}
	type due struct{ ws, slug, def, next string }
	var all []due
	for rows.Next() {
		var d due
		rows.Scan(&d.ws, &d.slug, &d.def, &d.next)
		all = append(all, d)
	}
	rows.Close()
	for _, d := range all {
		var r Rule
		if json.Unmarshal([]byte(d.def), &r) != nil {
			continue
		}
		every, err := time.ParseDuration(r.When.Every)
		if err != nil {
			continue
		}
		res, err := s.conn.Exec(`UPDATE rules SET next_at=? WHERE workspace=? AND slug=? AND next_at=?`,
			now.Add(every).Format(time.RFC3339Nano), d.ws, d.slug, d.next)
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue // another process took it
		}
		sys := Actor{Workspace: d.ws, Kind: "system", ID: "rule:" + d.slug}
		found, err := s.Query(sys, Query{Object: r.Object, Filter: r.If, Limit: maxScheduledRecords})
		if err != nil {
			log.Printf("bop: rule %s: schedule query: %v", d.slug, err)
			continue
		}
		evJSON, _ := json.Marshal(eventEnv("schedule", sys.String(), map[string]any{"every": r.When.Every}))
		s.tx(func(t *sql.Tx) error {
			for _, rec := range found.Records {
				if _, err := t.Exec(`INSERT INTO rule_runs(id, workspace, rule, record_id, trigger, event, definition, chain, status, created_by, created_at)
					VALUES(?,?,?,?,?,?,?,?,?,?,?)`, newID("rrun"), d.ws, d.slug, rec.ID, "schedule", string(evJSON), d.def, 1, RunQueued,
					sys.String(), s.stamp()); err != nil {
					return err
				}
			}
			return nil
		})
	}
}

// --- execution ------------------------------------------------------------------

// claimRule takes the oldest queued rule run.
func (s *Store) claimRule(worker string) (string, error) {
	var id string
	err := s.conn.QueryRow(`UPDATE rule_runs SET status=?, worker=?, started_at=?
		WHERE id=(SELECT id FROM rule_runs WHERE status=? ORDER BY rowid LIMIT 1) AND status=?
		RETURNING id`, RunRunning, worker, s.stamp(), RunQueued, RunQueued).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// recoverRules fails the rule runs this worker left running when it died. A
// rule may have posted half its messages; running it again could repeat them.
func (s *Store) recoverRules(worker string) {
	s.conn.Exec(`UPDATE rule_runs SET status=?, error='interrupted: the gateway stopped', finished_at=?
		WHERE status=? AND worker=?`, RunFailure, s.stamp(), RunRunning, worker)
}

// ruleTimeout bounds each runner a rule calls.
const ruleTimeout = 5 * time.Minute

// executeRule runs one claimed rule run: its steps in order (`if` was judged
// when the run was queued). The first failing step stops the run;
// the steps before it stay done — they may have spoken to the outside world,
// which no rollback can unsay.
func (s *Store) executeRule(ctx context.Context, id string) {
	var ws, slug, recordID, trigger, evJSON, def string
	var chain int
	if err := s.conn.QueryRow(`SELECT workspace, rule, record_id, trigger, event, definition, chain FROM rule_runs WHERE id=?`, id).
		Scan(&ws, &slug, &recordID, &trigger, &evJSON, &def, &chain); err != nil {
		s.finishRule(id, RunFailure, "", err.Error())
		return
	}
	var r Rule
	if err := json.Unmarshal([]byte(def), &r); err != nil {
		s.finishRule(id, RunFailure, "", err.Error())
		return
	}
	var ev map[string]any
	_ = json.Unmarshal([]byte(evJSON), &ev)
	sys := Actor{Workspace: ws, Kind: "system", ID: "rule:" + slug, chain: chain}
	logw := &capWriter{max: 32 << 10}

	rec, err := s.GetRecord(sys, recordID)
	gone := false
	if err != nil {
		if trigger != "record.deleted" {
			s.finishRule(id, RuleSkipped, "", "the record is gone")
			return
		}
		// A deleted record's last values are the event's data.
		data := map[string]any{}
		for k, v := range ev {
			if k != "kind" && k != "actor" {
				data[k] = v
			}
		}
		rec, gone = &Record{ID: recordID, Object: r.Object, Data: data}, true
	}
	env := pipeEnv{record: rec, jobs: map[string]map[string]any{}, run: id, now: s.stamp(), event: ev}
	for i, ac := range r.Do {
		step := ac.ID
		if step == "" {
			step = fmt.Sprint(i + 1)
		}
		if gone && ac.Type != "uses" && ac.Type != "create" {
			fmt.Fprintf(logw, "· %s %s: skipped, the record was deleted\n", step, ac.Type)
			continue
		}
		out, err := s.ruleStep(ctx, sys, &r, id, step, ac, env, logw)
		if err != nil {
			fmt.Fprintf(logw, "✗ %s %s: %v\n", step, ac.Type, err)
			s.finishRule(id, RunFailure, string(logw.buf), fmt.Sprintf("step %s (%s): %v", step, ac.Type, err))
			return
		}
		fmt.Fprintf(logw, "✓ %s %s\n", step, ac.Type)
		if out != nil {
			env.jobs[step] = out
		}
		if !gone && (ac.Type == "set" || ac.Type == "clear" || ac.Type == "transition") {
			// Later steps read what earlier ones wrote.
			if fresh, err := s.GetRecord(sys, recordID); err == nil {
				env.record = fresh
			}
		}
	}
	s.finishRule(id, RunSuccess, string(logw.buf), "")
}

func (s *Store) ruleStep(ctx context.Context, sys Actor, r *Rule, runID, step string, ac RuleAction, env pipeEnv, logw *capWriter) (map[string]any, error) {
	values := func() map[string]any {
		out, _ := env.resolve(ac.Values).(map[string]any)
		return out
	}
	switch ac.Type {
	case "set":
		_, err := s.UpdateRecord(sys, env.record.ID, map[string]any{ac.Attribute: env.resolve(ac.Value)})
		return nil, err
	case "clear":
		_, err := s.UpdateRecord(sys, env.record.ID, map[string]any{ac.Attribute: nil})
		return nil, err
	case "transition":
		_, err := s.Transition(sys, TransitionRequest{Record: env.record.ID, Transition: ac.Transition, Input: values()})
		return nil, err
	case "create":
		rec, err := s.CreateRecord(sys, ac.Object, values())
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(logw, "  created %s %s\n", ac.Object, rec.ID)
		return map[string]any{"id": rec.ID, "title": rec.Title}, nil
	case "pipeline":
		run, err := s.Dispatch(sys, ac.Pipeline, env.record.ID)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(logw, "  queued pipeline %s run %s\n", ac.Pipeline, run)
		return map[string]any{"run": run}, nil
	case "uses":
		run := runner(ac.Uses)
		if run == nil {
			return nil, fmt.Errorf("no runner %q on this gateway (have: %s)", ac.Uses, strings.Join(Runners(), ", "))
		}
		with, _ := env.resolve(ac.With).(map[string]any)
		rctx, cancel := context.WithTimeout(ctx, ruleTimeout)
		defer cancel()
		return run(rctx, RunnerCall{Workspace: sys.Workspace, Pipeline: "rule:" + r.Slug, Run: runID, Job: step,
			Record: env.record.ID, Actor: sys.String(), Store: s, With: with, Log: logw, By: sys})
	}
	return nil, invalid("unknown step type %q", ac.Type)
}

// keepRuleRuns is how many runs of one rule are kept: a rule on
// record.updated runs on every edit, and most of those runs are "if did not
// match".
const keepRuleRuns = 500

func (s *Store) finishRule(id, status, logText, msg string) {
	s.conn.Exec(`UPDATE rule_runs SET status=?, log=?, error=?, finished_at=? WHERE id=?`, status, logText, msg, s.stamp(), id)
	s.conn.Exec(`DELETE FROM rule_runs WHERE rowid IN (
		SELECT rr.rowid FROM rule_runs rr JOIN rule_runs me ON me.id=? AND rr.workspace=me.workspace AND rr.rule=me.rule
		WHERE rr.status NOT IN ('queued','running') ORDER BY rr.rowid DESC LIMIT -1 OFFSET ?)`, id, keepRuleRuns)
}

// --- reading runs ---------------------------------------------------------------

// RuleRun is one execution of a rule.
type RuleRun struct {
	ID         string         `json:"id"`
	Rule       string         `json:"rule"`
	Record     string         `json:"record"`
	Trigger    string         `json:"trigger"`
	Event      map[string]any `json:"event,omitempty"`
	Status     string         `json:"status"`
	Log        string         `json:"log,omitempty"`
	Error      string         `json:"error,omitempty"`
	CreatedBy  string         `json:"created_by"`
	CreatedAt  string         `json:"created_at"`
	FinishedAt string         `json:"finished_at,omitempty"`
}

// RuleRuns lists runs, newest first: of one rule, of one record, or of the
// whole workspace. A record's runs are open to whoever can see the record;
// anything wider is for schema managers, who wrote the rules.
func (s *Store) RuleRuns(a Actor, rule, recordID string, limit int) ([]RuleRun, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if recordID != "" && !a.ManagesSchema() {
		if err := canRecord(s.conn, a, recordID, "read"); err != nil {
			return nil, err
		}
	} else if err := a.requireSchema(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	q := `SELECT id, rule, record_id, trigger, event, status, log, error, created_by, created_at, finished_at FROM rule_runs WHERE workspace=?`
	args := []any{a.Workspace}
	if rule != "" {
		q += ` AND rule=?`
		args = append(args, rule)
	}
	if recordID != "" {
		q += ` AND record_id=?`
		args = append(args, recordID)
	}
	q += ` ORDER BY created_at DESC, rowid DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.conn.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RuleRun
	for rows.Next() {
		var r RuleRun
		var ev string
		if err := rows.Scan(&r.ID, &r.Rule, &r.Record, &r.Trigger, &ev, &r.Status, &r.Log, &r.Error, &r.CreatedBy, &r.CreatedAt, &r.FinishedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(ev), &r.Event)
		out = append(out, r)
	}
	return out, rows.Err()
}
