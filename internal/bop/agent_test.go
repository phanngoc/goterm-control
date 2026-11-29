package bop

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/mcpserver"
)

func agentTools(t *testing.T, s *Store, member map[string]string) map[string]mcpserver.Tool {
	tools := AgentTools(s, AgentActor("bomclaw", func(kind, id string) (map[string]string, error) {
		if kind != "agent" || id != "bomclaw" {
			return nil, nil
		}
		return member, nil
	}))
	out := map[string]mcpserver.Tool{}
	for _, tl := range tools {
		out[tl.Name] = tl
	}
	return out
}

func call(t *testing.T, tools map[string]mcpserver.Tool, name string, args any) (string, error) {
	t.Helper()
	b, _ := json.Marshal(args)
	return tools[name].Run(context.Background(), b)
}

func TestAgentWorksThroughTheSameRules(t *testing.T) {
	s := supportDesk(t)
	tools := agentTools(t, s, map[string]string{"ws1": "member"})

	out, err := call(t, tools, "bop_schema", map[string]any{})
	if err != nil || !strings.Contains(out, `"support"`) || !strings.Contains(out, `"http"`) {
		t.Fatalf("schema: %v %.200s", err, out)
	}
	out, err = call(t, tools, "bop_create", map[string]any{"object": "ticket", "values": map[string]any{"subject": "Printer on fire"}})
	if err != nil {
		t.Fatal(err)
	}
	var r Record
	json.Unmarshal([]byte(out), &r)
	if r.CreatedBy != "agent:bomclaw" {
		t.Fatalf("created by %q", r.CreatedBy)
	}
	// No back door: status only through a transition, guards apply.
	if _, err := call(t, tools, "bop_update", map[string]any{"record": r.ID, "values": map[string]any{"status": "closed"}}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("agent set status directly: %v", err)
	}
	if _, err := call(t, tools, "bop_transition", map[string]any{"record": r.ID, "transition": "close"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("agent ran an admin transition: %v", err)
	}
	out, _ = call(t, tools, "bop_transition", map[string]any{"record": r.ID, "available": true})
	if !strings.Contains(out, `"start"`) || strings.Contains(out, `"close"`) {
		t.Fatalf("available: %s", out)
	}
	if _, err := call(t, tools, "bop_transition", map[string]any{"record": r.ID, "transition": "start"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, tools, "bop_note", map[string]any{"record": r.ID, "title": "Why", "body": "Customer called twice"}); err != nil {
		t.Fatal(err)
	}
	out, _ = call(t, tools, "bop_context", map[string]any{"record": r.ID})
	if !strings.Contains(out, "Customer called twice") || !strings.Contains(out, `"assignee": "bomclaw"`) {
		t.Fatalf("context: %.400s", out)
	}
	out, _ = call(t, tools, "bop_query", map[string]any{"query": map[string]any{"object": "ticket",
		"filter": map[string]any{"attr": "status", "op": "category", "value": "in_progress"}}})
	if !strings.Contains(out, "Printer on fire") {
		t.Fatalf("query: %.300s", out)
	}
	if out, _ := call(t, tools, "bop_search", map[string]any{"q": "printer"}); !strings.Contains(out, r.ID) {
		t.Fatalf("search: %s", out)
	}
	for _, name := range []string{"bop_delete", "bop_dispatch", "bop_define"} {
		if _, ok := tools[name]; ok {
			t.Errorf("agents must not have %s", name)
		}
	}
}

func TestAgentWorkspaceResolution(t *testing.T) {
	s := supportDesk(t)
	if _, err := call(t, agentTools(t, s, nil), "bop_schema", map[string]any{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("agent in no workspace: %v", err)
	}
	two := agentTools(t, s, map[string]string{"ws1": "member", "ws2": "admin"})
	if _, err := call(t, two, "bop_schema", map[string]any{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("ambiguous workspace: %v", err)
	}
	if _, err := call(t, two, "bop_schema", map[string]any{"workspace": "ws9"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("workspace it is not in: %v", err)
	}
	out, err := call(t, two, "bop_query", map[string]any{"workspace": "ws2", "query": map[string]any{"object": "ticket"}})
	if err == nil || strings.Contains(out, "Printer") {
		t.Fatalf("ws2 has no tickets object: %v %s", err, out)
	}
}

func TestMCPServerSendsInstructions(t *testing.T) {
	srv := &mcpserver.Server{Name: "x", Version: "1", Instructions: AgentInstructions}
	var out strings.Builder
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}` + "\n")
	srv.Serve(context.Background(), in, &out)
	if !strings.Contains(out.String(), `"instructions"`) || !strings.Contains(out.String(), "bop_context") {
		t.Fatalf("initialize: %.300s", out.String())
	}
}
