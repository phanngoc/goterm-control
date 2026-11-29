package gateway

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/bop"
	"github.com/ngocp/goterm-control/internal/coord"
)

// Every bop.* method is a member method answered by the dashboard: missing
// from either list, a member gets "for the operator" or the call is relayed
// to an agent that has no store.
func TestBOPMethodsAreMemberAndDetached(t *testing.T) {
	for _, m := range bopMethods {
		if !memberMethods[m] || !DetachedMethods[m] {
			t.Errorf("%s: member=%v detached=%v", m, memberMethods[m], DetachedMethods[m])
		}
	}
}

func TestBOPOverRPCIsScopedByIdentity(t *testing.T) {
	s, err := bop.Open(filepath.Join(t.TempDir(), "bop.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	deps := Deps{BOP: s, Coord: testCoordDB(t)}
	as := func(ws, id, role string) context.Context {
		return auth.WithIdentity(context.Background(), &auth.Identity{AccountID: id, WorkspaceID: ws, Role: role})
	}
	owner, member, stranger := as("acme", "an", coord.RoleOwner), as("acme", "binh", coord.RoleMember), as("beta", "chi", coord.RoleOwner)
	call := func(ctx context.Context, method string, params any) (map[string]any, error) {
		raw, _ := json.Marshal(params)
		if err := Authorize(deps, auth.IdentityFrom(ctx), method, raw); err != nil {
			return nil, err
		}
		out, err := handleBOP(ctx, deps, method, raw)
		if err != nil {
			return nil, err
		}
		var m map[string]any
		json.Unmarshal(out, &m)
		return m, nil
	}

	if _, err := call(member, "bop.apps.install", map[string]any{"slug": "support"}); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("member installed an app: %v", err)
	}
	if _, err := call(owner, "bop.apps.install", map[string]any{"slug": "support"}); err != nil {
		t.Fatal(err)
	}
	tk, err := call(member, "bop.records.create", map[string]any{"object": "ticket", "values": map[string]any{"subject": "Broken"}})
	if err != nil {
		t.Fatal(err)
	}
	if tk["created_by"] != "user:binh" {
		t.Fatalf("created_by = %v", tk["created_by"])
	}
	id := tk["id"].(string)
	if _, err := call(member, "bop.transitions.run", map[string]any{"transition": map[string]any{"record": id, "transition": "start"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(stranger, "bop.records.get", map[string]any{"id": id}); err == nil {
		t.Fatal("another workspace read the ticket")
	}
	res, err := call(stranger, "bop.schema", nil)
	if err != nil || len(res["objects"].([]any)) != 0 {
		t.Fatalf("another workspace saw the schema: %v %v", err, res)
	}
	board, err := call(member, "bop.views.run", map[string]any{"slug": "triage"})
	if err != nil || board["total"].(float64) != 1 {
		t.Fatalf("triage board: %v %v", err, board)
	}
	if _, err := call(member, "bop.nope", nil); err == nil {
		t.Fatal("unknown bop method accepted")
	}
	// No workspace at all.
	if _, err := handleBOP(as("", "x", ""), deps, "bop.schema", nil); err == nil {
		t.Fatal("identity without a workspace was served")
	}
}
