package egress

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/providers"
)

// Another provider's calls go through the proxy too: the turn sends its
// token, the provider gets its real key the way it wants it, and a turn with
// no key for that provider — or no valid token — gets nothing.
func TestVendorCallsCarryTheRealKey(t *testing.T) {
	var gotAuth, gotPath string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		io.WriteString(w, `{"data":[]}`)
	}))
	defer up.Close()
	old := VendorBase
	VendorBase = func(p providers.Provider) string { return up.URL + "/v1" }
	defer func() { VendorBase = old }()

	p := newTestProxy(t, nil)
	tok := p.Register(Policy{Credential: Credential{Vendors: map[string]string{"deepseek": "sk-real-deepseek"}}})
	call := func(path, token string) int {
		req, _ := http.NewRequest(http.MethodGet, "http://"+p.Addr()+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := call("/v/deepseek/models", tok); code != 200 || gotAuth != "Bearer sk-real-deepseek" || gotPath != "/v1/models" {
		t.Fatalf("code %d auth %q path %q", code, gotAuth, gotPath)
	}
	if strings.Contains(gotAuth, tok) {
		t.Fatal("the turn token reached the provider")
	}
	if code := call("/v/moonshot/models", tok); code != http.StatusServiceUnavailable {
		t.Fatalf("a provider with no key in this turn: %d", code)
	}
	if code := call("/v/deepseek/models", "not-a-token"); code != http.StatusUnauthorized {
		t.Fatalf("a bad token: %d", code)
	}
	if code := call("/v/anthropic/models", tok); code != http.StatusNotFound {
		t.Fatalf("anthropic goes through /anthropic, not /v/: %d", code)
	}
}
