package models

import (
	"math"
	"testing"
)

func TestCostUSDMatchesMeasuredTurn(t *testing.T) {
	// The average agent turn measured in coord (2026-11-28 → 12-05): 2.204M
	// cache read, 70.2K cache write, 15.39K output. The CLI reported $2.22
	// for it, which is Opus 5's price with one-hour cache writes.
	got, ok := CostUSD("claude-opus-5", 0, 15_390, 2_204_000, 70_200, 44_000)
	if !ok || math.Abs(got-2.19) > 0.01 {
		t.Fatalf("opus 5 turn = %.3f, %v; want ≈2.19", got, ok)
	}
	got, _ = CostUSD("claude-opus-5-5-20261001", 0, 15_390, 2_204_000, 70_200, 44_000)
	if math.Abs(got-1.31) > 0.01 {
		t.Fatalf("opus 5.5 turn = %.3f; want ≈1.31", got)
	}
	// A CLI run on Opus 5.6 (2026-12-25) whose costUSD, at list price, was
	// $0.0965764. Without its own entry 5.6 would fall to "claude-opus-5".
	got, _ = CostUSD("claude-opus-5-6", 2, 172, 2_722, 11_573, 14_297)
	if math.Abs(got-0.0965764) > 1e-9 {
		t.Fatalf("opus 5.6 run = %.7f; want 0.0965764", got)
	}
}

func TestPriceForPrefixAndProvider(t *testing.T) {
	for model, want := range map[string]float64{
		"claude-opus-5":               5,
		"claude-opus-5-5":             4,
		"claude-opus-5-6":             4,
		"anthropic/claude-sonnet-5-5": 2,
		"claude-sonnet-5-6":           2,
		"CLAUDE-HAIKU-5-5":            0.10,
		"claude-haiku-4-5-20251001":   1,
	} {
		p, ok := PriceFor(model)
		if !ok || p.Input != want {
			t.Errorf("%s: input %.2f %v, want %.2f", model, p.Input, ok, want)
		}
	}
	if _, ok := PriceFor("gpt-6-astra"); ok {
		t.Error("an unpriced model must say so")
	}
}

func TestHaikuLongPromptTier(t *testing.T) {
	short, _ := CostUSD("claude-haiku-5-5", 1_000_000, 0, 0, 0, 50_000)
	long, _ := CostUSD("claude-haiku-5-5", 1_000_000, 0, 0, 0, 150_000)
	if short != 0.10 || long != 0.50 {
		t.Fatalf("short %.2f long %.2f", short, long)
	}
}
