package main

import (
	"log"
	"os"
	"time"

	"github.com/ngocp/goterm-control/internal/auth"
	"github.com/ngocp/goterm-control/internal/config"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/mailer"
	"github.com/ngocp/goterm-control/internal/storage"
)

// newAuthManager builds the dashboard login for a gateway or the dashboard
// process. With the shared database, accounts and workspaces live there and
// the single pre-workspace login is carried over as the operator ("owner");
// without it, the agent's own one-account table is all there is.
func newAuthManager(cfg *config.Config, db *storage.DB, coordDB *coord.DB) *auth.Manager {
	users := storage.NewUserStore(db)
	m := auth.NewManager(auth.Config{
		Enabled:             cfg.Gateway.Auth.Enabled,
		PublicHost:          cfg.Gateway.Auth.PublicHost,
		SessionTTL:          time.Duration(cfg.Gateway.Auth.SessionTTLHours) * time.Hour,
		Signup:              cfg.Gateway.Auth.Signup,
		EmailSignup:         cfg.Gateway.Auth.EmailSignupOn(),
		SelfServeWorkspaces: cfg.Gateway.Auth.SelfServeOn(),
		WorkspaceBots:       cfg.Gateway.Auth.WorkspaceBotList(),
		BaseURL:             cfg.Gateway.Auth.BaseURL(),
		GoogleClientID:      cfg.Gateway.Auth.Google.ClientID,
		GoogleClientSecret:  os.Getenv(cfg.Gateway.Auth.Google.ClientSecretEnv),
		Mailer: mailer.New(mailer.Config{
			Host:     cfg.Gateway.Auth.SMTP.Host,
			Port:     cfg.Gateway.Auth.SMTP.Port,
			Username: cfg.Gateway.Auth.SMTP.Username,
			Password: os.Getenv(cfg.Gateway.Auth.SMTP.PasswordEnv),
			From:     cfg.Gateway.Auth.SMTP.From,
		}),
	}, users)
	if coordDB == nil {
		return m
	}
	if legacy, err := users.FirstUser(); err != nil {
		log.Printf("accounts: read legacy login: %v", err)
	} else if legacy != nil {
		if ok, err := coordDB.ImportLegacyOwner(legacy.Username, legacy.PasswordHash); err != nil {
			log.Printf("accounts: import legacy login: %v", err)
		} else if ok {
			log.Printf("accounts: %q is now the operator account in the shared database — sign in again once", legacy.Username)
		}
	}
	m.UseCoord(coordDB)
	log.Printf("accounts: shared accounts and workspaces on (signup=%s, email=%v, google=%v)", m.SignupMode(), m.CanEmail(), m.GoogleEnabled())
	return m
}

// inviteMailer is the hook the invite RPC emails through, or nil.
func inviteMailer(m *auth.Manager) func(to, workspace, inviter, token string) error {
	if !m.CanEmail() {
		return nil
	}
	return m.EmailInvite
}
