package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/connectgw"
	"github.com/ngocp/goterm-control/internal/connectors"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/vault"
)

type failRT struct{}

func (failRT) RoundTrip(*http.Request) (*http.Response, error) { return nil, errors.New("offline") }

func TestConnectionsRPCNamesBindsAndLogs(t *testing.T) {
	db := testCoordDB(t)
	t.Setenv("BOMCLAW_VAULT_KEY", "")
	v, err := vault.Beside(filepath.Join(t.TempDir(), "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	old := connectors.HTTPClient
	connectors.HTTPClient = &http.Client{Transport: failRT{}}
	defer func() { connectors.HTTPClient = old }()
	deps := Deps{Coord: db, Connect: connectgw.New(db, v, func(string) string { return "" }, t.TempDir())}

	an, _ := db.CreateAccount(coord.NewAccount{Username: "an", Email: "an@acme.vn", PasswordHash: "x"})
	bo, _ := db.CreateAccount(coord.NewAccount{Username: "bo", Email: "bo@acme.vn", PasswordHash: "x"})
	acme, _ := db.CreateWorkspace("Acme", "", an.ID)
	_ = db.AddWorkspaceMember(acme.ID, coord.MemberUser, bo.ID, coord.RoleMember)
	shop, _ := db.CreateChannelIn(acme.ID, "shop", coord.ChannelPublic, "", an.ID, nil)
	admin := auth.WithIdentity(context.Background(), &auth.Identity{AccountID: an.ID, WorkspaceID: acme.ID, Role: coord.RoleOwner})
	member := auth.WithIdentity(context.Background(), &auth.Identity{AccountID: bo.ID, WorkspaceID: acme.ID, Role: coord.RoleMember})
	rpc := func(ctx context.Context, fn func(context.Context, Deps, json.RawMessage) (json.RawMessage, error), p any) (map[string]any, error) {
		b, _ := json.Marshal(p)
		out, err := fn(ctx, deps, b)
		if err != nil {
			return nil, err
		}
		var m map[string]any
		_ = json.Unmarshal(out, &m)
		return m, nil
	}

	res, err := rpc(admin, handleConnectionCreate, map[string]any{"connector": "stripe", "values": map[string]string{"STRIPE_SECRET_KEY": "sk_test_123"}, "project": shop.ID})
	if err != nil {
		t.Fatal(err)
	}
	if res["name"] != "stripe-test" || res["bind_error"] != nil {
		t.Fatalf("create: %+v", res)
	}
	if _, err := rpc(admin, handleConnectionCreate, map[string]any{"connector": "stripe", "name": "stripe", "values": map[string]string{"STRIPE_SECRET_KEY": "sk_live_1"}}); err == nil {
		t.Fatal("a connector id was accepted as a name")
	}
	// A member makes no workspace connection, binds nothing, sets no env delivery.
	if _, err := rpc(member, handleConnectionCreate, map[string]any{"connector": "stripe", "values": map[string]string{"STRIPE_SECRET_KEY": "sk_live_1"}}); err == nil {
		t.Fatal("a member made a workspace connection")
	}
	id := res["id"].(string)
	if _, err := rpc(member, handleConnectionBind, map[string]any{"project": shop.ID, "env": "prod", "connection": "stripe-test"}); err == nil {
		t.Fatal("a member bound a connection")
	}
	if _, err := rpc(admin, handleConnectionBind, map[string]any{"project": shop.ID, "env": "prod", "connection": "stripe-test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rpc(admin, handleConnectionUpdate, map[string]any{"id": id, "name": "pay-sandbox", "delivery": "env"}); err != nil {
		t.Fatal(err)
	}
	if c, _ := db.GetConnection(id); c.Name != "pay-sandbox" || c.Delivery != coord.DeliveryEnv {
		t.Fatalf("update: %+v", c)
	}
	if _, err := rpc(admin, handleConnectionRotate, map[string]any{"id": id, "values": map[string]string{"STRIPE_SECRET_KEY": "sk_test_456"}}); err != nil {
		t.Fatal(err)
	}
	if vals, _ := v.Get(id); vals["STRIPE_SECRET_KEY"] != "sk_test_456" {
		t.Fatal("rotate did not replace the value")
	}
	list, err := rpc(admin, handleConnectionsList, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(list)
	if strings.Contains(string(b), "sk_test_456") || strings.Contains(string(b), "sk_test_123") {
		t.Fatal("a value came back in connections.list")
	}
	if bs, _ := list["bindings"].([]any); len(bs) != 2 {
		t.Fatalf("bindings: %+v", list["bindings"])
	}
	ev, _ := rpc(admin, handleConnectionEvents, map[string]any{})
	got := map[string]bool{}
	for _, e := range ev["events"].([]any) {
		got[e.(map[string]any)["action"].(string)] = true
	}
	for _, want := range []string{"create", "bind", "rename", "delivery", "rotate"} {
		if !got[want] {
			t.Errorf("no %s event: %v", want, got)
		}
	}
}
