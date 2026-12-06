package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// A Keyring seals single values under the vault's master key, for stores
// that keep their own rows — the credentials table, the project variables —
// and only need the secret part of each row encrypted.
//
// A sealed value is "v1:" + base64(nonce ‖ ciphertext). The context (a row
// id) is bound in as additional data, so a sealed value copied onto another
// row does not open there.
type Keyring struct {
	aead cipher.AEAD
}

// SealedPrefix starts every sealed value.
const SealedPrefix = "v1:"

// KeyringBeside opens the keyring that shares the vault's master key, beside
// a coordination database.
func KeyringBeside(coordDB string) (*Keyring, error) {
	key, err := masterKey(filepath.Join(filepath.Dir(coordDB), KeyFile))
	if err != nil {
		return nil, err
	}
	return NewKeyring(key)
}

// NewKeyring is a keyring over a 32-byte key.
func NewKeyring(key []byte) (*Keyring, error) {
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
	return &Keyring{aead: aead}, nil
}

// Seal encrypts plain for context. An empty value seals to "".
func (k *Keyring) Seal(context, plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := k.aead.Seal(nonce, nonce, []byte(plain), []byte(context))
	return SealedPrefix + base64.StdEncoding.EncodeToString(out), nil
}

// Open decrypts a value Seal made for the same context.
func (k *Keyring) Open(context, sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	if !IsSealed(sealed) {
		return "", errors.New("vault: value is not sealed")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, SealedPrefix))
	if err != nil || len(raw) < k.aead.NonceSize() {
		return "", errors.New("vault: corrupt sealed value")
	}
	n := k.aead.NonceSize()
	plain, err := k.aead.Open(nil, raw[:n], raw[n:], []byte(context))
	if err != nil {
		return "", errors.New("vault: sealed value does not open with this key")
	}
	return string(plain), nil
}

// IsSealed says whether s is a sealed value rather than a plain one.
func IsSealed(s string) bool { return strings.HasPrefix(s, SealedPrefix) }

// The master key's sources, in order: $BOMCLAW_VAULT_KEY, the macOS
// Keychain (when an item is there), the key file beside the database.
//
// The Keychain is opt-in: `bomclaw vault keychain` copies the key file's key
// into it, and only then does it take over. A launchd service reading a
// login-keychain item the same user created works without a prompt; if it
// ever does not, the key file is still there as long as it was not removed.

// KeychainService and KeychainAccount name the Keychain item.
const (
	KeychainService = "bomclaw-vault-key"
	KeychainAccount = "bomclaw"
)

var keyCache sync.Map // key file path → []byte

func masterKey(keyPath string) ([]byte, error) {
	if v := os.Getenv("BOMCLAW_VAULT_KEY"); v != "" {
		k, err := base64.StdEncoding.DecodeString(v)
		if err != nil || len(k) != 32 {
			return nil, errors.New("vault: BOMCLAW_VAULT_KEY must be 32 bytes, base64")
		}
		return k, nil
	}
	if k, ok := keyCache.Load(keyPath); ok {
		return k.([]byte), nil
	}
	if k, ok := keychainKey(); ok {
		keyCache.Store(keyPath, k)
		return k, nil
	}
	if raw, err := os.ReadFile(keyPath); err == nil {
		k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
		if err != nil || len(k) != 32 {
			return nil, fmt.Errorf("vault: %s is not a 32-byte base64 key", keyPath)
		}
		keyCache.Store(keyPath, k)
		return k, nil
	}
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		return nil, err
	}
	// O_EXCL: two processes creating the key at once must not end up with
	// two keys; the loser reads the winner's.
	f, err := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return masterKey(keyPath)
	}
	if err != nil {
		return nil, err
	}
	if _, err := f.WriteString(base64.StdEncoding.EncodeToString(k)); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	keyCache.Store(keyPath, k)
	return k, nil
}

// keychainLookup is swapped in tests.
var keychainLookup = func() (string, error) {
	if runtime.GOOS != "darwin" {
		return "", errors.New("no keychain")
	}
	out, err := exec.Command("/usr/bin/security", "find-generic-password",
		"-a", KeychainAccount, "-s", KeychainService, "-w").Output()
	return strings.TrimSpace(string(out)), err
}

func keychainKey() ([]byte, bool) {
	v, err := keychainLookup()
	if err != nil || v == "" {
		return nil, false
	}
	k, err := base64.StdEncoding.DecodeString(v)
	if err != nil || len(k) != 32 {
		return nil, false
	}
	return k, true
}

// KeySource says where the master key for a database comes from now:
// "env", "keychain", "file" or "new" (none yet; the first use creates a file).
func KeySource(coordDB string) string {
	if os.Getenv("BOMCLAW_VAULT_KEY") != "" {
		return "env"
	}
	if _, ok := keychainKey(); ok {
		return "keychain"
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(coordDB), KeyFile)); err == nil {
		return "file"
	}
	return "new"
}

// MoveKeyToKeychain copies the key file's key into the macOS Keychain and
// reads it back. With removeFile, the key file is deleted afterwards — only
// once the read-back matched, so a failed write never loses the key.
func MoveKeyToKeychain(coordDB string, removeFile bool) error {
	if runtime.GOOS != "darwin" {
		return errors.New("vault: the Keychain is macOS only — set BOMCLAW_VAULT_KEY (e.g. a systemd credential) elsewhere")
	}
	keyPath := filepath.Join(filepath.Dir(coordDB), KeyFile)
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		return fmt.Errorf("vault: no key file to move: %w", err)
	}
	b64 := strings.TrimSpace(string(raw))
	if k, err := base64.StdEncoding.DecodeString(b64); err != nil || len(k) != 32 {
		return fmt.Errorf("vault: %s is not a 32-byte base64 key", keyPath)
	}
	if out, err := exec.Command("/usr/bin/security", "add-generic-password", "-U",
		"-a", KeychainAccount, "-s", KeychainService, "-w", b64).CombinedOutput(); err != nil {
		return fmt.Errorf("vault: keychain write: %v %s", err, strings.TrimSpace(string(out)))
	}
	got, err := keychainLookup()
	if err != nil || got != b64 {
		return errors.New("vault: the Keychain did not give the key back — key file kept")
	}
	if removeFile {
		return os.Remove(keyPath)
	}
	return nil
}
