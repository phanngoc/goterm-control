package auth

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/storage"
)

// Identity is who a request comes from: the account, and the workspace the
// session is looking at.
type Identity struct {
	AccountID     string `json:"id"`
	Username      string `json:"username"`
	Email         string `json:"email,omitempty"`
	DisplayName   string `json:"display_name"`
	PlatformAdmin bool   `json:"platform_admin"`

	WorkspaceID string `json:"workspace_id"`
	Role        string `json:"role"` // the account's role in WorkspaceID

	TOTPEnabled bool `json:"totp_enabled"`

	tokenHash string
}

// CanManageWorkspace reports whether this identity may invite and remove
// people in its current workspace. A platform admin may, everywhere.
func (id *Identity) CanManageWorkspace() bool {
	return id != nil && (id.PlatformAdmin || coord.CanManage(id.Role))
}

type ctxKey struct{}

// WithIdentity returns a context carrying who is asking.
func WithIdentity(ctx context.Context, id *Identity) context.Context {
	if id == nil {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{}, id)
}

// IdentityFrom returns who is asking, or nil when nobody signed in did — the
// local, auth-disabled case, or an agent's own CLI. Callers treat nil as the
// operator, which is what those callers have always been.
func IdentityFrom(ctx context.Context) *Identity {
	id, _ := ctx.Value(ctxKey{}).(*Identity)
	return id
}

// account is a credential as the login handler needs it.
type account struct {
	ID            string
	Username      string
	Email         string
	DisplayName   string
	PasswordHash  string
	PlatformAdmin bool
	TOTPSecret    string // set: a second factor is required
}

// store is where logins and sessions live: the shared coord database
// normally, the agent's own database for a coord-less install.
type store interface {
	lookup(login string) (*account, error) // nil, nil when there is none
	createSession(tokenHash, accountID, workspaceID string, expires time.Time) error
	session(tokenHash string) (*Identity, error) // nil, nil when there is none
	deleteSession(tokenHash string) error
}

// --- legacy: the one-account table in goterm.db ------------------------------

type legacyStore struct{ users *storage.UserStore }

func (s legacyStore) lookup(login string) (*account, error) {
	if s.users == nil {
		return nil, nil
	}
	u, err := s.users.GetUser(login)
	if err != nil || u == nil {
		return nil, err
	}
	return &account{ID: strconv.FormatInt(u.ID, 10), Username: u.Username, DisplayName: u.Username,
		PasswordHash: u.PasswordHash, PlatformAdmin: true}, nil
}

func (s legacyStore) createSession(tokenHash, accountID, _ string, expires time.Time) error {
	id, err := strconv.ParseInt(accountID, 10, 64)
	if err != nil {
		return err
	}
	return s.users.CreateWebSession(tokenHash, id, expires)
}

func (s legacyStore) session(tokenHash string) (*Identity, error) {
	if s.users == nil {
		return nil, nil
	}
	u, err := s.users.GetWebSession(tokenHash)
	if err != nil || u == nil {
		return nil, err
	}
	// The single account of a coord-less install is the operator.
	return &Identity{AccountID: coord.OwnerUserID, Username: u.Username, DisplayName: u.Username,
		PlatformAdmin: true, WorkspaceID: coord.DefaultWorkspaceID, Role: coord.RoleOwner, tokenHash: tokenHash}, nil
}

func (s legacyStore) deleteSession(tokenHash string) error {
	if s.users == nil {
		return nil
	}
	return s.users.DeleteWebSession(tokenHash)
}

// --- coord: accounts and workspaces shared by every process -----------------

type coordStore struct{ db *coord.DB }

func (s coordStore) lookup(login string) (*account, error) {
	a, err := s.db.AccountByLogin(login)
	if errors.Is(err, coord.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if a.Disabled {
		return nil, nil
	}
	return &account{ID: a.ID, Username: a.Username, Email: a.Email, DisplayName: a.Name(),
		PasswordHash: a.PasswordHash, PlatformAdmin: a.PlatformAdmin, TOTPSecret: a.TOTPSecret}, nil
}

func (s coordStore) createSession(tokenHash, accountID, workspaceID string, expires time.Time) error {
	return s.db.CreateAuthSession(tokenHash, accountID, workspaceID, expires)
}

func (s coordStore) session(tokenHash string) (*Identity, error) {
	sess, err := s.db.AuthSessionByToken(tokenHash)
	if errors.Is(err, coord.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a := sess.Account
	id := &Identity{AccountID: a.ID, Username: a.Username, Email: a.Email, DisplayName: a.Name(),
		PlatformAdmin: a.PlatformAdmin, WorkspaceID: sess.WorkspaceID, TOTPEnabled: a.TOTPEnabled, tokenHash: tokenHash}

	// The session names a workspace; the membership table decides whether
	// that still holds. Removed since? Fall back to one that does.
	if id.WorkspaceID != "" {
		role, err := s.db.WorkspaceRole(id.WorkspaceID, coord.MemberUser, a.ID)
		if err != nil {
			return nil, err
		}
		if _, werr := s.db.WorkspaceByID(id.WorkspaceID); werr != nil {
			role = ""
		}
		id.Role = role
	}
	if id.Role == "" {
		id.WorkspaceID = ""
		ws, err := s.db.WorkspacesFor(coord.MemberUser, a.ID)
		if err != nil {
			return nil, err
		}
		if len(ws) > 0 {
			id.WorkspaceID, id.Role = ws[0].ID, ws[0].Role
			_ = s.db.SetSessionWorkspace(tokenHash, id.WorkspaceID)
		}
	}
	return id, nil
}

func (s coordStore) deleteSession(tokenHash string) error { return s.db.DeleteAuthSession(tokenHash) }
