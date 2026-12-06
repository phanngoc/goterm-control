package credentials

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The first open imports tokens.yaml once: tokens and keys come over sealed,
// logins are dropped and named, the file is left for a rolled-back binary.
func TestLegacyTokensYAMLIsImportedOnce(t *testing.T) {
	dir := t.TempDir()
	legacy := `claude:
  rotate_every: 3
  adopted: [lit]
  tokens:
    - name: hue
      kind: setup_token
      value: sk-ant-oat01-HUEHUEHUEHUE1234
      rotate: true
      added: 2026-01-10T00:00:00Z
    - name: default
      kind: login
      config_dir: ~/.claude
      rotate: true
deepseek:
  tokens:
    - name: main
      kind: api_key
      value: sk-DEEPSEEKDEEPSEEK99
      rotate: true
`
	if err := os.WriteFile(filepath.Join(dir, TokenFile), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	s := OpenTokenStore(filepath.Join(dir, "coord.db"))
	all, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if pt := all[ProviderClaude]; pt == nil || len(pt.Tokens) != 1 || pt.Tokens[0].Name != "hue" ||
		pt.Tokens[0].Value != "sk-ant-oat01-HUEHUEHUEHUE1234" || pt.RotateEvery != 3 || len(pt.Adopted) != 1 {
		t.Fatalf("claude = %+v", all[ProviderClaude])
	}
	hue := all[ProviderClaude].Tokens[0]
	if want := time.Date(2027, 1, 10, 0, 0, 0, 0, time.UTC); !hue.ExpiresAt.Equal(want) || hue.Source != "tokens.yaml" {
		t.Fatalf("hue expiry %v source %q", hue.ExpiresAt, hue.Source)
	}
	if pt := all["deepseek"]; pt == nil || pt.Tokens[0].Value != "sk-DEEPSEEKDEEPSEEK99" {
		t.Fatalf("deepseek = %+v", all["deepseek"])
	}
	var report struct {
		Imported []string `json:"imported"`
		Dropped  []string `json:"dropped_logins"`
	}
	_ = json.Unmarshal([]byte(s.Meta("legacy_imported")), &report)
	if len(report.Imported) != 2 || len(report.Dropped) != 1 || report.Dropped[0] != "claude/default" {
		t.Fatalf("report %+v", report)
	}
	if _, err := os.Stat(filepath.Join(dir, TokenFile)); err != nil {
		t.Fatal("tokens.yaml must stay until purged:", err)
	}
	// A second store on the same database does not import again.
	_ = s.Delete(ProviderClaude, "hue")
	s2 := OpenTokenStore(filepath.Join(dir, "coord.db"))
	all, _ = s2.Load()
	if len(all[ProviderClaude].Tokens) != 0 {
		t.Fatal("tokens.yaml was imported twice")
	}
	if ok, err := s2.PurgeLegacy(); !ok || err != nil {
		t.Fatalf("purge %v %v", ok, err)
	}
	if _, err := os.Stat(filepath.Join(dir, TokenFile)); !os.IsNotExist(err) {
		t.Fatal("tokens.yaml survived the purge")
	}
}

// A failover account never takes a turn while a primary can; it answers when
// every primary is cooling, and the rotation takes back over afterwards.
func TestFailoverAccountOnlyWhenPrimariesCool(t *testing.T) {
	s := OpenTokenStore(filepath.Join(t.TempDir(), "coord.db"))
	for _, in := range []TokenInput{
		{Provider: ProviderClaude, Name: "a", Kind: KindSetupToken, Value: "sk-ant-oat01-aaaaaaaaaaaa", Rotate: true},
		{Provider: ProviderClaude, Name: "b", Kind: KindSetupToken, Value: "sk-ant-oat01-bbbbbbbbbbbb", Rotate: true},
		{Provider: ProviderClaude, Name: "console", Kind: KindAPIKey, Value: "sk-ant-api03-cccccccccccc", Rotate: true, Role: RoleFailover},
	} {
		if err := s.Save(in); err != nil {
			t.Fatal(err)
		}
	}
	p, _ := NewPool(ProviderClaude, nil, time.Hour)
	p.SetRotateEvery(1)
	p.AttachStore(s)
	for i := 0; i < 6; i++ {
		a, err := p.Pick(GroupPin)
		if err != nil || a.Name == "console" {
			t.Fatalf("turn %d went to %q (%v) while primaries were free", i, a.Name, err)
		}
	}
	rl := errors.New("429 rate_limit_error")
	p.MarkFailure("a", rl)
	if next, ok := p.Failover(Account{Name: "b", Provider: ProviderClaude, OAuthToken: "sk-ant-oat01-bbbbbbbbbbbb"}, rl); !ok || next.Name != "console" {
		t.Fatalf("with a and b cooling, failover went to %q %v", next.Name, ok)
	}
	if a, _ := p.Pick(GroupPin); a.Name != "console" {
		t.Fatalf("both primaries cooling: %q", a.Name)
	}
	if a, _ := p.Pick(""); a.Name != "console" {
		t.Fatalf("unpinned, both primaries cooling: %q", a.Name)
	}
	for _, st := range p.Status() {
		if st.Name == "console" && st.Role != RoleFailover {
			t.Fatalf("status %+v", st)
		}
	}
	p.MarkSuccess("a")
	if a, _ := p.Pick(GroupPin); a.Name != "a" {
		t.Fatalf("a recovered, but the turn went to %q", a.Name)
	}
}

// A token that fails to authenticate says so in the store.
func TestAuthFailureIsRecordedOnTheStoredToken(t *testing.T) {
	s := OpenTokenStore(filepath.Join(t.TempDir(), "coord.db"))
	_ = s.Save(TokenInput{Provider: ProviderClaude, Name: "a", Kind: KindSetupToken, Value: "sk-ant-oat01-aaaaaaaaaaaa", Rotate: true})
	p, _ := NewPool(ProviderClaude, nil, time.Hour)
	p.AttachStore(s)
	p.MarkFailure("a", errors.New("401 authentication_error: OAuth token has been revoked"))
	tok, ok, err := s.Find(ProviderClaude, "a")
	if err != nil || !ok || tok.Status != "auth_failed" || !strings.Contains(tok.StatusDetail, "revoked") {
		t.Fatalf("status %+v %v %v", tok, ok, err)
	}
}
