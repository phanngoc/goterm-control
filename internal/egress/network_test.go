package egress

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
)

// The workspace's mode decides what a turn reaches; the floor (private
// addresses, web ports) holds in every mode, and every refusal is reported
// with the scope that made it.
func TestNetworkModes(t *testing.T) {
	p := New()
	p.resolve = func(ctx context.Context, host string) ([]net.IP, error) {
		if host == "evil-rebind.example" {
			return []net.IP{net.ParseIP("169.254.169.254")}, nil
		}
		return []net.IP{net.ParseIP("203.0.113.7")}, nil
	}
	dialed := ""
	p.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialed = addr
		c, s := net.Pipe()
		s.Close()
		return c, nil
	}
	type block struct{ ws, host, reason string }
	var blocks []block
	p.OnBlocked = func(sc Scope, host, reason string) { blocks = append(blocks, block{sc.Workspace, host, reason}) }

	open := &Policy{Mode: ModeOpen, Deny: []string{"*.casino.example"}, Scope: Scope{Workspace: "w1"}}
	list := &Policy{Mode: ModeAllowlist, Allow: append(append([]string{}, DefaultAllow...), "tinhte.vn", "198.51.100.0/24"), Deny: []string{"gist.github.com"}, Scope: Scope{Workspace: "w2"}}
	off := &Policy{Mode: ModeOff, Allow: DefaultAllow, Scope: Scope{Workspace: "w3"}}
	legacy := &Policy{Allow: DefaultAllow, Scope: Scope{Workspace: "w4"}} // "" = allowlist

	for _, c := range []struct {
		pol    *Policy
		dest   string
		reason string // "" = allowed
	}{
		{open, "tinhte.vn:443", ""},
		{open, "news.ycombinator.com:80", ""},
		{open, "www.casino.example:443", BlockDenied},
		{open, "tinhte.vn:22", BlockPort},
		{open, "evil-rebind.example:443", BlockPrivate},
		{open, "10.0.0.5:443", BlockPrivate},
		{list, "tinhte.vn:443", ""},
		{list, "registry.npmjs.org:443", ""},
		{list, "198.51.100.9:443", ""},
		{list, "vnexpress.net:443", BlockNotAllowed},
		{list, "gist.github.com:443", BlockDenied},
		{off, "github.com:443", BlockOff},
		{off, "tinhte.vn:443", BlockOff},
		{legacy, "github.com:443", ""},
		{legacy, "tinhte.vn:443", BlockNotAllowed},
	} {
		blocks, dialed = nil, ""
		conn, err := p.dialAllowed(context.Background(), c.pol, c.dest)
		if c.reason == "" {
			if err != nil || dialed == "" {
				t.Errorf("%s %s: refused: %v", c.pol.Mode, c.dest, err)
				continue
			}
			conn.Close()
			if len(blocks) != 0 {
				t.Errorf("%s %s: allowed but reported %v", c.pol.Mode, c.dest, blocks)
			}
			continue
		}
		if err == nil {
			conn.Close()
			t.Errorf("%s %s: reached, want %s", c.pol.Mode, c.dest, c.reason)
			continue
		}
		if !errors.Is(err, ErrBlocked) {
			t.Errorf("%s %s: %v is not ErrBlocked", c.pol.Mode, c.dest, err)
		}
		host, _, _ := net.SplitHostPort(c.dest)
		if len(blocks) != 1 || blocks[0] != (block{c.pol.Scope.Workspace, host, c.reason}) {
			t.Errorf("%s %s: reported %v, want %s", c.pol.Mode, c.dest, blocks, c.reason)
		}
		// A refusal the policy can lift says where; the floor does not.
		hint := strings.Contains(err.Error(), "/app/admin/network")
		if want := c.reason != BlockPort && c.reason != BlockPrivate; hint != want {
			t.Errorf("%s %s: hint %v in %q", c.pol.Mode, c.dest, hint, err)
		}
	}
}

func TestAllowedCIDR(t *testing.T) {
	pats := []string{"203.0.113.0/24", "example.com"}
	if !Allowed(pats, "203.0.113.200") || Allowed(pats, "203.0.114.1") || Allowed(pats, "203.0.113.0.evil.com") {
		t.Error("CIDR patterns match only IP literals inside the range")
	}
	if !Allowed(pats, "EXAMPLE.com.") {
		t.Error("exact names still match, case and trailing dot aside")
	}
}

func TestCleanPatterns(t *testing.T) {
	got, err := CleanPatterns([]string{" https://TinhTe.vn/forum?x=1 ", "*.npmjs.org", "", "tinhte.vn", "api.example.com:443",
		"203.0.113.0/24", "2001:db8::1", "example.com."})
	want := []string{"tinhte.vn", "*.npmjs.org", "api.example.com", "203.0.113.0/24", "2001:db8::1", "example.com"}
	if err != nil || strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v %v, want %v", got, err, want)
	}
	for _, bad := range []string{"*", "localhost", "a..b", "bad_host.com", "*.*.com", "-x.com", "300.1.1.1/8", "10.0.0.300"} {
		if _, err := CleanPatterns([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
