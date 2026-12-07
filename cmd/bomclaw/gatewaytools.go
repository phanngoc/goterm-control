package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/ngocp/goterm-control/internal/bop"
	"github.com/ngocp/goterm-control/internal/connectgw"
	"github.com/ngocp/goterm-control/internal/connectors"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/egress"
	"github.com/ngocp/goterm-control/internal/gateway"
	"github.com/ngocp/goterm-control/internal/mcpserver"
)

// The tools and connectors a customer's sandboxed turn reaches through its
// egress proxy (docs/connectors.md). Both are served here, by the gateway,
// outside the sandbox: the turn holds only its token, the gateway knows from
// the token which workspace, room and person the turn is, and nothing a
// model passes can widen that.

// scopeOf is the coord scope of a turn registered with the proxy.
func scopeOf(pol *egress.Policy) coord.Scope {
	return coord.Scope{Workspace: pol.Scope.Workspace, Channel: pol.Scope.Channel, Agent: pol.Scope.Agent,
		Task: pol.Scope.Task, Requester: pol.Scope.Requester, Via: "turn"}
}

// sandboxRoutes are /mcp/<set>, /connect/<connector>/… and /ops/run for
// sandboxed turns.
func sandboxRoutes(db *coord.DB, envs *gateway.EnvManager, gw *connectgw.Gateway, store *bop.Store, dashURL string) map[string]egress.Route {
	return map[string]egress.Route{
		"/mcp/": func(pol *egress.Policy, w http.ResponseWriter, r *http.Request, rest string) {
			sc := scopeOf(pol)
			var srv *mcpserver.Server
			switch strings.Trim(rest, "/") {
			case "publish":
				srv = &mcpserver.Server{Name: "bomclaw", Version: "1", Tools: publishTools(db, envs, &sc)}
			case "connectors":
				srv = &mcpserver.Server{Name: "bomclaw-connectors", Version: "1", Tools: customerConnectorTools(db, gw, sc, dashURL)}
			case "wiki":
				srv = &mcpserver.Server{Name: "bomclaw-wiki", Version: "1", Instructions: wikiInstructions, Tools: wikiTools(db, &sc)}
			case "business":
				if store == nil {
					http.Error(w, "business objects are not available on this BomClaw", http.StatusServiceUnavailable)
					return
				}
				srv = &mcpserver.Server{Name: "bomclaw-business", Version: "1", Instructions: bop.AgentInstructions,
					Tools: bop.AgentTools(store, bop.AgentActor(sc.Agent, scopedMembership(db, sc.Workspace)))}
			default:
				http.NotFound(w, r)
				return
			}
			srv.ServeHTTP(w, r)
		},
		"/connect/": func(pol *egress.Policy, w http.ResponseWriter, r *http.Request, rest string) {
			gw.Serve(w, r, scopeOf(pol), rest)
		},
		// bomclaw ch / task / artifact from inside the sandbox (remotecli.go).
		"/ops/": opsRoute(db.Path()),
	}
}

// scopedMembership is coord's membership limited to one workspace: an agent
// that sits in several customers' workspaces acts, in a turn, only in the
// one the turn belongs to.
func scopedMembership(db *coord.DB, ws string) bop.MemberLookup {
	all := coordMembership(db)
	return func(kind, id string) (map[string]string, error) {
		roles, err := all(kind, id)
		if err != nil {
			return nil, err
		}
		out := map[string]string{}
		if r, ok := roles[ws]; ok {
			out[ws] = r
		}
		return out, nil
	}
}

// customerConnectorTools are the connector tools of a customer turn. Unlike
// the operator's, none takes a key: keys are pasted on the dashboard by a
// workspace admin, and calls go through the connector gateway.
func customerConnectorTools(db *coord.DB, gw *connectgw.Gateway, sc coord.Scope, dashURL string) []mcpserver.Tool {
	idArg := map[string]any{"type": "string", "description": "Connector id, e.g. stripe, gmail, email, search (connectors_list shows all)"}
	obj := func(props map[string]any, required ...string) map[string]any {
		s := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			s["required"] = required
		}
		return s
	}
	connectLink := strings.TrimRight(dashURL, "/") + "/app/admin/workspace#connections"
	usable := func(id string) (*coord.Connection, bool) {
		c, err := db.UsableConnection(sc, id)
		return c, err == nil
	}
	return []mcpserver.Tool{
		{
			Name:        "connectors_list",
			Description: "The services this turn can call through the connector gateway: BomClaw's own (email, web search, web read, storage — charged in credit) and the workspace's connected accounts. Shows which are connected and usable by you; never shows a key.",
			Schema:      obj(map[string]any{}),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var b strings.Builder
				b.WriteString("BomClaw (sẵn, trừ credit):\n")
				for _, id := range connectgw.Managed() {
					fmt.Fprintf(&b, "  %-10s %s\n", id, managedBlurb[id])
				}
				b.WriteString("\nTài khoản của workspace / cá nhân:\n")
				var ids []string
				for _, c := range connectors.All() {
					if !c.Hidden && connectgw.Callable(c.ID) {
						ids = append(ids, c.ID)
					}
				}
				sort.Strings(ids)
				for _, id := range ids {
					state := "chưa kết nối"
					if c, ok := usable(id); ok {
						state = "dùng được · " + c.Kind
						if c.AccountHint != "" {
							state += " · " + c.AccountHint
						}
					}
					fmt.Fprintf(&b, "  %-16s %s\n", id, state)
				}
				fmt.Fprintf(&b, "\nKết nối thêm: admin workspace mở %s", connectLink)
				return b.String(), nil
			},
		},
		{
			Name:        "connector_guide",
			Description: "How to call a connector through the gateway — from this turn (curl/fetch with $BOMCLAW_TURN_TOKEN) and from a published app's server code ($BOMCLAW_APP_KEY). Keys never appear in code.",
			Schema:      obj(map[string]any{"id": idArg}, "id"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var a struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(raw, &a)
				return gatewayGuide(a.ID), nil
			},
		},
		{
			Name:        "connector_connect",
			Description: "Ask for a service to be connected. Returns the dashboard link where a workspace admin pastes the key or signs in — keys must never be pasted into chat.",
			Schema:      obj(map[string]any{"id": idArg}, "id"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var a struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(raw, &a)
				c, ok := connectors.ByID(a.ID)
				if !ok {
					return "", fmt.Errorf("no connector %q", a.ID)
				}
				who := "Admin workspace"
				if connectgw.Personal(c.ID) {
					who = "Chính người cần dùng (tài khoản cá nhân)"
				}
				return fmt.Sprintf("%s cần kết nối %s tại: %s\nĐừng dán khóa vào chat. Sau khi kết nối, gọi connector_status để kiểm tra.", who, c.Title, connectLink), nil
			},
		},
		{
			Name:        "connector_status",
			Description: "Check a connected service from the gateway: which account it is, whether the key works. Changes nothing.",
			Schema:      obj(map[string]any{"id": idArg}, "id"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var a struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(raw, &a)
				if _, ok := managedBlurb[a.ID]; ok {
					return a.ID + ": BomClaw cung cấp, luôn bật (trừ credit).", nil
				}
				conn, ok := usable(a.ID)
				if !ok {
					return "", fmt.Errorf("%s chưa kết nối cho bạn trong workspace này — %s", a.ID, connectLink)
				}
				hint, err := gw.Verify(ctx, conn)
				if err != nil {
					return "", fmt.Errorf("%s: FAIL — %v", a.ID, err)
				}
				return a.ID + ": OK — " + hint, nil
			},
		},
		{
			Name:        "connector_enable",
			Description: "Let a project's published app use a connector (writes bomclaw.json \"connectors\"). The app calls it through the gateway with its app key; no key goes into the build.",
			Schema:      obj(map[string]any{"id": idArg, "project": projectArg, "on": map[string]any{"type": "boolean", "description": "false disables (default true)"}}, "id"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var a struct {
					ID string `json:"id"`
					On *bool  `json:"on"`
				}
				_ = json.Unmarshal(raw, &a)
				p, err := projectIn(db, &sc, raw)
				if err != nil {
					return "", err
				}
				c, ok := connectors.ByID(a.ID)
				if !ok {
					return "", fmt.Errorf("no connector %q", a.ID)
				}
				on := a.On == nil || *a.On
				if _, err := connectors.SetEnabled(p.Workspace, c.ID, on); err != nil {
					return "", err
				}
				return fmt.Sprintf("%s %s cho app của %s. Code phía server gọi %s qua gateway (connector_guide %s).",
					c.Title, map[bool]string{true: "bật", false: "tắt"}[on], p.ID, c.ID, c.ID), nil
			},
		},
	}
}

var managedBlurb = map[string]string{
	"email":   "gửi email từ tên miền của workspace (0,1 credit/email, hạn mức theo gói)",
	"search":  "tìm kiếm web (0,2 credit/lần)",
	"read":    "đọc một trang web thành văn bản (0,05 credit/trang)",
	"storage": "lưu file của workspace (1 credit/GB/tháng, dung lượng theo gói)",
}

// gatewayGuide is how to call one connector through the gateway.
func gatewayGuide(id string) string {
	turn := `curl -H "Authorization: Bearer $BOMCLAW_TURN_TOKEN" "$BOMCLAW_CONNECT_URL/` + id
	app := "fetch(`${env.BOMCLAW_GATEWAY_URL}/" + id
	switch id {
	case "email":
		return "Gửi email (từ tên miền đã xác minh của workspace, hoặc mail.bomclaw.org):\n" +
			turn + `/send" -H 'Content-Type: application/json' -d '{"to":["khach@vd.vn"],"subject":"…","html":"…"}'` + "\n\n" +
			"Trong app đã publish (code server/Worker, không bao giờ ở trình duyệt):\n" +
			app + "/send`, {method:'POST', headers:{Authorization:`Bearer ${env.BOMCLAW_APP_KEY}`,'Content-Type':'application/json'}, body: JSON.stringify({to, subject, html})})"
	case "search":
		return turn + `?q=gia+vang+hom+nay&count=5"` + "  → {results:[{title,url,snippet}]}"
	case "read":
		return turn + `?url=https://vnexpress.net"` + "  → {title, text}"
	case "storage":
		return "PUT/GET/DELETE " + `"$BOMCLAW_CONNECT_URL/storage/<key>"` + " (list: GET …/storage/<prefix>/), kèm Authorization như trên. Tối đa 100 MB mỗi file."
	}
	c, ok := connectors.ByID(id)
	if !ok {
		return fmt.Sprintf("no connector %q", id)
	}
	return fmt.Sprintf("%s qua gateway: đường dẫn sau /%s/ là đường dẫn API gốc của nhà cung cấp; gateway tự gắn khóa.\n"+
		"Từ lượt này: %s/<đường dẫn API>\"\n"+
		"Từ app đã publish (code server): %s/<đường dẫn API>`, {headers:{Authorization:`Bearer ${env.BOMCLAW_APP_KEY}`}})\n"+
		"Không đọc khóa từ biến môi trường: nó không có ở đó.", c.Title, id, turn, app)
}
