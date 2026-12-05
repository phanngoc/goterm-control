package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/egress"
	"github.com/ngocp/goterm-control/internal/gateway"
)

// TestMCPRouteIsScopedToTheTurnsWorkspace drives /mcp/publish the way a
// sandboxed CLI does and asks about another workspace's project.
func TestMCPRouteIsScopedToTheTurnsWorkspace(t *testing.T) {
	dir := t.TempDir()
	db, err := coord.Open(filepath.Join(dir, "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	an, _ := db.CreateAccount(coord.NewAccount{Username: "an", PasswordHash: "x"})
	binh, _ := db.CreateAccount(coord.NewAccount{Username: "binh", PasswordHash: "x"})
	acme, _ := db.CreateWorkspace("Acme", "", an.ID)
	other, _ := db.CreateWorkspace("Other", "", binh.ID)
	coord.CustomerProjectsRoot = func(ws string) string { return filepath.Join(dir, ws, "projects") }
	defer func() { coord.CustomerProjectsRoot = nil }()
	mine, err := db.CreateProjectIn(acme.ID, "shop", "", an.ID, dir, []coord.Member{{Kind: coord.MemberUser, ID: an.ID}})
	if err != nil {
		t.Fatal(err)
	}
	theirs, _ := db.CreateProjectIn(other.ID, "secret", "", binh.ID, dir, []coord.Member{{Kind: coord.MemberUser, ID: binh.ID}})
	if !strings.HasPrefix(mine.Workspace, filepath.Join(dir, acme.ID, "projects")) {
		t.Fatalf("a customer's project folder is %s, want it under its sandbox root", mine.Workspace)
	}

	p := egress.New()
	p.Routes = sandboxRoutes(db, gateway.NewEnvManager(db, nil), nil, nil, "https://x")
	srv := httptest.NewServer(p)
	defer srv.Close()
	tok := p.Register(egress.Policy{Scope: egress.Scope{Workspace: acme.ID, Channel: mine.ID, Requester: an.ID}})

	callTool := func(token, name string, args map[string]any) string {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": name, "arguments": args}})
		req, _ := http.NewRequest("POST", srv.URL+"/mcp/publish", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return resp.Status
		}
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		b, _ := json.Marshal(out)
		return string(b)
	}
	if got := callTool(tok, "publish_history", map[string]any{}); !strings.Contains(got, "No deployments") && !strings.Contains(got, mine.ID) {
		t.Fatalf("own project: %s", got)
	}
	got := callTool(tok, "publish_history", map[string]any{"project": theirs.ID})
	if !strings.Contains(got, `"isError":true`) || !strings.Contains(got, "no project room") {
		t.Fatalf("another workspace's project was reachable: %s", got)
	}
	if got := callTool("turn-made-up", "publish_history", map[string]any{}); !strings.Contains(got, "401") {
		t.Fatalf("a made-up token: %s", got)
	}
	p.Unregister(tok)
	if got := callTool(tok, "publish_history", map[string]any{}); !strings.Contains(got, "401") {
		t.Fatalf("a finished turn's token: %s", got)
	}
}
