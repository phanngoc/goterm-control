package coord

import (
	"errors"
	"testing"
	"time"
)

func TestScopeChannelStaysInItsWorkspace(t *testing.T) {
	db := testDB(t)
	an := mustAccount(t, db, "an", "")
	binh := mustAccount(t, db, "binh", "")
	acme, _ := db.CreateWorkspace("Acme", "", an.ID)
	other, _ := db.CreateWorkspace("Other", "", binh.ID)
	mine, err := db.CreateChannelIn(acme.ID, "shop", ChannelPublic, "", an.ID, []Member{{Kind: MemberUser, ID: an.ID}})
	if err != nil {
		t.Fatal(err)
	}
	theirs, _ := db.CreateChannelIn(other.ID, "secret", ChannelPublic, "", binh.ID, []Member{{Kind: MemberUser, ID: binh.ID}})
	s := Scope{Workspace: acme.ID, Channel: mine.ID}
	for _, ref := range []string{"", mine.ID, "shop", "#shop"} {
		if c, err := db.ScopeChannel(s, ref); err != nil || c.ID != mine.ID {
			t.Errorf("ScopeChannel(%q) = %v, %v", ref, c, err)
		}
	}
	for _, ref := range []string{theirs.ID, "secret", "ch_secret"} {
		if _, err := db.ScopeChannel(s, ref); err == nil {
			t.Errorf("ScopeChannel(%q) reached another workspace's room", ref)
		}
	}
}

func TestAppKeysRotateAndExpire(t *testing.T) {
	db := testDB(t)
	an := mustAccount(t, db, "an", "")
	acme, _ := db.CreateWorkspace("Acme", "", an.ID)
	k1, err := db.IssueAppKey(acme.ID, "ch_x", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if s, err := db.AppKeyScope(k1); err != nil || s.Workspace != acme.ID || s.Channel != "ch_x" || s.Via != "app" {
		t.Fatalf("scope %+v %v", s, err)
	}
	k2, _ := db.IssueAppKey(acme.ID, "ch_x", "prod")
	// The old key keeps working for its hour of grace.
	if _, err := db.AppKeyScope(k1); err != nil {
		t.Fatalf("old key inside its grace: %v", err)
	}
	if _, err := db.conn.Exec(`UPDATE app_keys SET revoked_at = ? WHERE revoked_at != ''`, ts(time.Now().Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AppKeyScope(k1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired key: %v", err)
	}
	if _, err := db.AppKeyScope(k2); err != nil {
		t.Fatalf("new key: %v", err)
	}
	if _, err := db.AppKeyScope("bca_guess"); err == nil {
		t.Fatal("a guessed key worked")
	}
}

func TestChargeSpendsIncludedThenBought(t *testing.T) {
	db := testDB(t)
	an := mustAccount(t, db, "an", "")
	acme, _ := db.CreateWorkspace("Acme", "", an.ID)
	_ = db.SetWorkspacePlan(acme.ID, PlanPro, time.Time{}, "", "t")
	if err := db.Charge(acme.ID, CreditConnector, 150, 0, "", "", "email"); err != nil {
		t.Fatal(err)
	}
	if err := db.Charge(acme.ID, CreditBuild, 100, 0, "", "", "build"); err != nil {
		t.Fatal(err)
	}
	b, _ := db.CreditBalanceOf(acme.ID)
	if b.IncludedLeft != 0 || b.PurchasedLeft != -50 || b.SpentThisMonth != 250 {
		t.Fatalf("balance %+v", b)
	}
	if err := db.Charge(acme.ID, CreditToken, 1, 0, "", "", ""); err == nil {
		t.Fatal("Charge must not write model-run kinds")
	}
}
