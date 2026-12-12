package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/connectgw"
	"github.com/ngocp/goterm-control/internal/connectors"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/secrets"
)

// A customer workspace's connections on the wire (coord/connections.go,
// internal/connectgw): the Connections section of the workspace page.
//
// Only a workspace owner or admin makes or removes the workspace's
// connections (decided 2026-12-05); anyone makes their own personal ones.
// No method here ever returns a stored value: a key goes in through
// connections.create and stays in the vault.

func errNoConnect() error { return errors.New("the connector gateway is not running on this BomClaw") }

// ConnectionView is a connection as the page shows it.
type ConnectionView struct {
	coord.Connection
	Title string `json:"title"`
	Mine  bool   `json:"mine"`
}

// ConnectorChoice is one connector the workspace can connect.
type ConnectorChoice struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Short    string `json:"short"`
	Category string `json:"category"`
	Personal bool   `json:"personal"`
	Auth     string `json:"auth"`
	Icon     string `json:"icon,omitempty"`  // simpleicons.org slug
	Color    string `json:"color,omitempty"` // brand color, hex without #
	Fields   []struct {
		Env, Label, Placeholder, Help string
		Secret, Required, Public      bool
	} `json:"fields"`
}

func handleConnectionsList(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	ws, id, err := currentWorkspace(ctx, "")
	if err != nil {
		return nil, err
	}
	conns, err := deps.Coord.WorkspaceConnections(ws)
	if err != nil {
		return nil, err
	}
	me := ""
	if id != nil {
		me = id.AccountID
	}
	views := []ConnectionView{}
	for _, c := range conns {
		// Someone else's personal account is theirs: listed, not usable.
		title := c.Connector
		if cn, ok := connectors.ByID(c.Connector); ok {
			title = cn.Title
		}
		views = append(views, ConnectionView{Connection: c, Title: title, Mine: c.Owner == me})
	}
	var choices []ConnectorChoice
	for _, cn := range connectors.All() {
		// The workspace's own Google OAuth client is a connection too, for
		// its admins, though nothing calls it through the gateway.
		ownClient := cn.ID == connectgw.GoogleOAuthConnector && (id == nil || id.CanManageWorkspace())
		if !ownClient && (cn.Hidden || !connectgw.Callable(cn.ID)) {
			continue
		}
		ch := ConnectorChoice{ID: cn.ID, Title: cn.Title, Short: cn.Short, Category: cn.Category, Personal: connectgw.Personal(cn.ID), Auth: cn.Auth, Icon: cn.Icon, Color: cn.Color}
		for _, f := range cn.Envs() {
			if f.Managed {
				continue
			}
			ch.Fields = append(ch.Fields, struct {
				Env, Label, Placeholder, Help string
				Secret, Required, Public      bool
			}{f.Env, f.Label, f.Placeholder, f.Help, f.Secret, f.Required, f.Public})
		}
		choices = append(choices, ch)
	}
	sort.Slice(choices, func(i, j int) bool { return choices[i].Title < choices[j].Title })
	out := map[string]any{"workspace_id": ws, "connections": views, "connectors": choices,
		"managed": connectgw.Managed(), "can_manage": id == nil || id.CanManageWorkspace()}
	// Projects and their bindings, and what agents asked for (v37).
	type projectView struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	projects := []projectView{}
	if chs, err := deps.Coord.ListWorkspaceChannels(ws, ""); err == nil {
		for _, c := range chs {
			if c.Kind != "dm" && c.ArchivedAt.IsZero() {
				projects = append(projects, projectView{ID: c.ID, Name: c.Name})
			}
		}
	}
	out["projects"] = projects
	out["bindings"], _ = deps.Coord.WorkspaceBindings(ws)
	out["requests"], _ = deps.Coord.ConnectionRequests(ws, "open")
	// Google sign-in: whose client, and the redirect URI a workspace's own
	// client must list.
	if deps.Connect != nil {
		cid, _, conn := deps.Connect.GoogleClient(ws)
		origin := connectors.Origin(secrets.PathBeside(deps.Coord.Path()))
		if origin == "" {
			origin = "https://bot.bomclaw.org"
		}
		out["google_oauth"] = map[string]any{"ready": cid != "", "own": conn != "", "redirect_uri": strings.TrimRight(origin, "/") + connectors.CallbackPath}
	}
	if deps.Connect != nil {
		domains, _ := deps.Coord.EmailDomains(ws)
		plan, _ := deps.Coord.WorkspacePlan(ws)
		sent, _ := deps.Coord.ConnectorCallsToday(ws, "email")
		out["email"] = map[string]any{"domains": domains, "sent_today": sent, "per_day": plan.EmailPerDay, "shared_domain": deps.Connect.SenderDomain}
		out["storage"] = map[string]any{"used_bytes": deps.Connect.StorageUsed(ws), "limit_gb": plan.StorageGB}
	}
	return json.Marshal(out)
}

type connCreateParams struct {
	Connector string            `json:"connector"`
	Personal  bool              `json:"personal"`
	Values    map[string]string `json:"values"`
	Label     string            `json:"label"`
	Share     string            `json:"share"`
	Name      string            `json:"name"`     // "" → suggested: <connector>-<mode>
	Delivery  string            `json:"delivery"` // proxy (default) | env (admin)
	Project   string            `json:"project"`  // bind it to this project at once (all envs)
}

func handleConnectionCreate(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	if deps.Connect == nil {
		return nil, errNoConnect()
	}
	var p connCreateParams
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	ws, id, err := currentWorkspace(ctx, "")
	if err != nil {
		return nil, err
	}
	cn, ok := connectors.ByID(p.Connector)
	if !ok || (!connectgw.Callable(cn.ID) && cn.ID != connectgw.GoogleOAuthConnector) {
		return nil, fmt.Errorf("connector %q cannot be connected here", p.Connector)
	}
	kind := coord.ConnWorkspace
	if p.Personal || connectgw.Personal(cn.ID) {
		kind = coord.ConnPersonal
	} else if err := requireManager(id); err != nil {
		return nil, fmt.Errorf("%w (kết nối của workspace do owner/admin tạo; tài khoản cá nhân thì tự bạn tạo được)", err)
	}
	vals := map[string]string{}
	for _, f := range cn.Envs() {
		v := strings.TrimSpace(p.Values[f.Env])
		if v == "" && f.Required && !f.Managed {
			return nil, fmt.Errorf("%s is required", f.Label)
		}
		if v != "" {
			vals[f.Env] = v
		}
	}
	owner := ""
	if id != nil {
		owner = id.AccountID
	}
	share := p.Share
	if cn.ID == connectgw.GoogleOAuthConnector {
		// Only the gateway reads it, to sign people in; no project uses it.
		share = coord.SharePrivate
	}
	if share == "" {
		share = coord.SharePrivate
		if kind == coord.ConnWorkspace {
			share = coord.ShareWorkspace
		}
	}
	name := strings.ToLower(strings.TrimSpace(p.Name))
	if name != "" {
		if err := checkName(name); err != nil {
			return nil, err
		}
	}
	if p.Delivery == coord.DeliveryEnv {
		if kind != coord.ConnWorkspace {
			return nil, fmt.Errorf("only a workspace connection can be delivered as env")
		}
		if err := requireManager(id); err != nil {
			return nil, err
		}
	}
	c, err := deps.Coord.CreateConnection(coord.Connection{WorkspaceID: ws, Connector: cn.ID, Kind: kind, Owner: owner,
		Share: share, Label: strings.TrimSpace(p.Label), CreatedBy: owner, Name: name, Delivery: p.Delivery, AccountHint: modeSeed(vals)})
	if err != nil {
		return nil, err
	}
	if err := deps.Connect.Vault.Put(c.ID, vals); err != nil {
		_ = deps.Coord.DeleteConnection(c.ID)
		return nil, err
	}
	logConnEvent(deps, ws, c, "create", actorOf(id), "", c.Name)
	deps.Coord.CloseRequestsFor(ws, c.Connector, c.ID)
	hint, verr := deps.Connect.Verify(ctx, c)
	// The provider knows the mode better than the key's prefix: a
	// suggested name follows what verify said.
	if verr == nil && name == "" {
		if want := deps.Coord.SuggestConnectionName(ws, c.Connector, hint); !strings.HasPrefix(c.Name, strings.TrimRight(want, "0123456789-")) {
			if deps.Coord.RenameConnection(c.ID, want) == nil {
				c.Name = want
			}
		}
	}
	res := map[string]any{"ok": true, "id": c.ID, "name": c.Name, "account_hint": hint}
	if verr != nil {
		res["verify_error"] = verr.Error()
	}
	if p.Project != "" && kind != coord.ConnPersonal {
		if ch, err := deps.Coord.ScopeChannel(coord.Scope{Workspace: ws}, p.Project); err == nil {
			if _, err := deps.Coord.BindConnection(ch.ID, coord.EnvAll, c.ID, actorOf(id), "person"); err != nil {
				res["bind_error"] = err.Error()
			} else {
				if ch.Workspace != "" {
					_, _ = connectors.SetEnabled(ch.Workspace, c.Connector, true)
				}
				logConnEvent(deps, ws, c, "bind", actorOf(id), ch.ID, coord.EnvAll)
			}
		}
	}
	return json.Marshal(res)
}

// connForCaller loads a connection of the caller's workspace that the caller
// may change: an admin any workspace one, anyone their own personal one.
func connForCaller(ctx context.Context, deps Deps, connID string) (*coord.Connection, *auth.Identity, error) {
	ws, id, err := currentWorkspace(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	c, err := deps.Coord.GetConnection(connID)
	if err != nil || c.WorkspaceID != ws {
		return nil, id, coord.ErrNotFound
	}
	if c.Kind == coord.ConnManaged {
		return nil, id, fmt.Errorf("%w: BomClaw's own connectors are part of the plan", ErrForbidden)
	}
	mine := id != nil && c.Owner == id.AccountID
	if c.Kind == coord.ConnPersonal && !mine && (id != nil && !id.PlatformAdmin) {
		return nil, id, fmt.Errorf("%w: a personal connection is changed by its owner only", ErrForbidden)
	}
	if c.Kind == coord.ConnWorkspace && !mine {
		if err := requireManager(id); err != nil {
			return nil, id, err
		}
	}
	return c, id, nil
}

func handleConnectionShare(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		ID    string   `json:"id"`
		Share string   `json:"share"`
		With  []string `json:"with"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	c, cid, err := connForCaller(ctx, deps, p.ID)
	if err != nil {
		return nil, err
	}
	if err := deps.Coord.SetConnectionShare(c.ID, p.Share, p.With); err != nil {
		return nil, err
	}
	logConnEvent(deps, c.WorkspaceID, c, "share", actorOf(cid), "", p.Share+" "+strings.Join(p.With, ","))
	return json.Marshal(map[string]any{"ok": true})
}

func handleConnectionVerify(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	if deps.Connect == nil {
		return nil, errNoConnect()
	}
	var p struct {
		ID string `json:"id"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	c, _, err := connForCaller(ctx, deps, p.ID)
	if err != nil {
		return nil, err
	}
	hint, err := deps.Connect.Verify(ctx, c)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true, "account_hint": hint})
}

func handleConnectionDelete(ctx context.Context, deps Deps, params json.RawMessage) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	var p struct {
		ID string `json:"id"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	c, cid, err := connForCaller(ctx, deps, p.ID)
	if err != nil {
		return nil, err
	}
	if deps.Connect != nil {
		if err := deps.Connect.Vault.Delete(c.ID); err != nil {
			return nil, err
		}
		deps.Connect.Forget(c.ID)
	}
	if err := deps.Coord.DeleteConnection(c.ID); err != nil {
		return nil, err
	}
	logConnEvent(deps, c.WorkspaceID, c, "delete", actorOf(cid), "", c.Name)
	return json.Marshal(map[string]any{"ok": true})
}

func handleEmailDomain(ctx context.Context, deps Deps, params json.RawMessage, op string) (json.RawMessage, error) {
	if deps.Coord == nil {
		return nil, errNoCoord()
	}
	if deps.Connect == nil {
		return nil, errNoConnect()
	}
	var p struct {
		Domain string `json:"domain"`
	}
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	ws, id, err := currentWorkspace(ctx, "")
	if err != nil {
		return nil, err
	}
	if err := requireManager(id); err != nil {
		return nil, err
	}
	var d *coord.EmailDomain
	switch op {
	case "add":
		d, err = deps.Connect.AddEmailDomain(ctx, ws, p.Domain)
	case "check":
		d, err = deps.Connect.CheckEmailDomain(ctx, ws, p.Domain)
	case "delete":
		err = deps.Coord.DeleteEmailDomain(ws, p.Domain)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true, "domain": d})
}
