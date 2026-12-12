package sandbox

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/egress"
)

// An operator's host turn reaches the gateway's routes on the proxy with its
// token, and only while the turn lasts.
func TestHostTokenReachesRoutesUntilDone(t *testing.T) {
	var seen egress.Scope
	m, err := New(Config{Enabled: true, Root: t.TempDir(), Routes: map[string]egress.Route{
		"/connect/": func(pol *egress.Policy, w http.ResponseWriter, r *http.Request, rest string) {
			seen = pol.Scope
			io.WriteString(w, "ok "+rest)
		},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	env, done := m.HostToken(egress.Scope{Workspace: "w_default", Channel: "ch_shop"})
	vars := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		vars[k] = v
	}
	get := func() (int, string) {
		req, _ := http.NewRequest("GET", vars["BOMCLAW_CONNECT_URL"]+"/stripe/v1/x", nil)
		req.Header.Set("Authorization", "Bearer "+vars["BOMCLAW_TURN_TOKEN"])
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := get(); code != 200 || body != "ok stripe/v1/x" || seen.Channel != "ch_shop" {
		t.Fatalf("with the token: %d %q %+v", code, body, seen)
	}
	done()
	if code, _ := get(); code != http.StatusUnauthorized {
		t.Fatalf("after the turn: %d", code)
	}
}
