// Package connectgw is the connector gateway: the one place that holds the
// keys of the services a customer workspace's agents and published apps
// call, and puts them on the request on the way out.
//
// Two kinds of caller, one set of rules:
//
//   - an agent turn in its sandbox, through the egress proxy at
//     /connect/<connector>/…, identified by the turn's token;
//   - a published app, over the Internet at /gw/<connector>/…, identified by
//     its project's app key (BOMCLAW_APP_KEY).
//
// Neither holds a provider key. The gateway finds the connection the scope
// may use (coord.UsableConnection: own workspace only, a personal account
// only for its owner, never from an app), opens its values from the vault,
// injects them as that provider expects, forwards, logs the call without
// headers or body, and for BomClaw's own managed connectors (email, web
// search, web read, storage) checks the plan's cap and charges credit.
package connectgw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/connectors"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/egress"
	"github.com/ngocp/goterm-control/internal/providers"
	"github.com/ngocp/goterm-control/internal/vault"
)

// Gateway serves connector calls.
type Gateway struct {
	DB    *coord.DB
	Vault *vault.Vault
	// Operator reads BomClaw's own secrets (secrets.yaml, then env): the
	// managed connectors' accounts and the Google OAuth client.
	Operator func(env string) string
	// StorageRoot holds managed storage: <root>/<workspace>/storage.
	StorageRoot string
	// SenderDomain is the shared sending domain for workspaces that have not
	// verified their own (mail.bomclaw.org).
	SenderDomain string

	client *http.Client
	rateMu sync.Mutex
	rate   map[string]*window
	tokMu  sync.Mutex
	tokens map[string]cachedToken // connection id → Google access token
}

type cachedToken struct {
	value string
	until time.Time
}

// New builds a gateway.
func New(db *coord.DB, v *vault.Vault, operator func(string) string, storageRoot string) *Gateway {
	g := &Gateway{DB: db, Vault: v, Operator: operator, StorageRoot: storageRoot, SenderDomain: "mail.bomclaw.org",
		tokens: map[string]cachedToken{}}
	g.client = &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{
		DialContext:         safeDial,
		TLSHandshakeTimeout: 10 * time.Second,
		MaxIdleConns:        50,
	}}
	return g
}

// safeDial refuses private, loopback and metadata addresses even when DNS
// points a public name there: the gateway runs on the host.
func safeDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if egress.Private(ip.IP) {
			return nil, fmt.Errorf("connectgw: %s resolves to a private address", host)
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("connectgw: %s has no address", host)
	}
	d := &net.Dialer{Timeout: 15 * time.Second}
	return d.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
}

// Serve handles one call for scope. path is "<ref>/<rest…>" where ref is a
// connector (stripe: the project's binding for the scope's env, else the
// workspace's default) or a connection's name (stripe-test), optionally
// written "c/<name>/<rest…>".
func (g *Gateway) Serve(w http.ResponseWriter, r *http.Request, s coord.Scope, path string) {
	ref, rest, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if ref == "c" {
		ref, rest, _ = strings.Cut(rest, "/")
	}
	if ref == "" {
		g.list(w, s)
		return
	}
	if m, ok := managed[ref]; ok {
		m(g, w, r, s, rest)
		return
	}
	g.forward(w, r, s, ref, rest)
}

// Rate limits for forwarded calls: per workspace and connection, a window
// of a minute. A provider's own limits still apply behind it.
const forwardPerMinute = 300

type window struct {
	start time.Time
	n     int
}

func (g *Gateway) allow(key string) bool {
	g.rateMu.Lock()
	defer g.rateMu.Unlock()
	if g.rate == nil {
		g.rate = map[string]*window{}
	}
	now := time.Now()
	w := g.rate[key]
	if w == nil || now.Sub(w.start) >= time.Minute {
		if len(g.rate) > 10000 {
			g.rate = map[string]*window{}
		}
		g.rate[key] = &window{start: now, n: 1}
		return true
	}
	if w.n >= forwardPerMinute {
		return false
	}
	w.n++
	return true
}

func jsonError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": msg})
}

// list answers GET /connect/: what this scope may call, without secrets.
func (g *Gateway) list(w http.ResponseWriter, s coord.Scope) {
	type item struct {
		Connector string `json:"connector"`
		Name      string `json:"name,omitempty"`
		Kind      string `json:"kind"`
		Account   string `json:"account,omitempty"`
		Resolves  bool   `json:"resolves,omitempty"` // what /<connector>/ reaches for this scope
	}
	out := []item{}
	for id := range managed {
		out = append(out, item{Connector: id, Kind: coord.ConnManaged, Account: "BomClaw (trừ credit)", Resolves: true})
	}
	if conns, err := g.DB.WorkspaceConnections(s.Workspace); err == nil {
		for _, c := range conns {
			if c.Kind == coord.ConnManaged || c.Status != "active" || !coord.ConnAllowed(c, s) {
				continue
			}
			u, err := g.DB.ResolveConnection(s, c.Connector)
			out = append(out, item{Connector: c.Connector, Name: c.Name, Kind: c.Kind, Account: c.AccountHint, Resolves: err == nil && u.ID == c.ID})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"connectors": out})
}

// forward sends a call to a workspace or personal connection's provider with
// its key put on.
func (g *Gateway) forward(w http.ResponseWriter, r *http.Request, s coord.Scope, ref, rest string) {
	conn, err := g.DB.ResolveConnection(s, ref)
	if err != nil {
		if _, known := apis[ref]; !known {
			if _, cat := connectors.ByID(ref); !cat {
				jsonError(w, http.StatusNotFound, fmt.Sprintf("không có connector hay kết nối tên %q trong workspace này (GET / liệt kê)", ref))
				return
			}
		}
		jsonError(w, http.StatusForbidden, fmt.Sprintf("%s chưa được kết nối cho dự án này (hoặc không chia sẻ cho bạn) — dùng connection_request, hoặc admin mở trang Kết nối", ref))
		return
	}
	connector := conn.Connector
	spec, ok := apis[connector]
	if !ok {
		jsonError(w, http.StatusNotFound, fmt.Sprintf("connector %q cannot be called through the gateway", connector))
		return
	}
	if !g.allow(s.Workspace + "/" + conn.ID) {
		w.Header().Set("Retry-After", "60")
		jsonError(w, http.StatusTooManyRequests, fmt.Sprintf("quá %d lượt/phút cho kết nối %s — thử lại sau", forwardPerMinute, conn.Name))
		return
	}
	vals, err := g.Vault.Get(conn.ID)
	if err != nil {
		jsonError(w, http.StatusServiceUnavailable, "the connection has no stored key — reconnect it on the Connections page")
		return
	}
	if spec.google {
		tok, err := g.googleToken(r.Context(), conn.ID, vals, spec.tokenField)
		if err != nil {
			jsonError(w, http.StatusBadGateway, "Google: "+err.Error())
			return
		}
		vals = map[string]string{"_access": tok}
	}
	base, err := spec.baseURL(vals)
	if err != nil {
		jsonError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	target, err := url.Parse(strings.TrimRight(base, "/") + "/" + strings.TrimLeft(rest, "/"))
	if err != nil {
		jsonError(w, http.StatusBadRequest, "bad path")
		return
	}
	target.RawQuery = r.URL.RawQuery
	out, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), io.LimitReader(r.Body, 32<<20))
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	for _, h := range []string{"Content-Type", "Accept", "Idempotency-Key", "Stripe-Version", "Notion-Version", "Anthropic-Version", "Anthropic-Beta"} {
		if v := r.Header.Get(h); v != "" {
			out.Header.Set(h, v)
		}
	}
	spec.inject(out, vals)
	resp, err := g.client.Do(out)
	status, n := 0, int64(0)
	if err != nil {
		jsonError(w, http.StatusBadGateway, err.Error())
	} else {
		defer resp.Body.Close()
		for _, h := range []string{"Content-Type", "Content-Disposition", "Retry-After", "Request-Id"} {
			if v := resp.Header.Get(h); v != "" {
				w.Header().Set(h, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		status = resp.StatusCode
		n, _ = io.Copy(w, resp.Body)
	}
	g.log(conn.ID, s, connector, r.Method, target.Host, target.Path, status, n, 0)
}

func (g *Gateway) log(connID string, s coord.Scope, connector, method, host, path string, status int, n int64, credits float64) {
	if err := g.DB.LogConnectorRequest(coord.ConnectorRequest{ConnectionID: connID, Workspace: s.Workspace, Connector: connector,
		Project: s.Channel, Requester: s.Requester, Via: s.Via, Method: method, Host: host, Path: path, Status: status,
		Bytes: n, Credits: credits}); err != nil {
		log.Printf("connectgw: log: %v", err)
	}
}

// OAuthClientKey, in a Google connection's vault values, is the id of the
// workspace's own google-oauth connection whose client issued its refresh
// token; absent means BomClaw's client. A refresh token only refreshes
// with the client that issued it.
const OAuthClientKey = "_OAUTH_CLIENT"

// GoogleOAuthConnector is the connector holding an OAuth client.
const GoogleOAuthConnector = "google-oauth"

// GoogleClient is the OAuth client a workspace signs in with: its own
// active google-oauth connection when it has one, else BomClaw's (connID
// ""). id is "" when neither is set up.
func (g *Gateway) GoogleClient(workspaceID string) (id, secret, connID string) {
	if conns, err := g.DB.WorkspaceConnections(workspaceID); err == nil {
		for _, c := range conns {
			if c.Connector != GoogleOAuthConnector || c.Status != "active" {
				continue
			}
			if vals, err := g.Vault.Get(c.ID); err == nil && vals["GOOGLE_CLIENT_ID"] != "" && vals["GOOGLE_CLIENT_SECRET"] != "" {
				return vals["GOOGLE_CLIENT_ID"], vals["GOOGLE_CLIENT_SECRET"], c.ID
			}
		}
	}
	return g.Operator("GOOGLE_CLIENT_ID"), g.Operator("GOOGLE_CLIENT_SECRET"), ""
}

// ClientByConn is the OAuth client of a google-oauth connection, or
// BomClaw's for "".
func (g *Gateway) ClientByConn(connID string) (id, secret string) {
	if connID == "" {
		return g.Operator("GOOGLE_CLIENT_ID"), g.Operator("GOOGLE_CLIENT_SECRET")
	}
	vals, err := g.Vault.Get(connID)
	if err != nil {
		return "", ""
	}
	return vals["GOOGLE_CLIENT_ID"], vals["GOOGLE_CLIENT_SECRET"]
}

func (g *Gateway) clientOf(vals map[string]string) (id, secret string) {
	return g.ClientByConn(vals[OAuthClientKey])
}

// googleToken is a fresh access token for a Google connection, refreshed
// with BomClaw's OAuth client and cached until shortly before it expires.
func (g *Gateway) googleToken(ctx context.Context, connID string, vals map[string]string, field string) (string, error) {
	g.tokMu.Lock()
	if t, ok := g.tokens[connID]; ok && time.Now().Before(t.until) {
		g.tokMu.Unlock()
		return t.value, nil
	}
	g.tokMu.Unlock()
	id, secret := g.clientOf(vals)
	tok, err := connectors.GoogleAccessToken(ctx, id, secret, vals[field])
	if err != nil {
		return "", err
	}
	g.tokMu.Lock()
	g.tokens[connID] = cachedToken{value: tok, until: time.Now().Add(50 * time.Minute)}
	g.tokMu.Unlock()
	return tok, nil
}

// apiSpec is how one provider is called: where, and how its key goes on.
type apiSpec struct {
	base       string
	baseFrom   func(vals map[string]string) (string, error)
	inject     func(r *http.Request, vals map[string]string)
	google     bool
	tokenField string
}

func (a apiSpec) baseURL(vals map[string]string) (string, error) {
	if a.baseFrom != nil {
		return a.baseFrom(vals)
	}
	return a.base, nil
}

func bearer(field string) func(*http.Request, map[string]string) {
	return func(r *http.Request, v map[string]string) { r.Header.Set("Authorization", "Bearer "+v[field]) }
}

func header(name, field string) func(*http.Request, map[string]string) {
	return func(r *http.Request, v map[string]string) { r.Header.Set(name, v[field]) }
}

// modelAPI is a model provider's connector, from the shared catalog
// (internal/providers): its host, and its key put on the request the way the
// pool and the sandbox proxy put it. The app keeps the API's own paths
// (/v1/…), so only the scheme and host of the catalog's root are used.
func modelAPI(id string) apiSpec {
	p, _ := providers.ByID(id)
	u, _ := url.Parse(p.Base)
	return apiSpec{base: u.Scheme + "://" + u.Host, inject: func(r *http.Request, v map[string]string) {
		p.Apply(func(k, val string) {
			if k == "Anthropic-Version" && r.Header.Get(k) != "" {
				return // the app chose its API version
			}
			r.Header.Set(k, val)
		}, v[p.Env])
	}}
}

func googleAPI(base, field string) apiSpec {
	return apiSpec{base: base, google: true, tokenField: field, inject: bearer("_access")}
}

// apis are the workspace/personal connectors the gateway can call. A
// connector missing here is still usable from a published app's build
// (public values) but not through the gateway.
var apis = map[string]apiSpec{
	"stripe":     {base: "https://api.stripe.com", inject: bearer("STRIPE_SECRET_KEY")},
	"resend":     {base: "https://api.resend.com", inject: bearer("RESEND_API_KEY")},
	"sendgrid":   {base: "https://api.sendgrid.com", inject: bearer("SENDGRID_API_KEY")},
	"openai":     modelAPI("openai"),
	"anthropic":  modelAPI("anthropic"),
	"gemini":     {base: "https://generativelanguage.googleapis.com", inject: header("X-Goog-Api-Key", "GEMINI_API_KEY")},
	"elevenlabs": {base: "https://api.elevenlabs.io", inject: header("Xi-Api-Key", "ELEVENLABS_API_KEY")},
	"firecrawl":  {base: "https://api.firecrawl.dev", inject: bearer("FIRECRAWL_API_KEY")},
	"replicate":  {base: "https://api.replicate.com", inject: bearer("REPLICATE_API_TOKEN")},
	"slack":      {base: "https://slack.com/api", inject: bearer("SLACK_BOT_TOKEN")},
	"notion": {base: "https://api.notion.com", inject: func(r *http.Request, v map[string]string) {
		r.Header.Set("Authorization", "Bearer "+v["NOTION_TOKEN"])
		if r.Header.Get("Notion-Version") == "" {
			r.Header.Set("Notion-Version", "2022-06-28")
		}
	}},
	"airtable": {base: "https://api.airtable.com", inject: bearer("AIRTABLE_TOKEN")},
	"github":   {base: "https://api.github.com", inject: bearer("GITHUB_TOKEN")},
	"linear":   {base: "https://api.linear.app", inject: header("Authorization", "LINEAR_API_KEY")},
	"paddle":   {base: "https://api.paddle.com", inject: bearer("PADDLE_API_KEY")},
	"mollie":   {base: "https://api.mollie.com", inject: bearer("MOLLIE_API_KEY")},
	"telegram": {baseFrom: func(v map[string]string) (string, error) {
		if v["TELEGRAM_BOT_TOKEN"] == "" {
			return "", errors.New("no bot token stored")
		}
		return "https://api.telegram.org/bot" + v["TELEGRAM_BOT_TOKEN"], nil
	}, inject: func(*http.Request, map[string]string) {}},
	"shopify": {baseFrom: func(v map[string]string) (string, error) {
		d := strings.TrimSuffix(strings.TrimPrefix(v["SHOPIFY_STORE_DOMAIN"], "https://"), "/")
		if !strings.HasSuffix(d, ".myshopify.com") {
			return "", errors.New("the store domain must be <shop>.myshopify.com")
		}
		return "https://" + d, nil
	}, inject: header("X-Shopify-Access-Token", "SHOPIFY_ADMIN_TOKEN")},
	"twilio": {base: "https://api.twilio.com", inject: func(r *http.Request, v map[string]string) {
		r.SetBasicAuth(v["TWILIO_ACCOUNT_SID"], v["TWILIO_AUTH_TOKEN"])
	}},
	"gmail":           googleAPI("https://gmail.googleapis.com", "GOOGLE_GMAIL_REFRESH_TOKEN"),
	"google-drive":    googleAPI("https://www.googleapis.com", "GOOGLE_DRIVE_REFRESH_TOKEN"),
	"google-sheets":   googleAPI("https://sheets.googleapis.com", "GOOGLE_SHEETS_REFRESH_TOKEN"),
	"google-calendar": googleAPI("https://www.googleapis.com", "GOOGLE_CALENDAR_REFRESH_TOKEN"),
}

// Callable reports whether a connector can be called through the gateway.
func Callable(id string) bool {
	_, a := apis[id]
	_, m := managed[id]
	return a || m
}

// Personal reports a connector that is one person's account.
func Personal(id string) bool {
	switch id {
	case "gmail", "google-drive", "google-calendar", "github", "linear":
		return true
	}
	return false
}

// Verify checks a connection's key against its provider (server-side, from
// the vault) and records what account it is. The key is never returned.
func (g *Gateway) Verify(ctx context.Context, c *coord.Connection) (string, error) {
	vals, err := g.Vault.Get(c.ID)
	if err != nil {
		return "", errors.New("no key stored — reconnect it")
	}
	get := func(env string) string {
		if v, ok := vals[env]; ok {
			return v
		}
		// A Google connection uses the OAuth client that signed it in: its
		// workspace's own, or BomClaw's.
		if env == "GOOGLE_CLIENT_ID" || env == "GOOGLE_CLIENT_SECRET" {
			id, secret := g.clientOf(vals)
			if env == "GOOGLE_CLIENT_ID" {
				return id
			}
			return secret
		}
		return ""
	}
	hint, err := connectors.Verify(ctx, c.Connector, get)
	if err != nil {
		return "", err
	}
	_ = g.DB.MarkConnectionVerified(c.ID, hint)
	return hint, nil
}

// Forget drops what the gateway cached for a connection (its Google access
// token), after its secret was replaced.
func (g *Gateway) Forget(connID string) {
	g.tokMu.Lock()
	delete(g.tokens, connID)
	g.tokMu.Unlock()
}
