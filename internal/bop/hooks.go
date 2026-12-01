package bop

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Inbound webhooks — the other way data gets in. A workspace admin creates a
// hook for one object; anything that can POST JSON (a web form, Shopee, SePay,
// GitHub, n8n/Zapier) then creates or updates records through it. The secret is
// shown once and stored hashed. A hook writes as actor `hook:<slug>`, so every
// change it makes is on the record's timeline and in the rules' events, and a
// transition whose guard names `actors: [user]` stays out of its reach.

func init() {
	register("hooks", []string{
		`CREATE TABLE hooks (
			id          TEXT PRIMARY KEY,
			workspace   TEXT NOT NULL,
			slug        TEXT NOT NULL,
			name        TEXT NOT NULL DEFAULT '',
			object_id   TEXT NOT NULL REFERENCES objects(id) ON DELETE CASCADE,
			upsert_by   TEXT NOT NULL DEFAULT '',
			secret_hash TEXT NOT NULL,
			enabled     INTEGER NOT NULL DEFAULT 1,
			created_by  TEXT NOT NULL,
			created_at  TEXT NOT NULL,
			last_at     TEXT NOT NULL DEFAULT '',
			last_error  TEXT NOT NULL DEFAULT '',
			calls       INTEGER NOT NULL DEFAULT 0,
			UNIQUE(workspace, slug)
		) STRICT`,
	})
}

// Hook is an inbound webhook. Secret is only filled when it is created.
type Hook struct {
	ID        string `json:"id"`
	Slug      string `json:"slug"`
	Name      string `json:"name,omitempty"`
	Object    string `json:"object"`
	UpsertBy  string `json:"upsert_by,omitempty"`
	Enabled   bool   `json:"enabled"`
	CreatedBy string `json:"created_by"`
	CreatedAt string `json:"created_at"`
	LastAt    string `json:"last_at,omitempty"`
	LastError string `json:"last_error,omitempty"`
	Calls     int    `json:"calls"`
	Secret    string `json:"secret,omitempty"`
}

// HookSpec defines a hook. Redefining an existing slug keeps its secret
// unless Rotate is set.
type HookSpec struct {
	Slug     string `json:"slug"`
	Name     string `json:"name,omitempty"`
	Object   string `json:"object"`
	UpsertBy string `json:"upsert_by,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
	Rotate   bool   `json:"rotate,omitempty"`
}

func hashSecret(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func newSecret() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return "bhk_" + hex.EncodeToString(b)
}

// DefineHook creates or updates a hook (schema-level: owners and admins).
func (s *Store) DefineHook(a Actor, spec HookSpec) (*Hook, error) {
	if err := a.requireSchema(); err != nil {
		return nil, err
	}
	if err := checkSlug("hook", spec.Slug); err != nil {
		return nil, err
	}
	obj, err := s.Object(a, spec.Object)
	if err != nil {
		return nil, err
	}
	if spec.UpsertBy != "" && obj.Attr(spec.UpsertBy) == nil {
		return nil, invalid("upsert_by: %s has no attribute %q", obj.Slug, spec.UpsertBy)
	}
	var secret string
	err = s.tx(func(t *sql.Tx) error {
		var id string
		err := t.QueryRow(`SELECT id FROM hooks WHERE workspace=? AND slug=?`, a.Workspace, spec.Slug).Scan(&id)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			secret = newSecret()
			_, err = t.Exec(`INSERT INTO hooks (id, workspace, slug, name, object_id, upsert_by, secret_hash, enabled, created_by, created_at)
				VALUES (?,?,?,?,?,?,?,?,?,?)`, newID("hk"), a.Workspace, spec.Slug, spec.Name, obj.ID, spec.UpsertBy,
				hashSecret(secret), boolInt(!spec.Disabled), a.String(), time.Now().UTC().Format(time.RFC3339))
			return err
		case err != nil:
			return err
		}
		if _, err := t.Exec(`UPDATE hooks SET name=?, object_id=?, upsert_by=?, enabled=? WHERE id=?`,
			spec.Name, obj.ID, spec.UpsertBy, boolInt(!spec.Disabled), id); err != nil {
			return err
		}
		if spec.Rotate {
			secret = newSecret()
			_, err = t.Exec(`UPDATE hooks SET secret_hash=? WHERE id=?`, hashSecret(secret), id)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	h, err := s.hookBy(`h.workspace=? AND h.slug=?`, a.Workspace, spec.Slug)
	if err != nil {
		return nil, err
	}
	h.Secret = secret
	return h, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

const hookCols = `h.id, h.slug, h.name, o.slug, h.upsert_by, h.enabled, h.created_by, h.created_at, h.last_at, h.last_error, h.calls`

func scanHook(sc interface{ Scan(...any) error }) (*Hook, error) {
	var h Hook
	var en int
	if err := sc.Scan(&h.ID, &h.Slug, &h.Name, &h.Object, &h.UpsertBy, &en, &h.CreatedBy, &h.CreatedAt, &h.LastAt, &h.LastError, &h.Calls); err != nil {
		return nil, err
	}
	h.Enabled = en == 1
	return &h, nil
}

func (s *Store) hookBy(where string, args ...any) (*Hook, error) {
	h, err := scanHook(s.conn.QueryRow(`SELECT `+hookCols+` FROM hooks h JOIN objects o ON o.id=h.object_id WHERE `+where, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: hook", ErrNotFound)
	}
	return h, err
}

// Hooks lists the workspace's hooks (admins only: a hook is a door in).
func (s *Store) Hooks(a Actor) ([]Hook, error) {
	if err := a.requireSchema(); err != nil {
		return nil, err
	}
	rows, err := s.conn.Query(`SELECT `+hookCols+` FROM hooks h JOIN objects o ON o.id=h.object_id
		WHERE h.workspace=? ORDER BY h.slug`, a.Workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Hook{}
	for rows.Next() {
		h, err := scanHook(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *h)
	}
	return out, rows.Err()
}

// DeleteHook removes a hook; its URL stops working at once.
func (s *Store) DeleteHook(a Actor, slug string) error {
	if err := a.requireSchema(); err != nil {
		return err
	}
	r, err := s.conn.Exec(`DELETE FROM hooks WHERE workspace=? AND slug=?`, a.Workspace, slug)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: hook %s", ErrNotFound, slug)
	}
	return nil
}

// HookResult is what the caller of a webhook gets back.
type HookResult struct {
	Record  string `json:"record"`
	Created bool   `json:"created"`
	Title   string `json:"title,omitempty"`
}

// ReceiveHook handles one call to /bop/hooks/<id>. payload is either the
// values themselves or {"values": {...}}; text values are converted by type.
// A wrong id or secret both say ErrNotFound, so the URL leaks nothing.
func (s *Store) ReceiveHook(id, secret string, payload map[string]any) (*HookResult, error) {
	var ws, slug, object, upsert, hash string
	var enabled int
	err := s.conn.QueryRow(`SELECT h.workspace, h.slug, o.slug, h.upsert_by, h.secret_hash, h.enabled
		FROM hooks h JOIN objects o ON o.id=h.object_id WHERE h.id=?`, id).Scan(&ws, &slug, &object, &upsert, &hash, &enabled)
	if err != nil || subtle.ConstantTimeCompare([]byte(hash), []byte(hashSecret(strings.TrimSpace(secret)))) != 1 {
		return nil, fmt.Errorf("%w: hook", ErrNotFound)
	}
	if enabled != 1 {
		return nil, fmt.Errorf("%w: hook %s is disabled", ErrForbidden, slug)
	}
	values := payload
	if v, ok := payload["values"].(map[string]any); ok {
		values = v
	}
	a := Actor{Workspace: ws, Kind: "hook", ID: slug, Role: "member"}
	rec, created, err := s.UpsertRecord(a, object, upsert, values)
	now := time.Now().UTC().Format(time.RFC3339)
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	_, _ = s.conn.Exec(`UPDATE hooks SET calls=calls+1, last_at=?, last_error=? WHERE id=?`, now, msg, id)
	if err != nil {
		return nil, err
	}
	return &HookResult{Record: rec.ID, Created: created, Title: rec.Title}, nil
}
