package credentials

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/providers"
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
// and opencode read (Vendor.Env); the stored key wins over the same variable
// in .env.

// Vendor is one model provider an API key can be stored for: an entry of
// the shared catalog (internal/providers).
type Vendor = providers.Provider

// Vendors in display order: every catalog provider whose section holds API
// keys only (all but Anthropic, whose section is the claude pool).
var Vendors = providers.Vendors()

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
// every vendor, the first stored key that serves agent.
//
// The store wins over the process environment. Until v29 a variable already
// set in base (from ~/.bomclaw/.env) was left alone, which meant a key typed
// on the Accounts page was silently never used while .env had one. Now the
// stored key is appended after base — the last value of a duplicated name is
// the one a child process sees — and a differing .env value is logged once.
func VendorEnv(store *TokenStore, agent string, base []string) []string {
	if store == nil {
		return nil
	}
	all, err := store.Load()
	if err != nil {
		return nil
	}
	set := map[string]string{}
	for _, kv := range base {
		if k, v, ok := strings.Cut(kv, "="); ok && v != "" {
			set[k] = v
		}
	}
	var out []string
	for _, v := range Vendors {
		pt := all[v.ID]
		if pt == nil {
			continue
		}
		for _, t := range pt.Tokens {
			if t.Value != "" && t.ServesAgent(agent) && t.ServesPool() {
				if prev, ok := set[v.Env]; ok && prev != t.Value {
					warnShadow(v.Env)
				}
				out = append(out, v.Env+"="+t.Value)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

var shadowWarned sync.Map

func warnShadow(env string) {
	if _, done := shadowWarned.LoadOrStore(env, true); !done {
		log.Printf("credentials: %s in the environment (.env) differs from the stored key; the stored key is used — remove it from .env", env)
	}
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
	var p providers.Provider
	switch {
	case provider == ProviderClaude && kind == KindAPIKey:
		p, _ = providers.ByID("anthropic")
		p.Base = anthropicAPI + "/v1"
	case provider == ProviderCodex && kind == KindAPIKey:
		p, _ = providers.ByID("openai")
		if v, ok := VendorByID("openai"); ok {
			p.Base = v.Base
		}
	case IsVendor(provider):
		p, _ = VendorByID(provider)
	default:
		return "", fmt.Errorf("a %s %s is used by the CLI and cannot be checked from here — the next turn on it shows whether it works", provider, kind)
	}
	path := p.ModelsPath
	if path == "" {
		path = "/models"
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, p.Base+path, nil)
	p.Apply(req.Header.Set, key)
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
		Error any    `json:"error"`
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
