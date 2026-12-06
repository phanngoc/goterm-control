package credentials

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// .env's Console key becomes the claude failover, a vendor key its "env"
// key; once only — deleted on the Accounts page, it stays deleted.
func TestImportEnvOnce(t *testing.T) {
	s := OpenTokenStore(filepath.Join(t.TempDir(), "coord.db"))
	env := map[string]string{"ANTHROPIC_API_KEY": "sk-ant-api03-consoleconsole", "GEMINI_API_KEY": "AIzaGEMINIGEMINIGEMINI"}
	got, err := ImportEnv(s, func(k string) string { return env[k] })
	if err != nil || strings.Join(got, ",") != "claude/env,gemini/env" {
		t.Fatalf("imported %v %v", got, err)
	}
	c, ok, _ := s.Find(ProviderClaude, "env")
	if !ok || c.Role != RoleFailover || c.Kind != KindAPIKey || c.Source != ".env" {
		t.Fatalf("console %+v", c)
	}
	if again, _ := ImportEnv(s, func(k string) string { return env[k] }); len(again) != 0 {
		t.Fatalf("imported twice: %v", again)
	}
	_ = s.Delete(ProviderClaude, "env")
	if again, _ := ImportEnv(s, func(k string) string { return env[k] }); len(again) != 0 {
		t.Fatalf("a deleted key came back: %v", again)
	}
	// A setup-token in ANTHROPIC_API_KEY is stored as a setup-token.
	s2 := OpenTokenStore(filepath.Join(t.TempDir(), "coord.db"))
	_, _ = ImportEnv(s2, func(k string) string {
		if k == "ANTHROPIC_API_KEY" {
			return "sk-ant-oat01-subscriptiontoken"
		}
		return ""
	})
	if tok, ok, _ := s2.Find(ProviderClaude, "env"); !ok || tok.Kind != KindSetupToken || tok.Role != RoleFailover {
		t.Fatalf("oat token imported as %+v", tok)
	}
}

// The audit names a key in .env that hides — or would hide — the stored one,
// tokens.yaml left on disk, and values seen in two places; it prints no value.
func TestAuditFindsShadowsAndLeftovers(t *testing.T) {
	t.Setenv("BOMCLAW_VAULT_KEY", "")
	keychainHas = func(string) bool { return false }
	dir := t.TempDir()
	coordPath := filepath.Join(dir, "coord.db")
	_ = os.WriteFile(filepath.Join(dir, TokenFile), []byte("claude:\n  tokens: []\n"), 0o600)
	s := OpenTokenStore(coordPath)
	_ = s.Save(TokenInput{Provider: "deepseek", Name: "main", Kind: KindAPIKey, Value: "sk-STOREDSTOREDSTORED"})
	envFile := filepath.Join(dir, ".env")
	_ = os.WriteFile(envFile, []byte("DEEPSEEK_API_KEY=sk-OTHEROTHEROTHER\nMOONSHOT_API_KEY=sk-kimi-only-in-env\nPATH=/bin\n"), 0o600)
	rep, err := Audit(coordPath, []string{envFile})
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]bool{}
	var text strings.Builder
	for _, f := range rep.Findings {
		codes[f.Code] = true
		text.WriteString(f.Text + "\n")
	}
	for _, want := range []string{"env_shadow", "env_not_imported", "legacy_plaintext"} {
		if !codes[want] {
			t.Errorf("no %s finding in:\n%s", want, text.String())
		}
	}
	for _, e := range rep.Entries {
		if strings.Contains(e.Hint+e.Note+e.Name, "STOREDSTORED") || strings.Contains(e.Hint, "OTHEROTHER") {
			t.Fatalf("the audit printed a value: %+v", e)
		}
	}
}
