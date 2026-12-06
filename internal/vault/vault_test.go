package vault

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestVaultSealsAndOpens(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BOMCLAW_VAULT_KEY", "")
	v, err := Beside(filepath.Join(dir, "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Put("conn_1", map[string]string{"STRIPE_SECRET_KEY": "sk_live_SECRET"}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, File))
	if strings.Contains(string(raw), "sk_live_SECRET") {
		t.Fatal("the vault file holds the secret in the clear")
	}
	if st, _ := os.Stat(filepath.Join(dir, File)); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("vault mode %v", st.Mode())
	}
	got, err := v.Get("conn_1")
	if err != nil || got["STRIPE_SECRET_KEY"] != "sk_live_SECRET" {
		t.Fatalf("get %v %v", got, err)
	}
	if err := v.Merge("conn_1", map[string]string{"ACCESS": "a"}); err != nil {
		t.Fatal(err)
	}
	got, _ = v.Get("conn_1")
	if got["ACCESS"] != "a" || got["STRIPE_SECRET_KEY"] == "" {
		t.Fatalf("merge %v", got)
	}
	// Another key cannot open it; a swapped id cannot either.
	other, _ := Open(filepath.Join(dir, File), make([]byte, 32))
	if _, err := other.Get("conn_1"); err == nil {
		t.Fatal("a wrong key opened the entry")
	}
	if err := v.Delete("conn_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Get("conn_1"); err != ErrNotFound {
		t.Fatalf("after delete: %v", err)
	}
}

func TestKeyringSealsPerContext(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BOMCLAW_VAULT_KEY", "")
	keychainLookup = func() (string, error) { return "", os.ErrNotExist }
	k, err := KeyringBeside(filepath.Join(dir, "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := k.Seal("cred_1", "sk-ant-api03-SECRET")
	if err != nil || !IsSealed(s) || strings.Contains(s, "SECRET") {
		t.Fatalf("sealed %q %v", s, err)
	}
	if got, err := k.Open("cred_1", s); err != nil || got != "sk-ant-api03-SECRET" {
		t.Fatalf("open %q %v", got, err)
	}
	if _, err := k.Open("cred_2", s); err == nil {
		t.Fatal("a sealed value opened under another row's context")
	}
	// The vault and the keyring share one master key file.
	k2, _ := KeyringBeside(filepath.Join(dir, "coord.db"))
	if got, _ := k2.Open("cred_1", s); got != "sk-ant-api03-SECRET" {
		t.Fatal("a second keyring beside the same database could not open it")
	}
	if KeySource(filepath.Join(dir, "coord.db")) != "file" {
		t.Fatal("key source should be the file")
	}
}
