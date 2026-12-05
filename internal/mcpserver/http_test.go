package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServeHTTP(t *testing.T) {
	s := &Server{Name: "t", Version: "1", Tools: []Tool{{Name: "echo", Run: func(ctx context.Context, a json.RawMessage) (string, error) {
		return "got " + string(a), nil
	}}}}
	srv := httptest.NewServer(s)
	defer srv.Close()
	post := func(body string) (*http.Response, map[string]any) {
		resp, err := http.Post(srv.URL, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}
	if _, out := post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`); out["result"] == nil {
		t.Fatalf("initialize: %v", out)
	}
	if resp, _ := post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("notification: %d", resp.StatusCode)
	}
	_, out := post(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{"x":1}}}`)
	b, _ := json.Marshal(out)
	if !strings.Contains(string(b), `got {\"x\":1}`) {
		t.Fatalf("tools/call: %s", b)
	}
	if resp, err := http.Get(srv.URL); err != nil || resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %v %v", resp, err)
	}
}
