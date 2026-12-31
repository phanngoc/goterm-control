package coord

import (
	"strings"
	"testing"
	"time"
)

func putCall(t *testing.T, db *DB, id, session, runType, model, tags string, start, end time.Time, ctx int) {
	t.Helper()
	ended := ""
	if !end.IsZero() {
		ended = ts(end)
	}
	if _, err := db.conn.Exec(`INSERT INTO runs (id, trace_id, dotted_order, agent_id, session_id, name, run_type, status,
		started_at, ended_at, model, provider, tags, context_tokens) VALUES (?, ?, ?, 'a1', ?, 'claude', ?, 'success', ?, ?, ?, 'claude', ?, ?)`,
		id, id, id, session, runType, ts(start), ended, model, tags, ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAConversationStaysOnItsModelWhileWarm(t *testing.T) {
	db := testDB(t)
	now := time.Now()
	shadow := `["router.shadow"]`
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	putCall(t, db, "r1", "warm", "llm", "old", shadow, ago(20*time.Minute), ago(10*time.Minute), 1)
	putCall(t, db, "r2", "cold", "llm", "old", shadow, ago(3*time.Hour), ago(2*time.Hour), 1)
	putCall(t, db, "r3", "chosen", "llm", "old", `["router.keyword:fast"]`, ago(20*time.Minute), ago(10*time.Minute), 1)
	putCall(t, db, "r4", "gone", "llm", "retired", shadow, ago(20*time.Minute), ago(10*time.Minute), 1)
	known := func(m string) bool { return m != "retired" }
	for session, want := range map[string]string{"warm": "old", "cold": "new", "chosen": "new", "gone": "new", "never": "new"} {
		if got := db.WarmModel("a1", session, "new", known); got != want {
			t.Errorf("%s: %s, want %s", session, got, want)
		}
	}
}

func TestLastCallsIsTheLatestPerSession(t *testing.T) {
	db := testDB(t)
	now := time.Now()
	putCall(t, db, "r1", "s", "llm", "m", "", now.Add(-3*time.Hour), now.Add(-2*time.Hour), 10)
	putCall(t, db, "r2", "s", "llm", "m", "", now.Add(-time.Minute), time.Time{}, 0) // running
	putCall(t, db, "r3", "s2", "tool", "m", "", now.Add(-time.Minute), now, 10)      // not a call
	got, err := db.LastCalls("a1", now.Add(-24*time.Hour))
	if err != nil || len(got) != 1 || !got[0].EndedAt.IsZero() {
		t.Fatalf("got %+v, %v", got, err)
	}
	last, err := db.LastCallOf("a1", "s")
	if err != nil || last == nil || last.ContextTokens != 10 {
		t.Fatalf("last finished = %+v, %v", last, err)
	}
}

func TestCacheMissNamesItsCause(t *testing.T) {
	now := time.Now()
	prev := func(model string, idle time.Duration, ctx int) *LastCall {
		return &LastCall{Model: model, EndedAt: now.Add(-idle), ContextTokens: ctx}
	}
	for name, c := range map[string]struct {
		prev  *LastCall
		read  int
		write int
		want  string
	}{
		"hit":            {prev("m", time.Minute, 100_000), 99_000, 1000, ""},
		"idle":           {prev("m", 2*time.Hour, 100_000), 14_000, 90_000, MissIdle},
		"model":          {prev("other", time.Minute, 100_000), 0, 100_000, MissModel},
		"unknown":        {prev("m", 15*time.Minute, 100_000), 14_000, 90_000, MissUnknown},
		"small":          {prev("m", 2*time.Hour, 20_000), 0, 20_000, ""},
		"first call":     {nil, 0, 50_000, ""},
		"compacted away": {prev("m", time.Minute, 200_000), 14_000, 9_000, ""},
	} {
		got := CacheMiss(c.prev, "m", now, c.read, c.write)
		if (c.want == "") != (got == "") || !strings.HasPrefix(got, CacheMissPrefix+c.want) && c.want != "" {
			t.Errorf("%s: %q, want cause %q", name, got, c.want)
		}
	}
}

func TestTraceStatsCountCacheMisses(t *testing.T) {
	db := testDB(t)
	now := time.Now()
	for _, id := range []string{"g1", "g2"} {
		putCall(t, db, id, "s", "generation", "m", "", now.Add(-time.Minute), now, 0)
		msg := CacheMiss(&LastCall{Model: "m", EndedAt: now.Add(-2 * time.Hour), ContextTokens: 90_000}, "m", now, 0, 90_000)
		if _, err := db.conn.Exec(`UPDATE runs SET status_message = ?, cache_write_tokens = 90000, cost_usd = 0.5 WHERE id = ?`, msg, id); err != nil {
			t.Fatal(err)
		}
	}
	st, err := db.TraceStatsSince(now.Add(-time.Hour), "a1")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.CacheMisses) != 1 || st.CacheMisses[0] != (CacheMissStat{Cause: MissIdle, Count: 2, CacheWrite: 180_000, CostUSD: 1}) {
		t.Fatalf("got %+v", st.CacheMisses)
	}
}
