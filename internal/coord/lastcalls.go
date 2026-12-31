package coord

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The provider's prompt cache, as the gateway can know it: when each
// conversation last called the model, on which model, and how big it was.

// PromptCacheTTL is how long the provider keeps a conversation's cache after
// its last use. Within it, reading the conversation again costs a fortieth of
// writing it; after it, or on another model, all of it is written again.
const PromptCacheTTL = time.Hour

// CompactRun names the trace of an idle compaction (bot.CompactSession).
const CompactRun = "compact"

// LastCall is a conversation's latest model call.
type LastCall struct {
	SessionID     string
	Name          string
	Model         string
	Provider      string
	ContextTokens int
	EndedAt       time.Time // zero while it runs
	// Default says the call ran on the agent's default model, rather than one
	// a person's keyword or the router chose for that turn alone.
	Default bool
}

const lastCallCols = `r.session_id, r.name, r.model, r.provider, r.context_tokens, r.ended_at, r.tags`

func scanLastCall(row interface{ Scan(...any) error }) (LastCall, error) {
	var c LastCall
	var ended, tags string
	if err := row.Scan(&c.SessionID, &c.Name, &c.Model, &c.Provider, &c.ContextTokens, &ended, &tags); err != nil {
		return c, err
	}
	if ended != "" {
		c.EndedAt = parseTS(ended)
	}
	c.Default = strings.Contains(tags, `"router.shadow"`)
	return c, nil
}

// LastCallOf is agent's latest finished call in a session, nil when there is
// none.
func (db *DB) LastCallOf(agentID, sessionID string) (*LastCall, error) {
	if db == nil || sessionID == "" {
		return nil, nil
	}
	c, err := scanLastCall(db.conn.QueryRow(`SELECT `+lastCallCols+` FROM runs r
		WHERE r.session_id = ? AND r.agent_id = ? AND r.run_type IN ('llm', 'memory') AND r.ended_at != ''
		ORDER BY r.started_at DESC LIMIT 1`, sessionID, agentID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("last call of %s: %w", sessionID, err)
	}
	return &c, nil
}

// LastCalls is the latest call of every session agent has worked in since
// since, one still running included (its EndedAt is zero).
func (db *DB) LastCalls(agentID string, since time.Time) ([]LastCall, error) {
	rows, err := db.conn.Query(`SELECT `+lastCallCols+` FROM runs r
		WHERE r.agent_id = ? AND r.started_at >= ? AND r.run_type IN ('llm', 'memory') AND r.session_id != ''
		ORDER BY r.started_at DESC`, agentID, ts(since))
	if err != nil {
		return nil, fmt.Errorf("last calls: %w", err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	var out []LastCall
	for rows.Next() {
		c, err := scanLastCall(rows)
		if err != nil {
			return nil, err
		}
		if !seen[c.SessionID] {
			seen[c.SessionID] = true
			out = append(out, c)
		}
	}
	return out, rows.Err()
}

// WarmModel is the model a session's next turn should run on when the agent's
// default is want: the one it last ran on while that one's cache is still
// warm and it was the default then, else want. Changing the default thus does
// not rewrite every conversation in progress; each moves over the first time
// its cache has expired, when rewriting is paid for anyway.
func (db *DB) WarmModel(agentID, sessionID, want string, known func(model string) bool) string {
	if db == nil || want == "" {
		return want
	}
	last, err := db.LastCallOf(agentID, sessionID)
	if err != nil || last == nil || !last.Default || last.Model == "" || last.Model == want ||
		time.Since(last.EndedAt) >= PromptCacheTTL || known == nil || !known(last.Model) {
		return want
	}
	return last.Model
}

// CacheMissPrefix begins a generation's status message when it had to write
// a conversation the cache should have held.
const CacheMissPrefix = "cache miss: "

// Causes of a cache miss, as CacheMissPrefix is followed by.
const (
	MissIdle    = "idle over 1h"
	MissModel   = "model changed"
	MissUnknown = "unknown"
)

// CacheMiss says why the first request after prev, which read cacheRead tokens
// from cache and wrote cacheWrite, missed it. "" when it did not, or when there
// was too little to miss.
func CacheMiss(prev *LastCall, model string, at time.Time, cacheRead, cacheWrite int) string {
	const worth = 30_000
	if prev == nil || prev.EndedAt.IsZero() || prev.ContextTokens < worth || cacheRead*2 >= prev.ContextTokens || cacheWrite < worth {
		return ""
	}
	idle := at.Sub(prev.EndedAt)
	cause, more := MissUnknown, ""
	switch {
	case prev.Model != "" && model != "" && prev.Model != model:
		cause, more = MissModel, prev.Model+" → "+model+", "
	case idle >= PromptCacheTTL:
		cause = MissIdle
	}
	return fmt.Sprintf("%s%s (%s%s since the last call, %dk tokens written)", CacheMissPrefix, cause, more,
		idle.Round(time.Minute), cacheWrite/1000)
}

// CacheMissStat is how often conversations were written again, and why.
type CacheMissStat struct {
	Cause      string  `json:"cause"`
	Count      int     `json:"count"`
	CacheWrite int     `json:"cache_write"`
	CostUSD    float64 `json:"cost_usd"`
}

func (db *DB) cacheMisses(since time.Time, agentID string) ([]CacheMissStat, error) {
	ac, args := agentCond(agentID)
	rows, err := db.conn.Query(`SELECT substr(r.status_message, ?, instr(r.status_message, ' (') - ?) AS cause,
			count(*), sum(r.cache_write_tokens), sum(r.cost_usd)
		FROM runs r WHERE r.run_type = 'generation' AND r.started_at >= ? AND r.status_message LIKE ?`+ac+`
		GROUP BY cause ORDER BY 3 DESC`,
		append([]any{len(CacheMissPrefix) + 1, len(CacheMissPrefix) + 1, ts(since), CacheMissPrefix + "%"}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("trace stats: cache misses: %w", err)
	}
	defer rows.Close()
	out := []CacheMissStat{}
	for rows.Next() {
		var s CacheMissStat
		if err := rows.Scan(&s.Cause, &s.Count, &s.CacheWrite, &s.CostUSD); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
