package coord

import (
	"errors"
	"testing"
)

func TestWorkspaceNetworkDefaultsOpenAndStores(t *testing.T) {
	db := testDB(t)
	an := mustAccount(t, db, "an", "")
	w, _ := db.CreateWorkspace("Acme", "", an.ID)

	n, err := db.WorkspaceNetwork(w.ID)
	if err != nil || n.Mode != NetworkOpen || n.Allow == nil || n.Deny == nil || !n.UpdatedAt.IsZero() {
		t.Fatalf("default = %+v %v", n, err)
	}
	if err := db.SetWorkspaceNetwork(WorkspaceNetwork{WorkspaceID: w.ID, Mode: "wide-open"}, an.ID); !errors.Is(err, ErrNetworkMode) {
		t.Errorf("bad mode: %v", err)
	}
	if err := db.SetWorkspaceNetwork(WorkspaceNetwork{WorkspaceID: "w_nope", Mode: NetworkOff}, an.ID); err == nil {
		t.Error("set a policy on a workspace that does not exist")
	}
	set := WorkspaceNetwork{WorkspaceID: w.ID, Mode: NetworkAllowlist, Allow: []string{"tinhte.vn", "*.vnexpress.net"}, Deny: []string{"gist.github.com"}}
	if err := db.SetWorkspaceNetwork(set, an.ID); err != nil {
		t.Fatal(err)
	}
	n, _ = db.WorkspaceNetwork(w.ID)
	if n.Mode != NetworkAllowlist || len(n.Allow) != 2 || n.Allow[1] != "*.vnexpress.net" || len(n.Deny) != 1 || n.UpdatedBy != an.ID || n.UpdatedAt.IsZero() {
		t.Errorf("stored = %+v", n)
	}
}

func TestEgressBlocksCountAndClear(t *testing.T) {
	db := testDB(t)
	for i := 0; i < 3; i++ {
		if err := db.RecordEgressBlock("w1", "TinhTe.vn", "not_allowed", "bomclaw", "ch_x"); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.RecordEgressBlock("w1", "10.0.0.1", "private", "bomclaw", "")
	_ = db.RecordEgressBlock("w2", "tinhte.vn", "off", "bomclaw", "")
	b, err := db.EgressBlocks("w1", 10)
	if err != nil || len(b) != 2 {
		t.Fatalf("blocks = %+v %v", b, err)
	}
	var tt EgressBlock
	for _, x := range b {
		if x.Host == "tinhte.vn" {
			tt = x
		}
	}
	if tt.Count != 3 || tt.Reason != "not_allowed" || tt.LastAgent != "bomclaw" || tt.LastChannel != "ch_x" {
		t.Errorf("tinhte.vn = %+v", tt)
	}
	if err := db.ClearEgressBlocks("w1", "tinhte.vn"); err != nil {
		t.Fatal(err)
	}
	if b, _ := db.EgressBlocks("w1", 10); len(b) != 1 || b[0].Host != "10.0.0.1" {
		t.Errorf("after clear = %+v", b)
	}
	if b, _ := db.EgressBlocks("w2", 10); len(b) != 1 {
		t.Errorf("another workspace's blocks were touched: %+v", b)
	}
}
