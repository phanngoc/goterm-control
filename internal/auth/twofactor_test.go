package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

func TestTwoFactorLifecycle(t *testing.T) {
	_, db, mux := coordManager(t, SignupInvite)
	_, sess := call(t, mux, "POST", "/api/signup", `{"username":"ngoc","email":"ngoc@acme.vn","password":"secret123"}`, nil)

	// Enabling without setup, or with a wrong code, does nothing.
	if w, _ := call(t, mux, "POST", "/api/2fa/enable", `{"code":"000000"}`, sess); w.Code != 400 {
		t.Fatalf("enable before setup = %d", w.Code)
	}
	w, _ := call(t, mux, "POST", "/api/2fa/setup", `{}`, sess)
	var setup struct{ Secret, URI string }
	_ = json.Unmarshal(w.Body.Bytes(), &setup)
	if setup.Secret == "" || !strings.HasPrefix(setup.URI, "otpauth://totp/BomClaw:") {
		t.Fatalf("setup = %s", w.Body.String())
	}
	// Still off until confirmed: login needs no code.
	if w, _ := call(t, mux, "POST", "/api/login", `{"login":"ngoc","password":"secret123"}`, nil); w.Code != 200 {
		t.Fatalf("login during pending setup = %d", w.Code)
	}
	code, _ := TOTPCode(setup.Secret, time.Now())
	w, _ = call(t, mux, "POST", "/api/2fa/enable", `{"code":"`+code+`"}`, sess)
	var en struct {
		RecoveryCodes []string `json:"recovery_codes"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &en)
	if w.Code != 200 || len(en.RecoveryCodes) != 10 {
		t.Fatalf("enable = %d %s", w.Code, w.Body.String())
	}

	// Password alone is no longer enough.
	w, _ = call(t, mux, "POST", "/api/login", `{"login":"ngoc","password":"secret123"}`, nil)
	if w.Code != 401 || !strings.Contains(w.Body.String(), `"totp_required":true`) {
		t.Fatalf("login without code = %d %s", w.Code, w.Body.String())
	}
	if w, _ := call(t, mux, "POST", "/api/login", `{"login":"ngoc","password":"secret123","code":"123456"}`, nil); w.Code != 401 {
		t.Errorf("wrong code accepted: %d", w.Code)
	}
	code, _ = TOTPCode(setup.Secret, time.Now())
	if w, _ := call(t, mux, "POST", "/api/login", `{"login":"ngoc","password":"secret123","code":"`+code+`"}`, nil); w.Code != 200 {
		t.Errorf("right code refused: %d", w.Code)
	}
	// A recovery code works once.
	rc := en.RecoveryCodes[0]
	if w, _ := call(t, mux, "POST", "/api/login", `{"login":"ngoc","password":"secret123","code":"`+rc+`"}`, nil); w.Code != 200 {
		t.Errorf("recovery code refused: %d", w.Code)
	}
	if w, _ := call(t, mux, "POST", "/api/login", `{"login":"ngoc","password":"secret123","code":"`+rc+`"}`, nil); w.Code != 401 {
		t.Errorf("recovery code reused: %d", w.Code)
	}
	w, _ = call(t, mux, "GET", "/api/me", "", sess)
	if !strings.Contains(w.Body.String(), `"recovery_codes_left":9`) || !strings.Contains(w.Body.String(), `"totp_enabled":true`) {
		t.Errorf("me = %s", w.Body.String())
	}

	// A reset link proves the inbox, not the phone: no session without the code.
	tok, _ := db.CreatePasswordReset(coord.OwnerUserID, time.Hour)
	w, c := call(t, mux, "POST", "/api/password/reset", `{"token":"`+tok+`","new":"another99x"}`, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "totp_required") || c != nil {
		t.Errorf("reset with 2FA on = %d %s cookie=%v", w.Code, w.Body.String(), c)
	}

	// Turning it off needs both factors.
	_, sess = call(t, mux, "POST", "/api/login", `{"login":"ngoc","password":"another99x","code":"`+en.RecoveryCodes[1]+`"}`, nil)
	if w, _ := call(t, mux, "POST", "/api/2fa/disable", `{"password":"another99x","code":"000000"}`, sess); w.Code != 401 {
		t.Errorf("disable with wrong code = %d", w.Code)
	}
	code, _ = TOTPCode(setup.Secret, time.Now())
	if w, _ := call(t, mux, "POST", "/api/2fa/disable", `{"password":"another99x","code":"`+code+`"}`, sess); w.Code != 200 {
		t.Errorf("disable = %d", w.Code)
	}
	if w, _ := call(t, mux, "POST", "/api/login", `{"login":"ngoc","password":"another99x"}`, nil); w.Code != 200 {
		t.Errorf("login after disable = %d", w.Code)
	}
}

// fakeGoogle is an OIDC provider that signs in whoever userinfo returns.
func fakeGoogle(t *testing.T, m *Manager, user *googleUser) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			if r.Form.Get("code") != "good-code" || r.Form.Get("client_secret") != "sec" {
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"at"}`))
		case "/userinfo":
			if r.Header.Get("Authorization") != "Bearer at" {
				w.WriteHeader(401)
				return
			}
			_ = json.NewEncoder(w).Encode(user)
		}
	}))
	t.Cleanup(srv.Close)
	m.google.authURL, m.google.tokenURL, m.google.userURL = srv.URL+"/auth", srv.URL+"/token", srv.URL+"/userinfo"
}

// googleLogin runs start → (provider) → callback, as a browser would.
func googleLogin(t *testing.T, mux *http.ServeMux, invite, code string) (*httptest.ResponseRecorder, *http.Cookie) {
	t.Helper()
	path := GoogleStartPath
	if invite != "" {
		path += "?invite=" + invite
	}
	req := httptest.NewRequest("GET", path, nil)
	req.RemoteAddr = "127.0.0.1:5000"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusFound {
		t.Fatalf("start = %d %s", w.Code, w.Body.String())
	}
	loc, _ := url.Parse(w.Header().Get("Location"))
	state := loc.Query().Get("state")
	var stateCookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == oauthStateCookie {
			stateCookie = c
		}
	}
	cb := httptest.NewRequest("GET", GoogleCallbackPath+"?code="+code+"&state="+state, nil)
	cb.RemoteAddr = "127.0.0.1:5000"
	cb.AddCookie(stateCookie)
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, cb)
	for _, c := range w.Result().Cookies() {
		if c.Name == CookieName && c.Value != "" {
			return w, c
		}
	}
	return w, nil
}

func googleManager(t *testing.T, signup string) (*Manager, *coord.DB, *http.ServeMux) {
	m, db, _ := coordManager(t, signup)
	m.cfg.GoogleClientID, m.cfg.GoogleClientSecret = "cid", "sec"
	mux := http.NewServeMux()
	m.Routes(mux)
	return m, db, mux
}

func TestGoogleSignIn(t *testing.T) {
	m, db, mux := googleManager(t, SignupInvite)
	user := &googleUser{Sub: "g-1", Email: "ngoc@acme.vn", EmailVerified: true, Name: "Ngọc Phan"}
	fakeGoogle(t, m, user)

	// Empty install: the Google login becomes the operator.
	w, c := googleLogin(t, mux, "", "good-code")
	if c == nil || w.Header().Get("Location") != "/" {
		t.Fatalf("bootstrap google = %d %s", w.Code, w.Header().Get("Location"))
	}
	a, _ := db.AccountByLogin("ngoc@acme.vn")
	if a.ID != coord.OwnerUserID || a.GoogleSub != "g-1" || a.Username != "ngoc" {
		t.Errorf("bootstrap account = %+v", a)
	}

	// A stranger with no invite is refused in invite mode.
	*user = googleUser{Sub: "g-2", Email: "x@evil.io", EmailVerified: true}
	if _, c := googleLogin(t, mux, "", "good-code"); c != nil {
		t.Error("stranger signed in with Google")
	}
	// An unverified email never matches anyone.
	*user = googleUser{Sub: "g-3", Email: "ngoc@acme.vn", EmailVerified: false}
	if _, c := googleLogin(t, mux, "", "good-code"); c != nil {
		t.Error("unverified email signed in")
	}
	// A bad code from the provider is refused.
	*user = googleUser{Sub: "g-1", Email: "ngoc@acme.vn", EmailVerified: true}
	if _, c := googleLogin(t, mux, "", "bad-code"); c != nil {
		t.Error("bad code signed in")
	}

	// With an invite, a new person joins that workspace.
	ws, _ := db.CreateWorkspace("Acme", "", coord.OwnerUserID)
	_, tok, _ := db.CreateInvite(ws.ID, coord.OwnerUserID, "", coord.RoleMember, time.Hour, 1)
	*user = googleUser{Sub: "g-4", Email: "an.nguyen@acme.vn", EmailVerified: true, Name: "An Nguyen"}
	if _, c := googleLogin(t, mux, tok, "good-code"); c == nil {
		t.Fatal("invited google signup refused")
	}
	an, err := db.AccountByLogin("an.nguyen@acme.vn")
	if err != nil || an.Username != "annguyen" {
		t.Fatalf("invited account = %+v, %v", an, err)
	}
	if role, _ := db.WorkspaceRole(ws.ID, coord.MemberUser, an.ID); role != coord.RoleMember {
		t.Errorf("invited role = %q", role)
	}

	// A state not bound to this browser is refused (login CSRF).
	cb := httptest.NewRequest("GET", GoogleCallbackPath+"?code=good-code&state=forged", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, cb)
	if !strings.Contains(rec.Header().Get("Location"), "sso_error") {
		t.Errorf("forged state = %s", rec.Header().Get("Location"))
	}
}

func TestGoogleOpenSignupNamesTheCompany(t *testing.T) {
	m, db, mux := googleManager(t, SignupOpen)
	user := &googleUser{Sub: "g-1", Email: "ngoc@acme.vn", EmailVerified: true}
	fakeGoogle(t, m, user)
	googleLogin(t, mux, "", "good-code") // operator
	*user = googleUser{Sub: "g-9", Email: "boss@globex.com", EmailVerified: true, Name: "Hank"}
	if _, c := googleLogin(t, mux, "", "good-code"); c == nil {
		t.Fatal("open google signup refused")
	}
	if w, err := db.WorkspaceBySlug("globex"); err != nil || w.Name != "Globex" {
		t.Errorf("company workspace = %+v, %v", w, err)
	}
	a, _ := db.AccountByLogin("boss@globex.com")
	if a.PlatformAdmin {
		t.Error("open google signup became operator")
	}
}
