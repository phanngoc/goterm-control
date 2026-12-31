package gateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/session"
	"github.com/ngocp/goterm-control/internal/trace"
)

type compactingTurn struct {
	recordingTurn
	compacted []string // session id | CLI session | model
	err       error
}

func (c *compactingTurn) CompactSession(_ context.Context, s *session.Session, model, channel string) (chat.Compaction, error) {
	c.compacted = append(c.compacted, strings.Join([]string{s.ID, s.GetSessionID(), model, channel}, "|"))
	return chat.Compaction{Before: 250_000, After: 4_000}, c.err
}

// say posts a line that names the agent and returns its thread's key.
func say(t *testing.T, db *coord.DB, thread, body string) string {
	t.Helper()
	m, _, err := db.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, ThreadRoot: thread, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "@bomclaw2 " + body,
	})
	if err != nil {
		t.Fatal(err)
	}
	return coord.ThreadKey(*m)
}

func TestOnlyLongIdleWarmThreadsAreCompacted(t *testing.T) {
	turn := &compactingTurn{recordingTurn: recordingTurn{reply: "ok", newID: "cli-1"}}
	deps, db := mentionTestDeps(t, &turn.recordingTurn)
	deps.Turn = turn
	w := NewMentionWatcher(deps)
	root := say(t, db, "", "xem log")
	w.sweep(context.Background())
	if mem, _ := db.GetThreadSession(root, "bomclaw2"); mem.Brief == "" {
		t.Fatal("the thread's brief was not recorded")
	}

	c := NewIdleCompactor(deps, 50*time.Minute, 200_000)
	if c == nil {
		t.Fatal("no compactor")
	}
	now := time.Now()
	call := coord.LastCall{SessionID: "ch_" + root, Provider: "claude", Model: "m", ContextTokens: 250_000, EndedAt: now.Add(-52 * time.Minute)}
	with := func(f func(*coord.LastCall)) coord.LastCall { x := call; f(&x); return x }
	for name, x := range map[string]coord.LastCall{
		"in conversation":   with(func(x *coord.LastCall) { x.EndedAt = now.Add(-10 * time.Minute) }),
		"cache already out": with(func(x *coord.LastCall) { x.EndedAt = now.Add(-58 * time.Minute) }),
		"small":             with(func(x *coord.LastCall) { x.ContextTokens = 199_999 }),
		"running":           with(func(x *coord.LastCall) { x.EndedAt = time.Time{} }),
		"another CLI's":     with(func(x *coord.LastCall) { x.Provider = "codex" }),
		"just compacted":    with(func(x *coord.LastCall) { x.Name = coord.CompactRun }),
	} {
		if c.due(x, now) {
			t.Errorf("%s: due", name)
		}
	}
	if !c.due(call, now) {
		t.Fatal("not due")
	}

	// Through the trace, as it happens on a gateway.
	rec := trace.New(db, "bomclaw2")
	span := rec.StartTrace("claude", coord.RunTypeLLM, trace.Meta{SessionID: "ch_" + root, Model: "m", Provider: "claude"})
	span.SetUsage(coord.Usage{Context: 250_000})
	span.End("", nil)
	rec.Close()
	c.after = 0 // it has only just ended
	c.Sweep(context.Background())
	c.Sweep(context.Background()) // and not a second time
	want := "ch_" + root + "|cli-1|m|" + coord.GeneralChannelID
	if len(turn.compacted) != 1 || turn.compacted[0] != want {
		t.Fatalf("compacted %v, want one %s", turn.compacted, want)
	}
	if mem, _ := db.GetThreadSession(root, "bomclaw2"); mem.Brief != "" {
		t.Error("a compacted conversation is still thought to hold the brief")
	}
}

func TestThreadsWithNoNextTurnAreNotCompacted(t *testing.T) {
	turn := &compactingTurn{recordingTurn: recordingTurn{reply: "ok", newID: "cli-1"}}
	deps, db := mentionTestDeps(t, &turn.recordingTurn)
	deps.Turn = turn
	c := NewIdleCompactor(deps, 50*time.Minute, 1)
	root := say(t, db, "", "xem")
	call := coord.LastCall{SessionID: "ch_" + root}
	if got, _ := c.target(call); got != nil {
		t.Error("a thread with no conversation yet")
	}
	for i := 0; i < MaxThreadTurns; i++ {
		if err := db.SaveThreadSession(root, "bomclaw2", "claude", "cli-1"); err != nil {
			t.Fatal(err)
		}
		if got, why := c.target(call); (got != nil) != (i < MaxThreadTurns-1) {
			t.Errorf("after %d turns: target %v (%s)", i+1, got != nil, why)
		}
	}
}

func TestACompactorNeedsAnEngineAndAWarmCache(t *testing.T) {
	deps, _ := mentionTestDeps(t, &recordingTurn{})
	if NewIdleCompactor(deps, 50*time.Minute, 1) != nil {
		t.Error("an engine that cannot compact")
	}
	deps.Turn = &compactingTurn{}
	if NewIdleCompactor(deps, -time.Minute, 1) != nil || NewIdleCompactor(deps, time.Hour, 1) != nil {
		t.Error("switched off, or too late to read the cache")
	}
}

func TestStandingSectionsAreSaidOnce(t *testing.T) {
	turn := &recordingTurn{reply: "ừ", newID: "cli-1"}
	deps, db := mentionTestDeps(t, turn)
	w := NewMentionWatcher(deps)
	next := func(thread, body string) (string, string) {
		root := say(t, db, thread, body)
		w.sweep(context.Background())
		return root, turn.prompts[len(turn.prompts)-1]
	}
	root, first := next("", "một")
	_, second := next(root, "hai")
	for _, want := range []string{"## How to answer", "## Work on a clock", "## The other agents on this machine"} {
		if !strings.Contains(first, want) {
			t.Errorf("first turn lacks %q", want)
		}
		if strings.Contains(second, want) {
			t.Errorf("second turn repeats %q", want)
		}
	}
	if !strings.Contains(second, "still in force") || !strings.Contains(second, "hai") {
		t.Errorf("second prompt:\n%s", second)
	}
	if len(second)*3 > len(first) {
		t.Errorf("second prompt is %d of %d bytes", len(second), len(first))
	}

	// One section changes: only it is said again.
	if err := db.RegisterAgent(coord.Agent{ID: "bomclaw3", DisplayName: "bomclaw3"}); err != nil {
		t.Fatal(err)
	}
	_, third := next(root, "ba")
	if !strings.Contains(third, "bomclaw3") || !strings.Contains(third, "has changed") || strings.Contains(third, "## How to answer") {
		t.Errorf("third prompt:\n%s", third)
	}

	// A conversation started anew holds nothing.
	turn.newID = "cli-2"
	next(root, "bốn") // the CLI moved to another session during this turn
	if err := db.NoteThreadSession(root, "bomclaw2", "claude", "cli-3"); err != nil {
		t.Fatal(err)
	}
	if _, fifth := next(root, "năm"); !strings.Contains(fifth, "## How to answer") {
		t.Error("a new conversation was not told how to answer")
	}
}

func TestAFailedTurnIsToldEverythingAgain(t *testing.T) {
	turn := &recordingTurn{reply: "ừ", newID: "cli-1"}
	deps, db := mentionTestDeps(t, turn)
	w := NewMentionWatcher(deps)
	root := say(t, db, "", "một")
	w.sweep(context.Background())
	turn.err = context.DeadlineExceeded
	say(t, db, root, "hai")
	w.sweep(context.Background())
	turn.err = nil
	say(t, db, root, "ba")
	w.sweep(context.Background())
	if p := turn.prompts[2]; !strings.Contains(p, "## How to answer") {
		t.Errorf("prompt after a failed turn:\n%s", p)
	}
}

func TestAProjectBriefIsAmongTheStandingSections(t *testing.T) {
	deps, db := mentionTestDeps(t, &recordingTurn{})
	c, err := db.CreateProject("du-an", "Thử", "bomclaw", t.TempDir(), []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}})
	if err != nil {
		t.Fatal(err)
	}
	w := NewMentionWatcher(deps)
	m := coord.ChannelMessage{ID: "m", ChannelID: c.ID, Body: "x", AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID}
	full, _, sums := w.compose(m, &coord.ThreadSession{}, "m", nil)
	short, again, _ := w.compose(m, &coord.ThreadSession{}, "m", sums)
	if !strings.Contains(full, "## Dự án: du-an") || strings.Contains(short, "## Dự án: du-an") || again != full {
		t.Errorf("full:\n%s\nshort:\n%s", full, short)
	}
}
