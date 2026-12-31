package config

import (
	"os"
	"path/filepath"
	"testing"
)

// Since 2026-12-01 neither a chat turn nor a task run has a time limit unless
// one is configured: long jobs were cut at 20 / 15 minutes mid-work.
func TestNoTimeLimitsByDefault(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte("provider: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Claude.ExecutionTimeout != 0 {
		t.Errorf("claude.execution_timeout default = %d, want 0 (no limit)", cfg.Claude.ExecutionTimeout)
	}
	if cfg.Tasks.TimeoutMinutes != 0 {
		t.Errorf("tasks.timeout_minutes default = %d, want 0 (no limit)", cfg.Tasks.TimeoutMinutes)
	}
	// Since 2026-12-25 not a /goal either, and a quiet turn is pointed out
	// after half an hour rather than cut.
	if cfg.Claude.GoalTimeout != 0 {
		t.Errorf("claude.goal_timeout default = %d, want 0 (no limit)", cfg.Claude.GoalTimeout)
	}
	if got := cfg.Turns.StallNotice(); got != DefaultStallNotice {
		t.Errorf("turns.stall_notice_minutes default = %v, want %v", got, DefaultStallNotice)
	}
	if got := (TurnsConfig{StallNoticeMinutes: -1}).StallNotice(); got != 0 {
		t.Errorf("stall_notice_minutes -1 = %v, want off", got)
	}
	if got := cfg.Turns.RoomParallelMax(); got != DefaultRoomParallel {
		t.Errorf("turns.room_parallel default = %d, want %d", got, DefaultRoomParallel)
	}
}

func TestContextEconomyDefaults(t *testing.T) {
	load := func(body string) *Config {
		t.Helper()
		p := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(p)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := load("telegram:\n  token: x\n").Claude
	if len(c.DisallowedTools) != len(DefaultDisallowedTools) || c.BashOutputMaxChars != 10000 ||
		c.IdleCompactMinutes != 50 || c.IdleCompactTokens != 200000 || c.ExploreModel != DefaultExploreModel {
		t.Errorf("defaults: %+v", c)
	}
	c = load("telegram:\n  token: x\nclaude:\n  disallowed_tools: []\n  bash_output_max_chars: -1\n  idle_compact_minutes: -1\n  explore_model: inherit\n").Claude
	if len(c.DisallowedTools) != 0 || c.BashOutputMaxChars != -1 || c.IdleCompactMinutes != -1 || c.ExploreModel != "inherit" {
		t.Errorf("switched off: %+v", c)
	}
}
