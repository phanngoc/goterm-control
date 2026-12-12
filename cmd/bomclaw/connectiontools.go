package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/ngocp/goterm-control/internal/connectgw"
	"github.com/ngocp/goterm-control/internal/connectors"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/mcpserver"
	"github.com/ngocp/goterm-control/internal/secrets"
	"github.com/ngocp/goterm-control/internal/vault"
)

// The connection tools every agent turn has (coord v37,
// docs/connections.md), the operator's and a customer's alike: list the
// workspace's connections by name, bind one to a project, ask an admin for
// one that does not exist, test one, learn how to call it. None takes or
// shows a value: a workspace admin enters values on the Connections page,
// and calls go through the connector gateway.

// localConnectGateway is the gateway over this machine's vault, for a
// process with no config (`bomclaw mcp connectors`, the CLI). Managed
// storage is not served from here.
func localConnectGateway(db *coord.DB) (*connectgw.Gateway, error) {
	v, err := vault.Beside(db.Path())
	if err != nil {
		return nil, err
	}
	store := secrets.New(secrets.PathBeside(db.Path()))
	operator := func(env string) string {
		if s := store.Lookup(env); s != "" {
			return s
		}
		return os.Getenv(env)
	}
	return connectgw.New(db, v, operator, ""), nil
}

// connectionsLink is the Connections page.
func connectionsLink(dashURL string) string {
	return strings.TrimRight(dashURL, "/") + "/app/admin/workspace#connections"
}

func connectionTools(db *coord.DB, gw *connectgw.Gateway, sc coord.Scope, dashURL string) []mcpserver.Tool {
	refArg := map[string]any{"type": "string", "description": "A connection's name (stripe-live) or a connector id (stripe: the project's bound connection). connections_list shows both."}
	obj := func(props map[string]any, required ...string) map[string]any {
		s := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			s["required"] = required
		}
		return s
	}
	link := connectionsLink(dashURL)
	agent := sc.Agent
	if agent == "" {
		agent = "agent"
	}
	project := func(raw json.RawMessage) (*coord.Channel, error) {
		return projectIn(db, &sc, raw)
	}
	return []mcpserver.Tool{
		{
			Name: "connections_list",
			Description: "The workspace's connections by name (stripe-live, resend-main…), which connector each is, whether this project may use it and in which environment it is bound; " +
				"BomClaw's own services (email, search, read, storage); and connectors nobody connected yet. Never shows a value.",
			Schema: obj(map[string]any{"project": projectArg}),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				return listConnections(db, sc, raw, link)
			},
		},
		{
			Name:        "connection_guide",
			Description: "How to call a connection through the gateway — from this turn (curl with $BOMCLAW_TURN_TOKEN) and from the project's app server code ($BOMCLAW_APP_KEY) — and which values are public. Read it before writing code that calls the service.",
			Schema:      obj(map[string]any{"ref": refArg}, "ref"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var a struct {
					Ref string `json:"ref"`
				}
				_ = json.Unmarshal(raw, &a)
				return connectionGuide(db, sc, strings.ToLower(strings.TrimSpace(a.Ref))), nil
			},
		},
		{
			Name: "connection_bind",
			Description: "Bind a connection to a project for an environment (all | preview | prod): its app and its Preview then call /<connector>/ and get that connection. " +
				"Any connection shared with the project can be bound, for any env. A PROD publish still needs its approval. Pass connection \"\" with connector to unbind.",
			Schema: obj(map[string]any{
				"connection": map[string]any{"type": "string", "description": "The connection's name, e.g. stripe-test"},
				"connector":  map[string]any{"type": "string", "description": "Only to unbind: the connector id"},
				"env":        map[string]any{"type": "string", "enum": []string{"all", "preview", "prod"}, "description": "default all"},
				"project":    projectArg,
			}),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var a struct {
					Connection string `json:"connection"`
					Connector  string `json:"connector"`
					Env        string `json:"env"`
				}
				_ = json.Unmarshal(raw, &a)
				if a.Env == "" {
					a.Env = coord.EnvAll
				}
				p, err := project(raw)
				if err != nil {
					return "", err
				}
				if strings.TrimSpace(a.Connection) == "" {
					if a.Connector == "" {
						return "", errors.New("connection (to bind) or connector (to unbind) is required")
					}
					if err := db.UnbindConnection(p.ID, a.Env, a.Connector); err != nil {
						return "", err
					}
					_ = db.LogConnectionEvent(coord.ConnectionEvent{WorkspaceID: sc.Workspace, Connector: a.Connector, Action: "unbind", Actor: agent, ActorKind: "agent", Project: p.ID, Detail: a.Env})
					return fmt.Sprintf("Đã bỏ gắn %s (%s) khỏi %s.", a.Connector, a.Env, p.ID), nil
				}
				c, err := db.ConnectionByName(sc.Workspace, strings.TrimSpace(a.Connection))
				if err != nil {
					return "", fmt.Errorf("không có kết nối tên %q trong workspace — connections_list để xem tên, connection_request để xin", a.Connection)
				}
				if _, err := db.BindConnection(p.ID, a.Env, c.ID, agent, "agent"); err != nil {
					return "", err
				}
				if p.Workspace != "" {
					_, _ = connectors.SetEnabled(p.Workspace, c.Connector, true)
				}
				_ = db.LogConnectionEvent(coord.ConnectionEvent{WorkspaceID: sc.Workspace, ConnectionID: c.ID, Connector: c.Connector, Action: "bind", Actor: agent, ActorKind: "agent", Project: p.ID, Detail: a.Env})
				return fmt.Sprintf("%s gắn cho %s (%s). Code gọi %s qua gateway: connection_guide %s.", c.Name, p.ID, a.Env, c.Connector, c.Connector), nil
			},
		},
		{
			Name: "connection_request",
			Description: "Ask the workspace's admins for a connection that does not exist yet (or is not shared with this project). It lands in the request inbox on the Connections page; " +
				"tell the person where. Never ask for a key in chat.",
			Schema: obj(map[string]any{
				"connector": map[string]any{"type": "string", "description": "Connector id, e.g. stripe, resend, openai"},
				"why":       map[string]any{"type": "string", "description": "One line: what the project needs it for"},
				"project":   projectArg,
			}, "connector"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var a struct {
					Connector string `json:"connector"`
					Why       string `json:"why"`
				}
				_ = json.Unmarshal(raw, &a)
				cn, ok := connectors.ByID(strings.TrimSpace(a.Connector))
				if !ok {
					return "", fmt.Errorf("no connector %q", a.Connector)
				}
				chID := ""
				if p, err := project(raw); err == nil {
					chID = p.ID
				}
				by := agent
				if sc.Requester != "" {
					by = sc.Requester + " via " + agent
				}
				r, err := db.RequestConnection(coord.ConnectionRequest{WorkspaceID: sc.Workspace, ChannelID: chID, Connector: cn.ID, Why: strings.TrimSpace(a.Why), RequestedBy: by})
				if err != nil {
					return "", err
				}
				_ = db.LogConnectionEvent(coord.ConnectionEvent{WorkspaceID: sc.Workspace, Connector: cn.ID, Action: "request", Actor: agent, ActorKind: "agent", Project: chID, Detail: a.Why})
				who := "Admin workspace"
				if connectgw.Personal(cn.ID) {
					who = "Chính người cần dùng (tài khoản cá nhân)"
				}
				return fmt.Sprintf("Đã gửi yêu cầu #%d: %s cho %s. %s tạo kết nối tại %s — đừng dán khóa vào chat. Khi có, connection_bind rồi connection_test.",
					r.ID, cn.Title, nonEmpty(chID, "workspace"), who, link), nil
			},
		},
		{
			Name:        "connection_test",
			Description: "Check a connection from the gateway: which account it reaches, live or test, whether the key works. Changes nothing but its last-checked time.",
			Schema:      obj(map[string]any{"ref": refArg, "project": projectArg}, "ref"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var a struct {
					Ref string `json:"ref"`
				}
				_ = json.Unmarshal(raw, &a)
				ref := strings.ToLower(strings.TrimSpace(a.Ref))
				if _, ok := managedBlurb[ref]; ok {
					return ref + ": BomClaw cung cấp, luôn bật (trừ credit).", nil
				}
				s := sc
				if p, err := project(raw); err == nil {
					s.Channel = p.ID
				}
				conn, err := db.ResolveConnection(s, ref)
				if err != nil {
					return "", fmt.Errorf("%s: không có kết nối dùng được cho dự án này — connection_request %s", ref, ref)
				}
				if gw == nil {
					return "", errors.New("the connector gateway is not available here")
				}
				hint, err := gw.Verify(ctx, conn)
				if err != nil {
					return "", fmt.Errorf("%s (%s): FAIL — %v", conn.Name, conn.Connector, err)
				}
				return fmt.Sprintf("%s (%s): OK — %s", conn.Name, conn.Connector, hint), nil
			},
		},
	}
}

func nonEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func listConnections(db *coord.DB, sc coord.Scope, raw json.RawMessage, link string) (string, error) {
	s := sc
	if p, err := projectIn(db, &sc, raw); err == nil {
		s.Channel = p.ID
	}
	var b strings.Builder
	b.WriteString("BomClaw (sẵn, trừ credit):\n")
	for _, id := range connectgw.Managed() {
		fmt.Fprintf(&b, "  %-10s %s\n", id, managedBlurb[id])
	}
	conns, err := db.WorkspaceConnections(sc.Workspace)
	if err != nil {
		return "", err
	}
	bound := map[string][]string{}
	if s.Channel != "" {
		bs, _ := db.ProjectBindings(s.Channel)
		for _, bd := range bs {
			bound[bd.ConnectionID] = append(bound[bd.ConnectionID], bd.Env)
		}
	}
	connected := map[string]bool{}
	b.WriteString("\nKết nối của workspace (tên · connector · loại · tài khoản):\n")
	n := 0
	for _, c := range conns {
		if c.Kind == coord.ConnManaged {
			continue
		}
		connected[c.Connector] = true
		usable := c.Status == "active" && coord.ConnAllowed(c, s)
		state := "dùng được"
		switch {
		case c.Status != "active":
			state = "đã tắt"
		case !usable && c.Kind == coord.ConnPersonal:
			state = "tài khoản cá nhân của người khác"
		case !usable:
			state = "chưa chia sẻ cho dự án này"
		}
		extra := ""
		if c.IsDefault {
			extra += " · mặc định"
		}
		if envs := bound[c.ID]; len(envs) > 0 {
			extra += " · gắn: " + strings.Join(envs, ",")
		}
		if c.Delivery == coord.DeliveryEnv {
			extra += " · env"
		}
		fmt.Fprintf(&b, "  %-22s %-14s %-9s %s · %s%s\n", c.Name, c.Connector, c.Kind, nonEmpty(c.AccountHint, "—"), state, extra)
		n++
	}
	if n == 0 {
		b.WriteString("  (chưa có)\n")
	}
	var free []string
	for _, c := range connectors.All() {
		if !c.Hidden && connectgw.Callable(c.ID) && !connected[c.ID] && !isManaged(c.ID) {
			free = append(free, c.ID)
		}
	}
	sort.Strings(free)
	fmt.Fprintf(&b, "\nChưa ai kết nối: %s\nCần cái chưa có: connection_request (admin tạo tại %s).", strings.Join(free, " "), link)
	return b.String(), nil
}

// connectionGuide is how to call ref (a name or a connector) through the
// gateway, from a turn and from the app.
func connectionGuide(db *coord.DB, sc coord.Scope, ref string) string {
	if _, ok := managedBlurb[ref]; ok {
		return gatewayGuide(ref)
	}
	connector, path := ref, ref
	if c, err := db.ConnectionByName(sc.Workspace, ref); err == nil && c.Name != c.Connector {
		connector, path = c.Connector, "c/"+c.Name
	}
	cn, ok := connectors.ByID(connector)
	if !ok {
		return fmt.Sprintf("Không có connector hay kết nối tên %q (connections_list).", ref)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s (%s)\n%s\n\n", cn.Title, cn.ID, cn.Purpose)
	b.WriteString(connectors.Rules)
	turn := `curl -H "Authorization: Bearer $BOMCLAW_TURN_TOKEN" "$BOMCLAW_CONNECT_URL/` + path + `/<đường dẫn API>"`
	app := "fetch(`${env.BOMCLAW_GATEWAY_URL}/" + path + "/<đường dẫn API>`, {headers:{Authorization:`Bearer ${env.BOMCLAW_APP_KEY}`}})"
	fmt.Fprintf(&b, "\n\nGọi %s: đường dẫn sau /%s/ là đường dẫn API gốc của nhà cung cấp; gateway tự gắn khóa.\n", cn.Title, path)
	fmt.Fprintf(&b, "Từ lượt này: %s\nTừ app (code server, Worker, route API): %s\n", turn, app)
	if path == ref {
		fmt.Fprintf(&b, "/%s/ là kết nối gắn cho dự án ở môi trường đang chạy (preview khi Preview, prod sau publish); /c/<tên>/ chọn đích danh một kết nối.\n", ref)
	}
	var pub []string
	for _, f := range cn.Envs() {
		if f.Public {
			pub = append(pub, f.Env+" (cũng VITE_"+f.Env+", NEXT_PUBLIC_"+f.Env+")")
		}
	}
	if len(pub) > 0 {
		fmt.Fprintf(&b, "Giá trị công khai có trong build và env của app: %s.\n", strings.Join(pub, ", "))
	}
	if cn.Guide != "" {
		b.WriteString("\nAPI của nhà cung cấp (tham khảo — thay phần gắn khóa bằng gateway như trên):\n")
		b.WriteString(cn.Guide)
		b.WriteString("\n")
	}
	return b.String()
}
