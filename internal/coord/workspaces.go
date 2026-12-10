package coord

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Workspaces and the people in them.
//
// Until v19 this installation had exactly one human, the constant OwnerUserID,
// and a login table of one row in agent 1's own database. A workspace is the
// Slack unit of "a company": the people, the bots, and the rooms they share.
// It lives here, in the database every process opens, because every process
// needs it — the dashboard checks a login, an agent resolves an @name in a
// room, and both must agree on who exists.
//
// Two kinds of power, kept apart on purpose:
//
//   - A workspace ROLE (owner | admin | member) is power over the workspace:
//     who is in it, what rooms it has.
//   - PLATFORM ADMIN is power over the machine. The agents run shell commands
//     here, so the terminal, secrets, infra and talking to an agent outside a
//     room are the operator's alone. Owning a workspace does not grant it, and
//     a bot only enters a workspace when a platform admin puts it there — a
//     stranger who signs up gets an empty workspace, not a shell.
//
// The legacy owner keeps the id "owner". Every DM, mention and Telegram mirror
// written since v6 names that id, so the account that inherits them must carry
// it rather than be translated to it.

// DefaultWorkspaceID is the workspace that existed before workspaces did: every
// channel created before v19 belongs to it, and every agent joins it.
const DefaultWorkspaceID = "w_default"

// Workspace roles.
const (
	RoleOwner  = "owner"
	RoleAdmin  = "admin"
	RoleMember = "member"
)

// Errors a caller is expected to branch on.
var (
	ErrLastOwner       = errors.New("coord: a workspace must keep at least one owner")
	ErrInviteInvalid   = errors.New("coord: invite is invalid, expired or used up")
	ErrResetInvalid    = errors.New("coord: reset link is invalid, expired or already used")
	ErrUsernameTaken   = errors.New("coord: username is taken")
	ErrEmailTaken      = errors.New("coord: email is already registered")
	ErrSlugTaken       = errors.New("coord: workspace address is taken")
	ErrNotMember       = errors.New("coord: not a member of this workspace")
	ErrChannelConflict = errors.New("coord: a room with that name already exists in another workspace")
)

var workspaceSchema = []string{
	`CREATE TABLE IF NOT EXISTS accounts (
		id             TEXT PRIMARY KEY,                -- 'owner' for the legacy account, else 'u_' || uuid
		username       TEXT NOT NULL COLLATE NOCASE UNIQUE,
		email          TEXT NOT NULL DEFAULT '' COLLATE NOCASE,
		display_name   TEXT NOT NULL DEFAULT '',
		password_hash  TEXT NOT NULL,
		platform_admin INTEGER NOT NULL DEFAULT 0,
		created_at     TEXT NOT NULL,
		disabled_at    TEXT NOT NULL DEFAULT ''
	) STRICT`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_accounts_email ON accounts(email) WHERE email != ''`,

	// The workspace a session is looking at travels with the session, not the
	// account: two tabs can be in two companies.
	`CREATE TABLE IF NOT EXISTS auth_sessions (
		token_hash   TEXT PRIMARY KEY,
		account_id   TEXT NOT NULL,
		workspace_id TEXT NOT NULL DEFAULT '',
		expires_at   TEXT NOT NULL,
		created_at   TEXT NOT NULL
	) STRICT`,
	`CREATE INDEX IF NOT EXISTS idx_auth_sessions_account ON auth_sessions(account_id)`,

	`CREATE TABLE IF NOT EXISTS workspaces (
		id          TEXT PRIMARY KEY,                   -- 'w_default' or 'w_' || uuid
		slug        TEXT NOT NULL COLLATE NOCASE UNIQUE,
		name        TEXT NOT NULL,
		created_by  TEXT NOT NULL,
		created_at  TEXT NOT NULL,
		archived_at TEXT NOT NULL DEFAULT ''
	) STRICT`,

	// People and bots, one table: a bot is a member of a company the same way
	// a person is, and "who is in here" should be one query.
	`CREATE TABLE IF NOT EXISTS workspace_members (
		workspace_id TEXT NOT NULL,
		member_kind  TEXT NOT NULL,                     -- user | agent
		member_id    TEXT NOT NULL,
		role         TEXT NOT NULL DEFAULT 'member',    -- owner | admin | member
		joined_at    TEXT NOT NULL,
		PRIMARY KEY (workspace_id, member_kind, member_id)
	) STRICT`,
	`CREATE INDEX IF NOT EXISTS idx_workspace_members_who ON workspace_members(member_kind, member_id)`,

	// Only the hash of an invite token is stored: the link is a credential,
	// and a copy of this file must not be a stack of working invitations.
	`CREATE TABLE IF NOT EXISTS workspace_invites (
		id           TEXT PRIMARY KEY,                  -- 'wi_' || uuid
		token_hash   TEXT NOT NULL UNIQUE,
		workspace_id TEXT NOT NULL,
		email        TEXT NOT NULL DEFAULT '',          -- '' = anyone holding the link
		role         TEXT NOT NULL DEFAULT 'member',
		created_by   TEXT NOT NULL,
		created_at   TEXT NOT NULL,
		expires_at   TEXT NOT NULL,
		max_uses     INTEGER NOT NULL DEFAULT 1,        -- 0 = unlimited until expiry
		uses         INTEGER NOT NULL DEFAULT 0,
		revoked_at   TEXT NOT NULL DEFAULT ''
	) STRICT`,
	`CREATE INDEX IF NOT EXISTS idx_workspace_invites_ws ON workspace_invites(workspace_id, created_at DESC)`,

	// A forgotten password: a one-time link, stored as a hash like invites.
	`CREATE TABLE IF NOT EXISTS password_resets (
		token_hash TEXT PRIMARY KEY,
		account_id TEXT NOT NULL,
		created_at TEXT NOT NULL,
		expires_at TEXT NOT NULL,
		used_at    TEXT NOT NULL DEFAULT ''
	) STRICT`,
	`CREATE INDEX IF NOT EXISTS idx_password_resets_account ON password_resets(account_id)`,
}

// migrateWorkspaces runs after the channel tables exist. Every statement is
// idempotent, so two processes opening the file together is harmless.
func (db *DB) migrateWorkspaces() error {
	for _, stmt := range workspaceSchema {
		if _, err := db.conn.Exec(stmt); err != nil {
			return fmt.Errorf("%s: %w", firstLine(stmt), err)
		}
	}
	// Two-factor sign-in (v19): the authenticator secret, one being set up
	// but not yet confirmed, and the hashes of unused recovery codes.
	for _, c := range []struct{ name, decl string }{
		{"totp_secret", "TEXT NOT NULL DEFAULT ''"},
		{"totp_pending", "TEXT NOT NULL DEFAULT ''"},
		{"totp_recovery", "TEXT NOT NULL DEFAULT ''"},
		{"google_sub", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := db.ensureColumn("accounts", c.name, c.decl); err != nil {
			return err
		}
	}
	// Not "workspace": that column (v8) is a project's folder on disk.
	if err := db.ensureColumn("channels", "workspace_id", "TEXT NOT NULL DEFAULT '"+DefaultWorkspaceID+"'"); err != nil {
		return err
	}
	if _, err := db.conn.Exec(`CREATE INDEX IF NOT EXISTS idx_channels_workspace ON channels(workspace_id)`); err != nil {
		return fmt.Errorf("index channels.workspace_id: %w", err)
	}
	now := ts(time.Now())
	if _, err := db.conn.Exec(`INSERT INTO workspaces (id, slug, name, created_by, created_at)
		VALUES (?, 'default', 'BomClaw', 'system', ?) ON CONFLICT DO NOTHING`, DefaultWorkspaceID, now); err != nil {
		return fmt.Errorf("seed default workspace: %w", err)
	}
	// The owner was in every room before workspaces existed; they own the
	// one those rooms now belong to. Membership by id works before the
	// account row exists — ImportLegacyOwner fills that in.
	if _, err := db.conn.Exec(`INSERT INTO workspace_members (workspace_id, member_kind, member_id, role, joined_at)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		DefaultWorkspaceID, MemberUser, OwnerUserID, RoleOwner, now); err != nil {
		return fmt.Errorf("seed default owner: %w", err)
	}
	if _, err := db.conn.Exec(`INSERT INTO workspace_members (workspace_id, member_kind, member_id, role, joined_at)
		SELECT ?, ?, id, ?, ? FROM agents WHERE true ON CONFLICT DO NOTHING`,
		DefaultWorkspaceID, MemberAgent, RoleMember, now); err != nil {
		return fmt.Errorf("seed default agents: %w", err)
	}
	return nil
}

// --- accounts ---------------------------------------------------------------

// Account is one person who can sign in.
type Account struct {
	ID            string    `json:"id"`
	Username      string    `json:"username"`
	Email         string    `json:"email,omitempty"`
	DisplayName   string    `json:"display_name"`
	PasswordHash  string    `json:"-"`
	PlatformAdmin bool      `json:"platform_admin"`
	CreatedAt     time.Time `json:"created_at"`
	Disabled      bool      `json:"disabled,omitempty"`
	TOTPEnabled   bool      `json:"totp_enabled"`
	TOTPSecret    string    `json:"-"`
	GoogleSub     string    `json:"-"`
}

// Name is what a person is called on screen.
func (a *Account) Name() string {
	if a.DisplayName != "" {
		return a.DisplayName
	}
	return a.Username
}

// usernamePattern matches mentionPattern, so every username can be @named.
var usernamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,31}$`)

// reservedNames cannot be usernames: they are words a room already uses.
var reservedNames = map[string]bool{
	"user": true, "all": true, "here": true, "channel": true, "everyone": true,
	"admin": true, "system": true, "bot": true,
}

// ValidUsername reports why a username cannot be used, or nil.
func (db *DB) ValidUsername(name string) error {
	if !usernamePattern.MatchString(name) {
		return fmt.Errorf("username must be 2–32 characters: lowercase letters, digits, - or _, starting with a letter")
	}
	if reservedNames[name] || (name == OwnerUserID) {
		return fmt.Errorf("username %q is reserved", name)
	}
	// An @name has to mean one thing. A person called "bomclaw2" would make
	// every mention of the agent ambiguous.
	if ok, err := db.IsAgent(name); err != nil {
		return err
	} else if ok {
		return fmt.Errorf("username %q belongs to an agent", name)
	}
	return nil
}

// NewAccount is the input to CreateAccount.
type NewAccount struct {
	ID            string // empty: generated. OwnerUserID only for the legacy import / bootstrap
	Username      string
	Email         string
	DisplayName   string
	PasswordHash  string
	PlatformAdmin bool
}

// CreateAccount adds a person. Username and email are unique, case-insensitively.
func (db *DB) CreateAccount(n NewAccount) (*Account, error) {
	n.Username = strings.ToLower(strings.TrimSpace(n.Username))
	n.Email = strings.ToLower(strings.TrimSpace(n.Email))
	if n.ID == "" {
		n.ID = "u_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if n.ID != OwnerUserID {
		if err := db.ValidUsername(n.Username); err != nil {
			return nil, err
		}
	}
	if n.PasswordHash == "" {
		return nil, fmt.Errorf("coord: password hash is required")
	}
	if n.Email != "" {
		var taken int
		if err := db.conn.QueryRow(`SELECT count(*) FROM accounts WHERE email = ?`, n.Email).Scan(&taken); err != nil {
			return nil, err
		}
		if taken > 0 {
			return nil, ErrEmailTaken
		}
	}
	_, err := db.conn.Exec(`INSERT INTO accounts
		(id, username, email, display_name, password_hash, platform_admin, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		n.ID, n.Username, n.Email, strings.TrimSpace(n.DisplayName), n.PasswordHash, boolInt(n.PlatformAdmin), ts(time.Now()))
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			if strings.Contains(err.Error(), "email") {
				return nil, ErrEmailTaken
			}
			return nil, ErrUsernameTaken
		}
		return nil, fmt.Errorf("create account: %w", err)
	}
	return db.AccountByID(n.ID)
}

// ImportLegacyOwner carries the single pre-workspace login over as the
// account "owner", a platform admin. Idempotent: it does nothing once an
// "owner" account exists, so every process may call it at startup.
func (db *DB) ImportLegacyOwner(username, passwordHash string) (bool, error) {
	if username == "" || passwordHash == "" {
		return false, nil
	}
	res, err := db.conn.Exec(`INSERT INTO accounts
		(id, username, email, display_name, password_hash, platform_admin, created_at)
		VALUES (?, ?, '', ?, ?, 1, ?) ON CONFLICT DO NOTHING`,
		OwnerUserID, strings.ToLower(username), username, passwordHash, ts(time.Now()))
	if err != nil {
		return false, fmt.Errorf("import legacy owner: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// CountAccounts is how many people can sign in. Zero means the next signup is
// the bootstrap one.
func (db *DB) CountAccounts() (int, error) {
	var n int
	err := db.conn.QueryRow(`SELECT count(*) FROM accounts`).Scan(&n)
	return n, err
}

const accountCols = `id, username, email, display_name, password_hash, platform_admin, created_at, disabled_at, totp_secret, google_sub`

func scanAccount(s scanner) (*Account, error) {
	var a Account
	var admin int
	var created, disabled string
	if err := s.Scan(&a.ID, &a.Username, &a.Email, &a.DisplayName, &a.PasswordHash, &admin, &created, &disabled,
		&a.TOTPSecret, &a.GoogleSub); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	a.PlatformAdmin = admin != 0
	a.CreatedAt = parseTS(created)
	a.Disabled = disabled != ""
	a.TOTPEnabled = a.TOTPSecret != ""
	return &a, nil
}

// AccountByID returns an account, or ErrNotFound.
func (db *DB) AccountByID(id string) (*Account, error) {
	return scanAccount(db.conn.QueryRow(`SELECT `+accountCols+` FROM accounts WHERE id = ?`, id))
}

// AccountByLogin finds an account by username or email, or ErrNotFound.
func (db *DB) AccountByLogin(login string) (*Account, error) {
	login = strings.ToLower(strings.TrimSpace(login))
	if login == "" {
		return nil, ErrNotFound
	}
	col := "username"
	if strings.Contains(login, "@") {
		col = "email"
	}
	return scanAccount(db.conn.QueryRow(`SELECT `+accountCols+` FROM accounts WHERE `+col+` = ?`, login))
}

// ListAccounts returns every account, oldest first.
func (db *DB) ListAccounts() ([]Account, error) {
	rows, err := db.conn.Query(`SELECT ` + accountCols + ` FROM accounts ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Account{}
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// SetAccountPassword replaces a password hash and signs the account out
// everywhere — a changed password that leaves old sessions alive changed
// nothing.
func (db *DB) SetAccountPassword(id, passwordHash string) error {
	res, err := db.conn.Exec(`UPDATE accounts SET password_hash = ? WHERE id = ?`, passwordHash, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return db.DeleteAccountSessions(id)
}

// SetPlatformAdmin grants or revokes power over the machine.
func (db *DB) SetPlatformAdmin(id string, admin bool) error {
	res, err := db.conn.Exec(`UPDATE accounts SET platform_admin = ? WHERE id = ?`, boolInt(admin), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetAccountEmail changes the address an account signs in with and gets
// mail at. Unique like at signup; "" removes it.
func (db *DB) SetAccountEmail(id, email string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	if email != "" {
		if !strings.Contains(email, "@") || strings.ContainsAny(email, " \t\r\n") {
			return fmt.Errorf("coord: %q is not an email address", email)
		}
		var other int
		if err := db.conn.QueryRow(`SELECT count(*) FROM accounts WHERE email = ? AND id != ?`, email, id).Scan(&other); err != nil {
			return err
		}
		if other > 0 {
			return ErrEmailTaken
		}
	}
	res, err := db.conn.Exec(`UPDATE accounts SET email = ? WHERE id = ?`, email, id)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return ErrEmailTaken
		}
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateProfile changes what a person is called.
func (db *DB) UpdateProfile(id, displayName string) error {
	_, err := db.conn.Exec(`UPDATE accounts SET display_name = ? WHERE id = ?`, strings.TrimSpace(displayName), id)
	return err
}

// --- sessions ---------------------------------------------------------------

// AuthSession is a signed-in browser.
type AuthSession struct {
	Account     *Account
	WorkspaceID string
	ExpiresAt   time.Time
}

// CreateAuthSession stores a login keyed by the hash of its token.
func (db *DB) CreateAuthSession(tokenHash, accountID, workspaceID string, expires time.Time) error {
	_, err := db.conn.Exec(`INSERT INTO auth_sessions (token_hash, account_id, workspace_id, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?)`, tokenHash, accountID, workspaceID, ts(expires), ts(time.Now()))
	return err
}

// AuthSessionByToken resolves a token hash, or ErrNotFound when it is unknown,
// expired, or its account is disabled.
func (db *DB) AuthSessionByToken(tokenHash string) (*AuthSession, error) {
	var accountID, wsID, expires string
	err := db.conn.QueryRow(`SELECT account_id, workspace_id, expires_at FROM auth_sessions WHERE token_hash = ?`,
		tokenHash).Scan(&accountID, &wsID, &expires)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	exp := parseTS(expires)
	if time.Now().After(exp) {
		_, _ = db.conn.Exec(`DELETE FROM auth_sessions WHERE token_hash = ?`, tokenHash)
		return nil, ErrNotFound
	}
	acct, err := db.AccountByID(accountID)
	if err != nil {
		return nil, err
	}
	if acct.Disabled {
		return nil, ErrNotFound
	}
	return &AuthSession{Account: acct, WorkspaceID: wsID, ExpiresAt: exp}, nil
}

// SetSessionWorkspace points a session at a workspace its account belongs to.
func (db *DB) SetSessionWorkspace(tokenHash, workspaceID string) error {
	_, err := db.conn.Exec(`UPDATE auth_sessions SET workspace_id = ? WHERE token_hash = ?`, workspaceID, tokenHash)
	return err
}

// DeleteAuthSession signs one browser out.
func (db *DB) DeleteAuthSession(tokenHash string) error {
	_, err := db.conn.Exec(`DELETE FROM auth_sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// DeleteAccountSessions signs an account out everywhere.
func (db *DB) DeleteAccountSessions(accountID string) error {
	_, err := db.conn.Exec(`DELETE FROM auth_sessions WHERE account_id = ?`, accountID)
	return err
}

// --- workspaces -------------------------------------------------------------

// WorkspaceInfo is one company.
type WorkspaceInfo struct {
	ID        string    `json:"id"`
	Slug      string    `json:"slug"`
	Name      string    `json:"name"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	// Role is the asking account's role here, when listed for one.
	Role string `json:"role,omitempty"`
}

var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$`)

// WorkspaceSlug turns a name into an address, the way slug does for rooms.
func WorkspaceSlug(name string) string {
	s := slug(name)
	if s == "channel" {
		s = "workspace"
	}
	return s
}

// CreateWorkspace makes a company with its creator as owner and a #general.
func (db *DB) CreateWorkspace(name, wsSlug, ownerID string) (*WorkspaceInfo, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("coord: workspace name is required")
	}
	if wsSlug == "" {
		wsSlug = WorkspaceSlug(name)
	}
	wsSlug = strings.ToLower(strings.TrimSpace(wsSlug))
	if !slugPattern.MatchString(wsSlug) {
		return nil, fmt.Errorf("workspace address must be 3–40 characters: lowercase letters, digits and -")
	}
	if wsSlug == "default" {
		return nil, ErrSlugTaken
	}
	id := "w_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	now := ts(time.Now())
	tx, err := db.conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO workspaces (id, slug, name, created_by, created_at) VALUES (?, ?, ?, ?, ?)`,
		id, wsSlug, name, ownerID, now); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, ErrSlugTaken
		}
		return nil, fmt.Errorf("create workspace: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO workspace_members (workspace_id, member_kind, member_id, role, joined_at)
		VALUES (?, ?, ?, ?, ?)`, id, MemberUser, ownerID, RoleOwner, now); err != nil {
		return nil, err
	}
	genID := workspaceChannelID(id, wsSlug, "general")
	if _, err := tx.Exec(`INSERT INTO channels (id, name, kind, purpose, created_by, created_at, workspace_id)
		VALUES (?, 'general', ?, 'Everything that does not need its own room', ?, ?, ?)`,
		genID, ChannelPublic, ownerID, now, id); err != nil {
		return nil, fmt.Errorf("create #general: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO channel_members (channel_id, member_kind, member_id, joined_at)
		VALUES (?, ?, ?, ?)`, genID, MemberUser, ownerID, now); err != nil {
		return nil, err
	}
	// Its own agent, made with it: a workspace with nobody to answer in its
	// rooms is a chat app (owner decision 2026-12-10; hostedagents.go).
	if _, err := db.createHosted(tx, id, DefaultHostedAgent(), ownerID, true); err != nil {
		return nil, fmt.Errorf("default agent: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return db.WorkspaceByID(id)
}

func scanWorkspace(s scanner) (*WorkspaceInfo, error) {
	var w WorkspaceInfo
	var created string
	if err := s.Scan(&w.ID, &w.Slug, &w.Name, &w.CreatedBy, &created); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	w.CreatedAt = parseTS(created)
	return &w, nil
}

// WorkspaceByID returns a live workspace, or ErrNotFound.
func (db *DB) WorkspaceByID(id string) (*WorkspaceInfo, error) {
	return scanWorkspace(db.conn.QueryRow(`SELECT id, slug, name, created_by, created_at
		FROM workspaces WHERE id = ? AND archived_at = ''`, id))
}

// WorkspaceBySlug returns a live workspace by its address, or ErrNotFound.
func (db *DB) WorkspaceBySlug(s string) (*WorkspaceInfo, error) {
	return scanWorkspace(db.conn.QueryRow(`SELECT id, slug, name, created_by, created_at
		FROM workspaces WHERE slug = ? AND archived_at = ''`, strings.ToLower(s)))
}

// RenameWorkspace changes a workspace's display name.
func (db *DB) RenameWorkspace(id, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("coord: workspace name is required")
	}
	_, err := db.conn.Exec(`UPDATE workspaces SET name = ? WHERE id = ?`, name, id)
	return err
}

// ListWorkspaces returns every live workspace — the operator's view.
func (db *DB) ListWorkspaces() ([]WorkspaceInfo, error) {
	rows, err := db.conn.Query(`SELECT id, slug, name, created_by, created_at FROM workspaces
		WHERE archived_at = '' ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkspaceInfo{}
	for rows.Next() {
		w, err := scanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *w)
	}
	return out, rows.Err()
}

// WorkspacesFor returns the workspaces a member belongs to, with their role.
func (db *DB) WorkspacesFor(kind, id string) ([]WorkspaceInfo, error) {
	rows, err := db.conn.Query(`SELECT w.id, w.slug, w.name, w.created_by, w.created_at, m.role
		FROM workspaces w JOIN workspace_members m ON m.workspace_id = w.id
		WHERE m.member_kind = ? AND m.member_id = ? AND w.archived_at = ''
		ORDER BY w.created_at`, kind, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkspaceInfo{}
	for rows.Next() {
		var w WorkspaceInfo
		var created string
		if err := rows.Scan(&w.ID, &w.Slug, &w.Name, &w.CreatedBy, &created, &w.Role); err != nil {
			return nil, err
		}
		w.CreatedAt = parseTS(created)
		out = append(out, w)
	}
	return out, rows.Err()
}

// WorkspaceRole is a member's role, or "" when they are not in it.
func (db *DB) WorkspaceRole(workspaceID, kind, id string) (string, error) {
	var role string
	err := db.conn.QueryRow(`SELECT role FROM workspace_members
		WHERE workspace_id = ? AND member_kind = ? AND member_id = ?`, workspaceID, kind, id).Scan(&role)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return role, err
}

// WorkspaceMember is one person or bot in a workspace, decorated for display.
type WorkspaceMember struct {
	Kind        string    `json:"kind"` // user | agent
	ID          string    `json:"id"`
	Role        string    `json:"role"`
	JoinedAt    time.Time `json:"joined_at"`
	Username    string    `json:"username,omitempty"`
	Email       string    `json:"email,omitempty"`
	DisplayName string    `json:"display_name"`
	Online      bool      `json:"online,omitempty"` // agents only
}

// WorkspaceMembers lists who is in a workspace: people first, then bots.
func (db *DB) WorkspaceMembers(workspaceID string) ([]WorkspaceMember, error) {
	rows, err := db.conn.Query(`SELECT m.member_kind, m.member_id, m.role, m.joined_at,
			COALESCE(a.username, ''), COALESCE(a.email, ''), COALESCE(a.display_name, ''),
			COALESCE(g.display_name, ''), COALESCE(g.last_seen_at, '')
		FROM workspace_members m
		LEFT JOIN accounts a ON m.member_kind = 'user'  AND a.id = m.member_id
		LEFT JOIN agents   g ON m.member_kind = 'agent' AND g.id = m.member_id
		WHERE m.workspace_id = ?
		ORDER BY m.member_kind DESC, m.joined_at, m.member_id`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cutoff := time.Now().Add(-StaleAfter)
	out := []WorkspaceMember{}
	for rows.Next() {
		var m WorkspaceMember
		var joined, agentName, seen string
		if err := rows.Scan(&m.Kind, &m.ID, &m.Role, &joined, &m.Username, &m.Email, &m.DisplayName, &agentName, &seen); err != nil {
			return nil, err
		}
		m.JoinedAt = parseTS(joined)
		if m.Kind == MemberAgent {
			m.DisplayName = agentName
			m.Online = parseTS(seen).After(cutoff)
		}
		if m.DisplayName == "" {
			m.DisplayName = m.Username
		}
		if m.DisplayName == "" {
			m.DisplayName = m.ID
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// AddWorkspaceMember puts a person or bot in a workspace. Re-adding keeps the
// existing role; use SetWorkspaceRole to change it.
func (db *DB) AddWorkspaceMember(workspaceID, kind, id, role string) error {
	if kind != MemberUser && kind != MemberAgent {
		return fmt.Errorf("coord: member kind must be user or agent")
	}
	if err := validRole(role); err != nil {
		return err
	}
	if kind == MemberAgent && role == RoleOwner {
		return fmt.Errorf("coord: a bot cannot own a workspace")
	}
	if _, err := db.WorkspaceByID(workspaceID); err != nil {
		return err
	}
	// The plan caps people (plans.go); someone already in is not one more.
	// Bots are not capped here: which bots a workspace has is the operator's
	// decision (workspace_bots for new ones, add-agent after), on any plan.
	if kind == MemberUser {
		if r, err := db.WorkspaceRole(workspaceID, kind, id); err != nil {
			return err
		} else if r == "" {
			if err := db.checkPlan(workspaceID, "members"); err != nil {
				return err
			}
		}
	}
	now := ts(time.Now())
	if _, err := db.conn.Exec(`INSERT INTO workspace_members (workspace_id, member_kind, member_id, role, joined_at)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`, workspaceID, kind, id, role, now); err != nil {
		return err
	}
	// Everyone lands in the workspace's #general, the way every agent lands
	// in the default one: a room you must be invited into before you can say
	// hello is a room nobody remembers to invite you into.
	if gen, err := db.generalOf(workspaceID); err == nil && gen != "" {
		return db.JoinChannel(gen, kind, id)
	}
	return nil
}

// RemoveWorkspaceMember takes someone out of a workspace and out of its rooms.
// The last owner cannot leave: a workspace with no owner has nobody who can
// let anyone else in.
func (db *DB) RemoveWorkspaceMember(workspaceID, kind, id string) error {
	tx, err := db.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var role string
	if err := tx.QueryRow(`SELECT role FROM workspace_members WHERE workspace_id = ? AND member_kind = ? AND member_id = ?`,
		workspaceID, kind, id).Scan(&role); err != nil {
		if err == sql.ErrNoRows {
			return ErrNotMember
		}
		return err
	}
	if role == RoleOwner {
		if n, err := countOwners(tx, workspaceID); err != nil {
			return err
		} else if n <= 1 {
			return ErrLastOwner
		}
	}
	if _, err := tx.Exec(`DELETE FROM workspace_members WHERE workspace_id = ? AND member_kind = ? AND member_id = ?`,
		workspaceID, kind, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM channel_members WHERE member_kind = ? AND member_id = ?
		AND channel_id IN (SELECT id FROM channels WHERE workspace_id = ?)`, kind, id, workspaceID); err != nil {
		return err
	}
	if kind == MemberUser {
		// A session still pointed here would keep reading the rooms it was
		// just removed from until it next switched.
		if _, err := tx.Exec(`UPDATE auth_sessions SET workspace_id = '' WHERE account_id = ? AND workspace_id = ?`,
			id, workspaceID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SetWorkspaceRole changes a person's role, keeping at least one owner.
func (db *DB) SetWorkspaceRole(workspaceID, accountID, role string) error {
	if err := validRole(role); err != nil {
		return err
	}
	tx, err := db.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var cur string
	if err := tx.QueryRow(`SELECT role FROM workspace_members WHERE workspace_id = ? AND member_kind = 'user' AND member_id = ?`,
		workspaceID, accountID).Scan(&cur); err != nil {
		if err == sql.ErrNoRows {
			return ErrNotMember
		}
		return err
	}
	if cur == RoleOwner && role != RoleOwner {
		if n, err := countOwners(tx, workspaceID); err != nil {
			return err
		} else if n <= 1 {
			return ErrLastOwner
		}
	}
	if _, err := tx.Exec(`UPDATE workspace_members SET role = ? WHERE workspace_id = ? AND member_kind = 'user' AND member_id = ?`,
		role, workspaceID, accountID); err != nil {
		return err
	}
	return tx.Commit()
}

func countOwners(tx *sql.Tx, workspaceID string) (int, error) {
	var n int
	err := tx.QueryRow(`SELECT count(*) FROM workspace_members WHERE workspace_id = ? AND member_kind = 'user' AND role = 'owner'`,
		workspaceID).Scan(&n)
	return n, err
}

func validRole(role string) error {
	switch role {
	case RoleOwner, RoleAdmin, RoleMember:
		return nil
	}
	return fmt.Errorf("coord: role must be owner, admin or member, got %q", role)
}

// CanManage reports whether a role may invite, remove and re-role people.
func CanManage(role string) bool { return role == RoleOwner || role == RoleAdmin }

// generalOf is a workspace's #general, or "" if it has none.
func (db *DB) generalOf(workspaceID string) (string, error) {
	if workspaceID == DefaultWorkspaceID {
		return GeneralChannelID, nil
	}
	var id string
	err := db.conn.QueryRow(`SELECT id FROM channels WHERE workspace_id = ? AND name = 'general' AND kind = ?
		ORDER BY created_at LIMIT 1`, workspaceID, ChannelPublic).Scan(&id)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return id, err
}

// --- invites ----------------------------------------------------------------

// Invite is a link that lets someone into a workspace.
type Invite struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	Email       string    `json:"email,omitempty"`
	Role        string    `json:"role"`
	CreatedBy   string    `json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"`
	MaxUses     int       `json:"max_uses"`
	Uses        int       `json:"uses"`
	Revoked     bool      `json:"revoked,omitempty"`
}

// Usable reports whether the invite can still be redeemed.
func (i *Invite) Usable(now time.Time) bool {
	return !i.Revoked && now.Before(i.ExpiresAt) && (i.MaxUses == 0 || i.Uses < i.MaxUses)
}

// HashInviteToken is how an invite token is stored and looked up.
func HashInviteToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CreateInvite makes an invite and returns it with its token. The token is
// shown once: only its hash is kept.
func (db *DB) CreateInvite(workspaceID, createdBy, email, role string, ttl time.Duration, maxUses int) (*Invite, string, error) {
	if role == "" {
		role = RoleMember
	}
	if err := validRole(role); err != nil {
		return nil, "", err
	}
	if role == RoleOwner {
		return nil, "", fmt.Errorf("coord: invite as admin or member; promote to owner once they are in")
	}
	if ttl <= 0 {
		ttl = 7 * 24 * time.Hour
	}
	if maxUses < 0 {
		maxUses = 0
	}
	if _, err := db.WorkspaceByID(workspaceID); err != nil {
		return nil, "", err
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return nil, "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	now := time.Now()
	inv := &Invite{
		ID: "wi_" + uuid.NewString(), WorkspaceID: workspaceID,
		Email: strings.ToLower(strings.TrimSpace(email)), Role: role, CreatedBy: createdBy,
		CreatedAt: now, ExpiresAt: now.Add(ttl), MaxUses: maxUses,
	}
	if _, err := db.conn.Exec(`INSERT INTO workspace_invites
		(id, token_hash, workspace_id, email, role, created_by, created_at, expires_at, max_uses)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		inv.ID, HashInviteToken(token), inv.WorkspaceID, inv.Email, inv.Role, inv.CreatedBy,
		ts(inv.CreatedAt), ts(inv.ExpiresAt), inv.MaxUses); err != nil {
		return nil, "", fmt.Errorf("create invite: %w", err)
	}
	return inv, token, nil
}

const inviteCols = `id, workspace_id, email, role, created_by, created_at, expires_at, max_uses, uses, revoked_at`

func scanInvite(s scanner) (*Invite, error) {
	var i Invite
	var created, expires, revoked string
	if err := s.Scan(&i.ID, &i.WorkspaceID, &i.Email, &i.Role, &i.CreatedBy, &created, &expires,
		&i.MaxUses, &i.Uses, &revoked); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrInviteInvalid
		}
		return nil, err
	}
	i.CreatedAt, i.ExpiresAt, i.Revoked = parseTS(created), parseTS(expires), revoked != ""
	return &i, nil
}

// InviteByToken returns a still-usable invite, or ErrInviteInvalid.
func (db *DB) InviteByToken(token string) (*Invite, error) {
	inv, err := scanInvite(db.conn.QueryRow(`SELECT `+inviteCols+` FROM workspace_invites WHERE token_hash = ?`,
		HashInviteToken(token)))
	if err != nil {
		return nil, err
	}
	if !inv.Usable(time.Now()) {
		return nil, ErrInviteInvalid
	}
	return inv, nil
}

// RedeemInvite spends one use of an invite on an account and adds it to the
// workspace. An invite addressed to an email only works for that email.
// Already being a member is not an error and spends nothing.
func (db *DB) RedeemInvite(token string, acct *Account) (*WorkspaceInfo, error) {
	tx, err := db.conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	inv, err := scanInvite(tx.QueryRow(`SELECT `+inviteCols+` FROM workspace_invites WHERE token_hash = ?`,
		HashInviteToken(token)))
	if err != nil {
		return nil, err
	}
	if !inv.Usable(time.Now()) {
		return nil, ErrInviteInvalid
	}
	if inv.Email != "" && !strings.EqualFold(inv.Email, acct.Email) {
		return nil, fmt.Errorf("%w: this invite is for %s", ErrInviteInvalid, inv.Email)
	}
	var existing int
	if err := tx.QueryRow(`SELECT count(*) FROM workspace_members WHERE workspace_id = ? AND member_kind = 'user' AND member_id = ?`,
		inv.WorkspaceID, acct.ID).Scan(&existing); err != nil {
		return nil, err
	}
	if existing == 0 {
		if _, err := tx.Exec(`UPDATE workspace_invites SET uses = uses + 1 WHERE id = ?`, inv.ID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`INSERT INTO workspace_members (workspace_id, member_kind, member_id, role, joined_at)
			VALUES (?, 'user', ?, ?, ?)`, inv.WorkspaceID, acct.ID, inv.Role, ts(time.Now())); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if gen, err := db.generalOf(inv.WorkspaceID); err == nil && gen != "" {
		if err := db.JoinChannel(gen, MemberUser, acct.ID); err != nil {
			return nil, err
		}
	}
	return db.WorkspaceByID(inv.WorkspaceID)
}

// ListInvites returns a workspace's invites, newest first, usable or not.
func (db *DB) ListInvites(workspaceID string) ([]Invite, error) {
	rows, err := db.conn.Query(`SELECT `+inviteCols+` FROM workspace_invites WHERE workspace_id = ?
		ORDER BY created_at DESC LIMIT 100`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Invite{}
	for rows.Next() {
		i, err := scanInvite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *i)
	}
	return out, rows.Err()
}

// RevokeInvite stops an invite working. Scoped to its workspace so an admin of
// one company cannot revoke another's.
func (db *DB) RevokeInvite(workspaceID, inviteID string) error {
	res, err := db.conn.Exec(`UPDATE workspace_invites SET revoked_at = ? WHERE id = ? AND workspace_id = ? AND revoked_at = ''`,
		ts(time.Now()), inviteID, workspaceID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- rooms inside a workspace -----------------------------------------------

// workspaceChannelID keeps the default workspace's ids exactly as they were
// (ch_<slug>) and prefixes every other workspace's, so two companies can both
// have a #general.
func workspaceChannelID(workspaceID, wsSlug, name string) string {
	if workspaceID == DefaultWorkspaceID || workspaceID == "" {
		return "ch_" + slug(name)
	}
	return "ch_" + wsSlug + "--" + slug(name)
}

// ChannelIDIn is the id a room named name gets in a workspace.
func (db *DB) ChannelIDIn(workspaceID, name string) (string, error) {
	if workspaceID == "" || workspaceID == DefaultWorkspaceID {
		return workspaceChannelID(DefaultWorkspaceID, "", name), nil
	}
	w, err := db.WorkspaceByID(workspaceID)
	if err != nil {
		return "", err
	}
	return workspaceChannelID(w.ID, w.Slug, name), nil
}

// ChannelWorkspace is the workspace a room belongs to.
func (db *DB) ChannelWorkspace(channelID string) (string, error) {
	var ws string
	err := db.conn.QueryRow(`SELECT workspace_id FROM channels WHERE id = ?`, channelID).Scan(&ws)
	if err == sql.ErrNoRows {
		return "", ErrNotFound
	}
	return ws, err
}

// IsChannelMember reports whether a member is in a room.
func (db *DB) IsChannelMember(channelID, kind, id string) (bool, error) {
	var n int
	err := db.conn.QueryRow(`SELECT count(*) FROM channel_members WHERE channel_id = ? AND member_kind = ? AND member_id = ?`,
		channelID, kind, id).Scan(&n)
	return n > 0, err
}

// CanReadChannel is the rule a person reading a room is held to: the room is
// in a workspace they belong to, and it is public there or they are in it.
// DMs are never public.
func (db *DB) CanReadChannel(channelID, accountID string) (bool, error) {
	var ws, kind string
	err := db.conn.QueryRow(`SELECT workspace_id, kind FROM channels WHERE id = ?`, channelID).Scan(&ws, &kind)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	role, err := db.WorkspaceRole(ws, MemberUser, accountID)
	if err != nil || role == "" {
		return false, err
	}
	if kind == ChannelPublic {
		return true, nil
	}
	return db.IsChannelMember(channelID, MemberUser, accountID)
}

// ListWorkspaceChannels is a person's sidebar in one workspace: the rooms they
// are in, plus every public room they could join (Joined false).
func (db *DB) ListWorkspaceChannels(workspaceID, accountID string) ([]Channel, error) {
	all, err := db.ListChannels("", "")
	if err != nil {
		return nil, err
	}
	out := []Channel{}
	for _, c := range all {
		if c.WorkspaceID != workspaceID {
			continue
		}
		joined := false
		for _, m := range c.Members {
			if m.Kind == MemberUser && m.ID == accountID {
				joined = true
				break
			}
		}
		if !joined && c.Kind != ChannelPublic {
			continue
		}
		c.Joined = joined
		if joined {
			if err := db.fillChannelCounters(&c, MemberUser, accountID); err != nil {
				return nil, err
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// CreateChannelIn makes a room inside a workspace. Rooms in the default
// workspace keep their historic ids.
func (db *DB) CreateChannelIn(workspaceID, name, kind, purpose, createdBy string, members []Member) (*Channel, error) {
	if workspaceID == "" {
		workspaceID = DefaultWorkspaceID
	}
	id, err := db.ChannelIDIn(workspaceID, name)
	if err != nil {
		return nil, err
	}
	// Ids are prefixed per workspace, so a room that already holds this id in
	// another workspace means a hand-made id collided — refuse rather than
	// quietly move someone else's room.
	if existing, err := db.ChannelWorkspace(id); err == nil && existing != workspaceID {
		return nil, ErrChannelConflict
	} else if err != nil && kind == ChannelPublic {
		// A new room counts against the plan's rooms (plans.go).
		if err := db.checkPlan(workspaceID, "rooms"); err != nil {
			return nil, err
		}
	}
	c, err := db.CreateChannel(id, name, kind, purpose, createdBy, nil)
	if err != nil {
		return nil, err
	}
	if c.WorkspaceID != workspaceID {
		if _, err := db.conn.Exec(`UPDATE channels SET workspace_id = ? WHERE id = ?`, workspaceID, id); err != nil {
			return nil, err
		}
	}
	for _, m := range members {
		if err := db.JoinChannel(id, m.Kind, m.ID); err != nil {
			return nil, err
		}
	}
	// Whoever makes a room runs it until they hand that on (channelroles.go).
	if kind == ChannelPublic && createdBy != "" {
		if ok, _ := db.IsChannelMember(id, MemberUser, createdBy); ok {
			if err := db.SetChannelRole(id, createdBy, ChannelRoleManager); err != nil {
				return nil, err
			}
		}
	}
	return db.GetChannel(id)
}

// EnsureUserDM is the private room between one person and one bot in a
// workspace. The owner's DMs keep their historic ids.
func (db *DB) EnsureUserDM(workspaceID, accountID, agentID string) (*Channel, error) {
	if accountID == OwnerUserID && (workspaceID == DefaultWorkspaceID || workspaceID == "") {
		return db.EnsureOwnerDM(agentID)
	}
	id := DMChannelID(accountID, agentID)
	if workspaceID != DefaultWorkspaceID {
		id += "@" + workspaceID
	}
	c, err := db.CreateChannel(id, agentID, ChannelDM, "", accountID,
		[]Member{{Kind: MemberUser, ID: accountID}, {Kind: MemberAgent, ID: agentID}})
	if err != nil {
		return nil, err
	}
	if c.WorkspaceID != workspaceID {
		if _, err := db.conn.Exec(`UPDATE channels SET workspace_id = ? WHERE id = ?`, workspaceID, id); err != nil {
			return nil, err
		}
		c.WorkspaceID = workspaceID
	}
	return c, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// PersonLabel is how an agent's prompt names a person: "@an (An Nguyen)", and
// the operator as the owner so the agents' standing habits still read right.
func (db *DB) PersonLabel(accountID string) string {
	a, err := db.AccountByID(accountID)
	if err != nil {
		if accountID == OwnerUserID || accountID == "" {
			return "the owner"
		}
		return accountID
	}
	label := "@" + a.Username
	if a.DisplayName != "" && !strings.EqualFold(a.DisplayName, a.Username) {
		label += " (" + a.DisplayName + ")"
	}
	if a.ID == OwnerUserID {
		return "the owner, " + label
	}
	return label
}

// --- password resets ----------------------------------------------------------

// CreatePasswordReset issues a one-time reset token for an account. Earlier
// unused tokens of the same account stop working: only the newest link counts.
func (db *DB) CreatePasswordReset(accountID string, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		ttl = time.Hour
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	now := time.Now()
	tx, err := db.conn.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE password_resets SET used_at = ? WHERE account_id = ? AND used_at = ''`, ts(now), accountID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`INSERT INTO password_resets (token_hash, account_id, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		HashInviteToken(token), accountID, ts(now), ts(now.Add(ttl))); err != nil {
		return "", err
	}
	return token, tx.Commit()
}

// ResetPassword spends a reset token: sets the new hash and signs the account
// out everywhere. ErrInviteInvalid-style failure (ErrResetInvalid) when the
// token is unknown, used or expired.
func (db *DB) ResetPassword(token, passwordHash string) (*Account, error) {
	tx, err := db.conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var accountID, expires, used string
	err = tx.QueryRow(`SELECT account_id, expires_at, used_at FROM password_resets WHERE token_hash = ?`,
		HashInviteToken(token)).Scan(&accountID, &expires, &used)
	if err == sql.ErrNoRows || (err == nil && (used != "" || time.Now().After(parseTS(expires)))) {
		return nil, ErrResetInvalid
	}
	if err != nil {
		return nil, err
	}
	now := ts(time.Now())
	if _, err := tx.Exec(`UPDATE password_resets SET used_at = ? WHERE token_hash = ?`, now, HashInviteToken(token)); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE accounts SET password_hash = ? WHERE id = ?`, passwordHash, accountID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM auth_sessions WHERE account_id = ?`, accountID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return db.AccountByID(accountID)
}

// --- two-factor sign-in --------------------------------------------------------

// SetTOTPPending stores a secret the account is setting up. It does nothing
// until EnableTOTP confirms it with a code — a half-finished setup must not
// lock anyone out.
func (db *DB) SetTOTPPending(accountID, secret string) error {
	_, err := db.conn.Exec(`UPDATE accounts SET totp_pending = ? WHERE id = ?`, secret, accountID)
	return err
}

// TOTPPending returns the secret being set up, or "".
func (db *DB) TOTPPending(accountID string) (string, error) {
	var s string
	err := db.conn.QueryRow(`SELECT totp_pending FROM accounts WHERE id = ?`, accountID).Scan(&s)
	if err == sql.ErrNoRows {
		return "", ErrNotFound
	}
	return s, err
}

// EnableTOTP turns two-factor on with the pending secret and a fresh set of
// recovery-code hashes.
func (db *DB) EnableTOTP(accountID, secret string, recoveryHashes []string) error {
	res, err := db.conn.Exec(`UPDATE accounts SET totp_secret = ?, totp_pending = '', totp_recovery = ?
		WHERE id = ? AND totp_pending = ?`, secret, strings.Join(recoveryHashes, "\n"), accountID, secret)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("coord: no two-factor setup in progress")
	}
	return nil
}

// DisableTOTP turns two-factor off.
func (db *DB) DisableTOTP(accountID string) error {
	_, err := db.conn.Exec(`UPDATE accounts SET totp_secret = '', totp_pending = '', totp_recovery = '' WHERE id = ?`, accountID)
	return err
}

// UseRecoveryCode spends one recovery code (given as its hash). True when it
// was unused.
func (db *DB) UseRecoveryCode(accountID, codeHash string) (bool, error) {
	tx, err := db.conn.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var list string
	if err := tx.QueryRow(`SELECT totp_recovery FROM accounts WHERE id = ?`, accountID).Scan(&list); err != nil {
		return false, err
	}
	var left []string
	found := false
	for _, h := range strings.Split(list, "\n") {
		if h == "" {
			continue
		}
		if !found && h == codeHash {
			found = true
			continue
		}
		left = append(left, h)
	}
	if !found {
		return false, nil
	}
	if _, err := tx.Exec(`UPDATE accounts SET totp_recovery = ? WHERE id = ?`, strings.Join(left, "\n"), accountID); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// RecoveryCodesLeft is how many unused recovery codes an account has.
func (db *DB) RecoveryCodesLeft(accountID string) (int, error) {
	var list string
	if err := db.conn.QueryRow(`SELECT totp_recovery FROM accounts WHERE id = ?`, accountID).Scan(&list); err != nil {
		return 0, err
	}
	n := 0
	for _, h := range strings.Split(list, "\n") {
		if h != "" {
			n++
		}
	}
	return n, nil
}

// --- Google sign-in --------------------------------------------------------------

// AccountByGoogle finds the account linked to a Google subject id.
func (db *DB) AccountByGoogle(sub string) (*Account, error) {
	if sub == "" {
		return nil, ErrNotFound
	}
	return scanAccount(db.conn.QueryRow(`SELECT `+accountCols+` FROM accounts WHERE google_sub = ?`, sub))
}

// LinkGoogle records which Google account signs in as this one.
func (db *DB) LinkGoogle(accountID, sub string) error {
	_, err := db.conn.Exec(`UPDATE accounts SET google_sub = ? WHERE id = ?`, sub, accountID)
	return err
}

// UsernameFromEmail turns an email into a free, valid username: the part
// before the @, lowercased, other characters made dashes, and a number added
// when the name is taken, reserved or an agent's.
func (db *DB) UsernameFromEmail(email string) (string, error) {
	local := strings.ToLower(strings.TrimSpace(email))
	if i := strings.IndexByte(local, '@'); i > 0 {
		local = local[:i]
	}
	var b strings.Builder
	for _, r := range local {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	base := strings.Trim(b.String(), "-_")
	for len(base) > 0 && (base[0] < 'a' || base[0] > 'z') {
		base = base[1:]
	}
	if len(base) < 2 {
		base = "user" + base
	}
	if len(base) > 28 {
		base = base[:28]
	}
	for n := 1; n < 1000; n++ {
		name := base
		if n > 1 {
			name = fmt.Sprintf("%s%d", base, n)
		}
		if db.ValidUsername(name) != nil {
			continue
		}
		if _, err := db.AccountByLogin(name); err == nil {
			continue
		}
		return name, nil
	}
	return "", fmt.Errorf("could not find a free username for %s", email)
}
