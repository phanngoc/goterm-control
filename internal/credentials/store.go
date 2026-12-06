package credentials

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/ngocp/goterm-control/internal/storage"
	"github.com/ngocp/goterm-control/internal/vault"

	_ "modernc.org/sqlite"
)

// The credential store: every model credential on the machine — the claude
// pool's setup-tokens and Console keys, codex's accounts, the other model
// providers' API keys — in one place, shared by every agent.
//
// Two layers (docs/credential-pools.md, "One store"):
//
//   - What a credential is lives in coord.db, table `credentials`: provider,
//     kind, name, role, purposes, which agents it serves, whether it rotates,
//     what the last check said, when it expires, a fingerprint. No value.
//   - The value lives in the same row, sealed (AES-256-GCM) under the vault's
//     master key (internal/vault): the key file, $BOMCLAW_VAULT_KEY or the
//     macOS Keychain. coord.db alone — a backup, a copy, any `bomclaw`
//     command that opens it — reveals no credential.
//
// Until v29 this was tokens.yaml beside the database, values in the clear.
// The first open imports it once and leaves it where it is (an older binary
// rolled back to still finds its tokens); `bomclaw credentials purge-legacy`
// removes it once the owner has checked the import.
//
// CLI logins (a config directory someone ran `claude login` in) are not
// stored any more: a login cannot be checked, does not expire visibly, has
// no secret the sandbox proxy can hold, and only rotates per session. The
// import drops them and says so; config.yaml's login accounts are ignored.
//
// Gateways see a change on their next turn: every write bumps a version
// number that the pool compares before each pick.

// TokenFile is the legacy store's name, beside the coordination database.
const TokenFile = "tokens.yaml"

// TokenKind is what a stored credential is, which decides how the CLI gets it.
type TokenKind string

const (
	// KindSetupToken is a claude `claude setup-token` token →
	// CLAUDE_CODE_OAUTH_TOKEN. Good for one year.
	KindSetupToken TokenKind = "setup_token"
	// KindAccessToken is a codex ChatGPT access token → CODEX_ACCESS_TOKEN.
	KindAccessToken TokenKind = "access_token"
	// KindAPIKey is a plain API key → ANTHROPIC_API_KEY for claude,
	// CODEX_API_KEY for codex, the provider's variable for the others.
	KindAPIKey TokenKind = "api_key"
	// KindLogin was a CLI login (a config directory). No longer stored; the
	// constant remains so the legacy import can recognise and drop one.
	KindLogin TokenKind = "login"
)

// Roles in a pool.
const (
	// RolePrimary takes turns in the rotation.
	RolePrimary = "primary"
	// RoleFailover is used only when every primary is cooling down — a
	// Console API key that bills per token, kept for when the subscriptions
	// are exhausted.
	RoleFailover = "failover"
)

// Purposes: what a credential may be used for.
const (
	PurposePool      = "pool"      // agent turns
	PurposeConnector = "connector" // app calls through the connector gateway
)

// SetupTokenLife is how long a `claude setup-token` token is good for.
const SetupTokenLife = 365 * 24 * time.Hour

// StoredToken is one credential in the store.
type StoredToken struct {
	ID       string    `yaml:"-" json:"id"`
	Name     string    `yaml:"name" json:"name"`
	Kind     TokenKind `yaml:"kind" json:"kind"`
	Value    string    `yaml:"value" json:"-"`
	Rotate   bool      `yaml:"rotate" json:"rotate"`
	Note     string    `yaml:"note,omitempty" json:"note,omitempty"`
	Role     string    `yaml:"-" json:"role"`
	Purposes []string  `yaml:"-" json:"purposes"`
	// ConfigDir is read from a legacy tokens.yaml only (a login), to drop it.
	ConfigDir string `yaml:"config_dir,omitempty" json:"-"`
	// Agents limits which agents may use this credential; empty is all.
	Agents []string `yaml:"agents,omitempty" json:"agents,omitempty"`
	// Fingerprint is a short hash of the value: the same key stored twice,
	// or the same key in .env, shows the same fingerprint.
	Fingerprint string `yaml:"-" json:"fingerprint"`
	Hint        string `yaml:"-" json:"hint"`
	// Status is what the last check or turn said: "ok", "auth_failed",
	// "error" or "" (not checked yet).
	Status       string    `yaml:"-" json:"status,omitempty"`
	StatusDetail string    `yaml:"-" json:"status_detail,omitempty"`
	VerifiedAt   time.Time `yaml:"-" json:"verified_at,omitempty"`
	ExpiresAt    time.Time `yaml:"-" json:"expires_at,omitempty"`
	// Source says where it came from: "dashboard", "cli", "tokens.yaml",
	// "config.yaml", ".env".
	Source  string    `yaml:"-" json:"source,omitempty"`
	Added   time.Time `yaml:"added" json:"added"`
	Updated time.Time `yaml:"updated" json:"updated"`
}

// ProviderTokens is one provider's section of the store.
type ProviderTokens struct {
	// RotateEvery, when > 0, overrides accounts.rotate_every for this
	// provider's agents: each rotating token serves this many turns.
	RotateEvery int           `yaml:"rotate_every" json:"rotate_every"`
	Tokens      []StoredToken `yaml:"tokens" json:"tokens"`
	// Adopted names the config.yaml accounts already moved into the store.
	// Adopt never takes one of them again, so deleting a moved account here
	// sticks even while an agent's config.yaml still lists it.
	Adopted []string `yaml:"adopted,omitempty" json:"-"`
}

// Schema is the store's tables. coord's migration runs it too (v29), so a
// database at that version has them whether or not a store opened it yet.
var Schema = []string{
	`CREATE TABLE IF NOT EXISTS credentials (
		id            TEXT PRIMARY KEY,
		provider      TEXT NOT NULL,
		name          TEXT NOT NULL,
		kind          TEXT NOT NULL,
		role          TEXT NOT NULL DEFAULT 'primary',
		purposes      TEXT NOT NULL DEFAULT '["pool"]',
		scope         TEXT NOT NULL DEFAULT 'machine',   -- machine | workspace
		workspace_id  TEXT NOT NULL DEFAULT '',
		rotate        INTEGER NOT NULL DEFAULT 1,
		agents        TEXT NOT NULL DEFAULT '[]',
		note          TEXT NOT NULL DEFAULT '',
		sealed        TEXT NOT NULL DEFAULT '',           -- the value, sealed; never plaintext
		fingerprint   TEXT NOT NULL DEFAULT '',
		hint          TEXT NOT NULL DEFAULT '',
		status        TEXT NOT NULL DEFAULT '',
		status_detail TEXT NOT NULL DEFAULT '',
		verified_at   TEXT NOT NULL DEFAULT '',
		expires_at    TEXT NOT NULL DEFAULT '',
		source        TEXT NOT NULL DEFAULT '',
		added_at      TEXT NOT NULL,
		updated_at    TEXT NOT NULL,
		UNIQUE (provider, name, workspace_id)
	) STRICT`,
	`CREATE INDEX IF NOT EXISTS credentials_fingerprint ON credentials(fingerprint)`,
	`CREATE TABLE IF NOT EXISTS credential_providers (
		provider     TEXT PRIMARY KEY,
		rotate_every INTEGER NOT NULL DEFAULT 0,
		adopted      TEXT NOT NULL DEFAULT '[]'
	) STRICT`,
	`CREATE TABLE IF NOT EXISTS credential_meta (
		key   TEXT PRIMARY KEY,
		value TEXT NOT NULL
	) STRICT`,
}

// EnsureSchema creates the store's tables on an open database.
func EnsureSchema(db *sql.DB) error {
	for _, q := range Schema {
		if _, err := db.Exec(q); err != nil {
			return fmt.Errorf("credentials schema: %w", err)
		}
	}
	return nil
}

// TokenStore reads and writes the store.
type TokenStore struct {
	coordPath string
	mu        sync.Mutex
	db        *sql.DB
	ring      *vault.Keyring
}

// OpenTokenStore is the store in the coordination database at coordPath.
// Opening is lazy: the database is touched on first use.
func OpenTokenStore(coordPath string) *TokenStore { return &TokenStore{coordPath: coordPath} }

// Path is the coordination database the store lives in.
func (s *TokenStore) Path() string { return s.coordPath }

// LegacyPath is the tokens.yaml the store imported from.
func (s *TokenStore) LegacyPath() string {
	return filepath.Join(filepath.Dir(s.coordPath), TokenFile)
}

// prepared remembers, per database path, that this process already made the
// tables and ran the legacy import.
var prepared sync.Map

// open connects for one operation, making the tables and importing
// tokens.yaml the first time this process sees the database. Caller holds
// s.mu and defers closeDB: a connection is held only for the operation, so
// nothing keeps the file open between turns (Windows cannot delete an open
// file, and an RPC per page view must not leak a handle).
func (s *TokenStore) open() error {
	if s.db != nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.coordPath), 0o755); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", storage.DSN(s.coordPath)+"&_txlock=immediate")
	if err != nil {
		return fmt.Errorf("credentials: %w", err)
	}
	if s.ring == nil {
		ring, err := vault.KeyringBeside(s.coordPath)
		if err != nil {
			db.Close()
			return fmt.Errorf("credentials: vault key: %w", err)
		}
		s.ring = ring
	}
	s.db = db
	if _, done := prepared.Load(s.coordPath); done {
		return nil
	}
	if err := EnsureSchema(db); err != nil {
		s.closeDB()
		return err
	}
	if err := s.importLegacy(); err != nil {
		s.closeDB()
		return fmt.Errorf("credentials: import %s: %w", s.LegacyPath(), err)
	}
	prepared.Store(s.coordPath, true)
	return nil
}

func (s *TokenStore) closeDB() {
	if s.db != nil {
		_ = s.db.Close()
		s.db = nil
	}
}

// Close releases the database handle, if an operation left one.
func (s *TokenStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeDB()
	return nil
}

// Version changes whenever the store does; the pool compares it before a pick.
func (s *TokenStore) Version() (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return 0, err
	}
	defer s.closeDB()
	var v string
	err := s.db.QueryRow(`SELECT value FROM credential_meta WHERE key = 'version'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n, _ := strconv.ParseInt(v, 10, 64)
	return n, nil
}

func bumpVersion(tx *sql.Tx) error {
	_, err := tx.Exec(`INSERT INTO credential_meta (key, value) VALUES ('version', '1')
		ON CONFLICT(key) DO UPDATE SET value = CAST(CAST(value AS INTEGER) + 1 AS TEXT)`)
	return err
}

func metaGet(q interface {
	QueryRow(string, ...any) *sql.Row
}, key string) string {
	var v string
	_ = q.QueryRow(`SELECT value FROM credential_meta WHERE key = ?`, key).Scan(&v)
	return v
}

func metaSet(tx *sql.Tx, key, value string) error {
	_, err := tx.Exec(`INSERT INTO credential_meta (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// Meta reads one of the store's bookkeeping values (the legacy import's
// report, for one).
func (s *TokenStore) Meta(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open() != nil {
		return ""
	}
	defer s.closeDB()
	return metaGet(s.db, key)
}

func ts(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func parseTS(v string) time.Time {
	t, _ := time.Parse(time.RFC3339, v)
	return t
}

func newCredID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "cred_" + hex.EncodeToString(b)
}

// Fingerprint is a short, stable hash of a secret: enough to tell two values
// apart or recognise the same one in two places, useless to recover it.
func Fingerprint(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:5])
}

const credColumns = `id, provider, name, kind, role, purposes, rotate, agents, note, sealed,
	fingerprint, hint, status, status_detail, verified_at, expires_at, source, added_at, updated_at`

type rowScanner interface{ Scan(...any) error }

func (s *TokenStore) scan(r rowScanner) (provider string, t StoredToken, err error) {
	var purposes, agents, sealed, verified, expires, added, updated string
	var rotate int
	if err = r.Scan(&t.ID, &provider, &t.Name, &t.Kind, &t.Role, &purposes, &rotate, &agents, &t.Note, &sealed,
		&t.Fingerprint, &t.Hint, &t.Status, &t.StatusDetail, &verified, &expires, &t.Source, &added, &updated); err != nil {
		return
	}
	_ = json.Unmarshal([]byte(purposes), &t.Purposes)
	_ = json.Unmarshal([]byte(agents), &t.Agents)
	t.Rotate = rotate != 0
	t.VerifiedAt, t.ExpiresAt, t.Added, t.Updated = parseTS(verified), parseTS(expires), parseTS(added), parseTS(updated)
	if sealed != "" {
		v, oerr := s.ring.Open(t.ID, sealed)
		if oerr != nil {
			// A row the key cannot open (a database copied without its key)
			// stays listed, without a value, and says why.
			t.Status, t.StatusDetail = "error", oerr.Error()
		}
		t.Value = v
	}
	return
}

// Load returns every provider's tokens, values opened.
func (s *TokenStore) Load() (map[string]*ProviderTokens, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

func (s *TokenStore) load() (map[string]*ProviderTokens, error) {
	if err := s.open(); err != nil {
		return nil, err
	}
	defer s.closeDB()
	out := map[string]*ProviderTokens{}
	rows, err := s.db.Query(`SELECT ` + credColumns + ` FROM credentials WHERE scope = 'machine' ORDER BY provider, added_at, name`)
	if err != nil {
		return nil, fmt.Errorf("credentials: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		p, t, err := s.scan(rows)
		if err != nil {
			return nil, err
		}
		if out[p] == nil {
			out[p] = &ProviderTokens{}
		}
		out[p].Tokens = append(out[p].Tokens, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	prow, err := s.db.Query(`SELECT provider, rotate_every, adopted FROM credential_providers`)
	if err != nil {
		return nil, err
	}
	defer prow.Close()
	for prow.Next() {
		var p, adopted string
		var n int
		if err := prow.Scan(&p, &n, &adopted); err != nil {
			return nil, err
		}
		if out[p] == nil {
			out[p] = &ProviderTokens{}
		}
		out[p].RotateEvery = n
		_ = json.Unmarshal([]byte(adopted), &out[p].Adopted)
	}
	return out, prow.Err()
}

var tokenNameOK = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,47}$`)

// TokenInput is a create-or-update. Value empty on an update keeps the old
// one: the dashboard never has it to send back.
type TokenInput struct {
	Provider string    `json:"provider"`
	Name     string    `json:"name"`
	OldName  string    `json:"old_name,omitempty"` // set to rename
	Kind     TokenKind `json:"kind"`
	Value    string    `json:"value,omitempty"`
	Rotate   bool      `json:"rotate"`
	Note     string    `json:"note,omitempty"`
	Agents   []string  `json:"agents,omitempty"`
	// Role is primary (default) or failover.
	Role string `json:"role,omitempty"`
	// Purposes default to ["pool"].
	Purposes []string `json:"purposes,omitempty"`
	// Source records where the value came from; the dashboard leaves it empty.
	Source string `json:"-"`
}

// Save creates or updates one token.
func (s *TokenStore) Save(in TokenInput) error {
	if err := validTokenInput(in); err != nil {
		return err
	}
	if in.Role == "" {
		in.Role = RolePrimary
	}
	if len(in.Purposes) == 0 {
		in.Purposes = []string{PurposePool}
	}
	if in.Source == "" {
		in.Source = "dashboard"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return err
	}
	defer s.closeDB()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	key := in.OldName
	if key == "" {
		key = in.Name
	}
	var id, kind string
	err = tx.QueryRow(`SELECT id, kind FROM credentials WHERE provider = ? AND name = ? AND workspace_id = ''`, in.Provider, key).Scan(&id, &kind)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// An edit names the token it edits (OldName); without one this is a
	// create, and a create never overwrites — a second "a" typed by mistake
	// must not replace the first.
	if in.OldName == "" && exists {
		return fmt.Errorf("credentials: %s already has a token named %q", in.Provider, in.Name)
	}
	if in.OldName != "" && !exists {
		return fmt.Errorf("credentials: no %s token named %q", in.Provider, in.OldName)
	}
	if in.Name != key {
		var n int
		_ = tx.QueryRow(`SELECT count(*) FROM credentials WHERE provider = ? AND name = ? AND workspace_id = ''`, in.Provider, in.Name).Scan(&n)
		if n > 0 {
			return fmt.Errorf("credentials: %s already has a token named %q", in.Provider, in.Name)
		}
	}
	value := strings.TrimSpace(in.Value)
	now := time.Now().UTC().Truncate(time.Second)
	purposes, _ := json.Marshal(in.Purposes)
	agents, _ := json.Marshal(nonNil(in.Agents))
	rotate := 0
	if in.Rotate {
		rotate = 1
	}
	if !exists {
		if value == "" {
			return fmt.Errorf("credentials: a new token needs its value")
		}
		id = newCredID()
		sealed, err := s.ring.Seal(id, value)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO credentials (id, provider, name, kind, role, purposes, rotate, agents, note,
			sealed, fingerprint, hint, expires_at, source, added_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, in.Provider, in.Name, string(in.Kind), in.Role, string(purposes), rotate, string(agents), in.Note,
			sealed, Fingerprint(value), Mask(value), ts(expiryFor(in.Kind, now)), in.Source, ts(now), ts(now)); err != nil {
			return err
		}
	} else {
		if _, err := tx.Exec(`UPDATE credentials SET name = ?, kind = ?, role = ?, purposes = ?, rotate = ?, agents = ?,
			note = ?, updated_at = ? WHERE id = ?`,
			in.Name, string(in.Kind), in.Role, string(purposes), rotate, string(agents), in.Note, ts(now), id); err != nil {
			return err
		}
		if value != "" {
			sealed, err := s.ring.Seal(id, value)
			if err != nil {
				return err
			}
			// A new value is a new credential as far as checks go.
			if _, err := tx.Exec(`UPDATE credentials SET sealed = ?, fingerprint = ?, hint = ?, expires_at = ?,
				status = '', status_detail = '', verified_at = '' WHERE id = ?`,
				sealed, Fingerprint(value), Mask(value), ts(expiryFor(in.Kind, now)), id); err != nil {
				return err
			}
		}
	}
	if err := bumpVersion(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// expiryFor is when a credential of kind, created at t, stops working on its
// own: a setup-token after a year; nothing else has a known end.
func expiryFor(kind TokenKind, t time.Time) time.Time {
	if kind == KindSetupToken {
		return t.Add(SetupTokenLife)
	}
	return time.Time{}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// Delete removes one token.
func (s *TokenStore) Delete(provider, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return err
	}
	defer s.closeDB()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`DELETE FROM credentials WHERE provider = ? AND name = ? AND workspace_id = ''`, provider, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("credentials: no %s token named %q", provider, name)
	}
	if err := bumpVersion(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// SetRotateEvery sets a provider's rotation length; 0 defers to config.
func (s *TokenStore) SetRotateEvery(provider string, n int) error {
	if !knownProvider(provider) {
		return fmt.Errorf("credentials: unknown provider %q", provider)
	}
	if n < 0 || n > 1000 {
		return fmt.Errorf("credentials: rotate_every must be between 0 and 1000")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return err
	}
	defer s.closeDB()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO credential_providers (provider, rotate_every) VALUES (?, ?)
		ON CONFLICT(provider) DO UPDATE SET rotate_every = excluded.rotate_every`, provider, n); err != nil {
		return err
	}
	if err := bumpVersion(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// SetStatus records what a check (or a turn that failed to authenticate)
// said about a credential. It does not bump the version: the pool does not
// pick on it, and every turn's status write would otherwise reload every
// agent's pool.
func (s *TokenStore) SetStatus(provider, name, status, detail string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return err
	}
	defer s.closeDB()
	_, err := s.db.Exec(`UPDATE credentials SET status = ?, status_detail = ?, verified_at = ?
		WHERE provider = ? AND name = ? AND workspace_id = ''`, status, truncate(detail), ts(at), provider, name)
	return err
}

// Find returns one stored credential, value opened.
func (s *TokenStore) Find(provider, name string) (StoredToken, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return StoredToken{}, false, err
	}
	defer s.closeDB()
	row := s.db.QueryRow(`SELECT `+credColumns+` FROM credentials WHERE provider = ? AND name = ? AND workspace_id = ''`, provider, name)
	_, t, err := s.scan(row)
	if errors.Is(err, sql.ErrNoRows) {
		return StoredToken{}, false, nil
	}
	return t, err == nil, err
}

// Fingerprints maps every stored value's fingerprint to "provider/name", so
// another store can refuse to take a copy of one (a project variable holding
// a pool key) without ever seeing the value.
func (s *TokenStore) Fingerprints() (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return nil, err
	}
	defer s.closeDB()
	rows, err := s.db.Query(`SELECT fingerprint, provider, name FROM credentials WHERE fingerprint != ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var fp, p, n string
		if err := rows.Scan(&fp, &p, &n); err != nil {
			return nil, err
		}
		out[fp] = p + "/" + n
	}
	return out, rows.Err()
}

func knownProvider(p string) bool { return p == ProviderClaude || p == ProviderCodex || IsVendor(p) }

func validTokenInput(in TokenInput) error {
	if !knownProvider(in.Provider) {
		ids := []string{ProviderClaude, ProviderCodex}
		for _, v := range Vendors {
			ids = append(ids, v.ID)
		}
		return fmt.Errorf("credentials: unknown provider %q (%s)", in.Provider, strings.Join(ids, ", "))
	}
	if !tokenNameOK.MatchString(in.Name) {
		return fmt.Errorf("credentials: %q — lowercase letters, digits, '.', '-' and '_'", in.Name)
	}
	if in.Kind == KindLogin {
		return fmt.Errorf("credentials: CLI logins are no longer stored — run `claude setup-token` and add the token, or add an API key")
	}
	if in.Role != "" && in.Role != RolePrimary && in.Role != RoleFailover {
		return fmt.Errorf("credentials: role is %q or %q", RolePrimary, RoleFailover)
	}
	for _, p := range in.Purposes {
		if p != PurposePool && p != PurposeConnector {
			return fmt.Errorf("credentials: unknown purpose %q", p)
		}
	}
	switch {
	case in.Provider == ProviderClaude && (in.Kind == KindSetupToken || in.Kind == KindAPIKey):
	case in.Provider == ProviderCodex && (in.Kind == KindAccessToken || in.Kind == KindAPIKey):
	case IsVendor(in.Provider) && in.Kind == KindAPIKey:
	case IsVendor(in.Provider):
		return fmt.Errorf("credentials: %s takes an API key", in.Provider)
	default:
		return fmt.Errorf("credentials: %s does not take a %q", in.Provider, in.Kind)
	}
	if strings.ContainsAny(in.Value, "\r\n") {
		return fmt.Errorf("credentials: a token is one line")
	}
	return nil
}

// Mask shows enough of a secret to tell two apart, and nothing more.
func Mask(v string) string {
	v = strings.TrimSpace(v)
	if len(v) <= 8 {
		return "••••"
	}
	prefix := ""
	if i := strings.Index(v, "-"); i > 0 && i <= 12 {
		// Keep a recognisable prefix such as "sk-ant-oat01" — it says what
		// kind of credential this is, not which one.
		parts := strings.SplitN(v, "-", 4)
		if len(parts) >= 3 {
			prefix = strings.Join(parts[:3], "-") + "-"
		}
	}
	return prefix + "…" + v[len(v)-4:]
}

// accounts turns one provider's stored tokens into pool accounts.
func (pt *ProviderTokens) accounts(provider, agent string) []Account {
	if pt == nil {
		return nil
	}
	out := make([]Account, 0, len(pt.Tokens))
	for _, t := range pt.Tokens {
		if !t.ServesAgent(agent) || !t.ServesPool() || t.Value == "" {
			continue
		}
		out = append(out, t.Account(provider))
	}
	return out
}

// ServesPool says whether agent turns may use this credential.
func (t StoredToken) ServesPool() bool {
	if len(t.Purposes) == 0 {
		return true
	}
	for _, p := range t.Purposes {
		if p == PurposePool {
			return true
		}
	}
	return false
}

// ServesAgent says whether agent may use this credential.
func (t StoredToken) ServesAgent(agent string) bool {
	if len(t.Agents) == 0 || agent == "" {
		return true
	}
	for _, a := range t.Agents {
		if a == agent {
			return true
		}
	}
	return false
}

// Account is the pool account this stored credential becomes.
func (t StoredToken) Account(provider string) Account {
	a := Account{Name: t.Name, Provider: provider, NoRotate: !t.Rotate, Failover: t.Role == RoleFailover, managed: true}
	switch t.Kind {
	case KindAPIKey:
		a.APIKey = t.Value
	default:
		a.OAuthToken = t.Value
	}
	return a
}

// Adopt moves an agent's config.yaml accounts into the store, so there is
// one place credentials live. It returns the accounts it could not take —
// ones that read their secret from an environment variable, which the store
// has no way to follow — for the pool to keep using from config as before.
//
// Login accounts (a config_dir and no secret) are neither moved nor
// returned: logins are no longer part of a pool. dropped names them.
//
// Idempotent, and an account moved once is never moved again: deleting it on
// the Accounts page lasts even while config.yaml still lists it.
func (s *TokenStore) Adopt(provider, agent string, accts []Account) (rest []Account, moved []string, err error) {
	rest, moved, _, err = s.AdoptReport(provider, agent, accts)
	return
}

// AdoptReport is Adopt, also naming the login accounts it dropped.
func (s *TokenStore) AdoptReport(provider, agent string, accts []Account) (rest []Account, moved, dropped []string, err error) {
	if s == nil || len(accts) == 0 {
		return accts, nil, nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return accts, nil, nil, err
	}
	defer s.closeDB()
	tx, err := s.db.Begin()
	if err != nil {
		return accts, nil, nil, err
	}
	defer tx.Rollback()
	var adoptedRaw string
	_ = tx.QueryRow(`SELECT adopted FROM credential_providers WHERE provider = ?`, provider).Scan(&adoptedRaw)
	var adoptedList []string
	_ = json.Unmarshal([]byte(adoptedRaw), &adoptedList)
	adopted := map[string]bool{}
	for _, n := range adoptedList {
		adopted[n] = true
	}
	now := time.Now().UTC().Truncate(time.Second)
	changed := false
	for _, a := range accts {
		if a.APIKeyEnv != "" || a.OAuthTokenEnv != "" {
			rest = append(rest, a) // a secret in the environment stays there
			continue
		}
		var kind TokenKind
		var value string
		switch {
		case strings.TrimSpace(a.OAuthToken) != "":
			kind, value = KindSetupToken, strings.TrimSpace(a.OAuthToken)
			if provider == ProviderCodex {
				kind = KindAccessToken
			}
		case strings.TrimSpace(a.APIKey) != "":
			kind, value = KindAPIKey, strings.TrimSpace(a.APIKey)
		default:
			dropped = append(dropped, a.Name)
			continue
		}
		if adopted[a.Name] {
			continue // moved once already; if it is gone now, it was deleted
		}
		var n int
		_ = tx.QueryRow(`SELECT count(*) FROM credentials WHERE provider = ? AND name = ? AND workspace_id = ''`, provider, a.Name).Scan(&n)
		adopted[a.Name], changed = true, true
		adoptedList = append(adoptedList, a.Name)
		if n > 0 {
			continue // already stored under that name: mark it, keep the stored one
		}
		id := newCredID()
		sealed, err := s.ring.Seal(id, value)
		if err != nil {
			return accts, nil, nil, err
		}
		agents := []string{}
		if agent != "" {
			agents = []string{agent}
		}
		agentsJSON, _ := json.Marshal(agents)
		rotate := 1
		if a.NoRotate {
			rotate = 0
		}
		role := RolePrimary
		if a.Failover {
			role = RoleFailover
		}
		if _, err := tx.Exec(`INSERT INTO credentials (id, provider, name, kind, role, rotate, agents, note, sealed,
			fingerprint, hint, expires_at, source, added_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, provider, a.Name, string(kind), role, rotate, string(agentsJSON), "chuyển từ config.yaml của "+agent, sealed,
			Fingerprint(value), Mask(value), ts(expiryFor(kind, now)), "config.yaml", ts(now), ts(now)); err != nil {
			return accts, nil, nil, err
		}
		moved = append(moved, a.Name)
	}
	if changed {
		raw, _ := json.Marshal(adoptedList)
		if _, err := tx.Exec(`INSERT INTO credential_providers (provider, adopted) VALUES (?, ?)
			ON CONFLICT(provider) DO UPDATE SET adopted = excluded.adopted`, provider, string(raw)); err != nil {
			return accts, nil, nil, err
		}
		if err := bumpVersion(tx); err != nil {
			return accts, nil, nil, err
		}
		if err := tx.Commit(); err != nil {
			return accts, nil, nil, err
		}
	}
	return rest, moved, dropped, nil
}

// importLegacy copies tokens.yaml into the table, once per database. Caller
// holds s.mu with s.db open.
func (s *TokenStore) importLegacy() error {
	if metaGet(s.db, "legacy_imported") != "" {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Another process may have imported between the check and the lock.
	if metaGet(tx, "legacy_imported") != "" {
		return nil
	}
	report := map[string]any{"at": ts(time.Now())}
	data, err := os.ReadFile(s.LegacyPath())
	switch {
	case os.IsNotExist(err):
		report["file"] = "none"
	case err != nil:
		return err
	default:
		var all map[string]*ProviderTokens
		if err := yaml.Unmarshal(data, &all); err != nil {
			return err
		}
		var imported, dropped []string
		providers := make([]string, 0, len(all))
		for p := range all {
			providers = append(providers, p)
		}
		sort.Strings(providers)
		for _, p := range providers {
			pt := all[p]
			if pt == nil {
				continue
			}
			adopted, _ := json.Marshal(nonNil(pt.Adopted))
			if _, err := tx.Exec(`INSERT INTO credential_providers (provider, rotate_every, adopted) VALUES (?, ?, ?)
				ON CONFLICT(provider) DO UPDATE SET rotate_every = excluded.rotate_every, adopted = excluded.adopted`,
				p, pt.RotateEvery, string(adopted)); err != nil {
				return err
			}
			for _, t := range pt.Tokens {
				v := strings.TrimSpace(t.Value)
				if t.Kind == KindLogin || v == "" {
					dropped = append(dropped, p+"/"+t.Name)
					continue
				}
				added, updated := t.Added, t.Updated
				if added.IsZero() {
					added = time.Now().UTC()
				}
				if updated.IsZero() {
					updated = added
				}
				id := newCredID()
				sealed, err := s.ring.Seal(id, v)
				if err != nil {
					return err
				}
				agents, _ := json.Marshal(nonNil(t.Agents))
				rotate := 0
				if t.Rotate {
					rotate = 1
				}
				if _, err := tx.Exec(`INSERT INTO credentials (id, provider, name, kind, rotate, agents, note, sealed,
					fingerprint, hint, expires_at, source, added_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
					ON CONFLICT(provider, name, workspace_id) DO NOTHING`,
					id, p, t.Name, string(t.Kind), rotate, string(agents), t.Note, sealed,
					Fingerprint(v), Mask(v), ts(expiryFor(t.Kind, added)), "tokens.yaml", ts(added), ts(updated)); err != nil {
					return err
				}
				imported = append(imported, p+"/"+t.Name)
			}
		}
		report["file"] = s.LegacyPath()
		report["imported"] = imported
		report["dropped_logins"] = dropped
	}
	raw, _ := json.Marshal(report)
	if err := metaSet(tx, "legacy_imported", string(raw)); err != nil {
		return err
	}
	if err := bumpVersion(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// PurgeLegacy deletes tokens.yaml once the import is done. Its values are
// in the clear; after the owner has checked the Accounts page, nothing
// should keep a copy.
func (s *TokenStore) PurgeLegacy() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return false, err
	}
	defer s.closeDB()
	if metaGet(s.db, "legacy_imported") == "" {
		return false, errors.New("credentials: tokens.yaml has not been imported yet")
	}
	err := os.Remove(s.LegacyPath())
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}
