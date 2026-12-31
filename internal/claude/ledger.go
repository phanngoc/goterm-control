package claude

import (
	"math"
	"sync"

	"github.com/ngocp/goterm-control/internal/models"
)

// What one call cost.
//
// The CLI's result line carries total_cost_usd and modelUsage, and both are
// the CONVERSATION's running totals: a resumed session goes on from where the
// last process stopped (measured against CLI 2.1.357: 0.2511 → 0.2765 →
// 0.3518 over three resumes). Booked as the call's own cost, every turn of a
// thread paid again for all the turns before it, and a week that cost $50
// read as $281.
//
// The call's cost is the difference from the last total seen for the same
// conversation. Two cases have no such difference: the first call after the
// gateway restarted (no last total), and a CLI that began counting afresh —
// it keeps one total per folder, so two threads resumed in one folder lose
// theirs to each other. The tokens the result reports are the call's own in
// every case, so they decide which reading is right, and stand in for the
// cost when neither is.

// spent is a conversation's running totals as the CLI last reported them.
type spent struct {
	cost   float64
	models map[string]cliModelUsage
}

type costLedger struct {
	mu   sync.Mutex
	last map[string]spent // CLI session id → its totals
}

// maxLedger bounds the map: a gateway sees a few hundred conversations
// between two restarts, and a forgotten one is only priced from its tokens.
const maxLedger = 4096

var ledger = &costLedger{last: map[string]spent{}}

// book takes a result line's totals and returns what this result alone cost.
//
// fresh says the conversation began in this process and nothing was booked
// for it yet. estimate is the result's own tokens at list price, 0 when the
// price is unknown. perModel is this result's share of modelUsage, nil when it
// cannot be told apart from what came before.
func (l *costLedger) book(sessionID string, fresh bool, total float64, usage map[string]cliModelUsage, estimate float64) (cost float64, perModel map[string]cliModelUsage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	prev, known := l.last[sessionID]
	if sessionID != "" && total > 0 {
		if len(l.last) >= maxLedger && !known {
			l.last = map[string]spent{}
		}
		l.last[sessionID] = spent{cost: total, models: usage}
	}
	if total <= 0 { // a CLI that does not price its calls
		if fresh {
			return estimate, usage
		}
		return estimate, nil
	}
	diff := total - prev.cost
	switch {
	case fresh && !known:
		return total, usage
	case known && diff >= 0 && (estimate <= 0 || math.Abs(diff-estimate) <= math.Abs(total-estimate)):
		return diff, subtractUsage(usage, prev.models)
	case known && estimate <= 0:
		return total, usage // the total went down: the CLI counts afresh
	case estimate <= 0:
		return 0, nil // a resumed conversation, no last total, no price
	case math.Abs(total-estimate) <= estimate/2:
		return total, usage // counting afresh
	default:
		return estimate, nil
	}
}

func subtractUsage(now, before map[string]cliModelUsage) map[string]cliModelUsage {
	out := make(map[string]cliModelUsage, len(now))
	for m, u := range now {
		b := before[m]
		out[m] = cliModelUsage{
			InputTokens:              max(u.InputTokens-b.InputTokens, 0),
			OutputTokens:             max(u.OutputTokens-b.OutputTokens, 0),
			CacheReadInputTokens:     max(u.CacheReadInputTokens-b.CacheReadInputTokens, 0),
			CacheCreationInputTokens: max(u.CacheCreationInputTokens-b.CacheCreationInputTokens, 0),
		}
	}
	return out
}

// priceOf is u at model's list price, 0 when the model has none.
func priceOf(model string, u *cliUsage) float64 {
	if u == nil {
		return 0
	}
	c, _ := models.CostUSD(model, u.InputTokens, u.OutputTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens, 0)
	return c
}

// subagentMeter adds up what subagents used since the last result, for the
// estimate: the result's own usage leaves them out.
type subagentMeter struct {
	cost float64
	seen map[string]float64 // message id → what it has been counted at
}

func (s *subagentMeter) add(id, model string, u *cliUsage) {
	if s.seen == nil {
		s.seen = map[string]float64{}
	}
	// Every block of a response repeats its usage: count the growth.
	c := priceOf(model, u)
	if d := c - s.seen[id]; d > 0 {
		s.cost += d
		s.seen[id] = c
	}
}

func (s *subagentMeter) take() float64 {
	c := s.cost
	s.cost = 0
	return c
}
