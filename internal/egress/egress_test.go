package egress

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func newTestProxy(t *testing.T, upstream *httptest.Server) *Proxy {
	t.Helper()
	p := New()
	if upstream != nil {
		u, _ := url.Parse(upstream.URL)
		p.upstream = u
	}
	if err := p.Listen(""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

func TestModelAPISwapsTheTurnTokenForTheRealCredential(t *testing.T) {
	var got http.Header
	var path string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, path = r.Header.Clone(), r.URL.Path
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer up.Close()
	p := newTestProxy(t, up)

	tok := p.Register(Policy{Workspace: "w1", Credential: FromValue("sk-ant-api03-real")})
	req, _ := http.NewRequest("POST", "http://"+p.Addr()+APIPrefix+"/v1/messages", strings.NewReader("{}"))
	req.Header.Set("X-Api-Key", tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("api call: %v %v", resp, err)
	}
	if path != "/v1/messages" || got.Get("X-Api-Key") != "sk-ant-api03-real" || strings.Contains(fmt.Sprint(got), tok) {
		t.Fatalf("upstream saw path %q headers %v", path, got)
	}

	oat := p.Register(Policy{Credential: FromValue("sk-ant-oat01-sub")})
	req, _ = http.NewRequest("POST", "http://"+p.Addr()+APIPrefix+"/v1/messages", strings.NewReader("{}"))
	req.Header.Set("X-Api-Key", oat)
	req.Header.Set("Anthropic-Beta", "fine-grained-tool-streaming-2025-05-14")
	if _, err := http.DefaultClient.Do(req); err != nil {
		t.Fatal(err)
	}
	if got.Get("Authorization") != "Bearer sk-ant-oat01-sub" || got.Get("X-Api-Key") != "" ||
		!strings.Contains(got.Get("Anthropic-Beta"), "oauth-2025-04-20") || !strings.Contains(got.Get("Anthropic-Beta"), "fine-grained") {
		t.Fatalf("oauth upstream headers %v", got)
	}

	// A token that was never issued, or one whose turn is over, is refused.
	p.Unregister(tok)
	for _, bad := range []string{tok, "sk-ant-api03-guess", ""} {
		req, _ = http.NewRequest("POST", "http://"+p.Addr()+APIPrefix+"/v1/messages", strings.NewReader("{}"))
		req.Header.Set("X-Api-Key", bad)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("token %q: %v %v, want 401", bad, resp, err)
		}
	}
}

// The pool's key is shared by every turn that draws it, so only the Messages
// API is reachable: the Files and Batches APIs keep state under the key, and
// one workspace's turn could list and download another's (byo-agents.md, M3).
func TestModelAPIReachesOnlyTheMessagesAPI(t *testing.T) {
	var hits []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.Method+" "+r.URL.Path)
		fmt.Fprint(w, `{}`)
	}))
	defer up.Close()
	p := newTestProxy(t, up)
	tok := p.Register(Policy{Workspace: "w1", Credential: FromValue("sk-ant-api03-real")})
	do := func(method, path string) int {
		req, _ := http.NewRequest(method, "http://"+p.Addr()+APIPrefix+path, strings.NewReader("{}"))
		req.Header.Set("X-Api-Key", tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, ok := range [][2]string{{"POST", "/v1/messages"}, {"POST", "/v1/messages/count_tokens"}, {"GET", "/v1/models"}, {"GET", "/v1/models/claude-haiku-5-5"}} {
		if c := do(ok[0], ok[1]); c != http.StatusOK {
			t.Errorf("%s %s: %d", ok[0], ok[1], c)
		}
	}
	for _, bad := range [][2]string{{"GET", "/v1/files"}, {"GET", "/v1/files/file_1/content"}, {"POST", "/v1/messages/batches"},
		{"GET", "/v1/messages/batches/b1/results"}, {"GET", "/v1/organizations/me"}, {"GET", "/v1/skills"}, {"DELETE", "/v1/models"}, {"GET", "/v1/messages/../files"}} {
		if c := do(bad[0], bad[1]); c != http.StatusForbidden && c != http.StatusNotFound && c != http.StatusMovedPermanently {
			t.Errorf("%s %s reached upstream: %d", bad[0], bad[1], c)
		}
	}
	for _, h := range hits {
		if strings.Contains(h, "files") || strings.Contains(h, "batches") || strings.Contains(h, "organizations") || strings.Contains(h, "skills") || strings.HasPrefix(h, "DELETE") {
			t.Errorf("upstream saw %s", h)
		}
	}
}

func connect(t *testing.T, addr, target, token string) (int, net.Conn) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	auth := ""
	if token != "" {
		auth = "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x:"+token)) + "\r\n"
	}
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n%s\r\n", target, target, auth)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, c
}

func TestConnectHonoursAllowlistAndBlocksPrivateAddresses(t *testing.T) {
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "hello") }))
	defer echo.Close()
	p := newTestProxy(t, nil)
	// Pretend DNS: github.com is public, evil.example points at the metadata
	// service, and every allowed public dial lands on the echo server.
	p.resolve = func(ctx context.Context, host string) ([]net.IP, error) {
		switch host {
		case "github.com":
			return []net.IP{net.ParseIP("140.82.112.3")}, nil
		case "rebind.github.com":
			return []net.IP{net.ParseIP("169.254.169.254")}, nil
		}
		return nil, fmt.Errorf("no such host")
	}
	echoAddr := echo.Listener.Addr().String()
	p.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return net.Dial("tcp", echoAddr)
	}
	tok := p.Register(Policy{Allow: []string{"github.com", "*.github.com"}})

	code, c := connect(t, p.Addr(), "github.com:443", tok)
	if code != 200 {
		t.Fatalf("allowed host: %d", code)
	}
	fmt.Fprint(c, "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	body, _ := io.ReadAll(c)
	if !strings.Contains(string(body), "hello") {
		t.Fatalf("tunnel body %q", body)
	}
	c.Close()

	for target, want := range map[string]int{
		"evil.example:443":      http.StatusForbidden, // not allowed
		"rebind.github.com:443": http.StatusForbidden, // allowed name, private address
		"127.0.0.1:18789":       http.StatusForbidden, // the gateway
		"169.254.169.254:80":    http.StatusForbidden, // metadata
		"github.com:22":         http.StatusForbidden, // allowed name, not a web port (M2)
		"github.com:5432":       http.StatusForbidden,
	} {
		if code, c := connect(t, p.Addr(), target, tok); code != want {
			t.Errorf("%s: %d, want %d", target, code, want)
		} else {
			c.Close()
		}
	}
	if code, c := connect(t, p.Addr(), "github.com:443", ""); code != http.StatusProxyAuthRequired {
		t.Errorf("no token: %d", code)
	} else {
		c.Close()
	}
}

func TestUnixSocketPerTurn(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }))
	defer up.Close()
	p := newTestProxy(t, up)
	tok := p.Register(Policy{Credential: FromValue("sk-ant-api03-x")})
	sock := filepath.Join(t.TempDir(), "p.sock")
	if err := p.ServeUnix(tok, sock); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return net.Dial("unix", sock)
	}}}
	req, _ := http.NewRequest("POST", "http://turn"+APIPrefix+"/v1/messages", nil)
	req.Header.Set("X-Api-Key", tok)
	resp, err := client.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("over the socket: %v %v", resp, err)
	}
	p.Unregister(tok)
	if _, err := net.Dial("unix", sock); err == nil {
		t.Fatal("the socket must be gone with the turn")
	}
}

func TestAllowedAndPrivate(t *testing.T) {
	pats := []string{"github.com", "*.npmjs.org"}
	for host, want := range map[string]bool{
		"github.com": true, "GitHub.com.": true, "api.github.com": false,
		"registry.npmjs.org": true, "npmjs.org": false, "evilnpmjs.org": false,
	} {
		if Allowed(pats, host) != want {
			t.Errorf("Allowed(%s) != %v", host, want)
		}
	}
	for ip, want := range map[string]bool{
		"10.1.2.3": true, "172.20.0.1": true, "192.168.1.1": true, "127.0.0.1": true,
		"169.254.169.254": true, "::1": true, "fd00::1": true, "100.64.1.1": true,
		"8.8.8.8": false, "140.82.112.3": false, "2606:4700::1111": false,
		// IPv6 that carries an IPv4 address (byo-agents.md, L2).
		"64:ff9b::a9fe:a9fe": true, "64:ff9b::808:808": false, "2002:a9fe:a9fe::1": true,
		"2002:808:808::1": false, "::a9fe:a9fe": true, "::ffff:169.254.169.254": true,
		"2001:0:4136:e378::1": true,
	} {
		if Private(net.ParseIP(ip)) != want {
			t.Errorf("Private(%s) != %v", ip, want)
		}
	}
}
