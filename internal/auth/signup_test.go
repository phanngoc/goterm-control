package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

// coordManager is an enabled manager over a fresh shared database.
func coordManager(t *testing.T, signup string) (*Manager, *coord.DB, *http.ServeMux) {
	t.Helper()
	db, err := coord.Open(filepath.Join(t.TempDir(), "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	m := NewManager(Config{Enabled: true, SessionTTL: time.Hour, Signup: signup}, nil)
	m.UseCoord(db)
	mux := http.NewServeMux()
	m.Routes(mux)
	return m, db, mux
}

var ipSeq int

// call posts JSON with an optional cookie, from a fresh address each time so
// rate limits only bite where a test means them to.
func call(t *testing.T, mux *http.ServeMux, method, path, body string, cookie *http.Cookie) (*httptest.ResponseRecorder, *http.Cookie) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	ipSeq++
	req.Header.Set("X-Forwarded-For", "198.51.100."+strconv.Itoa(ipSeq%250+1))
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	for _, c := range w.Result().Cookies() {
		if c.Name == CookieName && c.Value != "" {
			return w, c
		}
	}
	return w, cookie
}

func decodeMe(t *testing.T, w *httptest.ResponseRecorder) MeResponse {
	t.Helper()
	var me MeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &me); err != nil {
		t.Fatalf("decode %s: %v", w.Body.String(), err)
	}
	return me
}

func TestBootstrapSignupBecomesOperator(t *testing.T) {
	_, db, mux := coordManager(t, SignupClosed)

	w, _ := call(t, mux, "GET", "/api/auth/config", "", nil)
	var cfg AuthConfig
	_ = json.Unmarshal(w.Body.Bytes(), &cfg)
	if !cfg.Bootstrap {
		t.Fatal("fresh install should report bootstrap")
	}

	// Even with signup closed, the first account can be made.
	w, cookie := call(t, mux, "POST", "/api/signup",
		`{"username":"ngoc","email":"ngoc@acme.vn","password":"secret123","workspace_name":"Acme"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("bootstrap signup = %d %s", w.Code, w.Body.String())
	}
	me := decodeMe(t, w)
	if me.Account.AccountID != coord.OwnerUserID || !me.Account.PlatformAdmin {
		t.Errorf("bootstrap account = %+v", me.Account)
	}
	if me.Account.WorkspaceID != coord.DefaultWorkspaceID || me.Account.Role != coord.RoleOwner {
		t.Errorf("bootstrap workspace = %s/%s", me.Account.WorkspaceID, me.Account.Role)
	}
	if ws, _ := db.WorkspaceByID(coord.DefaultWorkspaceID); ws.Name != "Acme" {
		t.Errorf("default workspace name = %q", ws.Name)
	}
	if cookie == nil || !cookieHttpOnly(w) {
		t.Error("no HttpOnly session cookie")
	}

	// The second signup is no longer bootstrap: closed means closed.
	w, _ = call(t, mux, "POST", "/api/signup", `{"username":"stranger","password":"secret123","workspace_name":"X"}`, nil)
	if w.Code != http.StatusForbidden {
		t.Errorf("second signup with signup closed = %d", w.Code)
	}
}

func cookieHttpOnly(w *httptest.ResponseRecorder) bool {
	for _, c := range w.Result().Cookies() {
		if c.Name == CookieName {
			return c.HttpOnly
		}
	}
	return false
}

func TestInviteModeRequiresInvite(t *testing.T) {
	_, db, mux := coordManager(t, SignupInvite)
	_, owner := call(t, mux, "POST", "/api/signup", `{"username":"ngoc","password":"secret123"}`, nil)

	w, _ := call(t, mux, "POST", "/api/signup", `{"username":"an","password":"secret123","workspace_name":"An Co"}`, nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("signup without invite in invite mode = %d", w.Code)
	}

	_, token, err := db.CreateInvite(coord.DefaultWorkspaceID, coord.OwnerUserID, "", coord.RoleMember, time.Hour, 1)
	if err != nil {
		t.Fatal(err)
	}
	w, _ = call(t, mux, "GET", "/api/invite?token="+token, "", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"invited_by":"ngoc"`) {
		t.Fatalf("invite preview = %d %s", w.Code, w.Body.String())
	}
	w, an := call(t, mux, "POST", "/api/signup", `{"username":"an","email":"an@acme.vn","password":"secret123","invite":"`+token+`"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("signup with invite = %d %s", w.Code, w.Body.String())
	}
	me := decodeMe(t, w)
	if me.Account.PlatformAdmin || me.Account.Role != coord.RoleMember || me.Account.WorkspaceID != coord.DefaultWorkspaceID {
		t.Errorf("invited account = %+v", me.Account)
	}
	// Signed in, /api/me agrees.
	w, _ = call(t, mux, "GET", "/api/me", "", an)
	if w.Code != http.StatusOK || decodeMe(t, w).Account.Username != "an" {
		t.Errorf("/api/me = %d %s", w.Code, w.Body.String())
	}
	// A member cannot create workspaces unless signup is open.
	w, _ = call(t, mux, "POST", "/api/workspaces", `{"name":"Side"}`, an)
	if w.Code != http.StatusForbidden {
		t.Errorf("member creating workspace in invite mode = %d", w.Code)
	}
	// The operator can.
	w, _ = call(t, mux, "POST", "/api/workspaces", `{"name":"Beta Co"}`, owner)
	if w.Code != http.StatusOK {
		t.Errorf("operator creating workspace = %d %s", w.Code, w.Body.String())
	}
}

func TestOpenSignupCreatesWorkspaceAndSwitchIsScoped(t *testing.T) {
	_, db, mux := coordManager(t, SignupOpen)
	call(t, mux, "POST", "/api/signup", `{"username":"ngoc","password":"secret123"}`, nil)

	w, an := call(t, mux, "POST", "/api/signup", `{"username":"an","email":"an@acme.vn","password":"secret123","workspace_name":"Acme Corp"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("open signup = %d %s", w.Code, w.Body.String())
	}
	me := decodeMe(t, w)
	if me.Account.PlatformAdmin {
		t.Error("an open signup became a platform admin")
	}
	if me.Workspace == nil || me.Workspace.Slug != "acme-corp" || me.Account.Role != coord.RoleOwner {
		t.Errorf("new workspace = %+v role %s", me.Workspace, me.Account.Role)
	}

	// Duplicate username / email.
	w, _ = call(t, mux, "POST", "/api/signup", `{"username":"AN","password":"secret123","workspace_name":"Z"}`, nil)
	if w.Code != http.StatusConflict {
		t.Errorf("duplicate username = %d", w.Code)
	}
	w, _ = call(t, mux, "POST", "/api/signup", `{"username":"an2","email":"AN@acme.vn","password":"secret123","workspace_name":"Z"}`, nil)
	if w.Code != http.StatusConflict {
		t.Errorf("duplicate email = %d", w.Code)
	}
	// Weak password.
	w, _ = call(t, mux, "POST", "/api/signup", `{"username":"weak","password":"short","workspace_name":"Z"}`, nil)
	if w.Code != http.StatusBadRequest {
		t.Errorf("weak password = %d", w.Code)
	}

	// an may not switch into the default workspace — not a member.
	w, _ = call(t, mux, "POST", "/api/workspace/switch", `{"workspace_id":"`+coord.DefaultWorkspaceID+`"}`, an)
	if w.Code != http.StatusForbidden {
		t.Errorf("switch into a foreign workspace = %d", w.Code)
	}
	// Login by email lands in a workspace an belongs to.
	w, _ = call(t, mux, "POST", "/api/login", `{"login":"an@acme.vn","password":"secret123"}`, nil)
	if w.Code != http.StatusOK || decodeMe(t, w).Account.WorkspaceID == coord.DefaultWorkspaceID {
		t.Errorf("login by email = %d %s", w.Code, w.Body.String())
	}

	// Removed from the workspace, the session no longer points there.
	ws, _ := db.WorkspaceBySlug("acme-corp")
	bi, _ := db.CreateAccount(coord.NewAccount{Username: "bi", PasswordHash: "x"})
	_ = db.AddWorkspaceMember(ws.ID, coord.MemberUser, bi.ID, coord.RoleOwner)
	if err := db.RemoveWorkspaceMember(ws.ID, coord.MemberUser, me.Account.AccountID); err != nil {
		t.Fatal(err)
	}
	w, _ = call(t, mux, "GET", "/api/me", "", an)
	if got := decodeMe(t, w); got.Account.WorkspaceID != "" || got.Workspace != nil {
		t.Errorf("after removal: %+v", got.Account)
	}
}

func TestInviteAcceptAndPasswordChange(t *testing.T) {
	_, db, mux := coordManager(t, SignupInvite)
	call(t, mux, "POST", "/api/signup", `{"username":"ngoc","password":"secret123"}`, nil)
	ws, _ := db.CreateWorkspace("Acme", "", coord.OwnerUserID)
	_, tok, _ := db.CreateInvite(coord.DefaultWorkspaceID, coord.OwnerUserID, "", coord.RoleMember, time.Hour, 0)
	_, an := call(t, mux, "POST", "/api/signup", `{"username":"an","password":"secret123","invite":"`+tok+`"}`, nil)

	_, tok2, _ := db.CreateInvite(ws.ID, coord.OwnerUserID, "", coord.RoleAdmin, time.Hour, 1)
	w, _ := call(t, mux, "POST", "/api/invite/accept", `{"token":"`+tok2+`"}`, an)
	if w.Code != http.StatusOK {
		t.Fatalf("accept = %d %s", w.Code, w.Body.String())
	}
	me := decodeMe(t, w)
	if me.Account.WorkspaceID != ws.ID || me.Account.Role != coord.RoleAdmin || len(me.Workspaces) != 2 {
		t.Errorf("after accept: %+v, %d workspaces", me.Account, len(me.Workspaces))
	}

	w, _ = call(t, mux, "POST", "/api/password", `{"current":"wrong-one","new":"newsecret1"}`, an)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("wrong current password = %d", w.Code)
	}
	w, _ = call(t, mux, "POST", "/api/password", `{"current":"secret123","new":"newsecret1"}`, an)
	if w.Code != http.StatusOK {
		t.Fatalf("password change = %d %s", w.Code, w.Body.String())
	}
	w, _ = call(t, mux, "GET", "/api/me", "", an)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("session survived password change: %d", w.Code)
	}
	w, _ = call(t, mux, "POST", "/api/login", `{"login":"an","password":"newsecret1"}`, nil)
	if w.Code != http.StatusOK {
		t.Errorf("login with new password = %d", w.Code)
	}
}

func TestPlatformAdminGuards(t *testing.T) {
	m, db, mux := coordManager(t, SignupInvite)
	_, owner := call(t, mux, "POST", "/api/signup", `{"username":"ngoc","password":"secret123"}`, nil)
	_, tok, _ := db.CreateInvite(coord.DefaultWorkspaceID, coord.OwnerUserID, "", coord.RoleAdmin, time.Hour, 0)
	_, an := call(t, mux, "POST", "/api/signup", `{"username":"an","password":"secret123","invite":"`+tok+`"}`, nil)

	h := m.RequireAuthExceptLocal(func(w http.ResponseWriter, r *http.Request) {
		if IdentityFrom(r.Context()) == nil {
			t.Error("identity missing from context")
		}
		w.WriteHeader(http.StatusTeapot)
	})
	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		want   int
	}{
		{"operator", owner, http.StatusTeapot},
		{"workspace admin", an, http.StatusForbidden},
		{"nobody", nil, http.StatusUnauthorized},
	} {
		req := httptest.NewRequest("GET", "/preview/x/", nil)
		req.Header.Set("X-Forwarded-For", "203.0.113.9")
		if tc.cookie != nil {
			req.AddCookie(tc.cookie)
		}
		w := httptest.NewRecorder()
		h(w, req)
		if w.Code != tc.want {
			t.Errorf("%s = %d, want %d", tc.name, w.Code, tc.want)
		}
	}
}
