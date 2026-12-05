package credentials

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Model vendors: API keys for model providers other than the CLI backends.
//
// The claude and codex sections of the store are the accounts a CLI agent
// rotates through. A vendor section holds API keys for one model provider —
// OpenAI, DeepSeek, Kimi, GLM, Qwen, MiniMax, Gemini, OpenRouter, xAI — so an
// agent that reaches models through opencode (and later the router's cheaper
// tiers) has a key without anyone editing an .env file. Same file, same
// write-only rules: the dashboard writes a value, lists only a mask, and can
// check a key against the vendor without ever reading it back.
//
// A vendor key reaches a CLI as the environment variable that vendor's SDKs
// and opencode read (Vendor.Env), unless that variable is already set.

// Vendor is one model provider an API key can be stored for.
type Vendor struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Env is the variable the key is handed over in.
	Env string `json:"env"`
	// Base is the provider's OpenAI-compatible API root; GET Base+"/models"
	// with the key as a Bearer token checks it.
	Base string `json:"base"`
	// KeysURL is where a person creates a key.
	KeysURL     string `json:"keys_url"`
	Placeholder string `json:"placeholder"`
	// Region notes where its API is served, for the data-location question.
	Region string `json:"region,omitempty"`
}

// Vendors in display order.
var Vendors = []Vendor{
	{ID: "openai", Title: "OpenAI (ChatGPT API)", Env: "OPENAI_API_KEY", Base: "https://api.openai.com/v1",
		KeysURL: "https://platform.openai.com/api-keys", Placeholder: "sk-proj-…", Region: "Mỹ"},
	{ID: "deepseek", Title: "DeepSeek", Env: "DEEPSEEK_API_KEY", Base: "https://api.deepseek.com/v1",
		KeysURL: "https://platform.deepseek.com/api_keys", Placeholder: "sk-…", Region: "Trung Quốc"},
	{ID: "moonshot", Title: "Kimi (Moonshot)", Env: "MOONSHOT_API_KEY", Base: "https://api.moonshot.ai/v1",
		KeysURL: "https://platform.moonshot.ai/console/api-keys", Placeholder: "sk-…", Region: "Trung Quốc"},
	{ID: "zhipu", Title: "GLM (Zhipu / Z.ai)", Env: "ZHIPU_API_KEY", Base: "https://api.z.ai/api/paas/v4",
		KeysURL: "https://z.ai/manage-apikey/apikey-list", Placeholder: "….…", Region: "Singapore / Trung Quốc"},
	{ID: "qwen", Title: "Qwen (Alibaba DashScope)", Env: "DASHSCOPE_API_KEY", Base: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1",
		KeysURL: "https://modelstudio.console.alibabacloud.com/?tab=playground#/api-key", Placeholder: "sk-…", Region: "Singapore"},
	{ID: "minimax", Title: "MiniMax", Env: "MINIMAX_API_KEY", Base: "https://api.minimax.io/v1",
		KeysURL: "https://www.minimax.io/platform/user-center/basic-information/interface-key", Placeholder: "eyJ…", Region: "Singapore / Trung Quốc"},
	{ID: "gemini", Title: "Google Gemini", Env: "GEMINI_API_KEY", Base: "https://generativelanguage.googleapis.com/v1beta/openai",
		KeysURL: "https://aistudio.google.com/apikey", Placeholder: "AIza…", Region: "Mỹ"},
	{ID: "openrouter", Title: "OpenRouter", Env: "OPENROUTER_API_KEY", Base: "https://openrouter.ai/api/v1",
		KeysURL: "https://openrouter.ai/settings/keys", Placeholder: "sk-or-v1-…", Region: "nhiều nơi"},
	{ID: "xai", Title: "xAI (Grok)", Env: "XAI_API_KEY", Base: "https://api.x.ai/v1",
		KeysURL: "https://console.x.ai", Placeholder: "xai-…", Region: "Mỹ"},
}

// VendorByID finds a vendor; ok false for a CLI backend or an unknown id.
func VendorByID(id string) (Vendor, bool) {
	for _, v := range Vendors {
		if v.ID == id {
			return v, true
		}
	}
	return Vendor{}, false
}

// IsVendor reports a model-vendor section of the store.
func IsVendor(id string) bool {
	_, ok := VendorByID(id)
	return ok
}

// VendorEnv is the environment that hands each vendor's key to a CLI: for
// every vendor, the first stored key that serves agent. Variables already
// set in base are left alone — an operator's explicit .env wins.
func VendorEnv(store *TokenStore, agent string, base []string) []string {
	if store == nil {
		return nil
	}
	all, err := store.Load()
	if err != nil {
		return nil
	}
	set := map[string]bool{}
	for _, kv := range base {
		if k, v, ok := strings.Cut(kv, "="); ok && v != "" {
			set[k] = true
		}
	}
	var out []string
	for _, v := range Vendors {
		pt := all[v.ID]
		if pt == nil || set[v.Env] {
			continue
		}
		for _, t := range pt.Tokens {
			if t.Value != "" && t.ServesAgent(agent) {
				out = append(out, v.Env+"="+t.Value)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// verifyClient is swapped in tests.
var verifyClient = &http.Client{Timeout: 15 * time.Second}

// anthropicAPI is swapped in tests.
var anthropicAPI = "https://api.anthropic.com"

// VerifyKey checks an API key against its provider by listing its models,
// and says what it found. Only API keys can be checked this way: a
// setup-token or a ChatGPT access token is a subscription credential that
// the CLI uses, not an API key.
func VerifyKey(ctx context.Context, provider string, kind TokenKind, key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", fmt.Errorf("no value stored")
	}
	var req *http.Request
	switch {
	case provider == ProviderClaude && kind == KindAPIKey:
		req, _ = http.NewRequestWithContext(ctx, http.MethodGet, anthropicAPI+"/v1/models?limit=100", nil)
		req.Header.Set("X-Api-Key", key)
		req.Header.Set("Anthropic-Version", "2023-06-01")
	case provider == ProviderCodex && kind == KindAPIKey:
		v, _ := VendorByID("openai")
		req, _ = http.NewRequestWithContext(ctx, http.MethodGet, v.Base+"/models", nil)
		req.Header.Set("Authorization", "Bearer "+key)
	case IsVendor(provider):
		v, _ := VendorByID(provider)
		req, _ = http.NewRequestWithContext(ctx, http.MethodGet, v.Base+"/models", nil)
		req.Header.Set("Authorization", "Bearer "+key)
	default:
		return "", fmt.Errorf("a %s %s is used by the CLI and cannot be checked from here — the next turn on it shows whether it works", provider, kind)
	}
	resp, err := verifyClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("could not reach the provider: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode/100 != 2 {
		msg := strings.TrimSpace(apiError(body))
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return "", fmt.Errorf("%d — %s", resp.StatusCode, msg)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &list)
	if len(list.Data) == 0 {
		return "key works", nil
	}
	ids := make([]string, 0, 3)
	for i := 0; i < len(list.Data) && i < 3; i++ {
		ids = append(ids, list.Data[i].ID)
	}
	return fmt.Sprintf("key works · %d models (%s…)", len(list.Data), strings.Join(ids, ", ")), nil
}

// apiError pulls a readable message out of an error body, never echoing
// anything that could hold the key.
func apiError(b []byte) string {
	var e struct {
		Error any `json:"error"`
		Msg   string `json:"message"`
	}
	if json.Unmarshal(b, &e) != nil {
		return ""
	}
	switch x := e.Error.(type) {
	case string:
		return truncate(x)
	case map[string]any:
		if m, ok := x["message"].(string); ok {
			return truncate(m)
		}
	}
	return truncate(e.Msg)
}

func truncate(s string) string {
	if len(s) > 200 {
		return s[:200] + "…"
	}
	return s
}
