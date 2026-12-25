package coord

// Cores are what a workspace's agent can run on: the CLI that does its turns.
//
// A core is ready when a hosted agent's turn on it can run inside the
// workspace's sandbox, with its model calls through the egress proxy on the
// owner's pool, and its tokens written to the trace — because the trace is
// what a workspace is charged from (credits.go, settleTokens). A core that
// cannot do all three would either reach the whole machine or run unbilled,
// so it is listed, with why, and never started (owner decision 5, 2026-12-10).

// Core is one entry of the catalog.
type Core struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Vendor says whose models it speaks to, for the picker.
	Vendor string `json:"vendor"`
	Ready  bool   `json:"ready"`
	// Reason is why it is not ready yet, in a sentence for an admin.
	Reason string `json:"reason,omitempty"`
	// Models are the ones an admin may pick; "" in the list = the default.
	Models []CoreModel `json:"models"`
	// Docs is where it comes from.
	Docs string `json:"docs,omitempty"`
}

// CoreModel is a model a core may be asked to use.
type CoreModel struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// Cores is the catalog, in the order the picker shows it.
func Cores() []Core {
	return []Core{
		{
			ID: "claude-code", Name: "Claude Code", Vendor: "Anthropic", Ready: true,
			Docs: "https://docs.anthropic.com/en/docs/claude-code",
			Models: []CoreModel{
				{ID: "", Label: "Mặc định (theo router)"},
				{ID: "claude-sonnet-5-5", Label: "Sonnet 5.5"},
				{ID: "claude-opus-5-6", Label: "Opus 5.6"},
				// Kept so an agent already set to 5.5 still passes CoreAllows.
				{ID: "claude-opus-5-5", Label: "Opus 5.5"},
				{ID: "claude-haiku-5-5", Label: "Haiku 5.5"},
			},
		},
		{
			ID: "codex", Name: "Codex CLI", Vendor: "OpenAI",
			Reason: "chưa chạy được trong sandbox của workspace (bwrap/seatbelt riêng của codex chồng lên sandbox của hệ thống) và chưa ghi token vào trace để tính credit",
			Docs:   "https://github.com/openai/codex",
			Models: []CoreModel{{ID: "", Label: "Mặc định"}},
		},
		{
			ID: "hermes", Name: "Hermes Agent", Vendor: "Nous Research",
			Reason: "chưa có đường gọi model qua proxy của hệ thống bằng pool của chủ máy, và chưa ghi token vào trace",
			Docs:   "https://github.com/NousResearch/hermes-agent",
			Models: []CoreModel{{ID: "", Label: "Mặc định"}},
		},
		{
			ID: "omp", Name: "oh-my-pi (omp)", Vendor: "đa nhà cung cấp",
			Reason: "chạy qua ACP (`omp acp`) — lane ACP chưa có trong gateway, chưa ghi token vào trace",
			Docs:   "https://github.com/can1357/oh-my-pi",
			Models: []CoreModel{{ID: "", Label: "Mặc định"}},
		},
	}
}

// CoreByID finds a core of the catalog.
func CoreByID(id string) (Core, bool) {
	if id == "" {
		id = DefaultCore
	}
	for _, c := range Cores() {
		if c.ID == id {
			return c, true
		}
	}
	return Core{}, false
}

// CoreAllows reports whether model may be asked of core.
func CoreAllows(core Core, model string) bool {
	for _, m := range core.Models {
		if m.ID == model {
			return true
		}
	}
	return false
}
