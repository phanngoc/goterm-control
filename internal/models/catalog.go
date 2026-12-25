package models

// ModelAPI identifies the wire protocol for a provider.
type ModelAPI string

const (
	APIClaudeCLI   ModelAPI = "claude-cli"   // Claude Code CLI subprocess
	APICodexCLI    ModelAPI = "codex-cli"    // OpenAI Codex CLI subprocess
	APIOpenCodeCLI ModelAPI = "opencode-cli" // opencode CLI subprocess
	APIAnthropic   ModelAPI = "anthropic"    // Anthropic Messages API (future)
	APIOpenAI      ModelAPI = "openai"       // OpenAI-compatible completions (future)
)

// InputType describes what a model can accept.
type InputType string

const (
	InputText     InputType = "text"
	InputImage    InputType = "image"
	InputDocument InputType = "document"
)

// Model describes an AI model's capabilities, cost, and routing info.
type Model struct {
	ID            string      `yaml:"id" json:"id"`                         // canonical ID (e.g. "claude-opus-4-6")
	Name          string      `yaml:"name" json:"name"`                     // display name
	Provider      string      `yaml:"provider" json:"provider"`             // provider key (e.g. "anthropic", "openai")
	API           ModelAPI    `yaml:"api" json:"api"`                       // wire protocol
	Aliases       []string    `yaml:"aliases,omitempty" json:"aliases"`     // shorthand names (e.g. "opus", "o4")
	ContextWindow int         `yaml:"context_window" json:"context_window"` // max input tokens
	MaxTokens     int         `yaml:"max_tokens" json:"max_tokens"`         // max output tokens
	Reasoning     bool        `yaml:"reasoning" json:"reasoning"`           // extended thinking support
	Input         []InputType `yaml:"input" json:"input"`                   // supported modalities
	Cost          ModelCost   `yaml:"cost" json:"cost"`                     // pricing per 1M tokens
}

// ModelCost holds per-1M-token pricing.
type ModelCost struct {
	Input      float64 `yaml:"input" json:"input"`
	Output     float64 `yaml:"output" json:"output"`
	CacheRead  float64 `yaml:"cache_read" json:"cache_read"`
	CacheWrite float64 `yaml:"cache_write" json:"cache_write"`
}

// BuiltinModels returns the default Claude model catalog.
// These are hardcoded so the bot works with zero config beyond an API key.
func BuiltinModels() []Model {
	return []Model{
		// First entry doubles as the resolver's fallback when a configured
		// default is unknown, so the newest Opus goes first.
		//
		// ContextWindow/MaxTokens are carried over from Opus 4.8 and only drive
		// the /models display and the standalone `chat` command — they are not
		// verified for Opus 5, 5.5 or 5.6. Cost is left zero on purpose: the bot
		// reaches these models through the Claude CLI's subscription login,
		// which is not billed per token, so any figure here would be invented.
		{
			ID:            "claude-opus-5-6",
			Name:          "Claude Opus 5.6",
			Provider:      "anthropic",
			API:           APIClaudeCLI,
			Aliases:       []string{"opus", "o56", "opus-5-6"},
			ContextWindow: 1_000_000,
			MaxTokens:     32_000,
			Reasoning:     true,
			Input:         []InputType{InputText, InputImage, InputDocument},
		},
		{
			ID:            "claude-opus-5-5",
			Name:          "Claude Opus 5.5",
			Provider:      "anthropic",
			API:           APIClaudeCLI,
			Aliases:       []string{"o55", "opus-5-5"},
			ContextWindow: 1_000_000,
			MaxTokens:     32_000,
			Reasoning:     true,
			Input:         []InputType{InputText, InputImage, InputDocument},
		},
		{
			ID:            "claude-opus-5",
			Name:          "Claude Opus 5",
			Provider:      "anthropic",
			API:           APIClaudeCLI,
			Aliases:       []string{"o5", "opus-5"},
			ContextWindow: 1_000_000,
			MaxTokens:     32_000,
			Reasoning:     true,
			Input:         []InputType{InputText, InputImage, InputDocument},
		},
		// The router's lower tiers (internal/router): T1 and T0.
		{
			ID:            "claude-sonnet-5-5",
			Name:          "Claude Sonnet 5.5",
			Provider:      "anthropic",
			API:           APIClaudeCLI,
			Aliases:       []string{"sonnet", "s55", "sonnet-5-5"},
			ContextWindow: 1_000_000,
			MaxTokens:     32_000,
			Reasoning:     true,
			Input:         []InputType{InputText, InputImage, InputDocument},
		},
		{
			ID:            "claude-haiku-5-5",
			Name:          "Claude Haiku 5.5",
			Provider:      "anthropic",
			API:           APIClaudeCLI,
			Aliases:       []string{"haiku", "h55", "haiku-5-5"},
			ContextWindow: 200_000,
			MaxTokens:     16_000,
			Reasoning:     true,
			Input:         []InputType{InputText, InputImage, InputDocument},
		},
		{
			ID:            "claude-opus-4-8",
			Name:          "Claude Opus 4.8",
			Provider:      "anthropic",
			API:           APIClaudeCLI,
			Aliases:       []string{"o4", "opus-4-8"},
			ContextWindow: 1_000_000,
			MaxTokens:     32_000,
			Reasoning:     true,
			Input:         []InputType{InputText, InputImage, InputDocument},
			Cost:          ModelCost{Input: 15.0, Output: 75.0, CacheRead: 1.5, CacheWrite: 18.75},
		},
		{
			ID:            "claude-opus-4-6",
			Name:          "Claude Opus 4.6",
			Provider:      "anthropic",
			API:           APIClaudeCLI,
			Aliases:       []string{"opus-4-6", "o46"},
			ContextWindow: 200_000,
			MaxTokens:     32_000,
			Reasoning:     true,
			Input:         []InputType{InputText, InputImage, InputDocument},
			Cost:          ModelCost{Input: 15.0, Output: 75.0, CacheRead: 1.5, CacheWrite: 18.75},
		},
		{
			ID:            "claude-sonnet-4-6",
			Name:          "Claude Sonnet 4.6",
			Provider:      "anthropic",
			API:           APIClaudeCLI,
			Aliases:       []string{"s4", "sonnet-4-6"},
			ContextWindow: 200_000,
			MaxTokens:     16_000,
			Reasoning:     true,
			Input:         []InputType{InputText, InputImage, InputDocument},
			Cost:          ModelCost{Input: 3.0, Output: 15.0, CacheRead: 0.3, CacheWrite: 3.75},
		},
		{
			ID:            "claude-haiku-4-5",
			Name:          "Claude Haiku 4.5",
			Provider:      "anthropic",
			API:           APIClaudeCLI,
			Aliases:       []string{"h4", "haiku-4-5"},
			ContextWindow: 200_000,
			MaxTokens:     8_192,
			Reasoning:     false,
			Input:         []InputType{InputText, InputImage, InputDocument},
			Cost:          ModelCost{Input: 0.8, Output: 4.0, CacheRead: 0.08, CacheWrite: 1.0},
		},

		// --- Codex CLI models (provider: codex) ---
		// Verified against codex-cli 0.153.4 on a ChatGPT-account login
		// (2026-09-05): gpt-6-astra is what the CLI selects by default and the
		// only slug this auth mode accepts — gpt-5-codex and gpt-5.3-codex both
		// return 400 "not supported when using Codex with a ChatGPT account".
		// Context window is the CLI's own model_context_window for the turn.
		//
		// Cost stays zero on purpose: ChatGPT-subscription auth is not billed
		// per token, so any figure here would be invented. Running codex on an
		// API key instead? Add the model under models.custom with real pricing.
		{
			ID:            "gpt-6-astra",
			Name:          "GPT-6 Astra (Codex)",
			Provider:      "openai",
			API:           APICodexCLI,
			Aliases:       []string{"codex", "astra"},
			ContextWindow: 258_400,
			MaxTokens:     128_000,
			Reasoning:     true,
			Input:         []InputType{InputText, InputImage},
		},

		// opencode ships no builtin on purpose. Its --model takes a
		// provider/model pair resolved against whatever the user has
		// authenticated in opencode itself, so any id invented here would be
		// right for one install and a 400 for the next. Add your own:
		//
		//   models:
		//     default: "anthropic/claude-opus-5"
		//     custom:
		//       - id: "anthropic/claude-opus-5"
		//         name: "Opus 5 via opencode"
		//         api: "opencode-cli"
		//
		// The id is passed to --model verbatim.
	}
}
