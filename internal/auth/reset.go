package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/mailer"
)

// Forgotten passwords and emailed invites.
//
// A reset link is a one-time token (hash stored, 1 hour, newest only) sent to
// the account's email. The request answers the same whether or not the
// account exists, so it cannot be used to find out who has one. Without mail
// configured the operator makes the link: `bomclaw user reset-link <user>`.

// ResetPath is where a reset link lands in the dashboard.
const ResetPath = "/app/reset/"

// ResetTTL is how long a reset link works.
const ResetTTL = time.Hour

// CanEmail reports whether links can be emailed from here.
func (m *Manager) CanEmail() bool {
	return m != nil && m.cfg.Mailer.Enabled() && m.cfg.BaseURL != ""
}

// HandleForgot answers POST /api/password/forgot {login}.
func (m *Manager) HandleForgot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !m.Enabled() || m.coord == nil {
		jsonError(w, http.StatusNotFound, "accounts are not available on this installation")
		return
	}
	if !m.rl.allow("forgot:" + clientIP(r)) {
		jsonError(w, http.StatusTooManyRequests, "too many attempts, try again later")
		return
	}
	var req struct {
		Login string `json:"login"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "bad request")
		return
	}
	resp := map[string]any{"ok": true, "emailed": m.CanEmail()}
	if !m.CanEmail() {
		writeJSON(w, resp)
		return
	}
	// The work happens off the request so a hit and a miss take the same time.
	go func(login string) {
		a, err := m.coord.AccountByLogin(login)
		if err != nil || a.Email == "" || a.Disabled {
			return
		}
		token, err := m.coord.CreatePasswordReset(a.ID, ResetTTL)
		if err != nil {
			log.Printf("auth: reset token for %s: %v", a.Username, err)
			return
		}
		body := fmt.Sprintf("Xin chào %s,\n\nCó người (hy vọng là bạn) yêu cầu đặt lại mật khẩu BomClaw cho tài khoản @%s.\n"+
			"Mở link sau trong vòng 1 giờ để đặt mật khẩu mới:\n\n%s%s%s\n\n"+
			"Nếu không phải bạn, bỏ qua email này — mật khẩu hiện tại vẫn giữ nguyên.\n",
			a.Name(), a.Username, m.cfg.BaseURL, ResetPath, token)
		if err := m.cfg.Mailer.Send(mailer.Message{To: a.Email, Subject: "Đặt lại mật khẩu BomClaw", Body: body}); err != nil {
			log.Printf("auth: send reset email to %s: %v", a.Username, err)
			return
		}
		log.Printf("auth: reset link emailed to %s", a.Username)
	}(req.Login)
	writeJSON(w, resp)
}

// HandleReset answers POST /api/password/reset {token, new}.
func (m *Manager) HandleReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !m.Enabled() || m.coord == nil {
		jsonError(w, http.StatusNotFound, "accounts are not available on this installation")
		return
	}
	if !m.rl.allow("reset:" + clientIP(r)) {
		jsonError(w, http.StatusTooManyRequests, "too many attempts, try again later")
		return
	}
	var req struct {
		Token string `json:"token"`
		New   string `json:"new"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "bad request")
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
	a, err := m.coord.ResetPassword(req.Token, hash)
	if errors.Is(err, coord.ErrResetInvalid) {
		jsonError(w, http.StatusBadRequest, "this reset link is invalid, expired or already used")
		return
	}
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	log.Printf("auth: password reset for %s from %s", a.Username, clientIP(r))
	// A reset proves the inbox, not the authenticator: with two-factor on,
	// signing in still asks for the code.
	if a.TOTPEnabled {
		writeJSON(w, map[string]any{"ok": true, "totp_required": true})
		return
	}
	if err := m.startSession(w, r, a.ID, m.homeWorkspace(a.ID)); err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	m.writeMe(w, m.identityFor(&account{ID: a.ID, Username: a.Username, Email: a.Email,
		DisplayName: a.Name(), PlatformAdmin: a.PlatformAdmin}))
}

// EmailInvite sends an invite link to the address it was made for. The error
// is the caller's to show; the link still works when handed over by hand.
func (m *Manager) EmailInvite(to, workspace, inviter, token string) error {
	if !m.CanEmail() {
		return fmt.Errorf("email is not configured (gateway.auth.smtp and public_url)")
	}
	body := fmt.Sprintf("%s mời bạn tham gia workspace %s trên BomClaw — nơi người và bot làm việc cùng nhau.\n\n"+
		"Tham gia tại:\n\n%s/app/invite/%s\n\nLink có hạn 7 ngày.\n", inviter, workspace, m.cfg.BaseURL, token)
	return m.cfg.Mailer.Send(mailer.Message{To: to, Subject: inviter + " mời bạn vào " + workspace, Body: body})
}
