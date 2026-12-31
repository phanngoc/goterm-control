package models

import "strings"

// API list prices, USD per million tokens, for turning a run's tokens into
// what that run would cost on the Anthropic API.
//
// This is the basis credits are charged on (coord/credits.go), whichever
// account in the pool actually served the turn: a turn on a subscription
// login is charged the same as one on an API key, so a customer pays the
// same for the same work. The catalog's ModelCost stays zero for models the
// bot reaches through a subscription — that figure is for the /model display
// and says what a call costs this machine; this table says what it is worth.
//
// CacheWrite is the one-hour write price (2× input). The CLI writes its
// prompt cache with the one-hour TTL, which is what made the CLI's own cost
// figures match these prices when they were checked against coord's runs.
//
// Source: Anthropic's price list as of 2026-10-06. Haiku 5.5's cache-read
// price is not on that list; it is taken as 0.1× input like every other model.
// Opus 5.6 (2026-12-25) is read off the CLI's own list-price costUSD
// (costBasis "list") on three runs with different token mixes, each matched
// to the cent fraction by the 5.5 prices below. Sonnet 5.5 and 5.6 read the
// cache at 0.05× input, as Opus 5.5 and 5.6 do (price list, 2026-12-31).

// APIPrice is one model's per-million-token prices.
type APIPrice struct {
	Input, Output, CacheRead, CacheWrite float64
}

// apiPrices is keyed by model id prefix; the longest matching prefix wins, so
// a dated id ("claude-opus-5-5-20261001") prices as its family.
var apiPrices = map[string]APIPrice{
	"claude-fable-5-1":  {Input: 10, Output: 50, CacheRead: 0.25, CacheWrite: 20},
	"claude-opus-5-6":   {Input: 4, Output: 20, CacheRead: 0.20, CacheWrite: 8},
	"claude-opus-5-5":   {Input: 4, Output: 20, CacheRead: 0.20, CacheWrite: 8},
	"claude-opus-5":     {Input: 5, Output: 25, CacheRead: 0.50, CacheWrite: 10},
	"claude-opus-4-8":   {Input: 5, Output: 25, CacheRead: 0.50, CacheWrite: 10},
	"claude-opus-4-7":   {Input: 5, Output: 25, CacheRead: 0.50, CacheWrite: 10},
	"claude-opus-4-6":   {Input: 5, Output: 25, CacheRead: 0.50, CacheWrite: 10},
	"claude-sonnet-5-6": {Input: 2, Output: 10, CacheRead: 0.10, CacheWrite: 4},
	"claude-sonnet-5-5": {Input: 2, Output: 10, CacheRead: 0.10, CacheWrite: 4},
	"claude-sonnet-5":   {Input: 2, Output: 10, CacheRead: 0.20, CacheWrite: 4},
	"claude-sonnet-4-6": {Input: 3, Output: 15, CacheRead: 0.30, CacheWrite: 6},
	"claude-haiku-5-5":  {Input: 0.10, Output: 0.50, CacheRead: 0.01, CacheWrite: 0.20},
	"claude-haiku-4-5":  {Input: 1, Output: 5, CacheRead: 0.10, CacheWrite: 2},
}

// haikuLongPrompt is Haiku 5.5's price for a request over 100K prompt tokens.
var haikuLongPrompt = APIPrice{Input: 0.50, Output: 2.50, CacheRead: 0.05, CacheWrite: 1.00}

// PriceFor returns a model's API price and whether one is known. An alias or
// a provider-qualified id ("anthropic/claude-opus-5") resolves too.
func PriceFor(model string) (APIPrice, bool) {
	id := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	best, bestLen := APIPrice{}, 0
	for prefix, p := range apiPrices {
		if strings.HasPrefix(id, prefix) && len(prefix) > bestLen {
			best, bestLen = p, len(prefix)
		}
	}
	return best, bestLen > 0
}

// CostUSD is what one call's tokens cost at API prices; ok is false for a
// model with no known price. context is the call's prompt size, which only
// matters for Haiku 5.5's long-prompt tier (0 = unknown, priced as short).
func CostUSD(model string, input, output, cacheRead, cacheWrite, context int) (usd float64, ok bool) {
	p, ok := PriceFor(model)
	if !ok {
		return 0, false
	}
	if context > 100_000 && strings.Contains(strings.ToLower(model), "haiku-5-5") {
		p = haikuLongPrompt
	}
	return (float64(input)*p.Input + float64(output)*p.Output +
		float64(cacheRead)*p.CacheRead + float64(cacheWrite)*p.CacheWrite) / 1e6, true
}
