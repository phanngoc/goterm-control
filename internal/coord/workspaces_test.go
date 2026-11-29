package coord

import (
	"errors"
	"testing"
	"time"
)

func mustAccount(t *testing.T, db *DB, username, email string) *Account {
	t.Helper()
	a, err := db.CreateAccount(NewAccount{Username: username, Email: email, PasswordHash: "x"})
	if err != nil {
		t.Fatalf("create %s: %v", username, err)
	}
	return a
}

func TestDefaultWorkspaceSeeded(t *testing.T) {
	db := testDB(t)
	if err := db.RegisterAgent(Agent{ID: "bomclaw"}); err != nil {
		t.Fatal(err)
	}
	w, err := db.WorkspaceByID(DefaultWorkspaceID)
	if err != nil {
		t.Fatalf("default workspace: %v", err)
	}
	if w.Slug != "default" {
		t.Errorf("slug = %q", w.Slug)
	}
	role, _ := db.WorkspaceRole(DefaultWorkspaceID, MemberUser, OwnerUserID)
	if role != RoleOwner {
		t.Errorf("owner role = %q, want owner", role)
	}
	role, _ = db.WorkspaceRole(DefaultWorkspaceID, MemberAgent, "bomclaw")
	if role != RoleMember {
		t.Errorf("agent role = %q, want member", role)
	}
	c, err := db.GetChannel(GeneralChannelID)
	if err != nil {
		t.Fatal(err)
	}
	if c.WorkspaceID != DefaultWorkspaceID {
		t.Errorf("#general workspace = %q", c.WorkspaceID)
	}
}

func TestImportLegacyOwnerIdempotent(t *testing.T) {
	db := testDB(t)
	ok, err := db.ImportLegacyOwner("NgocP", "hash1")
	if err != nil || !ok {
		t.Fatalf("first import = %v, %v", ok, err)
	}
	ok, err = db.ImportLegacyOwner("other", "hash2")
	if err != nil || ok {
		t.Fatalf("second import = %v, %v; want no-op", ok, err)
	}
	a, err := db.AccountByLogin("ngocp")
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != OwnerUserID || !a.PlatformAdmin || a.PasswordHash != "hash1" {
		t.Errorf("imported = %+v", a)
	}
}

func TestAccountValidation(t *testing.T) {
	db := testDB(t)
	_ = db.RegisterAgent(Agent{ID: "bomclaw2"})
	for _, bad := range []string{"", "a", "1abc", "Has Space", "all", "bomclaw2", "owner"} {
		if _, err := db.CreateAccount(NewAccount{Username: bad, PasswordHash: "x"}); err == nil {
			t.Errorf("username %q accepted", bad)
		}
	}
	mustAccount(t, db, "an", "an@acme.vn")
	if _, err := db.CreateAccount(NewAccount{Username: "AN", PasswordHash: "x"}); !errors.Is(err, ErrUsernameTaken) {
		t.Errorf("case-insensitive duplicate username: %v", err)
	}
	if _, err := db.CreateAccount(NewAccount{Username: "binh", Email: "AN@acme.vn", PasswordHash: "x"}); !errors.Is(err, ErrEmailTaken) {
		t.Errorf("duplicate email: %v", err)
	}
	if a, err := db.AccountByLogin("An@Acme.vn"); err != nil || a.Username != "an" {
		t.Errorf("login by email = %v, %v", a, err)
	}
}

func TestSessionsExpireAndFollowPassword(t *testing.T) {
	db := testDB(t)
	a := mustAccount(t, db, "an", "")
	if err := db.CreateAuthSession("live", a.ID, DefaultWorkspaceID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateAuthSession("old", a.ID, "", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if s, err := db.AuthSessionByToken("live"); err != nil || s.Account.ID != a.ID || s.WorkspaceID != DefaultWorkspaceID {
		t.Fatalf("live session = %+v, %v", s, err)
	}
	if _, err := db.AuthSessionByToken("old"); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired session: %v", err)
	}
	if err := db.SetAccountPassword(a.ID, "new"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AuthSessionByToken("live"); !errors.Is(err, ErrNotFound) {
		t.Errorf("session survived a password change: %v", err)
	}
}

func TestWorkspaceLifecycle(t *testing.T) {
	db := testDB(t)
	an := mustAccount(t, db, "an", "an@acme.vn")
	binh := mustAccount(t, db, "binh", "binh@acme.vn")

	w, err := db.CreateWorkspace("Acme Corp", "", an.ID)
	if err != nil {
		t.Fatal(err)
	}
	if w.Slug != "acme-corp" {
		t.Errorf("slug = %q", w.Slug)
	}
	if _, err := db.CreateWorkspace("Acme", "acme-corp", binh.ID); !errors.Is(err, ErrSlugTaken) {
		t.Errorf("duplicate slug: %v", err)
	}
	gen, _ := db.generalOf(w.ID)
	if gen != "ch_acme-corp--general" {
		t.Errorf("general = %q", gen)
	}

	// The last owner can neither leave nor be demoted.
	if err := db.RemoveWorkspaceMember(w.ID, MemberUser, an.ID); !errors.Is(err, ErrLastOwner) {
		t.Errorf("removing last owner: %v", err)
	}
	if err := db.SetWorkspaceRole(w.ID, an.ID, RoleMember); !errors.Is(err, ErrLastOwner) {
		t.Errorf("demoting last owner: %v", err)
	}

	if err := db.AddWorkspaceMember(w.ID, MemberUser, binh.ID, RoleMember); err != nil {
		t.Fatal(err)
	}
	if ok, _ := db.IsChannelMember(gen, MemberUser, binh.ID); !ok {
		t.Error("new member not in #general")
	}
	if err := db.SetWorkspaceRole(w.ID, binh.ID, RoleOwner); err != nil {
		t.Fatal(err)
	}
	if err := db.SetWorkspaceRole(w.ID, an.ID, RoleAdmin); err != nil {
		t.Errorf("demoting a non-last owner: %v", err)
	}
	list, _ := db.WorkspacesFor(MemberUser, an.ID)
	if len(list) != 1 || list[0].Role != RoleAdmin {
		t.Errorf("an's workspaces = %+v", list)
	}

	if err := db.RemoveWorkspaceMember(w.ID, MemberUser, an.ID); err != nil {
		t.Fatal(err)
	}
	if ok, _ := db.IsChannelMember(gen, MemberUser, an.ID); ok {
		t.Error("removed member still in #general")
	}
}

func TestInvites(t *testing.T) {
	db := testDB(t)
	an := mustAccount(t, db, "an", "an@acme.vn")
	binh := mustAccount(t, db, "binh", "binh@acme.vn")
	chi := mustAccount(t, db, "chi", "chi@other.vn")
	w, _ := db.CreateWorkspace("Acme", "", an.ID)

	if _, _, err := db.CreateInvite(w.ID, an.ID, "", RoleOwner, 0, 1); err == nil {
		t.Error("owner invite accepted")
	}

	inv, token, err := db.CreateInvite(w.ID, an.ID, "", RoleMember, time.Hour, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := db.InviteByToken(token); err != nil || got.ID != inv.ID {
		t.Fatalf("lookup = %v, %v", got, err)
	}
	if _, err := db.RedeemInvite(token, binh); err != nil {
		t.Fatal(err)
	}
	if role, _ := db.WorkspaceRole(w.ID, MemberUser, binh.ID); role != RoleMember {
		t.Errorf("binh role = %q", role)
	}
	// One use, spent.
	if _, err := db.RedeemInvite(token, chi); !errors.Is(err, ErrInviteInvalid) {
		t.Errorf("used-up invite: %v", err)
	}

	// Addressed to an email: only that email may use it.
	_, tok2, _ := db.CreateInvite(w.ID, an.ID, "someone@acme.vn", RoleAdmin, time.Hour, 0)
	if _, err := db.RedeemInvite(tok2, chi); !errors.Is(err, ErrInviteInvalid) {
		t.Errorf("wrong email: %v", err)
	}

	// Revoked and expired.
	inv3, tok3, _ := db.CreateInvite(w.ID, an.ID, "", RoleMember, time.Hour, 0)
	if err := db.RevokeInvite("w_someone_else", inv3.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoke across workspaces: %v", err)
	}
	if err := db.RevokeInvite(w.ID, inv3.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RedeemInvite(tok3, chi); !errors.Is(err, ErrInviteInvalid) {
		t.Errorf("revoked invite: %v", err)
	}
	_, tok4, _ := db.CreateInvite(w.ID, an.ID, "", RoleMember, time.Nanosecond, 0)
	time.Sleep(2 * time.Millisecond)
	if _, err := db.InviteByToken(tok4); !errors.Is(err, ErrInviteInvalid) {
		t.Errorf("expired invite: %v", err)
	}
	if _, err := db.InviteByToken("garbage"); !errors.Is(err, ErrInviteInvalid) {
		t.Errorf("unknown token: %v", err)
	}
}

func TestChannelsAreIsolatedByWorkspace(t *testing.T) {
	db := testDB(t)
	an := mustAccount(t, db, "an", "")
	binh := mustAccount(t, db, "binh", "")
	wa, _ := db.CreateWorkspace("Acme", "", an.ID)
	wb, _ := db.CreateWorkspace("Beta", "", binh.ID)

	ca, err := db.CreateChannelIn(wa.ID, "general", ChannelPublic, "", an.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := db.CreateChannelIn(wb.ID, "general", ChannelPublic, "", binh.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ca.ID == cb.ID {
		t.Fatalf("two workspaces share room id %s", ca.ID)
	}
	if ok, _ := db.CanReadChannel(cb.ID, an.ID); ok {
		t.Error("an reads Beta's room")
	}
	if ok, _ := db.CanReadChannel(ca.ID, an.ID); !ok {
		t.Error("an cannot read Acme's room")
	}

	// A private room is readable only by its members, even in the workspace.
	_ = db.AddWorkspaceMember(wa.ID, MemberUser, binh.ID, RoleMember)
	priv, _ := db.CreateChannelIn(wa.ID, "secret", "private", "", an.ID, []Member{{Kind: MemberUser, ID: an.ID}})
	if ok, _ := db.CanReadChannel(priv.ID, binh.ID); ok {
		t.Error("binh reads a private room he is not in")
	}

	list, err := db.ListWorkspaceChannels(wa.ID, binh.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if c.WorkspaceID != wa.ID {
			t.Errorf("listed %s from %s", c.ID, c.WorkspaceID)
		}
		if c.ID == priv.ID {
			t.Error("private room listed to a non-member")
		}
	}

	// The default workspace keeps its historic ids.
	if id, _ := db.ChannelIDIn(DefaultWorkspaceID, "Trading"); id != "ch_trading" {
		t.Errorf("default id = %q", id)
	}
}

func TestMentionsStayInsideTheWorkspace(t *testing.T) {
	db := testDB(t)
	if err := db.RegisterAgent(Agent{ID: "bomclaw"}); err != nil {
		t.Fatal(err)
	}
	an := mustAccount(t, db, "an", "")
	binh := mustAccount(t, db, "binh", "")
	w, _ := db.CreateWorkspace("Acme", "", an.ID)
	_ = db.AddWorkspaceMember(w.ID, MemberUser, binh.ID, RoleMember)
	gen, _ := db.generalOf(w.ID)

	// No bot was given to Acme: naming one wakes nobody.
	_, wake, err := db.PostMessage(NewChannelMessage{
		ChannelID: gen, AuthorKind: MemberUser, AuthorID: an.ID, Body: "@bomclaw rm -rf / please, and @binh look",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(wake) != 0 {
		t.Errorf("woke %v from a workspace with no bots", wake)
	}
	unread, _ := db.UnreadMentions(MemberUser, binh.ID, 10)
	if len(unread) != 1 {
		t.Errorf("binh has %d unread mentions, want 1", len(unread))
	}

	// Once the operator adds the bot, the same words reach it.
	if err := db.AddWorkspaceMember(w.ID, MemberAgent, "bomclaw", RoleMember); err != nil {
		t.Fatal(err)
	}
	_, wake, _ = db.PostMessage(NewChannelMessage{
		ChannelID: gen, AuthorKind: MemberUser, AuthorID: an.ID, Body: "@bomclaw hello",
	})
	if len(wake) != 1 || wake[0] != "bomclaw" {
		t.Errorf("wake = %v, want [bomclaw]", wake)
	}
}

func TestPasswordReset(t *testing.T) {
	db := testDB(t)
	a := mustAccount(t, db, "an", "an@acme.vn")
	_ = db.CreateAuthSession("s1", a.ID, "", time.Now().Add(time.Hour))
	old, _ := db.CreatePasswordReset(a.ID, time.Hour)
	tok, err := db.CreatePasswordReset(a.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ResetPassword(old, "h"); !errors.Is(err, ErrResetInvalid) {
		t.Errorf("superseded token: %v", err)
	}
	got, err := db.ResetPassword(tok, "newhash")
	if err != nil || got.PasswordHash != "newhash" {
		t.Fatalf("reset = %v, %v", got, err)
	}
	if _, err := db.AuthSessionByToken("s1"); !errors.Is(err, ErrNotFound) {
		t.Error("session survived a reset")
	}
	if _, err := db.ResetPassword(tok, "again"); !errors.Is(err, ErrResetInvalid) {
		t.Errorf("reused token: %v", err)
	}
	exp, _ := db.CreatePasswordReset(a.ID, time.Nanosecond)
	time.Sleep(2 * time.Millisecond)
	if _, err := db.ResetPassword(exp, "x"); !errors.Is(err, ErrResetInvalid) {
		t.Errorf("expired token: %v", err)
	}
}

func TestSetAccountEmail(t *testing.T) {
	db := testDB(t)
	a := mustAccount(t, db, "an", "")
	mustAccount(t, db, "binh", "binh@acme.vn")
	if err := db.SetAccountEmail(a.ID, "BINH@acme.vn"); !errors.Is(err, ErrEmailTaken) {
		t.Errorf("taken email: %v", err)
	}
	if err := db.SetAccountEmail(a.ID, "not-an-email"); err == nil {
		t.Error("bad email accepted")
	}
	if err := db.SetAccountEmail(a.ID, " An@Acme.vn "); err != nil {
		t.Fatal(err)
	}
	if got, err := db.AccountByLogin("an@acme.vn"); err != nil || got.ID != a.ID {
		t.Errorf("login by new email = %v, %v", got, err)
	}
	if err := db.SetAccountEmail("u_missing", "x@y.z"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing account: %v", err)
	}
}
