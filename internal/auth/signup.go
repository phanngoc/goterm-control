package auth

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/mail"
	"strings"

	"github.com/ngocp/goterm-control/internal/coord"
)

// Slack-style account flows: create an account (with a new workspace, or
// through an invite into an existing one), accept an invite while signed in,
// switch workspace, create another workspace, change your name or password.
//
// All of them need the shared coord database: a coord-less install has one
// account made by `bomclaw passwd` and nothing to sign up into.

// Routes registers every auth endpoint on a mux.
func (m *Manager) Routes(mux *http.ServeMux) {
	mux.HandleFunc("/api/login", m.HandleLogin)
	mux.HandleFunc("/api/logout", m.HandleLogout)
	mux.HandleFunc("/api/me", m.HandleMe)
	mux.HandleFunc("/api/auth/config", m.HandleAuthConfig)
	mux.HandleFunc("/api/signup", m.HandleSignup)
	mux.HandleFunc("/api/invite", m.HandleInvitePreview)
	mux.HandleFunc("/api/invite/accept", m.HandleInviteAccept)
	mux.HandleFunc("/api/workspace/switch", m.HandleSwitchWorkspace)
	mux.HandleFunc("/api/workspaces", m.HandleCreateWorkspace)
	mux.HandleFunc("/api/profile", m.HandleProfile)
	mux.HandleFunc("/api/password", m.HandlePassword)
	mux.HandleFunc("/api/password/forgot", m.HandleForgot)
	mux.HandleFunc("/api/password/reset", m.HandleReset)
	mux.HandleFunc("/api/2fa/setup", m.HandleTOTPSetup)
	mux.HandleFunc("/api/2fa/enable", m.HandleTOTPEnable)
	mux.HandleFunc("/api/2fa/disable", m.HandleTOTPDisable)
	mux.HandleFunc(GoogleStartPath, m.HandleGoogleStart)
	mux.HandleFunc(GoogleCallbackPath, m.HandleGoogleCallback)
}

// AuthConfig is what the sign-in screen needs to know before anyone signs in.
type AuthConfig struct {
	Enabled bool   `json:"enabled"`
	Signup  string `json:"signup"`
	// Bootstrap: no account exists yet, so the next signup creates the
	// operator. The screen says so instead of offering a login nobody has.
	Bootstrap bool `json:"bootstrap"`
	// Accounts: whether signup is possible at all on this install.
	Accounts bool `json:"accounts"`
	// ResetByEmail: "forgot password" sends a link; otherwise the operator
	// makes one.
	ResetByEmail bool `json:"reset_by_email"`
	// Google: "Sign in with Google" is offered.
	Google bool `json:"google"`
	// EmailSignup: anyone may create an account with an email and a
	// password; it waits for the superadmin to approve it into a workspace.
	EmailSignup bool `json:"email_signup"`
	// SelfServe: after signing up, a person creates their own workspace.
	SelfServe bool `json:"self_serve"`
}

// HandleAuthConfig answers GET /api/auth/config. Public.
func (m *Manager) HandleAuthConfig(w http.ResponseWriter, r *http.Request) {
	cfg := AuthConfig{Enabled: m.Enabled(), Signup: m.SignupMode(), Accounts: m.coord != nil, ResetByEmail: m.CanEmail(), Google: m.GoogleEnabled(),
		EmailSignup: m.cfg.EmailSignup && m.coord != nil, SelfServe: m.cfg.SelfServeWorkspaces && m.coord != nil}
	if m.coord != nil {
		if n, err := m.coord.CountAccounts(); err == nil && n == 0 {
			cfg.Bootstrap = true
		}
	}
	if m.coord == nil {
		cfg.Signup = SignupClosed
	}
	writeJSON(w, cfg)
}

type signupRequest struct {
	Username      string `json:"username"`
	Email         string `json:"email"`
	DisplayName   string `json:"display_name"`
	Password      string `json:"password"`
	WorkspaceName string `json:"workspace_name"`
	WorkspaceSlug string `json:"workspace_slug"`
	Invite        string `json:"invite"`
	// ByEmail asks for an account made from an email alone (EmailSignup):
	// the username is derived from the address, and the account waits for
	// the superadmin to approve it into a workspace.
	ByEmail bool `json:"by_email"`
}

// HandleSignup creates an account and signs it in.
//
//   - The first account of an installation is the operator: it takes the id
//     "owner" — inheriting every room, DM and mention the single-account era
//     wrote under that name — and the default workspace, renamed if asked.
//   - With an invite, the account joins that workspace (modes invite, open).
//   - Without one, it creates a workspace of its own (mode open only).
func (m *Manager) HandleSignup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !m.Enabled() || m.coord == nil {
		jsonError(w, http.StatusNotFound, "signup is not available on this installation")
		return
	}
	if !m.signupRL.allow(clientIP(r)) {
		jsonError(w, http.StatusTooManyRequests, "too many signups from this address, try again later")
		return
	}
	var req signupRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "bad request")
		return
	}
	req.Username = strings.ToLower(strings.TrimSpace(req.Username))
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	if msg := ValidPassword(req.Password); msg != "" {
		jsonError(w, http.StatusBadRequest, msg)
		return
	}
	if req.Email != "" {
		if a, err := mail.ParseAddress(req.Email); err != nil || a.Address != req.Email {
			jsonError(w, http.StatusBadRequest, "email address is not valid")
			return
		}
	}

	n, err := m.coord.CountAccounts()
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	bootstrap := n == 0

	var inv *coord.Invite
	pending := false
	switch {
	case bootstrap:
	case req.ByEmail && req.Invite == "":
		// Not a way around the signup mode: the account gets no workspace,
		// so no room and no bot, until the superadmin approves it.
		if !m.cfg.EmailSignup {
			jsonError(w, http.StatusForbidden, "signup by email is turned off — ask for an invite link")
			return
		}
		if req.Email == "" {
			jsonError(w, http.StatusBadRequest, "email is required")
			return
		}
		if req.Username == "" {
			u, err := m.coord.UsernameFromEmail(req.Email)
			if err != nil {
				jsonError(w, http.StatusBadRequest, err.Error())
				return
			}
			req.Username = u
		}
		pending = true
	case req.Invite != "":
		if m.cfg.Signup == SignupClosed {
			jsonError(w, http.StatusForbidden, "signup is closed — ask the operator for an account")
			return
		}
		inv, err = m.coord.InviteByToken(req.Invite)
		if err != nil {
			jsonError(w, http.StatusBadRequest, "this invite link is invalid, expired or already used")
			return
		}
		if inv.Email != "" && inv.Email != req.Email {
			jsonError(w, http.StatusBadRequest, "this invite is for "+inv.Email)
			return
		}
	case m.cfg.Signup != SignupOpen:
		jsonError(w, http.StatusForbidden, "signup needs an invite link from a workspace admin")
		return
	default:
		if strings.TrimSpace(req.WorkspaceName) == "" {
			jsonError(w, http.StatusBadRequest, "workspace name is required")
			return
		}
	}

	hash, err := HashPassword(req.Password)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	na := coord.NewAccount{Username: req.Username, Email: req.Email, DisplayName: req.DisplayName, PasswordHash: hash}
	if bootstrap {
		na.ID, na.PlatformAdmin = coord.OwnerUserID, true
		// "owner" is reserved as a username, not as this id; check the
		// chosen name the same way any other signup is checked.
		if err := m.coord.ValidUsername(req.Username); err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	acct, err := m.coord.CreateAccount(na)
	if err != nil {
		jsonError(w, signupStatus(err), signupMessage(err))
		return
	}

	wsID := ""
	switch {
	case bootstrap:
		wsID = coord.DefaultWorkspaceID
		if name := strings.TrimSpace(req.WorkspaceName); name != "" {
			_ = m.coord.RenameWorkspace(wsID, name)
		}
	case inv != nil:
		ws, err := m.coord.RedeemInvite(req.Invite, acct)
		if err != nil {
			// The account exists; it can sign in and try another invite.
			log.Printf("auth: redeem invite for new account %s: %v", acct.Username, err)
			jsonError(w, http.StatusConflict, "account created, but the invite could not be used: "+err.Error())
			return
		}
		wsID = ws.ID
	case pending:
		// No workspace yet: the screen says the account waits for approval.
	default:
		ws, err := m.newWorkspace(req.WorkspaceName, req.WorkspaceSlug, acct.ID)
		if err != nil {
			log.Printf("auth: create workspace for %s: %v", acct.Username, err)
			jsonError(w, signupStatus(err), "account created, but the workspace could not be: "+signupMessage(err))
			return
		}
		wsID = ws.ID
	}

	if err := m.startSession(w, r, acct.ID, wsID); err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	log.Printf("auth: account %s (%s) signed up from %s, workspace %s, bootstrap=%v",
		acct.Username, acct.ID, clientIP(r), wsID, bootstrap)
	id := &Identity{AccountID: acct.ID, Username: acct.Username, Email: acct.Email, DisplayName: acct.Name(),
		PlatformAdmin: acct.PlatformAdmin, WorkspaceID: wsID}
	id.Role, _ = m.coord.WorkspaceRole(wsID, coord.MemberUser, acct.ID)
	m.writeMe(w, id)
}

func signupStatus(err error) int {
	switch {
	case errors.Is(err, coord.ErrUsernameTaken), errors.Is(err, coord.ErrEmailTaken), errors.Is(err, coord.ErrSlugTaken):
		return http.StatusConflict
	}
	return http.StatusBadRequest
}

func signupMessage(err error) string {
	switch {
	case errors.Is(err, coord.ErrUsernameTaken):
		return "that username is taken"
	case errors.Is(err, coord.ErrEmailTaken):
		return "an account with that email already exists — sign in instead"
	case errors.Is(err, coord.ErrSlugTaken):
		return "that workspace address is taken"
	}
	return strings.TrimPrefix(err.Error(), "coord: ")
}

// InvitePreview is what an invite link shows before anyone acts on it.
type InvitePreview struct {
	Workspace   string `json:"workspace"`
	Slug        string `json:"slug"`
	Role        string `json:"role"`
	Email       string `json:"email,omitempty"`
	InvitedBy   string `json:"invited_by"`
	ExpiresAt   string `json:"expires_at"`
	SignupOpen  bool   `json:"signup_open"` // whether a new account may be created with it
	AlreadyIn   bool   `json:"already_in,omitempty"`
	WorkspaceID string `json:"workspace_id"`
}

// HandleInvitePreview answers GET /api/invite?token=…. Public: the person
// clicking the link may not have an account yet.
func (m *Manager) HandleInvitePreview(w http.ResponseWriter, r *http.Request) {
	if m.coord == nil {
		jsonError(w, http.StatusNotFound, "invites are not available on this installation")
		return
	}
	if !m.rl.allow("invite:" + clientIP(r)) {
		jsonError(w, http.StatusTooManyRequests, "too many attempts, try again later")
		return
	}
	inv, err := m.coord.InviteByToken(r.URL.Query().Get("token"))
	if err != nil {
		jsonError(w, http.StatusNotFound, "this invite link is invalid, expired or already used")
		return
	}
	ws, err := m.coord.WorkspaceByID(inv.WorkspaceID)
	if err != nil {
		jsonError(w, http.StatusNotFound, "this invite link is invalid, expired or already used")
		return
	}
	p := InvitePreview{Workspace: ws.Name, Slug: ws.Slug, Role: inv.Role, Email: inv.Email,
		ExpiresAt: inv.ExpiresAt.Format("2006-01-02T15:04:05Z07:00"), SignupOpen: m.cfg.Signup != SignupClosed,
		WorkspaceID: ws.ID}
	if by, err := m.coord.AccountByID(inv.CreatedBy); err == nil {
		p.InvitedBy = by.Name()
	}
	if id := m.IdentityFromRequest(r); id != nil {
		role, _ := m.coord.WorkspaceRole(ws.ID, coord.MemberUser, id.AccountID)
		p.AlreadyIn = role != ""
	}
	writeJSON(w, p)
}

// HandleInviteAccept answers POST /api/invite/accept {token} for a signed-in
// account, and moves the session into the workspace it joined.
func (m *Manager) HandleInviteAccept(w http.ResponseWriter, r *http.Request) {
	id, ok := m.signedIn(w, r)
	if !ok {
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "bad request")
		return
	}
	acct, err := m.coord.AccountByID(id.AccountID)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	ws, err := m.coord.RedeemInvite(req.Token, acct)
	if err != nil {
		msg := "this invite link is invalid, expired or already used"
		if strings.Contains(err.Error(), "this invite is for") {
			msg = strings.TrimPrefix(err.Error(), coord.ErrInviteInvalid.Error()+": ")
		}
		jsonError(w, http.StatusBadRequest, msg)
		return
	}
	_ = m.coord.SetSessionWorkspace(id.tokenHash, ws.ID)
	m.writeMe(w, m.IdentityFromRequest(r))
}

// HandleSwitchWorkspace answers POST /api/workspace/switch {workspace_id}.
func (m *Manager) HandleSwitchWorkspace(w http.ResponseWriter, r *http.Request) {
	id, ok := m.signedIn(w, r)
	if !ok {
		return
	}
	var req struct {
		WorkspaceID string `json:"workspace_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "bad request")
		return
	}
	role, err := m.coord.WorkspaceRole(req.WorkspaceID, coord.MemberUser, id.AccountID)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if role == "" {
		jsonError(w, http.StatusForbidden, "you are not a member of that workspace")
		return
	}
	if err := m.coord.SetSessionWorkspace(id.tokenHash, req.WorkspaceID); err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	m.writeMe(w, m.IdentityFromRequest(r))
}

// newWorkspace makes a workspace for someone who asked for one of their own,
// and puts the configured bots in it. A bot that is not a registered agent is
// skipped, and a bot that cannot be added does not undo the workspace: the
// operator can still add one by hand (bomclaw workspace add-agent).
func (m *Manager) newWorkspace(name, slug, ownerID string) (*coord.WorkspaceInfo, error) {
	ws, err := m.coord.CreateWorkspace(name, slug, ownerID)
	if err != nil {
		return nil, err
	}
	for _, bot := range m.cfg.WorkspaceBots {
		if ok, err := m.coord.IsAgent(bot); err != nil || !ok {
			log.Printf("auth: workspace %s: %q is not a registered agent; not added", ws.Slug, bot)
			continue
		}
		if err := m.coord.AddWorkspaceMember(ws.ID, coord.MemberAgent, bot, coord.RoleMember); err != nil {
			log.Printf("auth: workspace %s: add bot %s: %v", ws.Slug, bot, err)
		}
	}
	return ws, nil
}

// HandleCreateWorkspace answers POST /api/workspaces {name, slug}. Anyone may
// when signup is open; otherwise only the operator, since a workspace is what
// a company is handed.
func (m *Manager) HandleCreateWorkspace(w http.ResponseWriter, r *http.Request) {
	id, ok := m.signedIn(w, r)
	if !ok {
		return
	}
	if !id.PlatformAdmin && m.cfg.Signup != SignupOpen && !m.cfg.SelfServeWorkspaces {
		jsonError(w, http.StatusForbidden, "only the operator can create workspaces on this installation")
		return
	}
	if !id.PlatformAdmin {
		// Self-serve, within the plan: one on Free, more on a paid plan.
		if err := m.coord.CanCreateWorkspace(id.AccountID); err != nil {
			jsonError(w, http.StatusPaymentRequired, err.Error())
			return
		}
	}
	var req struct {
		Name string `json:"name"`
		Slug string `json:"slug"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "bad request")
		return
	}
	ws, err := m.newWorkspace(req.Name, req.Slug, id.AccountID)
	if err != nil {
		jsonError(w, signupStatus(err), signupMessage(err))
		return
	}
	_ = m.coord.SetSessionWorkspace(id.tokenHash, ws.ID)
	m.writeMe(w, m.IdentityFromRequest(r))
}

// HandleProfile answers POST /api/profile {display_name}.
func (m *Manager) HandleProfile(w http.ResponseWriter, r *http.Request) {
	id, ok := m.signedIn(w, r)
	if !ok {
		return
	}
	var req struct {
		DisplayName string `json:"display_name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "bad request")
		return
	}
	if len([]rune(req.DisplayName)) > 64 {
		jsonError(w, http.StatusBadRequest, "display name is at most 64 characters")
		return
	}
	if err := m.coord.UpdateProfile(id.AccountID, req.DisplayName); err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	m.writeMe(w, m.IdentityFromRequest(r))
}

// HandlePassword answers POST /api/password {current, new}. Every session of
// the account ends, this one included; the browser signs in again.
func (m *Manager) HandlePassword(w http.ResponseWriter, r *http.Request) {
	id, ok := m.signedIn(w, r)
	if !ok {
		return
	}
	if !m.rl.allow("pw:" + id.AccountID) {
		jsonError(w, http.StatusTooManyRequests, "too many attempts, try again later")
		return
	}
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "bad request")
		return
	}
	acct, err := m.coord.AccountByID(id.AccountID)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !CheckPassword(acct.PasswordHash, req.Current) {
		jsonError(w, http.StatusUnauthorized, "current password is wrong")
		return
	}
	if msg := ValidPassword(req.New); msg != "" {
		jsonError(w, http.StatusBadRequest, msg)
		return
	}
	hash, err := HashPassword(req.New)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if err := m.coord.SetAccountPassword(acct.ID, hash); err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// signedIn is the guard shared by the endpoints that act on an account.
func (m *Manager) signedIn(w http.ResponseWriter, r *http.Request) (*Identity, bool) {
	if r.Method != http.MethodPost {
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		return nil, false
	}
	if !m.Enabled() || m.coord == nil {
		jsonError(w, http.StatusNotFound, "accounts are not available on this installation")
		return nil, false
	}
	id := m.IdentityFromRequest(r)
	if id == nil {
		jsonError(w, http.StatusUnauthorized, "unauthorized")
		return nil, false
	}
	return id, true
}
