package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

// Sign in with Google — OpenID Connect, authorization-code flow.
//
// Who a Google login becomes, in order:
//  1. the account already linked to that Google id;
//  2. the account with that VERIFIED email, which is then linked;
//  3. a new account — the operator on an empty install; through the invite
//     the person clicked; or, when signup is open, with a workspace of their
//     own named after their company's mail domain.
//
// Anything else is refused: a Google login is not a way past `signup: invite`.
// Two-factor is not asked again — Google's own sign-in is that second factor.

// Google endpoints and the paths here.
const (
	GoogleStartPath    = "/api/auth/google/start"
	GoogleCallbackPath = "/api/auth/google/callback"
	oauthStateCookie   = "bomclaw_oauth"
)

type googleFlow struct {
	authURL, tokenURL, userURL string
	client                     *http.Client

	mu     sync.Mutex
	states map[string]googleState
}

type googleState struct {
	invite  string
	created time.Time
}

func newGoogleFlow() *googleFlow {
	return &googleFlow{
		authURL:  "https://accounts.google.com/o/oauth2/v2/auth",
		tokenURL: "https://oauth2.googleapis.com/token",
		userURL:  "https://openidconnect.googleapis.com/v1/userinfo",
		client:   &http.Client{Timeout: 15 * time.Second},
		states:   map[string]googleState{},
	}
}

// GoogleEnabled reports whether "Sign in with Google" is configured.
func (m *Manager) GoogleEnabled() bool {
	return m != nil && m.coord != nil && m.cfg.GoogleClientID != "" && m.cfg.GoogleClientSecret != ""
}

// redirectURI is the callback Google sends the browser back to. From the
// configured public address; a loopback request (local testing) may use its
// own origin.
func (m *Manager) redirectURI(r *http.Request) string {
	if m.cfg.BaseURL != "" {
		return m.cfg.BaseURL + GoogleCallbackPath
	}
	if IsLocalDirect(r) {
		return "http://" + r.Host + GoogleCallbackPath
	}
	return ""
}

// HandleGoogleStart sends the browser to Google. ?invite=<token> carries an
// invite through the round trip.
func (m *Manager) HandleGoogleStart(w http.ResponseWriter, r *http.Request) {
	if !m.GoogleEnabled() {
		http.Error(w, "Google sign-in is not configured", http.StatusNotFound)
		return
	}
	redirect := m.redirectURI(r)
	if redirect == "" {
		http.Error(w, "set gateway.auth.public_url to use Google sign-in", http.StatusPreconditionFailed)
		return
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	state := base64.RawURLEncoding.EncodeToString(raw)
	g := m.google
	g.mu.Lock()
	for k, v := range g.states { // drop stale ones as we go
		if time.Since(v.created) > 10*time.Minute {
			delete(g.states, k)
		}
	}
	g.states[state] = googleState{invite: r.URL.Query().Get("invite"), created: time.Now()}
	g.mu.Unlock()
	// The state is also bound to this browser, so a link started elsewhere
	// cannot finish here (login CSRF).
	http.SetCookie(w, &http.Cookie{Name: oauthStateCookie, Value: state, Path: "/api/auth/google",
		HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteLaxMode, MaxAge: 600})
	q := url.Values{
		"client_id": {m.cfg.GoogleClientID}, "redirect_uri": {redirect}, "response_type": {"code"},
		"scope": {"openid email profile"}, "state": {state}, "prompt": {"select_account"},
	}
	http.Redirect(w, r, g.authURL+"?"+q.Encode(), http.StatusFound)
}

type googleUser struct {
	Sub           string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Name          string `json:"name"`
}

// HandleGoogleCallback finishes the round trip and signs the person in.
func (m *Manager) HandleGoogleCallback(w http.ResponseWriter, r *http.Request) {
	fail := func(reason string) {
		log.Printf("auth: google sign-in refused: %s", reason)
		http.Redirect(w, r, "/?sso_error="+url.QueryEscape(reason), http.StatusFound)
	}
	if !m.GoogleEnabled() {
		http.Error(w, "Google sign-in is not configured", http.StatusNotFound)
		return
	}
	if !m.signupRL.allow("google:" + clientIP(r)) {
		fail("too many attempts")
		return
	}
	state := r.URL.Query().Get("state")
	c, err := r.Cookie(oauthStateCookie)
	g := m.google
	g.mu.Lock()
	st, known := g.states[state]
	delete(g.states, state)
	g.mu.Unlock()
	if err != nil || c.Value != state || !known || time.Since(st.created) > 10*time.Minute {
		fail("sign-in expired, try again")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: oauthStateCookie, Value: "", Path: "/api/auth/google", MaxAge: -1})
	if e := r.URL.Query().Get("error"); e != "" {
		fail(e)
		return
	}
	user, err := m.googleUser(r.Context(), r.URL.Query().Get("code"), m.redirectURI(r))
	if err != nil {
		fail(err.Error())
		return
	}
	if !user.EmailVerified || user.Email == "" {
		fail("Google did not confirm this email address")
		return
	}
	acct, wsID, err := m.accountForGoogle(user, st.invite)
	if err != nil {
		fail(err.Error())
		return
	}
	if acct.Disabled {
		fail("this account is disabled")
		return
	}
	if wsID == "" {
		wsID = m.homeWorkspace(acct.ID)
	}
	if err := m.startSession(w, r, acct.ID, wsID); err != nil {
		fail("internal error")
		return
	}
	log.Printf("auth: %s signed in with Google from %s", acct.Username, clientIP(r))
	http.Redirect(w, r, "/", http.StatusFound)
}

func (m *Manager) googleUser(ctx context.Context, code, redirect string) (*googleUser, error) {
	if code == "" {
		return nil, errors.New("no authorization code")
	}
	g := m.google
	form := url.Values{"code": {code}, "client_id": {m.cfg.GoogleClientID}, "client_secret": {m.cfg.GoogleClientSecret},
		"redirect_uri": {redirect}, "grant_type": {"authorization_code"}}
	req, _ := http.NewRequestWithContext(ctx, "POST", g.tokenURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("token exchange: %w", err)
	}
	defer resp.Body.Close()
	var tok struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil || tok.AccessToken == "" {
		return nil, fmt.Errorf("token exchange failed %s", tok.Error)
	}
	req, _ = http.NewRequestWithContext(ctx, "GET", g.userURL, nil)
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	resp2, err := g.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("userinfo: %w", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("userinfo: HTTP %d", resp2.StatusCode)
	}
	var u googleUser
	if err := json.NewDecoder(resp2.Body).Decode(&u); err != nil || u.Sub == "" {
		return nil, errors.New("userinfo: no subject")
	}
	u.Email = strings.ToLower(strings.TrimSpace(u.Email))
	return &u, nil
}

// accountForGoogle resolves (or creates) the account a Google login is. The
// workspace id is set when the login just joined or made one.
func (m *Manager) accountForGoogle(u *googleUser, invite string) (*coord.Account, string, error) {
	db := m.coord
	if a, err := db.AccountByGoogle(u.Sub); err == nil {
		return a, "", m.redeemIfAny(a, invite)
	}
	if a, err := db.AccountByLogin(u.Email); err == nil {
		if a.GoogleSub != "" && a.GoogleSub != u.Sub {
			return nil, "", errors.New("this email is linked to a different Google account")
		}
		if err := db.LinkGoogle(a.ID, u.Sub); err != nil {
			return nil, "", err
		}
		return a, "", m.redeemIfAny(a, invite)
	}

	n, err := db.CountAccounts()
	if err != nil {
		return nil, "", err
	}
	bootstrap := n == 0
	var inv *coord.Invite
	switch {
	case bootstrap:
	case invite != "" && m.cfg.Signup != SignupClosed:
		if inv, err = db.InviteByToken(invite); err != nil {
			return nil, "", errors.New("this invite link is invalid, expired or already used")
		}
		if inv.Email != "" && inv.Email != u.Email {
			return nil, "", errors.New("this invite is for " + inv.Email)
		}
	case m.cfg.Signup == SignupOpen:
	default:
		return nil, "", errors.New("no account for " + u.Email + " — ask a workspace admin for an invite")
	}

	username, err := m.freeUsername(u.Email)
	if err != nil {
		return nil, "", err
	}
	// A random password nobody knows: the account signs in with Google, or
	// sets a password through "forgot password" later.
	pw := make([]byte, 24)
	_, _ = rand.Read(pw)
	hash, err := HashPassword(base64.RawURLEncoding.EncodeToString(pw))
	if err != nil {
		return nil, "", err
	}
	na := coord.NewAccount{Username: username, Email: u.Email, DisplayName: u.Name, PasswordHash: hash}
	if bootstrap {
		na.ID, na.PlatformAdmin = coord.OwnerUserID, true
	}
	a, err := db.CreateAccount(na)
	if err != nil {
		return nil, "", err
	}
	if err := db.LinkGoogle(a.ID, u.Sub); err != nil {
		return nil, "", err
	}
	switch {
	case bootstrap:
		return a, coord.DefaultWorkspaceID, nil
	case inv != nil:
		ws, err := db.RedeemInvite(invite, a)
		if err != nil {
			return nil, "", err
		}
		return a, ws.ID, nil
	default:
		ws, err := db.CreateWorkspace(companyName(u), "", a.ID)
		if errors.Is(err, coord.ErrSlugTaken) {
			ws, err = db.CreateWorkspace(companyName(u)+" "+username, "", a.ID)
		}
		if err != nil {
			return nil, "", err
		}
		return a, ws.ID, nil
	}
}

func (m *Manager) redeemIfAny(a *coord.Account, invite string) error {
	if invite == "" {
		return nil
	}
	_, err := m.coord.RedeemInvite(invite, a)
	return err
}

var nonUser = regexp.MustCompile(`[^a-z0-9_-]+`)

// freeUsername derives an unused username from an email's local part.
func (m *Manager) freeUsername(email string) (string, error) {
	base := strings.ToLower(strings.SplitN(email, "@", 2)[0])
	base = strings.Trim(nonUser.ReplaceAllString(strings.ReplaceAll(base, ".", ""), ""), "-_")
	if base == "" || base[0] < 'a' || base[0] > 'z' {
		base = "u" + base
	}
	if len(base) > 28 {
		base = base[:28]
	}
	if len(base) < 2 {
		base += "x"
	}
	for i := 0; i < 1000; i++ {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s%d", base, i+1)
		}
		if m.coord.ValidUsername(name) != nil {
			continue
		}
		if _, err := m.coord.AccountByLogin(name); errors.Is(err, coord.ErrNotFound) {
			return name, nil
		}
	}
	return "", errors.New("could not find a free username")
}

// companyName names a new workspace after the mail domain, the way a company
// is recognised — except for public mail, where it is the person's own.
func companyName(u *googleUser) string {
	domain := strings.SplitN(u.Email, "@", 2)[1]
	switch domain {
	case "gmail.com", "googlemail.com", "outlook.com", "hotmail.com", "yahoo.com", "icloud.com":
		if u.Name != "" {
			return u.Name + "'s workspace"
		}
		return "My workspace"
	}
	name := strings.SplitN(domain, ".", 2)[0]
	return strings.ToUpper(name[:1]) + name[1:]
}
