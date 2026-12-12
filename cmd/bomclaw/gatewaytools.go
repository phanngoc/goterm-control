package main

import (
	"fmt"
	"net/http"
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
		Task: pol.Scope.Task, Requester: pol.Scope.Requester, Via: "turn", Env: coord.EnvPreview}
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
				srv = &mcpserver.Server{Name: "bomclaw-connectors", Version: "1", Tools: connectionTools(db, gw, sc, dashURL)}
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
