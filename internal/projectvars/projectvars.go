// Package projectvars keeps a project's own variables: the configuration of
// an app the agents build, per environment (all, dev, preview, prod).
//
// Two kinds, after Fly, Lovable and Laravel Cloud
// (docs/project-variables.md):
//
//   - config: a value the app is configured with — an API base URL, a
//     feature flag, a public measurement id. Readable by anyone who may see
//     the project, the agents included, and editable by them.
//   - secret: a value only the app may read — a session signing key, a
//     webhook secret. Write-only: sealed under the vault key the moment it is
//     saved, shown afterwards as a digest. Nobody reads it back: not the
//     dashboard, not an agent. An agent may declare that a secret is needed
//     (a slot: name, why, required) and may ask the server to generate one;
//     a person fills in a value that comes from elsewhere.
//
// A value compiled into the browser bundle (build) is public by
// construction, so a secret can never be a build variable, and a build
// variable that looks like a key — or is one of the credential store's keys
// — is refused.
//
// Until v29 these lived in project-env.json beside the database, every value
// in the clear; the first open imports it once and leaves it for a rollback.
package projectvars

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/providers"
	"github.com/ngocp/goterm-control/internal/storage"
	"github.com/ngocp/goterm-control/internal/vault"

	_ "modernc.org/sqlite"
)

// Scopes: which environment a value is for.
const (
	ScopeAll     = "all"
	ScopeDev     = "dev"
	ScopePreview = "preview"
	ScopeProd    = "prod"
)

// Kinds.
const (
	KindConfig = "config"
	KindSecret = "secret"
)

// Actor kinds: who made a change. The line between a person's work and an
// agent's is kept in the data, not only in a log.
const (
	ActorHuman = "human"
	ActorAgent = "agent"
)

// MaxPerProject caps a project's variables, as Lovable does at 100.
const MaxPerProject = 100

// LegacyFile is the store before v29, beside the coordination database.
const LegacyFile = "project-env.json"

// Schema is the store's tables; coord's v29 migration runs it too.
var Schema = []string{
	`CREATE TABLE IF NOT EXISTS project_vars (
		channel_id  TEXT NOT NULL,
		name        TEXT NOT NULL,
		scope       TEXT NOT NULL,              -- all | dev | preview | prod
		kind        TEXT NOT NULL,              -- config | secret
		value       TEXT NOT NULL DEFAULT '',   -- config only
		sealed      TEXT NOT NULL DEFAULT '',   -- secret only, sealed under the vault key
		digest      TEXT NOT NULL DEFAULT '',   -- short hash of the value, either kind
		build       INTEGER NOT NULL DEFAULT 0,
		runtime     INTEGER NOT NULL DEFAULT 1,
		required    INTEGER NOT NULL DEFAULT 0,
		why         TEXT NOT NULL DEFAULT '',
		generate    TEXT NOT NULL DEFAULT '',   -- hex32 | base64url32 when the server may make it
		actor_kind  TEXT NOT NULL DEFAULT '',   -- human | agent, of the last change
		updated_by  TEXT NOT NULL DEFAULT '',
		updated_at  TEXT NOT NULL,
		created_at  TEXT NOT NULL,
		PRIMARY KEY (channel_id, name, scope)
	) STRICT`,
	`CREATE TABLE IF NOT EXISTS project_var_proposals (
		id          TEXT PRIMARY KEY,
		channel_id  TEXT NOT NULL,
		name        TEXT NOT NULL,
		scope       TEXT NOT NULL,
		value       TEXT NOT NULL DEFAULT '',
		build       INTEGER NOT NULL DEFAULT 0,
		runtime     INTEGER NOT NULL DEFAULT 1,
		unset       INTEGER NOT NULL DEFAULT 0,
		proposed_by TEXT NOT NULL,
		state       TEXT NOT NULL DEFAULT 'pending', -- pending | approved | rejected
		decided_by  TEXT NOT NULL DEFAULT '',
		created_at  TEXT NOT NULL,
		decided_at  TEXT NOT NULL DEFAULT ''
	) STRICT`,
	`CREATE INDEX IF NOT EXISTS project_var_proposals_channel ON project_var_proposals(channel_id, state)`,
	`CREATE TABLE IF NOT EXISTS project_vars_meta (
		key   TEXT PRIMARY KEY,
		value TEXT NOT NULL
	) STRICT`,
}

// EnsureSchema creates the tables on an open database.
func EnsureSchema(db *sql.DB) error {
	for _, q := range Schema {
		if _, err := db.Exec(q); err != nil {
			return fmt.Errorf("project vars schema: %w", err)
		}
	}
	return nil
}

// Var is one variable as a screen or an agent sees it: a secret's Value is
// always empty.
type Var struct {
	Name     string `json:"name"`
	Scope    string `json:"scope"`
	Kind     string `json:"kind"`
	Value    string `json:"value,omitempty"`
	Digest   string `json:"digest,omitempty"`
	Filled   bool   `json:"filled"`
	Build    bool   `json:"build"`
	Runtime  bool   `json:"runtime"`
	Required bool   `json:"required,omitempty"`
	Why      string `json:"why,omitempty"`
	Generate string `json:"generate,omitempty"`
	// Actor of the last change, and who.
	ActorKind string `json:"actor_kind,omitempty"`
	UpdatedBy string `json:"updated_by,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// Resolved is a variable in force, value opened, for a deploy or a dev server.
type Resolved struct {
	Name    string
	Value   string
	Kind    string
	Digest  string
	Build   bool
	Runtime bool
}

// Actor is who is changing something.
type Actor struct {
	Kind string // human | agent
	ID   string
}

// Store reads and writes one machine's project variables.
type Store struct {
	coordPath string
	mu        sync.Mutex
	db        *sql.DB
	ring      *vault.Keyring
	// Fingerprints, when set, gives the credential store's fingerprints
	// (credentials.Fingerprint) so a pool or connector key copied into a
	// build variable is refused.
	Fingerprints func() map[string]string
}

// Open is the store in the coordination database at coordPath (lazy).
func Open(coordPath string) *Store { return &Store{coordPath: coordPath} }

// prepared remembers, per database path, that this process made the tables
// and ran the legacy import.
var prepared sync.Map

// open connects for one operation (caller holds s.mu and defers closeDB).
func (s *Store) open() error {
	if s.db != nil {
		return nil
	}
	db, err := sql.Open("sqlite", storage.DSN(s.coordPath)+"&_txlock=immediate")
	if err != nil {
		return err
	}
	if s.ring == nil {
		ring, err := vault.KeyringBeside(s.coordPath)
		if err != nil {
			db.Close()
			return fmt.Errorf("project vars: vault key: %w", err)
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
		return fmt.Errorf("project vars: import %s: %w", LegacyFile, err)
	}
	prepared.Store(s.coordPath, true)
	return nil
}

func (s *Store) closeDB() {
	if s.db != nil {
		_ = s.db.Close()
		s.db = nil
	}
}

// Close releases the database handle, if an operation left one.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeDB()
	return nil
}

var nameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// reserved are names the platform sets itself.
var reserved = map[string]bool{"PORT": true, "BASE_PATH": true, "HOME": true, "PATH": true}

// publicPrefixes mark a variable a framework compiles into the browser bundle.
var publicPrefixes = []string{"VITE_", "NEXT_PUBLIC_", "PUBLIC_", "NUXT_PUBLIC_", "EXPO_PUBLIC_", "REACT_APP_", "GATSBY_"}

// IsPublicName says whether a framework will put a variable of this name in
// the browser bundle.
func IsPublicName(name string) bool {
	for _, p := range publicPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func validName(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("variable name %q must be letters, digits and _ and not start with a digit", name)
	}
	if strings.HasPrefix(name, "BOMCLAW_") || reserved[name] {
		return fmt.Errorf("%s is set by the platform and cannot be a project variable", name)
	}
	return nil
}

func validScope(scope string) (string, error) {
	switch scope {
	case "":
		return ScopeAll, nil
	case ScopeAll, ScopeDev, ScopePreview, ScopeProd:
		return scope, nil
	}
	return "", fmt.Errorf("scope %q must be all, dev, preview or prod", scope)
}

// Digest is a short hash of a value: enough to tell whether two environments
// hold the same one, or whether it changed since a deploy, without showing it.
func Digest(v string) string {
	if v == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:5])
}

// credentialFingerprint is credentials.Fingerprint (sha256 of the trimmed
// value, first 5 bytes) — repeated here so this package does not import the
// pool's.
func credentialFingerprint(v string) string { return Digest(strings.TrimSpace(v)) }

// SetInput is a create-or-update.
type SetInput struct {
	Name    string `json:"name"`
	Scope   string `json:"scope"`
	Value   string `json:"value"`
	Secret  bool   `json:"secret"`
	Build   bool   `json:"build"`
	Runtime bool   `json:"runtime"`
	// Keep leaves a stored secret's value when Value is empty (a screen
	// changing flags only ever has the digest).
	Keep bool `json:"keep,omitempty"`
}

// ErrPublicSecret and its friends are the refusals a person can act on.
var (
	ErrPublicSecret = errors.New("a secret cannot be compiled into the browser bundle")
	ErrKeyInBundle  = errors.New("this looks like a secret key, and a build variable is public to every visitor")
)

// Set creates or replaces one variable.
func (s *Store) Set(channelID string, in SetInput, by Actor) error {
	if err := validName(in.Name); err != nil {
		return err
	}
	scope, err := validScope(in.Scope)
	if err != nil {
		return err
	}
	if IsPublicName(in.Name) {
		in.Build = true
	}
	if !in.Build && !in.Runtime {
		in.Runtime = true
	}
	if in.Secret && in.Build {
		return fmt.Errorf("%s: %w — keep it server-side (no build flag, no %s prefix)", in.Name, ErrPublicSecret, publicPrefixFor(in.Name))
	}
	if strings.ContainsAny(in.Value, "\x00") {
		return errors.New("a value cannot contain NUL")
	}
	if in.Build && in.Value != "" {
		if providers.LooksLikeKey(in.Value) {
			return fmt.Errorf("%s: %w. Store it as a secret (server-side) or use a connector", in.Name, ErrKeyInBundle)
		}
		if s.Fingerprints != nil {
			if who, ok := s.Fingerprints()[credentialFingerprint(in.Value)]; ok {
				return fmt.Errorf("%s: %w — it is the stored credential %s. Enable the connector instead of copying the key", in.Name, ErrKeyInBundle, who)
			}
		}
	}
	if by.Kind == ActorAgent && in.Secret && in.Value != "" {
		// An agent never handles a secret's value: it declares the slot and
		// a person fills it, or it asks the server to generate one.
		return errors.New("an agent cannot set a secret's value — use `bomclaw env request` to ask for it (a person fills it in) or --generate")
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
	var curKind, curSealed, curValue string
	var required int
	var why, gen string
	row := tx.QueryRow(`SELECT kind, sealed, value, required, why, generate FROM project_vars WHERE channel_id = ? AND name = ? AND scope = ?`,
		channelID, in.Name, scope)
	exists := row.Scan(&curKind, &curSealed, &curValue, &required, &why, &gen) == nil
	if !exists {
		var n int
		_ = tx.QueryRow(`SELECT count(*) FROM project_vars WHERE channel_id = ?`, channelID).Scan(&n)
		if n >= MaxPerProject {
			return fmt.Errorf("a project has at most %d variables", MaxPerProject)
		}
	}
	kind := KindConfig
	if in.Secret {
		kind = KindSecret
	}
	now := stamp(time.Now())
	value, sealed, digest := "", "", ""
	switch {
	case kind == KindConfig:
		value, digest = in.Value, Digest(in.Value)
		if in.Value == "" && in.Keep && exists && curKind == KindConfig {
			value, digest = curValue, Digest(curValue)
		}
	case in.Value != "":
		sealed, err = s.ring.Seal(sealContext(channelID, in.Name, scope), in.Value)
		if err != nil {
			return err
		}
		digest = Digest(in.Value)
	case in.Keep && exists && curKind == KindSecret:
		sealed = curSealed
		if v, err := s.ring.Open(sealContext(channelID, in.Name, scope), curSealed); err == nil {
			digest = Digest(v)
		}
	case in.Keep && exists && curKind == KindConfig && curValue != "":
		// A config value turned into a secret: seal what is there.
		sealed, err = s.ring.Seal(sealContext(channelID, in.Name, scope), curValue)
		if err != nil {
			return err
		}
		digest = Digest(curValue)
	}
	if _, err := tx.Exec(`INSERT INTO project_vars (channel_id, name, scope, kind, value, sealed, digest, build, runtime,
		required, why, generate, actor_kind, updated_by, updated_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(channel_id, name, scope) DO UPDATE SET kind = excluded.kind, value = excluded.value,
			sealed = excluded.sealed, digest = excluded.digest, build = excluded.build, runtime = excluded.runtime,
			actor_kind = excluded.actor_kind, updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		channelID, in.Name, scope, kind, value, sealed, digest, b2i(in.Build), b2i(in.Runtime),
		required, why, gen, by.Kind, by.ID, now, now); err != nil {
		return err
	}
	return tx.Commit()
}

func publicPrefixFor(name string) string {
	for _, p := range publicPrefixes {
		if strings.HasPrefix(name, p) {
			return p
		}
	}
	return "VITE_"
}

func sealContext(channelID, name, scope string) string {
	return "penv/" + channelID + "/" + scope + "/" + name
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Unset removes one variable of one scope ("" removes the name everywhere).
func (s *Store) Unset(channelID, name, scope string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return err
	}
	defer s.closeDB()
	q, args := `DELETE FROM project_vars WHERE channel_id = ? AND name = ?`, []any{channelID, name}
	if scope != "" {
		q += ` AND scope = ?`
		args = append(args, scope)
	}
	_, err := s.db.Exec(q, args...)
	return err
}

// RequestInput is an agent (or a person) declaring a secret the app needs.
type RequestInput struct {
	Name     string `json:"name"`
	Scope    string `json:"scope"`
	Why      string `json:"why"`
	Required bool   `json:"required"`
	// Generate makes the server fill it at once with a random value:
	// "hex32" or "base64url32". Nobody sees the value, the agent included.
	Generate string `json:"generate,omitempty"`
}

// Request declares a secret slot. With Generate, the value is made now; the
// result says whether a person still has to fill it in.
func (s *Store) Request(channelID string, in RequestInput, by Actor) (needsPerson bool, err error) {
	if err := validName(in.Name); err != nil {
		return false, err
	}
	if IsPublicName(in.Name) {
		return false, fmt.Errorf("%s: %w", in.Name, ErrPublicSecret)
	}
	scope, err := validScope(in.Scope)
	if err != nil {
		return false, err
	}
	switch in.Generate {
	case "", "hex32", "base64url32":
	default:
		return false, fmt.Errorf("generate is hex32 or base64url32")
	}
	why := strings.TrimSpace(in.Why)
	if why == "" {
		return false, errors.New("say why the app needs it (--why): the person filling it in reads that")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return false, err
	}
	defer s.closeDB()
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var curSealed string
	var curKind string
	exists := tx.QueryRow(`SELECT kind, sealed FROM project_vars WHERE channel_id = ? AND name = ? AND scope = ?`,
		channelID, in.Name, scope).Scan(&curKind, &curSealed) == nil
	if exists && curKind == KindConfig {
		return false, fmt.Errorf("%s is a config variable in %s — unset it first to make it a secret", in.Name, scope)
	}
	sealed, digest := curSealed, ""
	if sealed == "" && in.Generate != "" {
		v, err := generate(in.Generate)
		if err != nil {
			return false, err
		}
		if sealed, err = s.ring.Seal(sealContext(channelID, in.Name, scope), v); err != nil {
			return false, err
		}
		digest = Digest(v)
	} else if sealed != "" {
		if v, err := s.ring.Open(sealContext(channelID, in.Name, scope), sealed); err == nil {
			digest = Digest(v)
		}
	}
	now := stamp(time.Now())
	if _, err := tx.Exec(`INSERT INTO project_vars (channel_id, name, scope, kind, sealed, digest, build, runtime,
		required, why, generate, actor_kind, updated_by, updated_at, created_at)
		VALUES (?, ?, ?, 'secret', ?, ?, 0, 1, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(channel_id, name, scope) DO UPDATE SET required = excluded.required, why = excluded.why,
			generate = excluded.generate, sealed = excluded.sealed, digest = excluded.digest,
			actor_kind = excluded.actor_kind, updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		channelID, in.Name, scope, sealed, digest, b2i(in.Required), why, in.Generate, by.Kind, by.ID, now, now); err != nil {
		return false, err
	}
	return sealed == "", tx.Commit()
}

// Generate fills a secret slot with a random value made here. Nobody sees it.
func (s *Store) Generate(channelID, name, scope, method string, by Actor) error {
	if method == "" {
		method = "hex32"
	}
	v, err := generate(method)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return err
	}
	defer s.closeDB()
	scope, err = validScope(scope)
	if err != nil {
		return err
	}
	sealed, err := s.ring.Seal(sealContext(channelID, name, scope), v)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE project_vars SET sealed = ?, digest = ?, actor_kind = ?, updated_by = ?, updated_at = ?
		WHERE channel_id = ? AND name = ? AND scope = ? AND kind = 'secret'`,
		sealed, Digest(v), by.Kind, by.ID, stamp(time.Now()), channelID, name, scope)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("no secret %s in %s", name, scope)
	}
	return nil
}

func generate(method string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	switch method {
	case "hex32":
		return hex.EncodeToString(b), nil
	case "base64url32":
		return base64.RawURLEncoding.EncodeToString(b), nil
	}
	return "", fmt.Errorf("unknown generator %q", method)
}

// List returns a project's variables, by name then scope; secrets carry a
// digest and never a value.
func (s *Store) List(channelID string) ([]Var, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return nil, err
	}
	defer s.closeDB()
	rows, err := s.db.Query(`SELECT name, scope, kind, value, sealed, digest, build, runtime, required, why, generate,
		actor_kind, updated_by, updated_at FROM project_vars WHERE channel_id = ? ORDER BY name, scope`, channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Var
	for rows.Next() {
		var v Var
		var sealed string
		var build, runtime, required int
		if err := rows.Scan(&v.Name, &v.Scope, &v.Kind, &v.Value, &sealed, &v.Digest, &build, &runtime, &required,
			&v.Why, &v.Generate, &v.ActorKind, &v.UpdatedBy, &v.UpdatedAt); err != nil {
			return nil, err
		}
		v.Build, v.Runtime, v.Required = build != 0, runtime != 0, required != 0
		if v.Kind == KindSecret {
			v.Value = ""
			v.Filled = sealed != ""
		} else {
			v.Filled = true
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// For is the variables in force in one environment, values opened: every
// "all" value, overridden by that environment's own. Unfilled secret slots
// are left out (Missing names the required ones).
func (s *Store) For(channelID, scope string) ([]Resolved, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return nil, err
	}
	defer s.closeDB()
	rows, err := s.db.Query(`SELECT name, scope, kind, value, sealed, digest, build, runtime FROM project_vars
		WHERE channel_id = ? AND (scope = 'all' OR scope = ?)`, channelID, scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type row struct {
		r     Resolved
		scope string
	}
	pick := map[string]row{}
	for rows.Next() {
		var r Resolved
		var sc, value, sealed string
		var build, runtime int
		if err := rows.Scan(&r.Name, &sc, &r.Kind, &value, &sealed, &r.Digest, &build, &runtime); err != nil {
			return nil, err
		}
		r.Build, r.Runtime = build != 0, runtime != 0
		if r.Kind == KindSecret {
			if sealed == "" {
				continue
			}
			v, err := s.ring.Open(sealContext(channelID, r.Name, sc), sealed)
			if err != nil {
				return nil, fmt.Errorf("%s (%s): %w", r.Name, sc, err)
			}
			r.Value = v
		} else {
			r.Value = value
		}
		if cur, ok := pick[r.Name]; ok && cur.scope != ScopeAll {
			continue // an environment's own value beats "all"
		}
		pick[r.Name] = row{r: r, scope: sc}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Resolved, 0, len(pick))
	for _, p := range pick {
		out = append(out, p.r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Missing names the required secrets an environment has no value for: a
// required slot of that scope or of "all", with no value in either.
func (s *Store) Missing(channelID, scope string) ([]Var, error) {
	vars, err := s.List(channelID)
	if err != nil {
		return nil, err
	}
	filled := map[string]bool{}
	for _, v := range vars {
		if v.Filled && (v.Scope == ScopeAll || v.Scope == scope) {
			filled[v.Name] = true
		}
	}
	var out []Var
	seen := map[string]bool{}
	for _, v := range vars {
		if v.Required && (v.Scope == ScopeAll || v.Scope == scope) && !filled[v.Name] && !seen[v.Name] {
			out = append(out, v)
			seen[v.Name] = true
		}
	}
	return out, nil
}

// ManifestEntry is one variable as a deployment recorded it: no value.
type ManifestEntry struct {
	Kind    string `json:"kind"`
	Digest  string `json:"digest"`
	Build   bool   `json:"build,omitempty"`
	Runtime bool   `json:"runtime,omitempty"`
}

// Manifest is the variables in force in scope, by digest.
func (s *Store) Manifest(channelID, scope string) (map[string]ManifestEntry, error) {
	vars, err := s.For(channelID, scope)
	if err != nil {
		return nil, err
	}
	out := make(map[string]ManifestEntry, len(vars))
	for _, v := range vars {
		out[v.Name] = ManifestEntry{Kind: v.Kind, Digest: v.Digest, Build: v.Build, Runtime: v.Runtime}
	}
	return out, nil
}

// Change is one difference between what is in force now and what a deploy
// recorded.
type Change struct {
	Name string `json:"name"`
	// What: added, changed, removed.
	What string `json:"what"`
	Kind string `json:"kind"`
	// NeedsBuild is a change to a build variable: only a rebuild applies it.
	NeedsBuild bool `json:"needs_build"`
}

// Diff is what changed between a recorded manifest and the current one.
func Diff(deployed, now map[string]ManifestEntry) []Change {
	var out []Change
	for name, n := range now {
		d, ok := deployed[name]
		switch {
		case !ok:
			out = append(out, Change{Name: name, What: "added", Kind: n.Kind, NeedsBuild: n.Build})
		case d.Digest != n.Digest || d.Build != n.Build || d.Runtime != n.Runtime:
			out = append(out, Change{Name: name, What: "changed", Kind: n.Kind, NeedsBuild: n.Build || d.Build})
		}
	}
	for name, d := range deployed {
		if _, ok := now[name]; !ok {
			out = append(out, Change{Name: name, What: "removed", Kind: d.Kind, NeedsBuild: d.Build})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Proposal is an agent's change to a production variable waiting for a
// person's yes (agent policy: production needs approval).
type Proposal struct {
	ID         string `json:"id"`
	ChannelID  string `json:"channel_id"`
	Name       string `json:"name"`
	Scope      string `json:"scope"`
	Value      string `json:"value,omitempty"`
	Build      bool   `json:"build"`
	Runtime    bool   `json:"runtime"`
	Unset      bool   `json:"unset,omitempty"`
	ProposedBy string `json:"proposed_by"`
	State      string `json:"state"`
	DecidedBy  string `json:"decided_by,omitempty"`
	CreatedAt  string `json:"created_at"`
}

// Propose records an agent's change to a config variable for a person to
// approve. Secrets are never proposed with a value: an agent cannot set one.
func (s *Store) Propose(channelID string, in SetInput, unset bool, by Actor) (*Proposal, error) {
	if in.Secret {
		return nil, errors.New("an agent cannot set a secret's value")
	}
	if err := validName(in.Name); err != nil {
		return nil, err
	}
	scope, err := validScope(in.Scope)
	if err != nil {
		return nil, err
	}
	if IsPublicName(in.Name) {
		in.Build = true
	}
	if !in.Build && !in.Runtime {
		in.Runtime = true
	}
	if in.Build && providers.LooksLikeKey(in.Value) {
		return nil, fmt.Errorf("%s: %w", in.Name, ErrKeyInBundle)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return nil, err
	}
	defer s.closeDB()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	p := &Proposal{ID: "pvp_" + hex.EncodeToString(b), ChannelID: channelID, Name: in.Name, Scope: scope, Value: in.Value,
		Build: in.Build, Runtime: in.Runtime, Unset: unset, ProposedBy: by.ID, State: "pending", CreatedAt: stamp(time.Now())}
	_, err = s.db.Exec(`INSERT INTO project_var_proposals (id, channel_id, name, scope, value, build, runtime, unset, proposed_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, p.ID, channelID, p.Name, scope, p.Value, b2i(p.Build), b2i(p.Runtime), b2i(unset), by.ID, p.CreatedAt)
	return p, err
}

// Proposals lists a project's pending proposals.
func (s *Store) Proposals(channelID string) ([]Proposal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return nil, err
	}
	defer s.closeDB()
	rows, err := s.db.Query(`SELECT id, channel_id, name, scope, value, build, runtime, unset, proposed_by, state, decided_by, created_at
		FROM project_var_proposals WHERE channel_id = ? AND state = 'pending' ORDER BY created_at`, channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Proposal
	for rows.Next() {
		var p Proposal
		var build, runtime, unset int
		if err := rows.Scan(&p.ID, &p.ChannelID, &p.Name, &p.Scope, &p.Value, &build, &runtime, &unset, &p.ProposedBy,
			&p.State, &p.DecidedBy, &p.CreatedAt); err != nil {
			return nil, err
		}
		p.Build, p.Runtime, p.Unset = build != 0, runtime != 0, unset != 0
		out = append(out, p)
	}
	return out, rows.Err()
}

// Decide approves (applying it, as the person who approved) or rejects a
// proposal.
func (s *Store) Decide(id string, approve bool, by Actor) (*Proposal, error) {
	if by.Kind != ActorHuman {
		return nil, errors.New("only a person decides a proposal")
	}
	p, err := s.proposal(id)
	if err != nil {
		return nil, err
	}
	if p.State != "pending" {
		return nil, fmt.Errorf("%s was already %s", id, p.State)
	}
	state := "rejected"
	if approve {
		state = "approved"
		if p.Unset {
			err = s.Unset(p.ChannelID, p.Name, p.Scope)
		} else {
			err = s.Set(p.ChannelID, SetInput{Name: p.Name, Scope: p.Scope, Value: p.Value, Build: p.Build, Runtime: p.Runtime}, by)
		}
		if err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return nil, err
	}
	defer s.closeDB()
	if _, err := s.db.Exec(`UPDATE project_var_proposals SET state = ?, decided_by = ?, decided_at = ? WHERE id = ?`,
		state, by.ID, stamp(time.Now()), id); err != nil {
		return nil, err
	}
	p.State, p.DecidedBy = state, by.ID
	return p, nil
}

func (s *Store) proposal(id string) (*Proposal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.open(); err != nil {
		return nil, err
	}
	defer s.closeDB()
	var p Proposal
	var build, runtime, unset int
	err := s.db.QueryRow(`SELECT id, channel_id, name, scope, value, build, runtime, unset, proposed_by, state, created_at
		FROM project_var_proposals WHERE id = ?`, id).Scan(&p.ID, &p.ChannelID, &p.Name, &p.Scope, &p.Value, &build, &runtime,
		&unset, &p.ProposedBy, &p.State, &p.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("no proposal %s", id)
	}
	if err != nil {
		return nil, err
	}
	p.Build, p.Runtime, p.Unset = build != 0, runtime != 0, unset != 0
	return &p, nil
}

// importLegacy copies project-env.json once. Caller holds s.mu, db open.
func (s *Store) importLegacy() error {
	var done string
	_ = s.db.QueryRow(`SELECT value FROM project_vars_meta WHERE key = 'legacy_imported'`).Scan(&done)
	if done != "" {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_ = tx.QueryRow(`SELECT value FROM project_vars_meta WHERE key = 'legacy_imported'`).Scan(&done)
	if done != "" {
		return nil
	}
	path := filepath.Join(filepath.Dir(s.coordPath), LegacyFile)
	raw, err := os.ReadFile(path)
	n := 0
	if err == nil {
		var doc map[string][]struct {
			Name      string `json:"name"`
			Value     string `json:"value"`
			Scope     string `json:"scope"`
			Build     bool   `json:"build"`
			Runtime   bool   `json:"runtime"`
			Secret    bool   `json:"secret"`
			UpdatedAt string `json:"updated_at"`
			UpdatedBy string `json:"updated_by"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return err
		}
		for channel, list := range doc {
			for _, v := range list {
				scope, err := validScope(v.Scope)
				if err != nil || !nameRe.MatchString(v.Name) {
					continue
				}
				kind, value, sealed := KindConfig, v.Value, ""
				// A legacy "secret" that is compiled into the bundle was never
				// secret; it stays a (public) config value rather than break
				// the build.
				if v.Secret && !v.Build {
					kind, value = KindSecret, ""
					if sealed, err = s.ring.Seal(sealContext(channel, v.Name, scope), v.Value); err != nil {
						return err
					}
				}
				at := v.UpdatedAt
				if at == "" {
					at = stamp(time.Now())
				}
				runtime := v.Runtime || !v.Build
				if _, err := tx.Exec(`INSERT INTO project_vars (channel_id, name, scope, kind, value, sealed, digest, build, runtime,
					actor_kind, updated_by, updated_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'human', ?, ?, ?)
					ON CONFLICT(channel_id, name, scope) DO NOTHING`,
					channel, v.Name, scope, kind, value, sealed, Digest(v.Value), b2i(v.Build), b2i(runtime), v.UpdatedBy, at, at); err != nil {
					return err
				}
				n++
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO project_vars_meta (key, value) VALUES ('legacy_imported', ?)`,
		fmt.Sprintf(`{"at":%q,"imported":%d}`, stamp(time.Now()), n)); err != nil {
		return err
	}
	return tx.Commit()
}
