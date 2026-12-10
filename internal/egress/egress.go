// Package egress is the only way out of a sandboxed turn.
//
// A customer workspace's turn runs with no network of its own (bubblewrap's
// network namespace on Linux, a sandbox-exec profile on macOS). Two things
// reach the world through this proxy, both authenticated by a token that
// exists only for the length of one turn:
//
//   - the model API. The CLI is started with ANTHROPIC_BASE_URL pointing here
//     and ANTHROPIC_API_KEY set to the turn token. The proxy checks the token
//     and forwards to api.anthropic.com with the real credential from the
//     pool — an API key as x-api-key, a subscription token as a Bearer
//     header. The real credential never enters the sandbox, so `env` inside a
//     customer's turn shows nothing worth stealing.
//   - other model providers (DeepSeek, Kimi, OpenAI…) the same way, under
//     /v/<provider>: the turn has <PROVIDER>_BASE_URL pointing there and its
//     key variable set to the turn token.
//   - everything else (git, npm, curl): an HTTP proxy (HTTPS_PROXY) that only
//     CONNECTs to hosts on the workspace's allowlist and never to a private,
//     loopback, link-local or metadata address, whatever DNS says.
//
// On macOS the proxy listens on one loopback port for every turn; on Linux
// each turn gets its own Unix socket bound into its sandbox, relayed to a
// loopback port inside (bomclaw sandbox-relay).
package egress

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/providers"
)

// APIPrefix is the path the model API is served under: ANTHROPIC_BASE_URL is
// http://<proxy>/anthropic.
const APIPrefix = "/anthropic"

// Credential is the real secret a turn's model calls are made with.
type Credential struct {
	APIKey     string // sk-ant-api…: sent as x-api-key
	OAuthToken string // sk-ant-oat…: sent as Authorization: Bearer
	// Vendors are other model providers' keys (provider id → key), served
	// under VendorPrefix the same way: the turn sends its token, the proxy
	// puts the key on the request the way that provider wants it
	// (internal/providers). None of them enters the sandbox.
	Vendors map[string]string
}

// VendorPrefix serves other model providers: http://<proxy>/v/<provider>/…
// forwards to that provider's API root with its key.
const VendorPrefix = "/v/"

// VendorBase is where a provider's calls go; tests point it at a fake.
var VendorBase = func(p providers.Provider) string { return p.Base }

// FromValue sorts a raw secret into the right field by its prefix.
func FromValue(v string) Credential {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "sk-ant-oat") {
		return Credential{OAuthToken: v}
	}
	return Credential{APIKey: v}
}

// Zero reports whether there is no secret at all.
func (c Credential) Zero() bool { return c.APIKey == "" && c.OAuthToken == "" }

// Scope is who a turn is, as the gateway knows it: never from anything the
// turn sends.
type Scope struct {
	Workspace string
	Channel   string
	Agent     string
	Task      string
	Requester string // the account that asked; "" for schedules and agents
	// Hosted: Agent is a workspace's own agent, whose turns live in their
	// own folder of the tree (agents/<Agent>/) and see no other agent's.
	Hosted bool
}

// Network modes: what a workspace's turns may reach on the internet, chosen
// by its admins (coord.WorkspaceNetwork; docs/sandbox.md). Whatever the mode,
// the floor holds: no private, loopback, link-local or metadata address, and
// web ports only. The model API and bomclaw's own routes are served by this
// proxy, not reached over the internet, so they work in every mode.
const (
	// ModeOpen reaches any public host, except the workspace's Deny list.
	// The default: an agent that cannot read the web cannot do most work.
	ModeOpen = "open"
	// ModeAllowlist reaches only Allow (the registries in DefaultAllow, the
	// operator's sandbox.allow_domains and the workspace's own list), minus
	// Deny.
	ModeAllowlist = "allowlist"
	// ModeOff reaches nothing on the internet.
	ModeOff = "off"
)

// Network is a workspace's internet policy, as its admins set it.
type Network struct {
	Mode  string   `json:"mode"`
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
}

// ValidMode reports one of the Mode* values.
func ValidMode(m string) bool { return m == ModeOpen || m == ModeAllowlist || m == ModeOff }

// Policy is what one turn may reach.
type Policy struct {
	Workspace string
	// Mode is one of the Mode* values; "" is ModeAllowlist, what every turn
	// had before workspaces chose (and what a publish build without a
	// workspace policy still gets).
	Mode       string
	Allow      []string // host patterns: "github.com", "*.npmjs.org", "203.0.113.0/24"
	Deny       []string // host patterns never reached, in any mode
	Credential Credential
	Scope      Scope
}

// Route serves a gateway path for a turn: /mcp/… (bomclaw's tools) and
// /connect/… (the connector gateway). rest is the path after the prefix.
type Route func(pol *Policy, w http.ResponseWriter, r *http.Request, rest string)

// DefaultAllow is reachable from every sandboxed turn: package registries and
// code hosts an agent needs to do ordinary work.
var DefaultAllow = []string{
	"github.com", "*.github.com", "*.githubusercontent.com", "codeload.github.com",
	"registry.npmjs.org", "*.npmjs.org", "pypi.org", "files.pythonhosted.org",
	"proxy.golang.org", "sum.golang.org", "*.cloudflare.com",
}

// UpstreamAPI is where model calls go.
var UpstreamAPI = "https://api.anthropic.com"

// Proxy serves every sandboxed turn of one gateway.
type Proxy struct {
	mu    sync.Mutex
	turns map[string]*Policy // token → policy
	tcp   net.Listener
	srv   *http.Server
	// dial is overridable in tests.
	dial     func(ctx context.Context, network, addr string) (net.Conn, error)
	resolve  func(ctx context.Context, host string) ([]net.IP, error)
	upstream *url.URL
	api      *httputil.ReverseProxy
	vendor   *httputil.ReverseProxy
	units    map[string]*unixListener // token → per-turn socket (Linux)
	// Routes are gateway paths a turn may call with its token, keyed by
	// prefix ("/mcp/", "/connect/").
	Routes map[string]Route
	// OnBlocked hears of every destination a turn was refused, so a
	// workspace's admins can see what their policy stopped and allow it
	// (coord.RecordEgressBlock). Called on the request's goroutine: keep it
	// quick. reason is one of the Block* values.
	OnBlocked func(sc Scope, host, reason string)
}

// Why a destination was refused.
const (
	BlockOff        = "off"         // the workspace has the internet off
	BlockNotAllowed = "not_allowed" // allowlist mode, not on the list
	BlockDenied     = "denied"      // on the workspace's deny list
	BlockPort       = "port"        // not 80 or 443
	BlockPrivate    = "private"     // resolves to a private address
)

// settingsHint tells the agent, and through it the person, where the policy
// is changed: a refusal that only says "blocked" sends people to the operator.
const settingsHint = " — a workspace owner or admin can change this under Workspace → Bảo mật Internet (/app/admin/network)"

type unixListener struct {
	ln   net.Listener
	path string
	srv  *http.Server
}

// New builds a proxy. Call Listen to start it on loopback.
func New() *Proxy {
	up, _ := url.Parse(UpstreamAPI)
	p := &Proxy{turns: map[string]*Policy{}, upstream: up, units: map[string]*unixListener{}}
	d := &net.Dialer{Timeout: 15 * time.Second}
	p.dial = d.DialContext
	p.resolve = func(ctx context.Context, host string) ([]net.IP, error) {
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		ips := make([]net.IP, 0, len(addrs))
		for _, a := range addrs {
			ips = append(ips, a.IP)
		}
		return ips, nil
	}
	p.api = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(p.upstream)
			r.Out.URL.Path = strings.TrimPrefix(r.In.URL.Path, APIPrefix)
			r.Out.URL.RawPath = ""
			r.Out.Host = p.upstream.Host
			pol, _ := r.In.Context().Value(policyKey{}).(*Policy)
			r.Out.Header.Del("X-Api-Key")
			r.Out.Header.Del("Authorization")
			r.Out.Header.Del("Proxy-Authorization")
			if pol == nil {
				return
			}
			if pol.Credential.OAuthToken != "" {
				r.Out.Header.Set("Authorization", "Bearer "+pol.Credential.OAuthToken)
				addBeta(r.Out.Header, "oauth-2025-04-20")
			} else {
				r.Out.Header.Set("X-Api-Key", pol.Credential.APIKey)
			}
		},
		FlushInterval: -1, // stream server-sent events as they come
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("egress: model API: %v", err)
			http.Error(w, "upstream model API unreachable", http.StatusBadGateway)
		},
	}
	p.vendor = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			vr, _ := r.In.Context().Value(vendorKey{}).(vendorReq)
			u, err := url.Parse(VendorBase(vr.provider))
			if err != nil {
				return
			}
			r.Out.URL.Scheme, r.Out.URL.Host = u.Scheme, u.Host
			r.Out.URL.Path = strings.TrimSuffix(u.Path, "/") + "/" + strings.TrimPrefix(vr.rest, "/")
			r.Out.URL.RawPath = ""
			r.Out.Host = u.Host
			q := r.Out.URL.Query()
			q.Del("key")
			r.Out.URL.RawQuery = q.Encode()
			for _, h := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Proxy-Authorization"} {
				r.Out.Header.Del(h)
			}
			vr.provider.Apply(r.Out.Header.Set, vr.key)
		},
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("egress: vendor API: %v", err)
			http.Error(w, "upstream model API unreachable", http.StatusBadGateway)
		},
	}
	return p
}

type policyKey struct{}

type vendorKey struct{}

type vendorReq struct {
	provider providers.Provider
	key      string
	rest     string
}

// serveVendor answers /v/<provider>/…: the turn token in whatever header that
// provider's SDK sends a key in, swapped for the real key.
func (p *Proxy) serveVendor(w http.ResponseWriter, r *http.Request) {
	id, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, VendorPrefix), "/")
	prov, ok := providers.ByID(id)
	if !ok || prov.CLI {
		http.Error(w, `{"error":{"message":"unknown provider"}}`, http.StatusNotFound)
		return
	}
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	for _, h := range []string{"X-Api-Key", "X-Goog-Api-Key"} {
		if tok == "" {
			tok = r.Header.Get(h)
		}
	}
	if tok == "" {
		tok = r.URL.Query().Get("key")
	}
	pol := p.lookup(tok)
	if pol == nil {
		http.Error(w, `{"error":{"message":"turn token not valid"}}`, http.StatusUnauthorized)
		return
	}
	key := pol.Credential.Vendors[id]
	if key == "" {
		http.Error(w, `{"error":{"message":"no key for this provider in this turn"}}`, http.StatusServiceUnavailable)
		return
	}
	ctx := context.WithValue(r.Context(), vendorKey{}, vendorReq{provider: prov, key: key, rest: rest})
	p.vendor.ServeHTTP(w, r.WithContext(ctx))
}

func addBeta(h http.Header, beta string) {
	cur := h.Get("Anthropic-Beta")
	for _, b := range strings.Split(cur, ",") {
		if strings.TrimSpace(b) == beta {
			return
		}
	}
	if cur == "" {
		h.Set("Anthropic-Beta", beta)
	} else {
		h.Set("Anthropic-Beta", cur+","+beta)
	}
}

// Listen starts the shared loopback listener (macOS, and Linux turns that
// share the host network). addr "" picks a free port.
func (p *Proxy) Listen(addr string) error {
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	p.tcp = ln
	p.srv = &http.Server{Handler: p, ReadHeaderTimeout: 30 * time.Second}
	go func() {
		if err := p.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("egress: %v", err)
		}
	}()
	return nil
}

// Addr is the loopback address, "" before Listen.
func (p *Proxy) Addr() string {
	if p.tcp == nil {
		return ""
	}
	return p.tcp.Addr().String()
}

// Close stops every listener.
func (p *Proxy) Close() error {
	p.mu.Lock()
	for tok, u := range p.units {
		_ = u.srv.Close()
		_ = os.Remove(u.path)
		delete(p.units, tok)
	}
	p.mu.Unlock()
	if p.srv != nil {
		return p.srv.Close()
	}
	return nil
}

// Register admits one turn and returns its token. Unregister when it ends;
// a token is useless afterwards.
func (p *Proxy) Register(pol Policy) string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	tok := "turn-" + hex.EncodeToString(b)
	cp := pol
	p.mu.Lock()
	p.turns[tok] = &cp
	p.mu.Unlock()
	return tok
}

// ServeUnix gives a registered turn its own socket at path (Linux: bound into
// its sandbox). Requests on it need the token all the same.
func (p *Proxy) ServeUnix(token, path string) error {
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o666); err != nil {
		ln.Close()
		return err
	}
	srv := &http.Server{Handler: p, ReadHeaderTimeout: 30 * time.Second}
	p.mu.Lock()
	p.units[token] = &unixListener{ln: ln, path: path, srv: srv}
	p.mu.Unlock()
	go func() { _ = srv.Serve(ln) }()
	return nil
}

// Unregister ends a turn's access, and closes its socket if it had one.
func (p *Proxy) Unregister(token string) {
	p.mu.Lock()
	delete(p.turns, token)
	u := p.units[token]
	delete(p.units, token)
	p.mu.Unlock()
	if u != nil {
		_ = u.srv.Close()
		_ = os.Remove(u.path)
	}
}

func (p *Proxy) lookup(token string) *Policy {
	if token == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for t, pol := range p.turns {
		if subtle.ConstantTimeCompare([]byte(t), []byte(token)) == 1 {
			return pol
		}
	}
	return nil
}

// ServeHTTP routes: the model API under APIPrefix, CONNECT and absolute-URI
// requests as a forward proxy.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodConnect:
		p.connect(w, r)
	case r.URL.IsAbs():
		p.forward(w, r)
	case strings.HasPrefix(r.URL.Path, VendorPrefix):
		p.serveVendor(w, r)
	case strings.HasPrefix(r.URL.Path, APIPrefix+"/") || r.URL.Path == APIPrefix:
		tok := r.Header.Get("X-Api-Key")
		if tok == "" {
			tok = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		}
		pol := p.lookup(tok)
		if pol == nil {
			http.Error(w, `{"type":"error","error":{"type":"authentication_error","message":"turn token not valid"}}`, http.StatusUnauthorized)
			return
		}
		if pol.Credential.Zero() {
			http.Error(w, `{"type":"error","error":{"type":"authentication_error","message":"no credential for this turn"}}`, http.StatusServiceUnavailable)
			return
		}
		if !apiPathAllowed(r.Method, strings.TrimPrefix(r.URL.Path, APIPrefix)) {
			log.Printf("egress: model API %s %s refused (workspace %s)", r.Method, r.URL.Path, pol.Workspace)
			http.Error(w, `{"type":"error","error":{"type":"permission_error","message":"only the Messages API is reachable from a sandboxed turn"}}`, http.StatusForbidden)
			return
		}
		p.api.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), policyKey{}, pol)))
	default:
		for prefix, route := range p.Routes {
			if strings.HasPrefix(r.URL.Path, prefix) {
				tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
				if tok == "" {
					tok = r.Header.Get("X-Api-Key")
				}
				pol := p.lookup(tok)
				if pol == nil {
					http.Error(w, `{"error":"turn token not valid (it ends with its turn)"}`, http.StatusUnauthorized)
					return
				}
				route(pol, w, r, strings.TrimPrefix(r.URL.Path, prefix))
				return
			}
		}
		http.NotFound(w, r)
	}
}

// apiPathAllowed is what a turn may call on the model API with the pool's
// credential. The credential is shared by every turn that draws it, so an
// API that keeps state under the key — Files, Batches, Skills, the admin
// endpoints — would let one workspace's turn list and download what another
// put there (docs/design/byo-agents.md, M3). Measured 2026-12-08: the claude
// CLI calls POST /v1/messages and nothing else through the proxy.
func apiPathAllowed(method, path string) bool {
	switch path {
	case "/v1/messages", "/v1/messages/count_tokens":
		return method == http.MethodPost
	case "/v1/models":
		return method == http.MethodGet
	}
	return method == http.MethodGet && strings.HasPrefix(path, "/v1/models/") && !strings.Contains(strings.TrimPrefix(path, "/v1/models/"), "/")
}

// proxyAuth is the turn token from Proxy-Authorization (Basic, any user).
func (p *Proxy) proxyAuth(r *http.Request) *Policy {
	h := r.Header.Get("Proxy-Authorization")
	if !strings.HasPrefix(h, "Basic ") {
		return nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(h, "Basic "))
	if err != nil {
		return nil
	}
	_, pass, _ := strings.Cut(string(raw), ":")
	return p.lookup(pass)
}

func (p *Proxy) connect(w http.ResponseWriter, r *http.Request) {
	pol := p.proxyAuth(r)
	if pol == nil {
		w.Header().Set("Proxy-Authenticate", `Basic realm="bomclaw"`)
		http.Error(w, "proxy authentication required", http.StatusProxyAuthRequired)
		return
	}
	conn, err := p.dialAllowed(r.Context(), pol, r.Host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		conn.Close()
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		conn.Close()
		return
	}
	_, _ = client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
	if buf != nil && buf.Reader.Buffered() > 0 {
		pending, _ := buf.Reader.Peek(buf.Reader.Buffered())
		_, _ = conn.Write(pending)
	}
	go pipe(conn, client)
	pipe(client, conn)
}

func pipe(dst, src net.Conn) {
	defer dst.Close()
	defer src.Close()
	_, _ = io.Copy(dst, src)
}

func (p *Proxy) forward(w http.ResponseWriter, r *http.Request) {
	pol := p.proxyAuth(r)
	if pol == nil {
		w.Header().Set("Proxy-Authenticate", `Basic realm="bomclaw"`)
		http.Error(w, "proxy authentication required", http.StatusProxyAuthRequired)
		return
	}
	host := r.URL.Host
	if r.URL.Port() == "" {
		host = net.JoinHostPort(r.URL.Hostname(), "80")
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return p.dialAllowed(ctx, pol, host)
		},
		Proxy: nil,
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	out.Header.Del("Proxy-Authorization")
	out.Header.Del("Proxy-Connection")
	resp, err := tr.RoundTrip(out)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	defer resp.Body.Close()
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// ErrBlocked is a destination the turn may not reach.
var ErrBlocked = errors.New("egress: blocked")

// dialAllowed connects to host:port if the host is on the turn's allowlist
// and none of its addresses is private. The connection goes to the address
// that was checked, so a DNS answer cannot change between check and dial.
func (p *Proxy) dialAllowed(ctx context.Context, pol *Policy, hostport string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host, port = hostport, "443"
	}
	block := func(reason, format string, a ...any) error {
		if p.OnBlocked != nil {
			p.OnBlocked(pol.Scope, strings.ToLower(strings.TrimSuffix(host, ".")), reason)
		}
		return fmt.Errorf("%w: "+format, append([]any{ErrBlocked}, a...)...)
	}
	switch {
	case pol.Mode == ModeOff:
		return nil, block(BlockOff, "this workspace has the internet turned off (%s)%s", host, settingsHint)
	case Allowed(pol.Deny, host):
		return nil, block(BlockDenied, "%s is on this workspace's deny list%s", host, settingsHint)
	case pol.Mode != ModeOpen && !Allowed(pol.Allow, host):
		return nil, block(BlockNotAllowed, "%s is not on this workspace's allowlist%s", host, settingsHint)
	}
	// A web service's other ports are not part of what was allowed (SSH,
	// SMTP, a database a CDN edge also answers on) (docs/design/byo-agents.md,
	// M2). The operator's floor: no mode lifts it.
	if port != "443" && port != "80" {
		return nil, block(BlockPort, "port %s of %s (only 443 and 80)", port, host)
	}
	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else if ips, err = p.resolve(ctx, host); err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if Private(ip) {
			return nil, block(BlockPrivate, "%s resolves to a private address", host)
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("egress: %s has no address", host)
	}
	return p.dial(ctx, "tcp", net.JoinHostPort(ips[0].String(), port))
}

// Allowed matches a host against patterns: exact, "*.example.com" for any
// subdomain (not the apex), or a CIDR ("203.0.113.0/24") for an IP literal.
func Allowed(patterns []string, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	ip := net.ParseIP(host)
	for _, p := range patterns {
		p = strings.ToLower(strings.TrimSpace(p))
		if strings.Contains(p, "/") {
			if _, n, err := net.ParseCIDR(p); err == nil && ip != nil && n.Contains(ip) {
				return true
			}
			continue
		}
		switch {
		case p == "":
		case strings.HasPrefix(p, "*."):
			if strings.HasSuffix(host, p[1:]) && host != p[2:] {
				return true
			}
		case host == p:
			return true
		}
	}
	return false
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

var privateNets = func() []*net.IPNet {
	var out []*net.IPNet
	for _, c := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.0.0.0/24", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/4", "240.0.0.0/4",
		"::1/128", "fc00::/7", "fe80::/10", "ff00::/8", "::/128",
	} {
		_, n, _ := net.ParseCIDR(c)
		out = append(out, n)
	}
	return out
}()

// Private reports an address a sandboxed turn must never reach: loopback
// (the gateway and dashboard listen there), private and carrier-grade NAT
// ranges, link-local (the VPS metadata service at 169.254.169.254).
func Private(ip net.IP) bool {
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	} else if len(ip) == net.IPv6len {
		// IPv6 forms that carry an IPv4 address the network may route to it:
		// NAT64 (64:ff9b::/96), 6to4 (2002::/16), IPv4-compatible (::/96).
		// Each is judged by the address inside. Teredo (2001::/32) tunnels
		// to an address it obfuscates: refused outright.
		switch {
		case ip[0] == 0x00 && ip[1] == 0x64 && ip[2] == 0xff && ip[3] == 0x9b && allZero(ip[4:12]):
			return Private(net.IP(ip[12:16]))
		case ip[0] == 0x20 && ip[1] == 0x02:
			return Private(net.IP(ip[2:6]))
		case allZero(ip[:12]) && !allZero(ip[12:16]) && !ip.Equal(net.IPv6loopback):
			return Private(net.IP(ip[12:16]))
		case ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x00 && ip[3] == 0x00:
			return true
		}
	}
	for _, n := range privateNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

var cidrLike = regexp.MustCompile(`^[0-9a-f.:]+/[0-9]+$`)

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// MaxPatterns caps one list an admin keeps: a list longer than this is not
// a policy anyone reads.
const MaxPatterns = 500

var hostLabel = func() func(string) bool {
	ok := func(r rune) bool { return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' }
	return func(l string) bool {
		if l == "" || len(l) > 63 || strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") {
			return false
		}
		for _, r := range l {
			if !ok(r) {
				return false
			}
		}
		return true
	}
}()

// CleanPatterns turns what an admin typed into host patterns: a name
// ("tinhte.vn"), "*.name" for its subdomains, an IP or a CIDR. A pasted URL
// is cut down to its host. Blanks and repeats go; anything else that is not
// a pattern is an error naming it.
func CleanPatterns(in []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, raw := range in {
		p := strings.ToLower(strings.TrimSpace(raw))
		if i := strings.Index(p, "://"); i >= 0 {
			p = p[i+3:]
		}
		// "a.b.c.d/nn" or "2001:db8::/32" is a CIDR; any other "/" starts the
		// path of a pasted URL.
		if i := strings.IndexAny(p, "/?#"); i >= 0 && !cidrLike.MatchString(p) {
			p = p[:i]
		}
		if h, _, err := net.SplitHostPort(p); err == nil {
			p = h
		}
		p = strings.TrimSuffix(p, ".")
		if p == "" {
			continue
		}
		valid := false
		switch {
		case strings.Contains(p, "/"):
			_, _, err := net.ParseCIDR(p)
			valid = err == nil
		case net.ParseIP(p) != nil:
			valid = true
		default:
			name := strings.TrimPrefix(p, "*.")
			labels := strings.Split(name, ".")
			valid = len(name) <= 253 && len(labels) >= 2 && !allDigits(labels[len(labels)-1])
			for _, l := range labels {
				valid = valid && hostLabel(l)
			}
		}
		if !valid {
			return nil, fmt.Errorf("%q is not a host name, *.domain, IP or CIDR", strings.TrimSpace(raw))
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	if len(out) > MaxPatterns {
		return nil, fmt.Errorf("at most %d entries in one list", MaxPatterns)
	}
	return out, nil
}
