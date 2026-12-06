// Package providers is the one catalog of model providers BomClaw holds keys
// for: what each is called, the variable its SDKs read, its API root, how a
// key goes on a request, and where a person creates one.
//
// Before this there were four lists: credentials.Vendors (the pool's API
// keys), the connector catalog's AI section, the connector gateway's inject
// table and the token store's own provider switch. They disagreed on small
// things (a base URL, a header) and every new provider meant four edits.
// Now the pool, the key check, the connector gateway and the sandbox's
// egress proxy all read this.
package providers

import (
	"net/url"
	"strings"
)

// Auth is how a key goes on a request.
type Auth struct {
	// Header carries the key: "Authorization" (with Prefix "Bearer "),
	// "X-Api-Key", "X-Goog-Api-Key".
	Header string `json:"header"`
	Prefix string `json:"prefix,omitempty"`
	// Extra headers every request needs (Anthropic's version header).
	Extra map[string]string `json:"extra,omitempty"`
}

// Provider is one model provider.
type Provider struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Env is the variable its SDKs (and opencode) read the key from.
	Env string `json:"env"`
	// Base is the API root; GET Base+ModelsPath checks a key.
	Base       string `json:"base"`
	ModelsPath string `json:"-"`
	Auth       Auth   `json:"-"`
	// KeysURL is where a person creates a key.
	KeysURL     string `json:"keys_url"`
	Placeholder string `json:"placeholder"`
	// Region is where its API is served, for the data-location question.
	Region string `json:"region,omitempty"`
	// CLI marks a provider a CLI backend runs on (claude, codex): its pool
	// section also takes the subscription credential that CLI uses.
	CLI bool `json:"cli,omitempty"`
	// Pool is the token-store section its keys live in ("claude" for
	// Anthropic, "codex" for OpenAI's CLI accounts, else the provider id).
	Pool string `json:"pool"`
}

// Host is the API's host name, for the egress proxy's allow and inject rules.
func (p Provider) Host() string {
	u, err := url.Parse(p.Base)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// Apply puts key on a request's headers.
func (p Provider) Apply(set func(k, v string), key string) {
	set(p.Auth.Header, p.Auth.Prefix+key)
	for k, v := range p.Auth.Extra {
		set(k, v)
	}
}

var bearer = Auth{Header: "Authorization", Prefix: "Bearer "}

// All, in display order. Anthropic and OpenAI first: they are also the CLI
// backends' providers.
var All = []Provider{
	{ID: "anthropic", Title: "Anthropic (Claude)", Env: "ANTHROPIC_API_KEY", Base: "https://api.anthropic.com/v1",
		ModelsPath: "/models?limit=100", Auth: Auth{Header: "X-Api-Key", Extra: map[string]string{"Anthropic-Version": "2023-06-01"}},
		KeysURL: "https://console.anthropic.com/settings/keys", Placeholder: "sk-ant-api03-…", Region: "Mỹ", CLI: true, Pool: "claude"},
	{ID: "openai", Title: "OpenAI (ChatGPT API)", Env: "OPENAI_API_KEY", Base: "https://api.openai.com/v1",
		ModelsPath: "/models", Auth: bearer,
		KeysURL: "https://platform.openai.com/api-keys", Placeholder: "sk-proj-…", Region: "Mỹ", Pool: "openai"},
	{ID: "deepseek", Title: "DeepSeek", Env: "DEEPSEEK_API_KEY", Base: "https://api.deepseek.com/v1",
		ModelsPath: "/models", Auth: bearer,
		KeysURL: "https://platform.deepseek.com/api_keys", Placeholder: "sk-…", Region: "Trung Quốc", Pool: "deepseek"},
	{ID: "moonshot", Title: "Kimi (Moonshot)", Env: "MOONSHOT_API_KEY", Base: "https://api.moonshot.ai/v1",
		ModelsPath: "/models", Auth: bearer,
		KeysURL: "https://platform.moonshot.ai/console/api-keys", Placeholder: "sk-…", Region: "Trung Quốc", Pool: "moonshot"},
	{ID: "zhipu", Title: "GLM (Zhipu / Z.ai)", Env: "ZHIPU_API_KEY", Base: "https://api.z.ai/api/paas/v4",
		ModelsPath: "/models", Auth: bearer,
		KeysURL: "https://z.ai/manage-apikey/apikey-list", Placeholder: "….…", Region: "Singapore / Trung Quốc", Pool: "zhipu"},
	{ID: "qwen", Title: "Qwen (Alibaba DashScope)", Env: "DASHSCOPE_API_KEY", Base: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1",
		ModelsPath: "/models", Auth: bearer,
		KeysURL: "https://modelstudio.console.alibabacloud.com/?tab=playground#/api-key", Placeholder: "sk-…", Region: "Singapore", Pool: "qwen"},
	{ID: "minimax", Title: "MiniMax", Env: "MINIMAX_API_KEY", Base: "https://api.minimax.io/v1",
		ModelsPath: "/models", Auth: bearer,
		KeysURL: "https://www.minimax.io/platform/user-center/basic-information/interface-key", Placeholder: "eyJ…", Region: "Singapore / Trung Quốc", Pool: "minimax"},
	{ID: "gemini", Title: "Google Gemini", Env: "GEMINI_API_KEY", Base: "https://generativelanguage.googleapis.com/v1beta/openai",
		ModelsPath: "/models", Auth: bearer,
		KeysURL: "https://aistudio.google.com/apikey", Placeholder: "AIza…", Region: "Mỹ", Pool: "gemini"},
	{ID: "openrouter", Title: "OpenRouter", Env: "OPENROUTER_API_KEY", Base: "https://openrouter.ai/api/v1",
		ModelsPath: "/models", Auth: bearer,
		KeysURL: "https://openrouter.ai/settings/keys", Placeholder: "sk-or-v1-…", Region: "nhiều nơi", Pool: "openrouter"},
	{ID: "xai", Title: "xAI (Grok)", Env: "XAI_API_KEY", Base: "https://api.x.ai/v1",
		ModelsPath: "/models", Auth: bearer,
		KeysURL: "https://console.x.ai", Placeholder: "xai-…", Region: "Mỹ", Pool: "xai"},
}

// ByID finds a provider by id.
func ByID(id string) (Provider, bool) {
	for _, p := range All {
		if p.ID == id {
			return p, true
		}
	}
	return Provider{}, false
}

// ByPool finds the provider whose keys live in a token-store section.
func ByPool(section string) (Provider, bool) {
	for _, p := range All {
		if p.Pool == section {
			return p, true
		}
	}
	return Provider{}, false
}

// ByEnv finds the provider whose SDKs read env.
func ByEnv(env string) (Provider, bool) {
	for _, p := range All {
		if p.Env == env {
			return p, true
		}
	}
	return Provider{}, false
}

// ByHost finds the provider serving host.
func ByHost(host string) (Provider, bool) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, p := range All {
		if p.Host() == host {
			return p, true
		}
	}
	return Provider{}, false
}

// Vendors are the providers whose section holds API keys only — every one
// but Anthropic, whose section is the claude CLI's pool.
func Vendors() []Provider {
	var out []Provider
	for _, p := range All {
		if !p.CLI {
			out = append(out, p)
		}
	}
	return out
}

// LooksLikeKey says whether a value has the shape of a provider or platform
// secret: used to refuse one in a variable that is compiled into a public
// bundle. Conservative on purpose — a false "yes" asks a person to confirm,
// a false "no" ships a key to every visitor.
func LooksLikeKey(v string) bool {
	v = strings.TrimSpace(v)
	for _, p := range keyPrefixes {
		if strings.HasPrefix(v, p) && len(v) >= len(p)+12 {
			return true
		}
	}
	return strings.Contains(v, "-----BEGIN") && strings.Contains(v, "PRIVATE KEY")
}

var keyPrefixes = []string{
	"sk-ant-", "sk-proj-", "sk-or-v1-", "sk_live_", "rk_live_", "sk_test_", "rk_test_", "whsec_",
	"sk-", "xai-", "AKIA", "ASIA", "ghp_", "github_pat_", "gho_", "glpat-", "xoxb-", "xoxp-",
	"re_", "SG.", "AIza", "cfat_", "fo1_", "sbp_", "eyJhbGciOi",
}
