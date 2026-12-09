package config

import "testing"

// A package that uses config without importing a provider would otherwise find
// an empty registry and reject every valid config. The blank imports in this
// package are what stop that; this test is what notices if they are removed.
func TestBackendsAreRegisteredWhereverConfigIs(t *testing.T) {
	cfg := &Config{Provider: ProviderClaude}
	cfg.Claude.APIKey = "x"
	cfg.Claude.Model = "claude-opus-5"
	cfg.Telegram.Token = "t"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a valid claude config was rejected — is the registry empty? %v", err)
	}
	cfg2 := &Config{Provider: ProviderCodex}
	cfg2.Claude.Model = "gpt-6-astra"
	cfg2.Telegram.Token = "t"
	if err := cfg2.Validate(); err != nil {
		t.Fatalf("a valid codex config was rejected: %v", err)
	}
}

func TestTelegramAPIEndpointNeedsTokenAndMethod(t *testing.T) {
	cfg := &Config{Provider: ProviderClaude}
	cfg.Claude.APIKey = "x"
	cfg.Claude.Model = "claude-opus-5"
	cfg.Telegram.Token = "t"
	cfg.Telegram.APIEndpoint = "http://127.0.0.1:8081/bot%s/%s"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a self-hosted endpoint was rejected: %v", err)
	}
	cfg.Telegram.APIEndpoint = "http://127.0.0.1:8081/"
	if err := cfg.Validate(); err == nil {
		t.Fatal("an endpoint with no token/method placeholders was accepted")
	}
}

func TestPerAgentTurnsFollowTheMachineLimit(t *testing.T) {
	for _, c := range []struct{ per, machine, want int }{
		{0, 19, 19}, // the machine-wide gate is the cap
		{0, 0, 3},   // no gate: the old fixed cap
		{5, 19, 5},  // said in config
		{5, 0, 5},
	} {
		if got := (TurnsConfig{PerAgent: c.per}).PerAgentMax(c.machine); got != c.want {
			t.Errorf("per_agent %d, machine %d: got %d, want %d", c.per, c.machine, got, c.want)
		}
	}
}
