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
}
