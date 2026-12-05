// Package vault keeps connection secrets encrypted, beside the coordination
// database, readable only by the gateway process.
//
// Write-only from the outside: there is Put and Delete, and a Get the
// connector gateway uses to put a key on an outgoing request — but no RPC,
// tool or page that returns a value. Once saved, a key cannot be read back
// by a workspace member, an admin or an agent; the dashboard shows only what
// a check of the account said ("acct_…42 · live").
//
// One file (connector-vault.json, 0600), each value sealed with AES-256-GCM
// under a master key from $BOMCLAW_VAULT_KEY (base64, 32 bytes) or, when
// unset, a key file beside the vault created on first use. The key file sits
// next to the ciphertext, so on one machine it protects against a copied
// database or a backup that took coord.db without it, not against root.
package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// File and KeyFile are the vault's names beside the coordination database.
const (
	File    = "connector-vault.json"
	KeyFile = "connector-vault.key"
)

// Vault is safe for concurrent use within one process; across processes the
// file is rewritten atomically.
type Vault struct {
	path string
	aead cipher.AEAD
	mu   sync.Mutex
}

type sealed struct {
	Nonce string `json:"n"`
	Data  string `json:"d"`
}

// Beside opens the vault next to a coordination database.
func Beside(coordDB string) (*Vault, error) {
	dir := filepath.Dir(coordDB)
	key, err := masterKey(filepath.Join(dir, KeyFile))
	if err != nil {
		return nil, err
	}
	return Open(filepath.Join(dir, File), key)
}

// Open opens the vault at path with a 32-byte key.
func Open(path string, key []byte) (*Vault, error) {
	if len(key) != 32 {
		return nil, errors.New("vault: key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Vault{path: path, aead: aead}, nil
}

func masterKey(keyPath string) ([]byte, error) {
	if v := os.Getenv("BOMCLAW_VAULT_KEY"); v != "" {
		k, err := base64.StdEncoding.DecodeString(v)
		if err != nil || len(k) != 32 {
			return nil, errors.New("vault: BOMCLAW_VAULT_KEY must be 32 bytes, base64")
		}
		return k, nil
	}
	if raw, err := os.ReadFile(keyPath); err == nil {
		k, err := base64.StdEncoding.DecodeString(string(raw))
		if err != nil || len(k) != 32 {
			return nil, fmt.Errorf("vault: %s is not a 32-byte base64 key", keyPath)
		}
		return k, nil
	}
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	if err := os.WriteFile(keyPath, []byte(base64.StdEncoding.EncodeToString(k)), 0o600); err != nil {
		return nil, err
	}
	return k, nil
}

func (v *Vault) load() (map[string]sealed, error) {
	raw, err := os.ReadFile(v.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]sealed{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]sealed{}
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("vault: %w", err)
	}
	return m, nil
}

func (v *Vault) save(m map[string]sealed) error {
	b, _ := json.Marshal(m)
	tmp := v.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, v.path)
}

// Put stores a connection's values (field name → value), replacing any.
func (v *Vault) Put(id string, values map[string]string) error {
	plain, _ := json.Marshal(values)
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	data := v.aead.Seal(nil, nonce, plain, []byte(id))
	v.mu.Lock()
	defer v.mu.Unlock()
	m, err := v.load()
	if err != nil {
		return err
	}
	m[id] = sealed{Nonce: base64.StdEncoding.EncodeToString(nonce), Data: base64.StdEncoding.EncodeToString(data)}
	return v.save(m)
}

// Merge updates some of a connection's values (an OAuth refresh rotating its
// token) and keeps the rest.
func (v *Vault) Merge(id string, values map[string]string) error {
	cur, err := v.Get(id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if cur == nil {
		cur = map[string]string{}
	}
	for k, val := range values {
		cur[k] = val
	}
	return v.Put(id, cur)
}

// ErrNotFound is a connection with nothing in the vault.
var ErrNotFound = errors.New("vault: no secret for that connection")

// Get opens a connection's values. Only the connector gateway calls this.
func (v *Vault) Get(id string) (map[string]string, error) {
	v.mu.Lock()
	m, err := v.load()
	v.mu.Unlock()
	if err != nil {
		return nil, err
	}
	s, ok := m[id]
	if !ok {
		return nil, ErrNotFound
	}
	nonce, err1 := base64.StdEncoding.DecodeString(s.Nonce)
	data, err2 := base64.StdEncoding.DecodeString(s.Data)
	if err1 != nil || err2 != nil {
		return nil, errors.New("vault: corrupt entry")
	}
	plain, err := v.aead.Open(nil, nonce, data, []byte(id))
	if err != nil {
		return nil, errors.New("vault: entry does not open with this key")
	}
	out := map[string]string{}
	if err := json.Unmarshal(plain, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Delete removes a connection's values at once.
func (v *Vault) Delete(id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	m, err := v.load()
	if err != nil {
		return err
	}
	delete(m, id)
	return v.save(m)
}
