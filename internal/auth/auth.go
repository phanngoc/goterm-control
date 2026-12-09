// Package auth implements accounts and workspaces for the dashboard: bcrypt
// credentials, opaque session tokens in HttpOnly cookies, Slack-style signup
// (a new workspace, or an invite into an existing one), per-IP rate limiting,
// and a WebSocket Origin check.
//
// Accounts live in the shared coord database once UseCoord is called, so every
// process — the dashboard and each agent — accepts the same session. Without
// coord the manager falls back to the single account in the agent's own
// database, which is what an install looked like before workspaces.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/mailer"
	"github.com/ngocp/goterm-control/internal/storage"
	"golang.org/x/crypto/bcrypt"
)

// CookieName is the session cookie set on successful login.
const CookieName = "bomclaw_session"

const bcryptCost = 12

// Signup modes.
const (
	SignupClosed = "closed" // accounts are made by the operator (`bomclaw user create`)
	SignupInvite = "invite" // only with an invite link — the default
	SignupOpen   = "open"   // anyone may create an account and a workspace
)

// Config controls dashboard authentication.
type Config struct {
	Enabled    bool
	PublicHost string        // public hostname (for WS Origin checks), e.g. "bot.bomclaw.org"
	SessionTTL time.Duration // login session lifetime
	// Signup is one of the Signup* modes; empty means SignupInvite. The very
	// first account of an installation can always be created — someone has
	// to be the operator.
	Signup string
	// EmailSignup: an account can be created with an email and a password,
	// waiting for the superadmin to approve it into a workspace.
	EmailSignup bool
	// SelfServeWorkspaces: a signed-in person may create a workspace of
	// their own, within their plan.
	SelfServeWorkspaces bool
	// WorkspaceBots are the agents a workspace someone makes for themselves
	// (signup, "new workspace", Google) starts with. Without one there is
	// nobody to @: the server drops an @name that is not a member of the
	// room's workspace.
	WorkspaceBots []string
	// BaseURL is where emailed links point ("https://bot.example.org").
	// Configured, never derived from a request.
	BaseURL string
	// Mailer sends invite and reset emails; nil sends none.
	Mailer *mailer.Mailer
	// Google enables "Sign in with Google" when both are set.
	GoogleClientID     string
	GoogleClientSecret string
}

// Manager owns credential verification and web sessions.
type Manager struct {
	cfg      Config
	store    store
	coord    *coord.DB // nil until UseCoord: no signup, no workspaces
	rl       *rateLimiter
	signupRL *rateLimiter
	google   *googleFlow
}

func NewManager(cfg Config, users *storage.UserStore) *Manager {
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = 7 * 24 * time.Hour
	}
	switch cfg.Signup {
	case SignupClosed, SignupInvite, SignupOpen:
	default:
		cfg.Signup = SignupInvite
	}
	return &Manager{
		cfg:      cfg,
		store:    legacyStore{users: users},
		rl:       newRateLimiter(5, time.Minute), // 5 login attempts per IP per minute
		signupRL: newRateLimiter(10, time.Hour),  // 10 signups per IP per hour
		google:   newGoogleFlow(),
	}
}

// UseCoord moves accounts, sessions and workspaces to the shared database.
// Call before serving.
func (m *Manager) UseCoord(db *coord.DB) {
	if m == nil || db == nil {
		return
	}
	m.coord = db
	m.store = coordStore{db: db}
}

// Enabled reports whether auth is enforced. Safe on nil.
func (m *Manager) Enabled() bool { return m != nil && m.cfg.Enabled }

// SignupMode is the configured signup mode.
func (m *Manager) SignupMode() string {
	if m == nil {
		return SignupClosed
	}
	return m.cfg.Signup
}

// HashPassword bcrypt-hashes a plaintext password.
func HashPassword(password string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	return string(b), err
}

// CheckPassword compares a plaintext password with a hash.
func CheckPassword(hash, password string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// ValidPassword reports why a password is too weak, or "".
func ValidPassword(pw string) string {
	switch {
	case len(pw) < 8:
		return "password must be at least 8 characters"
	case len(pw) > 72:
		// bcrypt ignores everything past 72 bytes; refusing beats silently
		// accepting a password that is shorter than it looks.
		return "password must be at most 72 bytes"
	}
	return ""
}

// --- HTTP handlers ---

type loginRequest struct {
	Login    string `json:"login"`    // username or email
	Username string `json:"username"` // older clients
	Password string `json:"password"`
	// Code is the second factor: a 6-digit authenticator code or a recovery
	// code, when the account has two-factor on.
	Code string `json:"code"`
}

// dummyHash is compared against when the login names nobody, so a missing
// account costs the same bcrypt time as a wrong password.
const dummyHash = "$2a$12$invalidinvalidinvalidinvalidinvalidinvalidinvalidinva"

// HandleLogin verifies credentials and sets the session cookie.
func (m *Manager) HandleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ip := clientIP(r)
	if !m.rl.allow(ip) {
		jsonError(w, http.StatusTooManyRequests, "too many attempts, try again later")
		return
	}

	var req loginRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "bad request")
		return
	}
	login := strings.TrimSpace(req.Login)
	if login == "" {
		login = strings.TrimSpace(req.Username)
	}

	acct, err := m.store.lookup(login)
	if err != nil {
		log.Printf("auth: lookup: %v", err)
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// Constant-shape failure: run bcrypt even when the account doesn't exist
	// so logins can't be enumerated by response timing.
	hash := dummyHash
	if acct != nil {
		hash = acct.PasswordHash
	}
	if !CheckPassword(hash, req.Password) || acct == nil {
		log.Printf("auth: failed login for %q from %s", login, ip)
		jsonError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}

	if acct.TOTPSecret != "" {
		if strings.TrimSpace(req.Code) == "" {
			// The password was right; the second factor is still owed.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "two-factor code required", "totp_required": true})
			return
		}
		if !m.checkSecondFactor(acct, req.Code) {
			log.Printf("auth: wrong second factor for %q from %s", login, ip)
			jsonError(w, http.StatusUnauthorized, "invalid two-factor code")
			return
		}
	}

	if err := m.startSession(w, r, acct.ID, m.homeWorkspace(acct.ID)); err != nil {
		log.Printf("auth: create session: %v", err)
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	log.Printf("auth: %s logged in from %s", acct.Username, ip)
	m.writeMe(w, m.identityFor(acct))
}

// homeWorkspace is where a fresh login lands: the default workspace when the
// account is in it, else the first it joined.
func (m *Manager) homeWorkspace(accountID string) string {
	if m.coord == nil {
		return coord.DefaultWorkspaceID
	}
	ws, err := m.coord.WorkspacesFor(coord.MemberUser, accountID)
	if err != nil || len(ws) == 0 {
		return ""
	}
	for _, w := range ws {
		if w.ID == coord.DefaultWorkspaceID {
			return w.ID
		}
	}
	return ws[0].ID
}

// startSession issues a session token and sets the cookie.
func (m *Manager) startSession(w http.ResponseWriter, r *http.Request, accountID, workspaceID string) error {
	token, tokenHash, err := newToken()
	if err != nil {
		return err
	}
	if err := m.store.createSession(tokenHash, accountID, workspaceID, time.Now().Add(m.cfg.SessionTTL)); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(m.cfg.SessionTTL.Seconds()),
	})
	return nil
}

// identityFor builds the identity /api/me reports right after a login, before
// the browser has sent the cookie back.
func (m *Manager) identityFor(a *account) *Identity {
	id := &Identity{AccountID: a.ID, Username: a.Username, Email: a.Email, DisplayName: a.DisplayName,
		PlatformAdmin: a.PlatformAdmin}
	if ws := m.homeWorkspace(a.ID); ws != "" {
		id.WorkspaceID = ws
		if m.coord != nil {
			id.Role, _ = m.coord.WorkspaceRole(ws, coord.MemberUser, a.ID)
		} else {
			id.Role = coord.RoleOwner
		}
	}
	return id
}

// HandleLogout deletes the current session and clears the cookie.
func (m *Manager) HandleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(CookieName); err == nil {
		_ = m.store.deleteSession(hashToken(c.Value))
	}
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: "", Path: "/", HttpOnly: true, MaxAge: -1,
		Secure: isHTTPS(r), SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, map[string]bool{"ok": true})
}

// MeResponse is what /api/me answers: who you are, where you are, and where
// else you could be.
type MeResponse struct {
	Enabled    bool                  `json:"enabled"`
	Username   string                `json:"username"` // kept for older clients
	Account    *Identity             `json:"account,omitempty"`
	Workspace  *coord.WorkspaceInfo  `json:"workspace,omitempty"`
	Workspaces []coord.WorkspaceInfo `json:"workspaces"`
	Signup     string                `json:"signup"`
	// RecoveryCodesLeft warns before two-factor recovery runs out.
	RecoveryCodesLeft int `json:"recovery_codes_left,omitempty"`
}

// HandleMe reports the logged-in user, or 401. When auth is disabled it
// returns 200 with enabled=false so the SPA skips the login screen.
func (m *Manager) HandleMe(w http.ResponseWriter, r *http.Request) {
	if !m.Enabled() {
		// Local and auth-off: the person at this browser is the operator.
		id := &Identity{AccountID: coord.OwnerUserID, Username: "", DisplayName: "owner",
			PlatformAdmin: true, WorkspaceID: coord.DefaultWorkspaceID, Role: coord.RoleOwner}
		resp := m.meFor(id)
		resp.Enabled = false
		writeJSON(w, resp)
		return
	}
	id := m.IdentityFromRequest(r)
	if id == nil {
		jsonError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	m.writeMe(w, id)
}

func (m *Manager) writeMe(w http.ResponseWriter, id *Identity) {
	writeJSON(w, m.meFor(id))
}

func (m *Manager) meFor(id *Identity) MeResponse {
	resp := MeResponse{Enabled: true, Username: id.Username, Account: id, Workspaces: []coord.WorkspaceInfo{},
		Signup: m.SignupMode()}
	if m.coord == nil {
		resp.Workspace = &coord.WorkspaceInfo{ID: coord.DefaultWorkspaceID, Slug: "default", Name: "BomClaw", Role: coord.RoleOwner}
		resp.Workspaces = []coord.WorkspaceInfo{*resp.Workspace}
		return resp
	}
	if id.TOTPEnabled {
		resp.RecoveryCodesLeft = m.recoveryLeft(id.AccountID)
	}
	if ws, err := m.coord.WorkspacesFor(coord.MemberUser, id.AccountID); err == nil {
		resp.Workspaces = ws
		for i := range ws {
			if ws[i].ID == id.WorkspaceID {
				resp.Workspace = &ws[i]
			}
		}
	}
	return resp
}

// IdentityFromRequest resolves the session cookie to who is asking, or nil.
func (m *Manager) IdentityFromRequest(r *http.Request) *Identity {
	if m == nil {
		return nil
	}
	c, err := r.Cookie(CookieName)
	if err != nil || c.Value == "" {
		return nil
	}
	id, err := m.store.session(hashToken(c.Value))
	if err != nil {
		log.Printf("auth: session lookup: %v", err)
		return nil
	}
	return id
}

// UserFromRequest is IdentityFromRequest under its older name.
func (m *Manager) UserFromRequest(r *http.Request) *Identity { return m.IdentityFromRequest(r) }

// RequestIdentity is who a request is from for the purposes of authorization:
// the signed-in identity, or nil when auth is off (and the caller is then the
// operator, as it always was).
func (m *Manager) RequestIdentity(r *http.Request) *Identity {
	if !m.Enabled() {
		return nil
	}
	return m.IdentityFromRequest(r)
}

// RequireAuth wraps a handler with a session check. When auth is disabled it
// passes through unchanged (local-only setups keep working with no users).
func (m *Manager) RequireAuth(next http.HandlerFunc) http.HandlerFunc {
	if !m.Enabled() {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		id := m.IdentityFromRequest(r)
		if id == nil {
			jsonError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r.WithContext(WithIdentity(r.Context(), id)))
	}
}

// RequirePlatformAdmin is RequireAuth for what reaches the machine itself:
// a shell, a dev server, a stored key. A workspace member is a login, not an
// operator.
func (m *Manager) RequirePlatformAdmin(next http.HandlerFunc) http.HandlerFunc {
	if !m.Enabled() {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		id := m.IdentityFromRequest(r)
		if id == nil {
			jsonError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if !id.PlatformAdmin {
			jsonError(w, http.StatusForbidden, "forbidden: operator only")
			return
		}
		next(w, r.WithContext(WithIdentity(r.Context(), id)))
	}
}

// IsLocalDirect reports whether the request came straight from loopback
// without any proxy/tunnel forwarding headers. Tunnel traffic always carries
// CF-Connecting-IP / X-Forwarded-* (added by cloudflared), so it can never
// masquerade as local-direct.
func IsLocalDirect(r *http.Request) bool {
	if r.Header.Get("CF-Connecting-IP") != "" ||
		r.Header.Get("X-Forwarded-For") != "" ||
		r.Header.Get("X-Forwarded-Proto") != "" {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// RequireAuthExceptLocal is RequirePlatformAdmin with a carve-out for direct
// loopback clients (the menu bar tray, local curl, an agent's own tools).
//
// Every route that used it — project files, previews, the status mirror,
// connector sign-in — hands out the machine, so a signed-in workspace member
// who is not the operator is refused here too.
func (m *Manager) RequireAuthExceptLocal(next http.HandlerFunc) http.HandlerFunc {
	if !m.Enabled() {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		id := m.IdentityFromRequest(r)
		if id == nil {
			if IsLocalDirect(r) {
				next(w, r)
				return
			}
			jsonError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if !id.PlatformAdmin {
			jsonError(w, http.StatusForbidden, "forbidden: operator only")
			return
		}
		next(w, r.WithContext(WithIdentity(r.Context(), id)))
	}
}

// CheckOrigin validates a WebSocket Origin header: same-host requests,
// localhost, and the configured public host are allowed.
func (m *Manager) CheckOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true // non-browser client
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	if host == r.Host || host == hostOnly(r.Host) {
		return true
	}
	if m != nil && m.cfg.PublicHost != "" && strings.EqualFold(host, m.cfg.PublicHost) {
		return true
	}
	return false
}

// --- helpers ---

func newToken() (token, tokenHash string, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(raw)
	return token, hashToken(token), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// clientIP prefers the Cloudflare/proxy headers set by the tunnel.
func clientIP(r *http.Request) string {
	if ip := r.Header.Get("CF-Connecting-IP"); ip != "" {
		return ip
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if first, _, ok := strings.Cut(xff, ","); ok {
			return strings.TrimSpace(first)
		}
		return strings.TrimSpace(xff)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return hostport
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func jsonError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
