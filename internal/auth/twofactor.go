package auth

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"
)

// Two-factor sign-in: an authenticator app (TOTP) plus ten one-time recovery
// codes. Set up in two steps — setup shows a secret, enable proves the app has
// it — so a half-finished setup never locks anyone out.

const recoveryCount = 10

// checkSecondFactor accepts a current authenticator code, or spends a
// recovery code.
func (m *Manager) checkSecondFactor(a *account, code string) bool {
	code = strings.ToLower(strings.TrimSpace(code))
	if CheckTOTP(a.TOTPSecret, code, time.Now()) {
		return true
	}
	if m.coord == nil || len(code) < 8 {
		return false
	}
	ok, err := m.coord.UseRecoveryCode(a.ID, hashToken(code))
	if err != nil {
		log.Printf("auth: recovery code for %s: %v", a.Username, err)
		return false
	}
	if ok {
		log.Printf("auth: %s signed in with a recovery code", a.Username)
	}
	return ok
}

// HandleTOTPSetup answers POST /api/2fa/setup: a new pending secret and the
// otpauth:// URI for it.
func (m *Manager) HandleTOTPSetup(w http.ResponseWriter, r *http.Request) {
	id, ok := m.signedIn(w, r)
	if !ok {
		return
	}
	secret, err := NewTOTPSecret()
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if err := m.coord.SetTOTPPending(id.AccountID, secret); err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	label := id.Username
	if id.Email != "" {
		label = id.Email
	}
	writeJSON(w, map[string]string{"secret": secret, "uri": TOTPURI(secret, label, "BomClaw")})
}

// HandleTOTPEnable answers POST /api/2fa/enable {code}: the pending secret
// becomes the account's, and the recovery codes are shown — once.
func (m *Manager) HandleTOTPEnable(w http.ResponseWriter, r *http.Request) {
	id, ok := m.signedIn(w, r)
	if !ok {
		return
	}
	if !m.rl.allow("2fa:" + id.AccountID) {
		jsonError(w, http.StatusTooManyRequests, "too many attempts, try again later")
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "bad request")
		return
	}
	secret, err := m.coord.TOTPPending(id.AccountID)
	if err != nil || secret == "" {
		jsonError(w, http.StatusBadRequest, "start two-factor setup first")
		return
	}
	if !CheckTOTP(secret, req.Code, time.Now()) {
		jsonError(w, http.StatusBadRequest, "that code does not match — check the time on your phone and try the next one")
		return
	}
	codes, err := NewRecoveryCodes(recoveryCount)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	hashes := make([]string, len(codes))
	for i, c := range codes {
		hashes[i] = hashToken(c)
	}
	if err := m.coord.EnableTOTP(id.AccountID, secret, hashes); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	log.Printf("auth: %s turned on two-factor sign-in", id.Username)
	writeJSON(w, map[string]any{"ok": true, "recovery_codes": codes})
}

// HandleTOTPDisable answers POST /api/2fa/disable {password, code}: both
// factors, so a borrowed open session cannot strip the second one.
func (m *Manager) HandleTOTPDisable(w http.ResponseWriter, r *http.Request) {
	id, ok := m.signedIn(w, r)
	if !ok {
		return
	}
	if !m.rl.allow("2fa:" + id.AccountID) {
		jsonError(w, http.StatusTooManyRequests, "too many attempts, try again later")
		return
	}
	var req struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "bad request")
		return
	}
	a, err := m.coord.AccountByID(id.AccountID)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	acct := &account{ID: a.ID, Username: a.Username, TOTPSecret: a.TOTPSecret}
	if !CheckPassword(a.PasswordHash, req.Password) || (a.TOTPSecret != "" && !m.checkSecondFactor(acct, req.Code)) {
		jsonError(w, http.StatusUnauthorized, "password or code is wrong")
		return
	}
	if err := m.coord.DisableTOTP(a.ID); err != nil {
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	log.Printf("auth: %s turned off two-factor sign-in", a.Username)
	writeJSON(w, map[string]bool{"ok": true})
}

// recoveryLeft is how many recovery codes an account has left, for /api/me.
func (m *Manager) recoveryLeft(accountID string) int {
	if m.coord == nil {
		return 0
	}
	n, _ := m.coord.RecoveryCodesLeft(accountID)
	return n
}
