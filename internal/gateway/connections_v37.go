package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/connectors"
	"github.com/ngocp/goterm-control/internal/coord"
)

// Connections, unified (coord v37, docs/connections.md): names, project
// bindings, rotation, the request inbox and the event log, for every
// workspace — the operator's w_default included. A workspace's admins
// manage its connections; values go in and never come back out.

func actorOf(id *auth.Identity) string {
	if id == nil {
		return "operator"
	}
	return id.AccountID
}

func logConnEvent(deps Deps, ws string, c *coord.Connection, action, actor, project, detail string) {
	e := coord.ConnectionEvent{WorkspaceID: ws, Action: action, Actor: actor, Project: project, Detail: detail}
	if c != nil {
		e.ConnectionID, e.Connector = c.ID, c.Connector
	}
	if err := deps.Coord.LogConnectionEvent(e); err != nil {
		log.Printf("connections: event %s: %v", action, err)
	}
}

// modeSeed guesses a key's mode from its prefix, for the suggested name
// before the provider has been asked.
func modeSeed(vals map[string]string) string {
	for k, v := range vals {
		lv := strings.ToLower(v)
		switch {
		case strings.HasPrefix(lv, "sk_test") || strings.HasPrefix(lv, "pk_test") || strings.HasPrefix(lv, "rk_test") || strings.HasPrefix(lv, "test_"):
			return "test"
		case strings.HasPrefix(lv, "sk_live") || strings.HasPrefix(lv, "pk_live") || strings.HasPrefix(lv, "rk_live") || strings.HasPrefix(lv, "live_"):
			return "live"
		case strings.HasSuffix(k, "_ENV") && (lv == "live" || lv == "sandbox" || lv == "test"):
			return lv
		}
	}
	return ""
}

// checkName refuses a name that is a connector's id: /connect/<id>/ must
// keep meaning "the project's binding".
func checkName(name string) error {
	if _, ok := connectors.ByID(name); ok {
		return fmt.Errorf("%q là tên một connector — đặt tên khác (vd %s-live)", name, name)
	}
	if !coord.ValidConnectionName(name) {
		return fmt.Errorf("tên %q không hợp lệ: chữ thường, số, dấu gạch; tối đa 40 ký tự", name)
	}
	return nil
}

func handleConnectionRotate(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	if deps.Connect == nil {
		return nil, errNoConnect()
	}
	var p struct {
		ID     string            `json:"id"`
		Values map[string]string `json:"values"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	c, id, err := connForCaller(ctx, deps, p.ID)
	if err != nil {
		return nil, err
	}
	cn, ok := connectors.ByID(c.Connector)
	if !ok {
		return nil, fmt.Errorf("connector %q is gone", c.Connector)
	}
	old, _ := deps.Connect.Vault.Get(c.ID)
	vals := map[string]string{}
	for _, f := range cn.Envs() {
		v := strings.TrimSpace(p.Values[f.Env])
		if v == "" {
			v = old[f.Env] // a field left empty keeps its value
		}
		if v == "" && f.Required && !f.Managed {
			return nil, fmt.Errorf("%s is required", f.Label)
		}
		if v != "" {
			vals[f.Env] = v
		}
	}
	if err := deps.Connect.Vault.Put(c.ID, vals); err != nil {
		return nil, err
	}
	deps.Connect.Forget(c.ID)
	_ = deps.Coord.MarkConnectionRotated(c.ID)
	logConnEvent(deps, c.WorkspaceID, c, "rotate", actorOf(id), "", "")
	hint, verr := deps.Connect.Verify(ctx, c)
	res := map[string]any{"ok": true, "account_hint": hint}
	if verr != nil {
		res["verify_error"] = verr.Error()
	}
	return json.Marshal(res)
}

func handleConnectionUpdate(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		ID       string  `json:"id"`
		Name     *string `json:"name"`
		Label    *string `json:"label"`
		Default  bool    `json:"default"`
		Delivery string  `json:"delivery"`
		Status   string  `json:"status"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	c, id, err := connForCaller(ctx, deps, p.ID)
	if err != nil {
		return nil, err
	}
	actor := actorOf(id)
	if p.Name != nil {
		n := strings.ToLower(strings.TrimSpace(*p.Name))
		if err := checkName(n); err != nil {
			return nil, err
		}
		if err := deps.Coord.RenameConnection(c.ID, n); err != nil {
			return nil, err
		}
		logConnEvent(deps, c.WorkspaceID, c, "rename", actor, "", c.Name+" → "+n)
	}
	if p.Label != nil {
		if err := deps.Coord.SetConnectionLabel(c.ID, strings.TrimSpace(*p.Label)); err != nil {
			return nil, err
		}
	}
	if p.Default {
		if err := deps.Coord.SetConnectionDefault(c.ID); err != nil {
			return nil, err
		}
		logConnEvent(deps, c.WorkspaceID, c, "default", actor, "", "")
	}
	if p.Delivery != "" && p.Delivery != c.Delivery {
		// Raw values into a published app: only a workspace admin decides.
		if err := requireManager(id); err != nil {
			return nil, err
		}
		if err := deps.Coord.SetConnectionDelivery(c.ID, p.Delivery); err != nil {
			return nil, err
		}
		logConnEvent(deps, c.WorkspaceID, c, "delivery", actor, "", p.Delivery)
	}
	if p.Status != "" && p.Status != c.Status {
		st := map[string]string{"active": "active", "disabled": "suspended", "suspended": "suspended"}[p.Status]
		if st == "" {
			return nil, fmt.Errorf("status %q: active or disabled", p.Status)
		}
		if err := deps.Coord.SetConnectionStatus(c.ID, st); err != nil {
			return nil, err
		}
		logConnEvent(deps, c.WorkspaceID, c, map[string]string{"active": "enable", "suspended": "disable"}[st], actor, "", "")
	}
	return json.Marshal(map[string]any{"ok": true})
}

// projectForCaller is a project of the caller's workspace.
func projectForCaller(ctx context.Context, deps Deps, ref string) (*coord.Channel, string, *auth.Identity, error) {
	ws, id, err := currentWorkspace(ctx, "")
	if err != nil {
		return nil, "", nil, err
	}
	ch, err := deps.Coord.ScopeChannel(coord.Scope{Workspace: ws}, ref)
	if err != nil {
		return nil, ws, id, err
	}
	return ch, ws, id, nil
}

func handleConnectionBind(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		Project    string `json:"project"`
		Env        string `json:"env"`
		Connection string `json:"connection"` // id or name; "" with connector unbinds
		Connector  string `json:"connector"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	if p.Env == "" {
		p.Env = coord.EnvAll
	}
	ch, ws, id, err := projectForCaller(ctx, deps, p.Project)
	if err != nil {
		return nil, err
	}
	if err := requireManager(id); err != nil {
		return nil, err
	}
	if p.Connection == "" {
		if p.Connector == "" {
			return nil, fmt.Errorf("connection (to bind) or connector (to unbind) is required")
		}
		if err := deps.Coord.UnbindConnection(ch.ID, p.Env, p.Connector); err != nil {
			return nil, err
		}
		logConnEvent(deps, ws, &coord.Connection{Connector: p.Connector}, "unbind", actorOf(id), ch.ID, p.Env)
		return json.Marshal(map[string]any{"ok": true})
	}
	c, err := deps.Coord.GetConnection(p.Connection)
	if err != nil || c.WorkspaceID != ws {
		if c, err = deps.Coord.ConnectionByName(ws, p.Connection); err != nil {
			return nil, fmt.Errorf("no connection %q in this workspace", p.Connection)
		}
	}
	b, err := deps.Coord.BindConnection(ch.ID, p.Env, c.ID, actorOf(id), "person")
	if err != nil {
		return nil, err
	}
	if ch.Workspace != "" {
		_, _ = connectors.SetEnabled(ch.Workspace, c.Connector, true)
	}
	logConnEvent(deps, ws, c, "bind", actorOf(id), ch.ID, p.Env)
	return json.Marshal(map[string]any{"ok": true, "binding": b})
}

func handleConnectionRequests(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		Status string `json:"status"`
		Close  int64  `json:"close"`
		As     string `json:"as"` // done | declined
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	ws, id, err := currentWorkspace(ctx, "")
	if err != nil {
		return nil, err
	}
	if p.Close > 0 {
		if err := requireManager(id); err != nil {
			return nil, err
		}
		if err := deps.Coord.CloseConnectionRequest(ws, p.Close, p.As, ""); err != nil {
			return nil, err
		}
		logConnEvent(deps, ws, nil, "request_"+p.As, actorOf(id), "", fmt.Sprint(p.Close))
	}
	reqs, err := deps.Coord.ConnectionRequests(ws, p.Status)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"requests": reqs})
}

func handleConnectionEvents(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		Limit int `json:"limit"`
	}
	_ = decodeParams(params, &p)
	ws, _, err := currentWorkspace(ctx, "")
	if err != nil {
		return nil, err
	}
	ev, err := deps.Coord.ConnectionEvents(ws, p.Limit)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"events": ev})
}
