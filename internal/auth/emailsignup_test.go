package auth

import (
	"net/http"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
)

// Signing up with an email alone works in invite mode, gives a username
// derived from the address, signs the person in — and puts them in no
// workspace, so they reach no room and no bot until approved. Logging in
// with the email works afterwards.
func TestEmailSignupWaitsForApprovalAndLogsInByEmail(t *testing.T) {
	m, db, mux := coordManager(t, SignupInvite)
	m.cfg.EmailSignup = true
	if _, err := db.ImportLegacyOwner("ngoc", "x"); err != nil {
		t.Fatal(err)
	}

	w, _ := call(t, mux, http.MethodGet, "/api/auth/config", "", nil)
	if !contains(w.Body.String(), `"email_signup":true`) {
		t.Fatalf("auth config does not offer email signup: %s", w.Body.String())
	}

	w, cookie := call(t, mux, http.MethodPost, "/api/signup",
		`{"by_email":true,"email":"Lan.Pham@Acme.vn","password":"correct horse","display_name":"Lan Phạm"}`, nil)
	if w.Code != http.StatusOK || cookie == nil {
		t.Fatalf("email signup: %d %s", w.Code, w.Body.String())
	}
	me := decodeMe(t, w)
	if me.Account == nil || me.Account.Username != "lan-pham" || me.Account.WorkspaceID != "" || me.Account.PlatformAdmin {
		t.Fatalf("account = %+v, want lan-pham with no workspace", me.Account)
	}
	if ws, _ := db.WorkspacesFor(coord.MemberUser, me.Account.AccountID); len(ws) != 0 {
		t.Errorf("an email signup landed in %d workspaces before approval", len(ws))
	}

	// A second person with the same local part gets a different username.
	w, _ = call(t, mux, http.MethodPost, "/api/signup",
		`{"by_email":true,"email":"lan.pham@other.vn","password":"correct horse"}`, nil)
	if me2 := decodeMe(t, w); me2.Account == nil || me2.Account.Username != "lan-pham2" {
		t.Fatalf("second signup: %d %s", w.Code, w.Body.String())
	}

	w, _ = call(t, mux, http.MethodPost, "/api/login", `{"login":"lan.pham@acme.vn","password":"correct horse"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("login by email: %d %s", w.Code, w.Body.String())
	}

	m.cfg.EmailSignup = false
	w, _ = call(t, mux, http.MethodPost, "/api/signup", `{"by_email":true,"email":"x@y.vn","password":"correct horse"}`, nil)
	if w.Code != http.StatusForbidden {
		t.Errorf("email signup while turned off: %d, want 403", w.Code)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// Signed up, no workspace: one may be created, on Free; a second is refused.
func TestSelfServeWorkspaceAfterSignup(t *testing.T) {
	m, db, mux := coordManager(t, SignupInvite)
	m.cfg.EmailSignup, m.cfg.SelfServeWorkspaces = true, true
	if _, err := db.ImportLegacyOwner("ngoc", "x"); err != nil {
		t.Fatal(err)
	}
	w, cookie := call(t, mux, http.MethodPost, "/api/signup", `{"by_email":true,"email":"mai@acme.vn","password":"correct horse"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("signup: %d %s", w.Code, w.Body.String())
	}
	w, cookie = call(t, mux, http.MethodPost, "/api/workspaces", `{"name":"Acme","slug":"acme"}`, cookie)
	me := decodeMe(t, w)
	if w.Code != http.StatusOK || me.Account == nil || me.Account.WorkspaceID == "" {
		t.Fatalf("create workspace: %d %s", w.Code, w.Body.String())
	}
	if role, _ := db.WorkspaceRole(me.Account.WorkspaceID, coord.MemberUser, me.Account.AccountID); role != coord.RoleOwner {
		t.Errorf("creator's role = %q, want owner", role)
	}
	if bots, _ := db.WorkspaceUsage(me.Account.WorkspaceID); bots.Bots != 0 {
		t.Errorf("a self-serve workspace came with %d bots", bots.Bots)
	}
	w, _ = call(t, mux, http.MethodPost, "/api/workspaces", `{"name":"Second","slug":"second"}`, cookie)
	if w.Code != http.StatusPaymentRequired {
		t.Errorf("a second workspace on Free: %d, want 402", w.Code)
	}
}

// A workspace someone makes for themselves starts with the configured bots,
// so "@bomclaw" in its #general reaches an agent. A name that is not a
// registered agent is skipped rather than failing the workspace.
func TestSelfServeWorkspaceStartsWithItsBots(t *testing.T) {
	m, db, mux := coordManager(t, SignupInvite)
	m.cfg.EmailSignup, m.cfg.SelfServeWorkspaces = true, true
	m.cfg.WorkspaceBots = []string{"bomclaw", "ghost"}
	if _, err := db.ImportLegacyOwner("ngoc", "x"); err != nil {
		t.Fatal(err)
	}
	if err := db.RegisterAgent(coord.Agent{ID: "bomclaw"}); err != nil {
		t.Fatal(err)
	}
	_, cookie := call(t, mux, http.MethodPost, "/api/signup", `{"by_email":true,"email":"le@fr.vn","password":"correct horse"}`, nil)
	w, _ := call(t, mux, http.MethodPost, "/api/workspaces", `{"name":"FR Bot","slug":"fr-bot"}`, cookie)
	me := decodeMe(t, w)
	if w.Code != http.StatusOK || me.Account == nil || me.Account.WorkspaceID == "" {
		t.Fatalf("create workspace: %d %s", w.Code, w.Body.String())
	}
	ws := me.Account.WorkspaceID
	if role, _ := db.WorkspaceRole(ws, coord.MemberAgent, "bomclaw"); role != coord.RoleMember {
		t.Fatalf("bomclaw's role in the new workspace = %q, want member", role)
	}
	if role, _ := db.WorkspaceRole(ws, coord.MemberAgent, "ghost"); role != "" {
		t.Errorf("an unregistered bot joined as %q", role)
	}
	gen, err := db.ChannelIDIn(ws, "general")
	if err != nil {
		t.Fatal(err)
	}
	_, wake, err := db.PostMessage(coord.NewChannelMessage{
		ChannelID: gen, AuthorKind: coord.MemberUser, AuthorID: me.Account.AccountID, Body: "@bomclaw chào bạn",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(wake) != 1 || wake[0] != "bomclaw" {
		t.Errorf("@bomclaw in the new workspace woke %v, want [bomclaw]", wake)
	}
}

// Open signup and Google make the workspace through the same path.
func TestOpenSignupWorkspaceStartsWithItsBots(t *testing.T) {
	m, db, mux := coordManager(t, SignupOpen)
	m.cfg.WorkspaceBots = []string{"bomclaw"}
	call(t, mux, "POST", "/api/signup", `{"username":"ngoc","password":"secret123"}`, nil)
	if err := db.RegisterAgent(coord.Agent{ID: "bomclaw"}); err != nil {
		t.Fatal(err)
	}
	w, _ := call(t, mux, "POST", "/api/signup", `{"username":"an","password":"secret123","workspace_name":"Acme Corp"}`, nil)
	me := decodeMe(t, w)
	if me.Workspace == nil {
		t.Fatalf("signup: %d %s", w.Code, w.Body.String())
	}
	if role, _ := db.WorkspaceRole(me.Workspace.ID, coord.MemberAgent, "bomclaw"); role != coord.RoleMember {
		t.Errorf("bomclaw's role = %q, want member", role)
	}
}
