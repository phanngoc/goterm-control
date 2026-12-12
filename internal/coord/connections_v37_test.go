package coord

import (
	"errors"
	"testing"
)

func TestConnectionNamesBindingsAndResolve(t *testing.T) {
	db := testDB(t)
	an := mustAccount(t, db, "an", "")
	acme, _ := db.CreateWorkspace("Acme", "", an.ID)
	shop, err := db.CreateChannelIn(acme.ID, "shop", "project", "", an.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := db.CreateChannelIn(acme.ID, "blog", "project", "", an.ID, nil)

	live, err := db.CreateConnection(Connection{WorkspaceID: acme.ID, Connector: "stripe", Kind: ConnWorkspace, Share: ShareWorkspace, AccountHint: "acct_1 · live"})
	if err != nil {
		t.Fatal(err)
	}
	if live.Name != "stripe-live" || !live.IsDefault || live.Delivery != DeliveryProxy {
		t.Fatalf("first connection: %+v", live)
	}
	test, _ := db.CreateConnection(Connection{WorkspaceID: acme.ID, Connector: "stripe", Kind: ConnWorkspace, Share: ShareList, ShareWith: []string{shop.ID}, AccountHint: "acct_1 · test"})
	if test.Name != "stripe-test" || test.IsDefault {
		t.Fatalf("second connection: %+v", test)
	}
	dup, _ := db.CreateConnection(Connection{WorkspaceID: acme.ID, Connector: "stripe", Kind: ConnWorkspace, AccountHint: "test"})
	if dup.Name != "stripe-test-2" {
		t.Fatalf("numbered name: %q", dup.Name)
	}
	if err := db.RenameConnection(dup.ID, "stripe-test"); err == nil {
		t.Fatal("a taken name was accepted")
	}
	if err := db.RenameConnection(dup.ID, "Bad Name"); err == nil {
		t.Fatal("an invalid name was accepted")
	}

	// No binding: the default.
	prev := Scope{Workspace: acme.ID, Channel: shop.ID, Via: "turn", Env: EnvPreview}
	if c, err := db.ResolveConnection(prev, "stripe"); err != nil || c.ID != live.ID {
		t.Fatalf("default: %v %v", c, err)
	}
	// Bind test for preview: preview gets test, prod still the default.
	if _, err := db.BindConnection(shop.ID, EnvPreview, test.ID, an.ID, "agent"); err != nil {
		t.Fatal(err)
	}
	if c, _ := db.ResolveConnection(prev, "stripe"); c == nil || c.ID != test.ID {
		t.Fatalf("preview binding not used: %v", c)
	}
	prod := Scope{Workspace: acme.ID, Channel: shop.ID, Via: "app", Env: EnvProd}
	if c, _ := db.ResolveConnection(prod, "stripe"); c == nil || c.ID != live.ID {
		t.Fatalf("prod: %v", c)
	}
	// An explicit name.
	if c, err := db.ResolveConnection(prod, "stripe-test"); err != nil || c.ID != test.ID {
		t.Fatalf("by name: %v %v", c, err)
	}
	// stripe-test is shared with shop only: blog may neither bind nor name it.
	if _, err := db.BindConnection(other.ID, EnvAll, test.ID, an.ID, ""); !errors.Is(err, ErrNotShared) {
		t.Fatalf("bind of an unshared connection: %v", err)
	}
	if _, err := db.ResolveConnection(Scope{Workspace: acme.ID, Channel: other.ID, Via: "app", Env: EnvProd}, "stripe-test"); err == nil {
		t.Fatal("an unshared connection resolved by name")
	}
	// Another workspace's name never resolves.
	bo := mustAccount(t, db, "bo", "")
	beta, _ := db.CreateWorkspace("Beta", "", bo.ID)
	if _, err := db.ResolveConnection(Scope{Workspace: beta.ID, Via: "turn"}, "stripe-live"); err == nil {
		t.Fatal("cross-workspace name resolved")
	}
	// Default moves; deleting a connection drops its bindings.
	if err := db.SetConnectionDefault(dup.ID); err != nil {
		t.Fatal(err)
	}
	if c, _ := db.GetConnection(live.ID); c.IsDefault {
		t.Fatal("two defaults")
	}
	if err := db.DeleteConnection(test.ID); err != nil {
		t.Fatal(err)
	}
	if bs, _ := db.ProjectBindings(shop.ID); len(bs) != 0 {
		t.Fatalf("bindings left: %+v", bs)
	}
	if err := db.SetConnectionDelivery(live.ID, DeliveryEnv); err != nil {
		t.Fatal(err)
	}
}

func TestConnectionRequestsAndEvents(t *testing.T) {
	db := testDB(t)
	an := mustAccount(t, db, "an", "")
	acme, _ := db.CreateWorkspace("Acme", "", an.ID)
	r1, err := db.RequestConnection(ConnectionRequest{WorkspaceID: acme.ID, ChannelID: "ch_a", Connector: "resend", Why: "send receipts", RequestedBy: "agent:bomclaw"})
	if err != nil {
		t.Fatal(err)
	}
	r2, _ := db.RequestConnection(ConnectionRequest{WorkspaceID: acme.ID, ChannelID: "ch_a", Connector: "resend"})
	if r1.ID != r2.ID {
		t.Fatal("an open request was doubled")
	}
	db.CloseRequestsFor(acme.ID, "resend", "conn_x")
	open, _ := db.ConnectionRequests(acme.ID, "open")
	if len(open) != 0 {
		t.Fatalf("still open: %+v", open)
	}
	if err := db.LogConnectionEvent(ConnectionEvent{WorkspaceID: acme.ID, Action: "create", Actor: an.ID}); err != nil {
		t.Fatal(err)
	}
	ev, _ := db.ConnectionEvents(acme.ID, 10)
	if len(ev) != 1 || ev[0].Action != "create" {
		t.Fatalf("events %+v", ev)
	}
}

func TestAppKeyEnv(t *testing.T) {
	db := testDB(t)
	an := mustAccount(t, db, "an", "")
	acme, _ := db.CreateWorkspace("Acme", "", an.ID)
	p, _ := db.IssueAppKey(acme.ID, "ch_x", "preview")
	k, _ := db.IssueAppKey(acme.ID, "ch_x", "prod")
	sp, err := db.AppKeyScope(p)
	if err != nil || sp.Env != EnvPreview {
		t.Fatalf("preview key %+v %v", sp, err)
	}
	if sk, _ := db.AppKeyScope(k); sk.Env != EnvProd {
		t.Fatalf("prod key %+v", sk)
	}
	// Issuing a prod key leaves the preview key alone.
	var revoked string
	_ = db.conn.QueryRow(`SELECT revoked_at FROM app_keys WHERE env = 'preview'`).Scan(&revoked)
	if revoked != "" {
		t.Fatal("a prod key revoked the preview key")
	}
}
