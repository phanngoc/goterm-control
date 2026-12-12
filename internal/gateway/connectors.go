package gateway

import (
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"strings"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/connectgw"
	"github.com/ngocp/goterm-control/internal/connectors"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/secrets"
)

// Google sign-in for a connection (coord v37, docs/connections.md): the
// person signs in with BomClaw's Google OAuth client (the hidden
// google-oauth connector in the machine's secrets), and the refresh token
// becomes a connection of their workspace — personal for Gmail, Drive and
// Calendar, the workspace's for Sheets — in the vault, never shown again.

// ── Google sign-in ────────────────────────────────────────────────────────

// requestOrigin is the address the browser used to reach the dashboard,
// through the tunnel or not — Google must send it back to the same place.
func requestOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	return scheme + "://" + host
}

// ConnectorsOAuthHandler serves StartPath and CallbackPath. Both need a
// login: the connection belongs to whoever signed in, in their workspace.
func ConnectorsOAuthHandler(deps Deps, am *auth.Manager) http.HandlerFunc {
	return am.RequireAuthExceptLocal(func(w http.ResponseWriter, r *http.Request) {
		if deps.Coord == nil || deps.Connect == nil {
			oauthPage(w, http.StatusServiceUnavailable, "", errNoConnect().Error())
			return
		}
		id := am.IdentityFromRequest(r)
		switch r.URL.Path {
		case connectors.StartPath:
			c, ok := connectors.ByID(r.URL.Query().Get("id"))
			if !ok || c.Auth != connectors.AuthOAuth {
				oauthPage(w, http.StatusBadRequest, "", "no Google connector "+r.URL.Query().Get("id"))
				return
			}
			ws, by := coord.DefaultWorkspaceID, coord.OwnerUserID
			if id != nil {
				ws, by = id.WorkspaceID, id.AccountID
				if !connectgw.Personal(c.ID) && !id.CanManageWorkspace() {
					oauthPage(w, http.StatusForbidden, c.ID, "Kết nối "+c.Title+" của workspace do owner/admin tạo.")
					return
				}
			}
			// The workspace's own OAuth client when it has one, else BomClaw's.
			clientID, secret, clientConn := deps.Connect.GoogleClient(ws)
			if clientID == "" || secret == "" {
				oauthPage(w, http.StatusPreconditionFailed, c.ID,
					"Chưa có Google OAuth client: admin thêm \"Google OAuth client\" trên trang Kết nối, hoặc operator thiết lập client của BomClaw.")
				return
			}
			redirect := requestOrigin(r) + connectors.CallbackPath
			st := connectors.NewState(connectors.Pending{Connector: c.ID, Project: r.URL.Query().Get("project"), Redirect: redirect,
				By: by, Workspace: ws, Client: clientConn})
			http.Redirect(w, r, connectors.AuthURL(c, clientID, redirect, st), http.StatusFound)
		case connectors.CallbackPath:
			q := r.URL.Query()
			pend, ok := connectors.TakeState(q.Get("state"))
			if !ok {
				oauthPage(w, http.StatusBadRequest, "", "Phiên đăng nhập đã hết hạn hoặc không hợp lệ — bấm Kết nối lại.")
				return
			}
			if id != nil && id.AccountID != pend.By {
				oauthPage(w, http.StatusForbidden, pend.Connector, "Phiên đăng nhập này của người khác.")
				return
			}
			if e := q.Get("error"); e != "" {
				oauthPage(w, http.StatusBadRequest, pend.Connector, "Google từ chối: "+e)
				return
			}
			c, _ := connectors.ByID(pend.Connector)
			cid, csecret := deps.Connect.ClientByConn(pend.Client)
			refresh, err := connectors.Exchange(r.Context(), cid, csecret, q.Get("code"), pend.Redirect)
			if err != nil {
				oauthPage(w, http.StatusBadGateway, c.ID, err.Error())
				return
			}
			kind, owner, share := coord.ConnWorkspace, "", coord.ShareWorkspace
			if connectgw.Personal(c.ID) {
				kind, owner, share = coord.ConnPersonal, pend.By, coord.SharePrivate
			}
			conn, err := deps.Coord.CreateConnection(coord.Connection{WorkspaceID: pend.Workspace, Connector: c.ID, Kind: kind,
				Owner: owner, Share: share, CreatedBy: pend.By})
			if err != nil {
				oauthPage(w, http.StatusInternalServerError, c.ID, err.Error())
				return
			}
			vals := map[string]string{c.TokenField(): refresh}
			if pend.Client != "" {
				vals[connectgw.OAuthClientKey] = pend.Client
			}
			if err := deps.Connect.Vault.Put(conn.ID, vals); err != nil {
				_ = deps.Coord.DeleteConnection(conn.ID)
				oauthPage(w, http.StatusInternalServerError, c.ID, err.Error())
				return
			}
			logConnEvent(deps, pend.Workspace, conn, "create", pend.By, "", conn.Name+" (google sign-in)")
			deps.Coord.CloseRequestsFor(pend.Workspace, c.ID, conn.ID)
			if pend.Project != "" && kind != coord.ConnPersonal {
				if ch, err := deps.Coord.ScopeChannel(coord.Scope{Workspace: pend.Workspace}, pend.Project); err == nil {
					if _, err := deps.Coord.BindConnection(ch.ID, coord.EnvAll, conn.ID, pend.By, "person"); err == nil {
						logConnEvent(deps, pend.Workspace, conn, "bind", pend.By, ch.ID, coord.EnvAll)
					}
				}
			}
			detail, verr := deps.Connect.Verify(r.Context(), conn)
			if verr != nil {
				detail = "đã lưu, nhưng kiểm tra lỗi: " + verr.Error()
			}
			log.Printf("connections: %s %s connected in %s", conn.Name, c.ID, pend.Workspace)
			oauthPage(w, http.StatusOK, c.ID, "✓ Đã kết nối "+c.Title+" ("+conn.Name+") — "+detail)
		default:
			http.NotFound(w, r)
		}
	})
}

// oauthPage is the small page a sign-in ends on. Opened as a popup by the
// panel, it tells its opener and closes; opened from a chat link, it stays
// and says what happened.
func oauthPage(w http.ResponseWriter, code int, id, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	ok := code == http.StatusOK
	payload, _ := json.Marshal(map[string]any{"type": "bomclaw-connector", "id": id, "ok": ok, "message": msg})
	color := "#b91c1c"
	if ok {
		color = "#047857"
	}
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Connectors</title>
<body style="font:15px system-ui,sans-serif;max-width:32rem;margin:15vh auto;padding:0 16px;color:#111;background:#fff">
<p style="color:%s">%s</p><p style="color:#666;font-size:13px">Có thể đóng tab này.</p>
<script>try{if(window.opener){window.opener.postMessage(%s,location.origin);%s}}catch(e){}</script>`,
		color, html.EscapeString(msg), payload, map[bool]string{true: "setTimeout(()=>window.close(),900)", false: ""}[ok])
}

// SaveOrigin records where the dashboard is reached from outside, so tools
// in other processes (`bomclaw mcp connectors`) can hand out links to it.
func SaveOrigin(coordPath, origin string) {
	if origin == "" {
		return
	}
	if err := connectors.SaveOrigin(secrets.PathBeside(coordPath), origin); err != nil {
		log.Printf("connectors: %v", err)
	}
}
