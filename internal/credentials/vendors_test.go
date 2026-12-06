package credentials

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestVendorKeysAreStoredAndHandedOver(t *testing.T) {
	store := OpenTokenStore(filepath.Join(t.TempDir(), "coord.db"))
	if err := store.Save(TokenInput{Provider: "deepseek", Name: "chinh", Kind: KindAPIKey, Value: "sk-ds-1"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(TokenInput{Provider: "moonshot", Name: "kimi", Kind: KindAPIKey, Value: "sk-kimi", Agents: []string{"bomclaw3"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(TokenInput{Provider: "zhipu", Name: "x", Kind: KindSetupToken, Value: "v"}); err == nil {
		t.Fatal("a vendor must take only an API key")
	}
	if err := store.Save(TokenInput{Provider: "nosuch", Name: "x", Kind: KindAPIKey, Value: "v"}); err == nil {
		t.Fatal("an unknown provider must be refused")
	}
	env := strings.Join(VendorEnv(store, "bomclaw", nil), " ")
	if env != "DEEPSEEK_API_KEY=sk-ds-1" {
		t.Fatalf("agent bomclaw gets %q", env)
	}
	env = strings.Join(VendorEnv(store, "bomclaw3", nil), " ")
	if !strings.Contains(env, "MOONSHOT_API_KEY=sk-kimi") || !strings.Contains(env, "DEEPSEEK_API_KEY=sk-ds-1") {
		t.Fatalf("agent bomclaw3 gets %q", env)
	}
	// The stored key wins over the same variable in .env: it is appended
	// after it, and the last of a duplicated name is what a child sees.
	if got := VendorEnv(store, "bomclaw", []string{"DEEPSEEK_API_KEY=from-env"}); len(got) != 1 || got[0] != "DEEPSEEK_API_KEY=sk-ds-1" {
		t.Fatalf("stored key did not win over .env: %v", got)
	}
	// A key kept for the connector gateway only is not handed to agents.
	if err := store.Save(TokenInput{Provider: "xai", Name: "app", Kind: KindAPIKey, Value: "xai-abcdefghijklmnop",
		Purposes: []string{PurposeConnector}}); err != nil {
		t.Fatal(err)
	}
	if env := strings.Join(VendorEnv(store, "bomclaw", nil), " "); strings.Contains(env, "XAI_API_KEY") {
		t.Fatalf("a connector-only key reached an agent: %q", env)
	}
}

func TestVerifyKeyAsksTheProvider(t *testing.T) {
	var auth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization")+r.Header.Get("X-Api-Key"), r.URL.Path
		if strings.Contains(auth, "bad") {
			w.WriteHeader(401)
			w.Write([]byte(`{"error":{"message":"Invalid API key"}}`))
			return
		}
		w.Write([]byte(`{"data":[{"id":"deepseek-chat"},{"id":"deepseek-reasoner"}]}`))
	}))
	defer srv.Close()
	for i := range Vendors {
		if Vendors[i].ID == "deepseek" {
			old := Vendors[i].Base
			Vendors[i].Base = srv.URL + "/v1"
			defer func() { Vendors[i].Base = old }()
		}
	}
	got, err := VerifyKey(context.Background(), "deepseek", KindAPIKey, "sk-good")
	if err != nil || !strings.Contains(got, "2 models") || auth != "Bearer sk-good" || path != "/v1/models" {
		t.Fatalf("verify: %q %v (auth %q path %q)", got, err, auth, path)
	}
	if _, err := VerifyKey(context.Background(), "deepseek", KindAPIKey, "sk-bad"); err == nil || !strings.Contains(err.Error(), "Invalid API key") {
		t.Fatalf("a bad key: %v", err)
	}
	anthropicAPI = srv.URL
	defer func() { anthropicAPI = "https://api.anthropic.com" }()
	if _, err := VerifyKey(context.Background(), ProviderClaude, KindAPIKey, "sk-ant-api03-x"); err != nil || auth != "sk-ant-api03-x" {
		t.Fatalf("anthropic: %v auth %q", err, auth)
	}
	if _, err := VerifyKey(context.Background(), ProviderClaude, KindSetupToken, "sk-ant-oat01-x"); err == nil {
		t.Fatal("a setup-token cannot be checked as an API key")
	}
}
