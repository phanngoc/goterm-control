package gateway

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/bop"
	"github.com/ngocp/goterm-control/internal/coord"
)

// bop.* — the Business Object Platform over the dashboard's RPC.
//
// Answered by the dashboard process (it holds the store and runs the
// pipelines), and open to workspace members: authorization is the store's
// job — every call carries an Actor built from the caller's identity, and the
// store scopes it to their workspace and checks their role for schema
// changes. Repeating those rules here would let the two drift.

// bopMethods lists every bop.* method. init adds them to memberMethods and
// DetachedMethods, the two lists a member-facing dashboard method must be in.
var bopMethods = []string{
	"bop.schema",
	"bop.objects.define", "bop.attributes.define", "bop.attributes.delete",
	"bop.workflows.define", "bop.workflows.delete", "bop.lists.define", "bop.pipelines.define", "bop.pipelines.delete",
	"bop.records.query", "bop.records.aggregate", "bop.records.get", "bop.records.context",
	"bop.records.create", "bop.records.update", "bop.records.delete", "bop.records.events", "bop.records.backlinks",
	"bop.transitions.available", "bop.transitions.run",
	"bop.notes.list", "bop.notes.get", "bop.notes.create", "bop.notes.update", "bop.notes.delete", "bop.notes.history",
	"bop.lists.entries", "bop.lists.add", "bop.lists.update_entry", "bop.lists.remove_entry",
	"bop.views.list", "bop.views.save", "bop.views.run", "bop.views.render", "bop.views.delete",
	"bop.search",
	"bop.runs.list", "bop.runs.get", "bop.runs.dispatch", "bop.runs.cancel",
	"bop.apps.templates", "bop.apps.installed", "bop.apps.install",
	"bop.access.get", "bop.access.set",
	"bop.rules.list", "bop.rules.define", "bop.rules.delete", "bop.rules.runs", "bop.rules.trigger",
	"bop.links.list", "bop.links.add", "bop.links.remove", "bop.links.records",
	"bop.records.post", "bop.records.task",
	"bop.records.import", "bop.hooks.list", "bop.hooks.define", "bop.hooks.delete",
}

func init() {
	for _, m := range bopMethods {
		memberMethods[m] = true
		DetachedMethods[m] = true
	}
}

// bopActor is the caller as the platform sees them. With auth off (the
// local operator) it is the owner in the default workspace.
func bopActor(ctx context.Context) (bop.Actor, error) {
	me := auth.IdentityFrom(ctx)
	if me == nil {
		return bop.Actor{Workspace: coord.DefaultWorkspaceID, Kind: "user", ID: coord.OwnerUserID, Role: coord.RoleOwner}, nil
	}
	if me.WorkspaceID == "" {
		return bop.Actor{}, fmt.Errorf("%w: you are not in any workspace", ErrForbidden)
	}
	role := me.Role
	if me.PlatformAdmin {
		role = coord.RoleOwner
	}
	return bop.Actor{Workspace: me.WorkspaceID, Kind: "user", ID: me.AccountID, Role: role}, nil
}

type bopParams struct {
	Object     string                `json:"object"`
	Slug       string                `json:"slug"`
	ID         string                `json:"id"`
	Record     string                `json:"record"`
	List       string                `json:"list"`
	Entry      string                `json:"entry"`
	Parent     string                `json:"parent"`
	Values     map[string]any        `json:"values"`
	Query      bop.Query             `json:"query"`
	GroupBy    string                `json:"group_by"`
	Metrics    []bop.Metric          `json:"metrics"`
	Transition bop.TransitionRequest `json:"transition"`
	Note       bop.NoteInput         `json:"note"`
	View       bop.View              `json:"view"`
	Spec       json.RawMessage       `json:"spec"`
	App        json.RawMessage       `json:"app"`
	Grants     []bop.Grant           `json:"grants"`
	Ref        string                `json:"ref"`
	Rule       string                `json:"rule"`
	With       json.RawMessage       `json:"with"`
	Q          string                `json:"q"`
	Kind       string                `json:"kind"`
	Limit      int                   `json:"limit"`
	Offset     int                   `json:"offset"`
	Rows       []map[string]string   `json:"rows"`
	Import     bop.ImportOptions     `json:"import"`
}

func handleBOP(ctx context.Context, deps Deps, method string, params json.RawMessage) (json.RawMessage, error) {
	if deps.BOP == nil {
		return nil, fmt.Errorf("the business platform is served by the dashboard process")
	}
	a, err := bopActor(ctx)
	if err != nil {
		return nil, err
	}
	var p bopParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("invalid params: %w", err)
		}
	}
	out, handled, err := bopCoordCall(deps, a, method, p)
	if !handled {
		out, err = bopCall(deps.BOP, a, method, p)
	}
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]any{"ok": true}
	}
	return json.Marshal(out)
}

func spec[T any](raw json.RawMessage) (T, error) {
	var v T
	if len(raw) == 0 {
		return v, fmt.Errorf("spec is required")
	}
	err := json.Unmarshal(raw, &v)
	return v, err
}

func bopCall(s *bop.Store, a bop.Actor, method string, p bopParams) (any, error) {
	switch method {
	case "bop.schema":
		return s.Schema(a)
	case "bop.objects.define":
		o, err := spec[bop.ObjectSpec](p.Spec)
		if err != nil {
			return nil, err
		}
		return s.DefineObject(a, o)
	case "bop.attributes.define":
		at, err := spec[bop.Attribute](p.Spec)
		if err != nil {
			return nil, err
		}
		return s.DefineAttribute(a, p.Object, at)
	case "bop.attributes.delete":
		return nil, s.DeleteAttribute(a, p.Object, p.Slug)
	case "bop.workflows.define":
		w, err := spec[bop.Workflow](p.Spec)
		if err != nil {
			return nil, err
		}
		return s.DefineWorkflow(a, w)
	case "bop.workflows.delete":
		return nil, s.DeleteWorkflow(a, p.Slug)
	case "bop.lists.define":
		l, err := spec[bop.List](p.Spec)
		if err != nil {
			return nil, err
		}
		return s.DefineList(a, l)
	case "bop.pipelines.define":
		pl, err := spec[bop.Pipeline](p.Spec)
		if err != nil {
			return nil, err
		}
		return s.DefinePipeline(a, pl)
	case "bop.pipelines.delete":
		return nil, s.DeletePipeline(a, p.Slug)

	case "bop.records.query":
		return s.Query(a, p.Query)
	case "bop.records.aggregate":
		return s.Aggregate(a, p.Query, p.GroupBy, p.Metrics)
	case "bop.records.get":
		return s.GetRecord(a, p.ID)
	case "bop.records.context":
		return s.Context(a, p.ID)
	case "bop.records.create":
		return s.CreateRecord(a, p.Object, p.Values)
	case "bop.records.update":
		return s.UpdateRecord(a, p.ID, p.Values)
	case "bop.records.delete":
		return nil, s.DeleteRecord(a, p.ID)
	case "bop.records.events":
		return s.Events(a, p.ID, p.Limit)
	case "bop.records.backlinks":
		return s.Backlinks(a, p.ID)

	case "bop.transitions.available":
		return s.AvailableTransitions(a, p.ID)
	case "bop.transitions.run":
		return s.Transition(a, p.Transition)

	case "bop.notes.list":
		return s.Notes(a, p.Record, p.Parent)
	case "bop.notes.get":
		return s.Note(a, p.ID)
	case "bop.notes.create":
		return s.CreateNote(a, p.Note)
	case "bop.notes.update":
		return s.UpdateNote(a, p.ID, p.Note)
	case "bop.notes.delete":
		return nil, s.DeleteNote(a, p.ID)
	case "bop.notes.history":
		return s.NoteHistory(a, p.ID)

	case "bop.lists.entries":
		return s.Entries(a, p.List, p.Limit, p.Offset)
	case "bop.lists.add":
		return s.AddToList(a, p.List, p.Record, p.Values)
	case "bop.lists.update_entry":
		return s.UpdateEntry(a, p.Entry, p.Values)
	case "bop.lists.remove_entry":
		return nil, s.RemoveEntry(a, p.Entry)

	case "bop.views.list":
		return s.Views(a)
	case "bop.views.save":
		return s.SaveView(a, p.View)
	case "bop.views.run":
		return s.RunView(a, p.Slug, p.Limit, p.Offset)
	case "bop.views.render":
		return s.Render(a, p.View, p.Limit, p.Offset)
	case "bop.views.delete":
		return nil, s.DeleteView(a, p.Slug)

	case "bop.search":
		return s.Search(a, p.Q, p.Kind, p.Limit)

	case "bop.runs.list":
		return s.Runs(a, p.Record, p.Limit)
	case "bop.runs.get":
		return s.Run(a, p.ID)
	case "bop.runs.dispatch":
		id, err := s.Dispatch(a, p.Slug, p.Record)
		return map[string]string{"run": id}, err
	case "bop.runs.cancel":
		return nil, s.CancelRun(a, p.ID)

	case "bop.access.get":
		if p.Kind == "note" {
			return s.NoteAccess(a, p.ID)
		}
		return s.RecordAccess(a, p.ID)
	case "bop.access.set":
		if p.Kind == "note" {
			return s.SetNoteAccess(a, p.ID, p.Grants)
		}
		return s.SetRecordAccess(a, p.ID, p.Grants)

	case "bop.records.import":
		return s.ImportRecords(a, p.Object, p.Rows, p.Import)
	case "bop.hooks.list":
		return s.Hooks(a)
	case "bop.hooks.define":
		h, err := spec[bop.HookSpec](p.Spec)
		if err != nil {
			return nil, err
		}
		return s.DefineHook(a, h)
	case "bop.hooks.delete":
		return nil, s.DeleteHook(a, p.Slug)
	case "bop.rules.list":
		return s.Rules(a)
	case "bop.rules.define":
		r, err := spec[bop.Rule](p.Spec)
		if err != nil {
			return nil, err
		}
		return s.DefineRule(a, r)
	case "bop.rules.delete":
		return nil, s.DeleteRule(a, p.Slug)
	case "bop.rules.runs":
		return s.RuleRuns(a, p.Rule, p.Record, p.Limit)
	case "bop.rules.trigger":
		id, err := s.TriggerRule(a, p.Slug, p.Record)
		return map[string]string{"run": id}, err

	case "bop.apps.templates":
		return bop.Templates()
	case "bop.apps.installed":
		return s.InstalledApps(a)
	case "bop.apps.install":
		var app *bop.App
		var err error
		switch {
		case p.Slug != "":
			app, err = bop.Template(p.Slug)
		case len(p.App) > 0:
			app, err = bop.ParseApp(p.App)
		default:
			err = fmt.Errorf("give slug (a bundled app) or app (a bundle)")
		}
		if err != nil {
			return nil, err
		}
		return s.InstallApp(a, *app)
	}
	return nil, fmt.Errorf("unknown method: %s", method)
}
