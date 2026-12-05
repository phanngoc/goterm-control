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
