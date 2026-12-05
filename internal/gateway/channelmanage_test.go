package gateway

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
)

// A room is run by its managers: an ordinary member cannot add people, archive
// it or make it read-only until a manager (or the workspace owner) says so.
func TestOnlyARoomsManagersRunIt(t *testing.T) {
	f := newWSFixture(t)
	room := f.acmeGe
	dung, err := f.deps.Coord.CreateAccount(coord.NewAccount{Username: "dung", PasswordHash: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.deps.Coord.AddWorkspaceMember(f.acme.ID, coord.MemberUser, dung.ID, coord.RoleMember); err != nil {
		t.Fatal(err)
	}
	if err := f.deps.Coord.JoinChannel(room, coord.MemberUser, f.binh.AccountID); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		method string
		params map[string]any
	}{
		{"channels.add_member", map[string]any{"channel_id": room, "member": "dung"}},
		{"channels.archive", map[string]any{"channel_id": room, "archived": true}},
		{"channels.set_read_only", map[string]any{"channel_id": room, "read_only": true}},
		{"channels.set_role", map[string]any{"channel_id": room, "member": "binh", "role": "manager"}},
	} {
		if _, err := f.as(f.binh, c.method, c.params); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s by an ordinary member: %v, want forbidden", c.method, err)
		}
	}

	// The workspace owner makes binh a manager; now binh runs the room.
	if _, err := f.as(f.an, "channels.set_role", map[string]any{"channel_id": room, "member": "binh", "role": "manager"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.binh, "channels.add_member", map[string]any{"channel_id": room, "member": "dung"}); err != nil {
		t.Fatalf("a manager could not add a member: %v", err)
	}
	if _, err := f.as(f.binh, "channels.set_read_only", map[string]any{"channel_id": room, "read_only": true}); err != nil {
		t.Fatal(err)
	}
	dungIdent := *f.binh
	dungIdent.AccountID, dungIdent.Username = dung.ID, "dung"
	if _, err := f.as(&dungIdent, "channels.post", map[string]any{"channel_id": room, "body": "hello"}); err == nil {
		t.Error("an ordinary member posted in a read-only room")
	}

	raw, err := f.as(f.binh, "channels.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var list []coord.Channel
	_ = json.Unmarshal(raw, &list)
	for _, c := range list {
		if c.ID == room && (!c.CanManage || !c.ReadOnly) {
			t.Errorf("channels.list for the manager: can_manage=%v read_only=%v", c.CanManage, c.ReadOnly)
		}
	}
	if _, err := f.as(f.binh, "channels.archive", map[string]any{"channel_id": room, "archived": true}); err != nil {
		t.Fatalf("a manager could not archive: %v", err)
	}
}

// The members and channels pages, and the burn page, are the superadmin's.
func TestTheSuperadminPagesAreTheSuperadminsAlone(t *testing.T) {
	f := newWSFixture(t)
	for _, m := range []string{"admin.accounts", "admin.channels", "admin.account_update", "burn.get"} {
		if _, err := f.as(f.an, m, map[string]any{"id": f.binh.AccountID, "disabled": true}); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s by a workspace owner: %v, want forbidden", m, err)
		}
	}
	raw, err := f.as(f.op, "admin.accounts", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var accts []AdminAccount
	if err := json.Unmarshal(raw, &accts); err != nil || len(accts) < 4 {
		t.Fatalf("admin.accounts = %d rows, %v", len(accts), err)
	}
	if _, err := f.as(f.op, "admin.account_update", map[string]any{"id": coord.OwnerUserID, "platform_admin": false}); err == nil {
		t.Error("the superadmin removed superadmin from themselves")
	}
	if _, err := f.as(f.op, "admin.account_update", map[string]any{"id": f.binh.AccountID, "disabled": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.op, "admin.channels", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.op, "burn.get", map[string]any{"days": 7}); err != nil {
		t.Fatal(err)
	}
}
