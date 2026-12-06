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

// TestWikiMCPIsTheTurnsOwnRoom drives /mcp/wiki as a sandboxed CLI does: the
// turn's room is read and written; another room — even in the same
// workspace — is not.
func TestWikiMCPIsTheTurnsOwnRoom(t *testing.T) {
	dir := t.TempDir()
	db, err := coord.Open(filepath.Join(dir, "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	an, _ := db.CreateAccount(coord.NewAccount{Username: "an", PasswordHash: "x"})
	acme, _ := db.CreateWorkspace("Acme", "", an.ID)
	coord.CustomerProjectsRoot = func(ws string) string { return filepath.Join(dir, ws, "projects") }
	defer func() { coord.CustomerProjectsRoot = nil }()
	members := []coord.Member{{Kind: coord.MemberUser, ID: an.ID}}
	mine, err := db.CreateProjectIn(acme.ID, "shop", "", an.ID, dir, members)
	if err != nil {
		t.Fatal(err)
	}
	sibling, _ := db.CreateProjectIn(acme.ID, "hr", "", an.ID, dir, members)
	db.WriteWiki(sibling.ID, "salaries.md", "# Lương\n\nbí mật", "", "x")

	p := egress.New()
	p.Routes = sandboxRoutes(db, gateway.NewEnvManager(db, nil), nil, nil, "https://x")
	srv := httptest.NewServer(p)
	defer srv.Close()
	tok := p.Register(egress.Policy{Scope: egress.Scope{Workspace: acme.ID, Channel: mine.ID, Agent: "bomclaw", Requester: an.ID}})
	call := func(name string, args map[string]any) string {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": name, "arguments": args}})
		req, _ := http.NewRequest("POST", srv.URL+"/mcp/wiki", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		b, _ := json.Marshal(out)
		return string(b)
	}

	if got := call("wiki_write", map[string]any{"path": "docs/a.md", "body": "# A\n\nvề giá bán, xem [[docs/b]]"}); !strings.Contains(got, "saved docs/a.md") {
		t.Fatalf("write: %s", got)
	}
	if info, _ := db.WikiInfo(mine.ID, "docs/a.md"); info.UpdatedBy != "bomclaw" {
		t.Errorf("saved by %q, want the turn's agent", info.UpdatedBy)
	}
	if got := call("wiki_search", map[string]any{"query": "gia ban"}); !strings.Contains(got, "docs/a.md") {
		t.Fatalf("search: %s", got)
	}
	if got := call("wiki_backlinks", map[string]any{"path": "docs/a.md"}); !strings.Contains(got, "docs/b.md (no such page yet)") {
		t.Fatalf("backlinks: %s", got)
	}
	for _, tool := range []string{"wiki_read", "wiki_search", "wiki_list"} {
		got := call(tool, map[string]any{"channel": sibling.ID, "path": "salaries.md", "query": "lương"})
		if !strings.Contains(got, `"isError":true`) || strings.Contains(got, "bí mật") {
			t.Fatalf("%s reached another room: %s", tool, got)
		}
	}
}
