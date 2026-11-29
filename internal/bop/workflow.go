package bop

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// State Machine Engine.
//
// A workflow owns one status attribute of an object. The attribute's options
// are the workflow's states, and the attribute can only change through a
// transition: guards decide whether it may run, its input fields and actions
// change the record, and the state's on_enter actions follow — all in one
// transaction, so a failed guard or action leaves nothing half done.

func init() {
	migrations = append(migrations, []string{
		// v3 — State Machine Engine.
		`CREATE TABLE workflows (
			id         TEXT PRIMARY KEY,
			workspace  TEXT NOT NULL,
			slug       TEXT NOT NULL,
			object_id  TEXT NOT NULL REFERENCES objects(id) ON DELETE CASCADE,
			attribute  TEXT NOT NULL,
			definition TEXT NOT NULL,
			UNIQUE(workspace, slug),
			UNIQUE(object_id, attribute)
		) STRICT`,
	})
}

// State categories, as in Jira: every board and report can tell "not
// started" from "moving" from "finished" without knowing each app's states.
const (
	CategoryTodo       = "todo"
	CategoryInProgress = "in_progress"
	CategoryDone       = "done"
)

// State is one node of a workflow.
type State struct {
	Key      string   `json:"key"`
	Name     string   `json:"name,omitempty"`
	Category string   `json:"category"`
	Color    string   `json:"color,omitempty"`
	OnEnter  []Action `json:"on_enter,omitempty"`
}

// Guards decide whether a transition may run.
type Guards struct {
	// Roles that may run it (owner, admin, member). Empty: anyone.
	Roles []string `json:"roles,omitempty"`
	// Actors kinds that may run it (user, agent). Empty: anyone.
	Actors []string `json:"actors,omitempty"`
	// Required attributes must hold a value once input is applied.
	Required []string `json:"required,omitempty"`
}

// Action is a post-function: set or clear an attribute, or create a record.
//
// Values may be tokens: $now, $today, $actor (the actor's id), $record (the
// record's id) and $input.<field> (what the transition was given).
type Action struct {
	Type      string         `json:"type"` // set | clear | create
	Attribute string         `json:"attribute,omitempty"`
	Value     any            `json:"value,omitempty"`
	Object    string         `json:"object,omitempty"` // create
	Values    map[string]any `json:"values,omitempty"` // create
}

// Transition is one edge.
type Transition struct {
	Key  string `json:"key"`
	Name string `json:"name,omitempty"`
	// From lists the states it leaves; empty means any state (a global
	// transition).
	From    []string `json:"from,omitempty"`
	To      string   `json:"to"`
	Fields  []string `json:"fields,omitempty"`
	Guards  Guards   `json:"guards,omitempty"`
	Actions []Action `json:"actions,omitempty"`
}

// Workflow is the definition stored for one object's status attribute.
type Workflow struct {
	Slug        string       `json:"slug"`
	Object      string       `json:"object"`
	Attribute   string       `json:"attribute"`
	Initial     string       `json:"initial"`
	States      []State      `json:"states"`
	Transitions []Transition `json:"transitions"`
}

func (w *Workflow) state(key string) *State {
	for i := range w.States {
		if w.States[i].Key == key {
			return &w.States[i]
		}
	}
	return nil
}

func (w *Workflow) transition(key string) *Transition {
	for i := range w.Transitions {
		if w.Transitions[i].Key == key {
			return &w.Transitions[i]
		}
	}
	return nil
}

func (w *Workflow) validate(obj *Object) error {
	if err := checkSlug("workflow", w.Slug); err != nil {
		return err
	}
	if len(w.States) == 0 {
		return invalid("workflow %s has no states", w.Slug)
	}
	seen := map[string]bool{}
	for i := range w.States {
		st := &w.States[i]
		if st.Key == "" || seen[st.Key] {
			return invalid("workflow %s: state keys must be non-empty and distinct", w.Slug)
		}
		seen[st.Key] = true
		if st.Category == "" {
			st.Category = CategoryTodo
		}
		switch st.Category {
		case CategoryTodo, CategoryInProgress, CategoryDone:
		default:
			return invalid("state %s: category must be todo, in_progress or done", st.Key)
		}
		if err := checkActions(obj, st.OnEnter, nil); err != nil {
			return invalid("state %s: %v", st.Key, err)
		}
	}
	if w.Initial == "" {
		w.Initial = w.States[0].Key
	}
	if !seen[w.Initial] {
		return invalid("workflow %s: initial state %q is not a state", w.Slug, w.Initial)
	}
	tseen := map[string]bool{}
	for _, tr := range w.Transitions {
		if tr.Key == "" || tseen[tr.Key] {
			return invalid("workflow %s: transition keys must be non-empty and distinct", w.Slug)
		}
		tseen[tr.Key] = true
		if !seen[tr.To] {
			return invalid("transition %s: to %q is not a state", tr.Key, tr.To)
		}
		for _, f := range tr.From {
			if !seen[f] {
				return invalid("transition %s: from %q is not a state", tr.Key, f)
			}
		}
		for _, f := range append(slices.Clone(tr.Fields), tr.Guards.Required...) {
			if at := obj.Attr(f); at == nil || f == w.Attribute {
				return invalid("transition %s: %q is not a field it can take", tr.Key, f)
			}
		}
		if err := checkActions(obj, tr.Actions, tr.Fields); err != nil {
			return invalid("transition %s: %v", tr.Key, err)
		}
	}
	return nil
}

func checkActions(obj *Object, actions []Action, fields []string) error {
	for _, ac := range actions {
		switch ac.Type {
		case "set", "clear":
			if at := obj.Attr(ac.Attribute); at == nil || at.Config.Workflow != "" {
				return fmt.Errorf("action %s: %q is not an attribute it may change", ac.Type, ac.Attribute)
			}
		case "create":
			if ac.Object == "" {
				return fmt.Errorf("create action needs an object")
			}
		default:
			return fmt.Errorf("unknown action type %q", ac.Type)
		}
		if s, ok := ac.Value.(string); ok && strings.HasPrefix(s, "$input.") && !slices.Contains(fields, strings.TrimPrefix(s, "$input.")) {
			return fmt.Errorf("%s reads a field the transition does not take", s)
		}
	}
	return nil
}

// DefineWorkflow creates or replaces the workflow on obj.attribute. The
// attribute becomes (or is created as) a status whose options are the states.
func (s *Store) DefineWorkflow(a Actor, w Workflow) (*Workflow, error) {
	if err := a.requireSchema(); err != nil {
		return nil, err
	}
	if w.Attribute == "" {
		w.Attribute = "status"
	}
	err := s.tx(func(t *sql.Tx) error {
		obj, err := loadObject(t, a.Workspace, w.Object)
		if err != nil {
			return err
		}
		at := obj.Attr(w.Attribute)
		if at != nil && at.Type != TypeStatus {
			return invalid("%s.%s is a %s, not a status", w.Object, w.Attribute, at.Type)
		}
		if at != nil && at.Config.Workflow != "" && at.Config.Workflow != w.Slug {
			return fmt.Errorf("%w: %s.%s already belongs to workflow %s", ErrConflict, w.Object, w.Attribute, at.Config.Workflow)
		}
		// Validate against the object as it will be: the status attribute
		// is not a field transitions may set directly.
		if err := w.validate(obj); err != nil {
			return err
		}
		opts := make([]Option, len(w.States))
		keys := make([]any, len(w.States))
		for i, st := range w.States {
			opts[i] = Option{Value: st.Key, Label: st.Name, Color: st.Color}
			keys[i] = st.Key
		}
		// A record sitting in a state the new definition drops would be stranded.
		var stranded int
		b, _ := json.Marshal(keys)
		t.QueryRow(`SELECT COUNT(*) FROM records WHERE object_id=? AND json_extract(data, '$.'||?) IS NOT NULL
			AND json_extract(data, '$.'||?) NOT IN (SELECT value FROM json_each(?))`,
			obj.ID, w.Attribute, w.Attribute, string(b)).Scan(&stranded)
		if stranded > 0 {
			return fmt.Errorf("%w: %d %s are in states this workflow no longer has", ErrConflict, stranded, obj.Plural)
		}
		cfg := AttrConfig{Options: opts, Workflow: w.Slug}
		// A status the workflow creates is named like one a person would.
		name := strings.ToUpper(w.Attribute[:1]) + strings.ReplaceAll(w.Attribute[1:], "_", " ")
		pos := 0
		if at != nil {
			name, pos = at.Name, at.Position
		}
		if pos == 0 {
			t.QueryRow(`SELECT COALESCE(MAX(position),0)+1 FROM attributes WHERE object_id=?`, obj.ID).Scan(&pos)
		}
		cb, _ := json.Marshal(cfg)
		if at == nil {
			_, err = t.Exec(`INSERT INTO attributes(id, object_id, slug, name, type, config, position) VALUES(?,?,?,?,?,?,?)`,
				newID("att"), obj.ID, w.Attribute, name, TypeStatus, string(cb), pos)
		} else {
			_, err = t.Exec(`UPDATE attributes SET config=? WHERE id=?`, string(cb), at.ID)
		}
		if err != nil {
			return err
		}
		def, _ := json.Marshal(w)
		if _, err := t.Exec(`INSERT INTO workflows(id, workspace, slug, object_id, attribute, definition) VALUES(?,?,?,?,?,?)
			ON CONFLICT(workspace, slug) DO UPDATE SET definition=excluded.definition`,
			newID("wf"), a.Workspace, w.Slug, obj.ID, w.Attribute, string(def)); err != nil {
			return err
		}
		// Records created before the workflow start in its initial state.
		if _, err := t.Exec(`UPDATE records SET data=json_set(data, '$.'||?, ?)
			WHERE object_id=? AND json_extract(data, '$.'||?) IS NULL`, w.Attribute, w.Initial, obj.ID, w.Attribute); err != nil {
			return err
		}
		return s.emit(t, a, "", w.Object, "schema.workflow", map[string]any{"slug": w.Slug})
	})
	if err != nil {
		return nil, err
	}
	return s.Workflow(a, w.Slug)
}

// DeleteWorkflow removes a workflow. Its status attribute stays, with its
// states as plain options, and becomes freely editable again.
func (s *Store) DeleteWorkflow(a Actor, slug string) error {
	if err := a.requireSchema(); err != nil {
		return err
	}
	return s.tx(func(t *sql.Tx) error {
		var objectID, attr string
		err := t.QueryRow(`SELECT object_id, attribute FROM workflows WHERE workspace=? AND slug=?`, a.Workspace, slug).Scan(&objectID, &attr)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: workflow %q", ErrNotFound, slug)
		}
		if err != nil {
			return err
		}
		if _, err := t.Exec(`DELETE FROM workflows WHERE workspace=? AND slug=?`, a.Workspace, slug); err != nil {
			return err
		}
		if _, err := t.Exec(`UPDATE attributes SET config=json_remove(config, '$.workflow') WHERE object_id=? AND slug=?`, objectID, attr); err != nil {
			return err
		}
		return s.emit(t, a, "", "", "schema.workflow_deleted", map[string]any{"slug": slug})
	})
}

// Workflow loads one workflow by slug.
func (s *Store) Workflow(a Actor, slug string) (*Workflow, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	var def string
	err := s.conn.QueryRow(`SELECT definition FROM workflows WHERE workspace=? AND slug=?`, a.Workspace, slug).Scan(&def)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: workflow %q", ErrNotFound, slug)
	}
	if err != nil {
		return nil, err
	}
	w := &Workflow{}
	return w, json.Unmarshal([]byte(def), w)
}

// Workflows lists the workspace's workflows.
func (s *Store) Workflows(a Actor) ([]Workflow, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	rows, err := s.conn.Query(`SELECT definition FROM workflows WHERE workspace=? ORDER BY slug`, a.Workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Workflow
	for rows.Next() {
		var def string
		rows.Scan(&def)
		var w Workflow
		if err := json.Unmarshal([]byte(def), &w); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// workflowsOf loads the workflows owning attributes of obj.
func workflowsOf(q querier, obj *Object) ([]Workflow, error) {
	rows, err := q.Query(`SELECT definition FROM workflows WHERE object_id=?`, obj.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Workflow
	for rows.Next() {
		var def string
		rows.Scan(&def)
		var w Workflow
		if err := json.Unmarshal([]byte(def), &w); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// initialState puts a new record in each owning workflow's initial state.
// Naming another state on create is refused: entering it needs a transition.
func (s *Store) initialState(t *sql.Tx, a Actor, obj *Object, data, values map[string]any, opt *writeOpts) error {
	wfs, err := workflowsOf(t, obj)
	if err != nil {
		return err
	}
	for _, w := range wfs {
		if v, ok := values[w.Attribute]; ok && v != nil && v != w.Initial {
			return fmt.Errorf("%w: a new %s starts in %q; reach %v with a transition", ErrForbidden, obj.Singular, w.Initial, v)
		}
		delete(values, w.Attribute)
		data[w.Attribute] = w.Initial
	}
	return nil
}

func (w *Workflow) allowed(a Actor, tr *Transition, current string) bool {
	if len(tr.From) > 0 && !slices.Contains(tr.From, current) {
		return false
	}
	if tr.To == current && len(tr.From) == 0 {
		return false // a global transition never loops onto itself
	}
	if a.Kind == "system" {
		return true
	}
	if len(tr.Guards.Roles) > 0 && !slices.Contains(tr.Guards.Roles, a.Role) {
		return false
	}
	if len(tr.Guards.Actors) > 0 && !slices.Contains(tr.Guards.Actors, a.Kind) {
		return false
	}
	return true
}

// recordWorkflow finds the workflow of a record, by slug or, when the object
// has only one, implicitly.
func recordWorkflow(q querier, obj *Object, slug string) (*Workflow, error) {
	wfs, err := workflowsOf(q, obj)
	if err != nil {
		return nil, err
	}
	for i := range wfs {
		if slug == "" && len(wfs) == 1 || wfs[i].Slug == slug {
			return &wfs[i], nil
		}
	}
	if slug == "" && len(wfs) > 1 {
		return nil, invalid("%s has %d workflows; name one", obj.Slug, len(wfs))
	}
	return nil, fmt.Errorf("%w: %s has no workflow %q", ErrNotFound, obj.Slug, slug)
}

// Available is a transition an actor may run from the record's current state.
type Available struct {
	Workflow string   `json:"workflow"`
	Key      string   `json:"key"`
	Name     string   `json:"name,omitempty"`
	From     string   `json:"from"`
	To       string   `json:"to"`
	Fields   []string `json:"fields,omitempty"`
	Missing  []string `json:"missing,omitempty"` // required attributes still empty
}

// AvailableTransitions lists what the actor can do next with a record.
func (s *Store) AvailableTransitions(a Actor, recordID string) ([]Available, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	r, err := s.GetRecord(a, recordID)
	if err != nil {
		return nil, err
	}
	if canRecord(s.conn, a, recordID, "write") != nil {
		return []Available{}, nil // can see it, may not move it
	}
	obj, err := loadObject(s.conn, a.Workspace, r.Object)
	if err != nil {
		return nil, err
	}
	wfs, err := workflowsOf(s.conn, obj)
	if err != nil {
		return nil, err
	}
	var out []Available
	for _, w := range wfs {
		cur, _ := r.Data[w.Attribute].(string)
		for i := range w.Transitions {
			tr := &w.Transitions[i]
			if !w.allowed(a, tr, cur) {
				continue
			}
			av := Available{Workflow: w.Slug, Key: tr.Key, Name: tr.Name, From: cur, To: tr.To, Fields: tr.Fields}
			for _, req := range tr.Guards.Required {
				if empty(r.Data[req]) && !slices.Contains(tr.Fields, req) {
					av.Missing = append(av.Missing, req)
				}
			}
			out = append(out, av)
		}
	}
	return out, nil
}

// TransitionRequest names a transition to run on a record.
type TransitionRequest struct {
	Record     string         `json:"record"`
	Workflow   string         `json:"workflow,omitempty"` // needed only when the object has several
	Transition string         `json:"transition"`
	Input      map[string]any `json:"input,omitempty"`
}

// Transition runs one transition: guards, input, actions, the state change,
// the target state's on_enter actions and the domain hook, atomically.
func (s *Store) Transition(a Actor, req TransitionRequest) (*Record, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	err := s.tx(func(t *sql.Tx) error {
		obj, old, err := s.loadForWrite(t, a, req.Record)
		if err != nil {
			return err
		}
		w, err := recordWorkflow(t, obj, req.Workflow)
		if err != nil {
			return err
		}
		tr := w.transition(req.Transition)
		if tr == nil {
			return fmt.Errorf("%w: workflow %s has no transition %q", ErrNotFound, w.Slug, req.Transition)
		}
		cur, _ := old[w.Attribute].(string)
		if len(tr.From) > 0 && !slices.Contains(tr.From, cur) {
			return fmt.Errorf("%w: %s cannot run from %q (only from %s)", ErrConflict, tr.Key, cur, strings.Join(tr.From, ", "))
		}
		if !w.allowed(a, tr, cur) {
			return fmt.Errorf("%w: %s may not run %s", ErrForbidden, a, tr.Key)
		}
		patch := map[string]any{}
		for k, v := range req.Input {
			if !slices.Contains(tr.Fields, k) {
				return invalid("transition %s does not take %q", tr.Key, k)
			}
			patch[k] = v
		}
		env := tokens{a: a, record: req.Record, input: req.Input, now: s.stamp()}
		var creates []Action
		run := func(actions []Action) {
			for _, ac := range actions {
				switch ac.Type {
				case "set":
					patch[ac.Attribute] = env.resolve(ac.Value)
				case "clear":
					patch[ac.Attribute] = nil
				case "create":
					creates = append(creates, ac)
				}
			}
		}
		run(tr.Actions)
		if st := w.state(tr.To); st != nil && tr.To != cur {
			run(st.OnEnter)
		}
		for _, req := range tr.Guards.Required {
			v, set := patch[req]
			if (!set && empty(old[req])) || (set && empty(v)) {
				return invalid("%s needs %s before %s", obj.Singular, req, tr.Key)
			}
		}
		if h := s.hooks[obj.Slug]; h != nil && h.Transition != nil {
			if err := h.Transition(a, old, cur, tr.To); err != nil {
				return fmt.Errorf("%w: %v", ErrInvalid, err)
			}
		}
		patch[w.Attribute] = tr.To
		if err := s.updateRecord(t, a, req.Record, patch, writeOpts{workflow: w.Slug}); err != nil {
			return err
		}
		for _, ac := range creates {
			vals := map[string]any{}
			for k, v := range ac.Values {
				vals[k] = env.resolve(v)
			}
			if _, err := s.createRecord(t, a, ac.Object, vals, writeOpts{}); err != nil {
				return fmt.Errorf("transition %s, create %s: %w", tr.Key, ac.Object, err)
			}
		}
		if err := s.emit(t, a, req.Record, obj.Slug, "transition", map[string]any{
			"workflow": w.Slug, "transition": tr.Key, "from": cur, "to": tr.To,
		}); err != nil {
			return err
		}
		return s.fire(t, a, obj, req.Record, "transition:"+tr.Key, func(on Trigger) bool {
			return on.Transition == tr.Key || (on.State != "" && on.State == tr.To && tr.To != cur)
		})
	})
	if err != nil {
		return nil, err
	}
	return s.GetRecord(a, req.Record)
}

type tokens struct {
	a      Actor
	record string
	input  map[string]any
	now    string
}

func (e tokens) resolve(v any) any {
	s, ok := v.(string)
	if !ok || !strings.HasPrefix(s, "$") {
		return v
	}
	switch {
	case s == "$now":
		return e.now[:19] + "Z"
	case s == "$today":
		return e.now[:10]
	case s == "$actor":
		return e.a.ID
	case s == "$record":
		return e.record
	case strings.HasPrefix(s, "$input."):
		return e.input[strings.TrimPrefix(s, "$input.")]
	}
	return v
}
