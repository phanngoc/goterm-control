package bot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/config"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/execution"
	"github.com/ngocp/goterm-control/internal/memory"
	"github.com/ngocp/goterm-control/internal/session"
	"github.com/ngocp/goterm-control/internal/storage"
)

// goalCLI stands in for the Claude CLI's goal loop: a conversation holds a
// goal from the turn that sets it until it is cleared or met, and the judge's
// verdicts arrive through the turn's callbacks.
type goalCLI struct {
	mu       sync.Mutex
	active   bool
	sent     []string // turns, in order
	commands []string // /goal lines that were not turns
	verdict  chat.GoalVerdict
	known    bool
	// clearFails makes /goal clear fail, as a CLI that cannot start does.
	clearFails bool
	// round plays one turn. It may emit verdicts and must leave active
	// and verdict as the CLI would.
	round func(ctx context.Context, c *goalCLI, text string, cb chat.StreamCallbacks) error
}

func (c *goalCLI) Name() string { return "claude" }

func (c *goalCLI) SendMessage(ctx context.Context, sess *session.Session, modelID, text, mem string, cb chat.StreamCallbacks) error {
	c.mu.Lock()
	c.sent = append(c.sent, text)
	if gc, ok := chat.ParseGoal(text); ok && gc.Kind == chat.GoalSet {
		c.active = true
	}
	c.mu.Unlock()
	if sess.GetSessionID() == "" {
		sess.SetSessionID("cli-1")
	}
	if c.round == nil {
		cb.OnText("ok")
		return nil
	}
	return c.round(ctx, c, text, cb)
}

func (c *goalCLI) GoalCommand(ctx context.Context, sess *session.Session, modelID, line string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.commands = append(c.commands, line)
	switch line {
	case "/goal clear":
		if c.clearFails {
			return "", errors.New("the CLI did not start")
		}
		c.active = false
		return "Goal cleared", nil
	case "/goal":
		if c.active {
			return "Goal active: x (not yet evaluated)", nil
		}
		return "No goal set", nil
	}
	return "", errors.New("unexpected " + line)
}

func (c *goalCLI) LastGoalVerdict(*session.Session) (chat.GoalVerdict, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.verdict, c.known
}

func (c *goalCLI) meet(reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.active, c.verdict, c.known = false, chat.GoalVerdict{Met: true, Reason: reason}, true
}

func (c *goalCLI) snapshot() (sent, commands []string, active bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.sent...), append([]string(nil), c.commands...), c.active
}

type goalHarness struct {
	h        *Handler
	cli      *goalCLI
	sessions *session.Manager
	coord    *coord.DB
	sdb      *storage.DB
	work     string
}

func newGoalHarness(t *testing.T, cli *goalCLI) *goalHarness {
	t.Helper()
	dir := t.TempDir()
	sdb, err := storage.Open(filepath.Join(dir, "goterm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sdb.Close() })
	cdb, err := coord.Open(filepath.Join(dir, "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cdb.Close() })
	work := filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Claude.GoalMaxTurns = 20
	cfg.Claude.Workspace = work
	h := &Handler{
		sessions: session.NewManager(storage.NewSessionStore(sdb)),
		llm:      cli,
		cfg:      cfg,
		engine:   execution.NewEngine(execution.Hooks{}, 3),
		memory:   memory.NewManager(memory.Config{}),
		coord:    cdb,
		agentID:  "a1",
	}
	h.SetGoalStore(storage.NewGoalStore(sdb))
	return &goalHarness{h: h, cli: cli, sessions: h.sessions, coord: cdb, sdb: sdb, work: work}
}

func (g *goalHarness) turn(t *testing.T, sess *session.Session, text string) string {
	t.Helper()
	sink := &recordingSink{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := g.h.RunTurn(ctx, sess, sess.ChatID, "m", text, sink); err != nil {
		t.Fatalf("RunTurn(%q): %v", text, err)
	}
	return sink.text.String()
}

// The judge sends the agent back twice, then the goal holds. Every verdict
// shows where the person is watching, and the goal ends met.
func TestAGoalRunsUntilTheJudgeSaysMet(t *testing.T) {
	cli := &goalCLI{round: func(ctx context.Context, c *goalCLI, text string, cb chat.StreamCallbacks) error {
		cb.OnText("did a")
		cb.OnGoalVerdict("only a")
		cb.OnText("did b")
		cb.OnGoalVerdict("only a and b")
		cb.OnText("did c")
		cb.OnGoalUsage(7000, 300)
		c.meet("a, b and c are there")
		return nil
	}}
	g := newGoalHarness(t, cli)
	sess := g.sessions.Get(1)
	out := g.turn(t, sess, "/goal steps.txt has a, b, c")

	for _, want := range []string{"Chưa đạt (1/20): only a", "Chưa đạt (2/20): only a and b", "Goal đạt", "a, b and c are there"} {
		if !strings.Contains(out, want) {
			t.Errorf("the turn's output lacks %q:\n%s", want, out)
		}
	}
	sent, _, active := cli.snapshot()
	if len(sent) != 1 || sent[0] != "/goal steps.txt has a, b, c" {
		t.Errorf("turns sent = %q, want the one /goal line", sent)
	}
	if active {
		t.Error("the CLI still holds the goal")
	}
	rec := g.h.goal(sess.ID)
	if rec.State != goalMet || rec.Verdicts != 2 || rec.JudgeIn != 7000 || rec.JudgeOut != 300 {
		t.Errorf("record = %+v", rec)
	}
}

// The judge cannot count turns, so the gateway does: at the cap the turn is
// stopped, the goal cleared, and it is put in front of a person.
func TestAGoalStopsAtTheTurnCapAndWaitsOnAPerson(t *testing.T) {
	cli := &goalCLI{round: func(ctx context.Context, c *goalCLI, text string, cb chat.StreamCallbacks) error {
		for i := 0; i < 50; i++ {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			cb.OnText("trying")
			cb.OnGoalVerdict("still not there")
		}
		return nil
	}}
	g := newGoalHarness(t, cli)
	g.h.cfg.Claude.GoalMaxTurns = 3
	sess := g.sessions.Get(1)
	out := g.turn(t, sess, "/goal the impossible")

	if !strings.Contains(out, "Chưa đạt (3/3)") || strings.Contains(out, "(4/3)") {
		t.Errorf("verdicts past the cap, or the cap never shown:\n%s", out)
	}
	if !strings.Contains(out, "chạm trần") {
		t.Errorf("the cap was not said:\n%s", out)
	}
	_, commands, active := cli.snapshot()
	if active || len(commands) == 0 || commands[len(commands)-1] != "/goal clear" {
		t.Errorf("goal left in the CLI (active=%v, commands=%q)", active, commands)
	}
	rec := g.h.goal(sess.ID)
	if rec.State != goalCapped || rec.TaskID == "" {
		t.Fatalf("record = %+v, want capped with a waiting entry", rec)
	}
	waiting, err := g.coord.WaitingOnPerson(10)
	if err != nil || len(waiting) != 1 || waiting[0].Task.ID != rec.TaskID {
		t.Fatalf("waiting on a person = %+v, %v; want the goal's entry", waiting, err)
	}
	if !strings.Contains(waiting[0].Task.Acceptance, "the impossible") {
		t.Errorf("the entry's criteria = %q, want the goal", waiting[0].Task.Acceptance)
	}
}

// The judge reads; it runs nothing. A check: line is run by the gateway once
// the judge says met, and a failing one sends the agent back.
func TestAFailingCheckSendsAMetGoalBack(t *testing.T) {
	var g *goalHarness
	cli := &goalCLI{round: func(ctx context.Context, c *goalCLI, text string, cb chat.StreamCallbacks) error {
		if strings.Contains(text, "checks failed") || strings.Contains(text, "they failed") {
			if err := os.WriteFile(filepath.Join(g.work, "done.txt"), []byte("x"), 0o644); err != nil {
				return err
			}
		}
		cb.OnText("done")
		c.meet("looks done")
		return nil
	}}
	g = newGoalHarness(t, cli)
	sess := g.sessions.Get(1)
	out := g.turn(t, sess, "/goal done.txt exists\ncheck: test -f done.txt")

	sent, _, _ := cli.snapshot()
	if len(sent) != 2 {
		t.Fatalf("turns = %q; want the goal, then one more round after the check failed", sent)
	}
	if sent[0] != "/goal done.txt exists" {
		t.Errorf("the check line went to the CLI: %q", sent[0])
	}
	if !strings.HasPrefix(sent[1], "/goal done.txt exists") || !strings.Contains(sent[1], "test -f done.txt") {
		t.Errorf("the second round does not carry the failed check: %q", sent[1])
	}
	if !strings.Contains(out, "Check trượt") || !strings.Contains(out, "Goal đạt") {
		t.Errorf("output:\n%s", out)
	}
	if rec := g.h.goal(sess.ID); rec.State != goalMet || rec.Reworks != 1 {
		t.Errorf("record = %+v", rec)
	}
}

// /cancel mid-goal must not leave the goal in the conversation: the CLI keeps
// it across a killed process, and the next message would start it again.
func TestCancellingAGoalClearsIt(t *testing.T) {
	started := make(chan struct{})
	cli := &goalCLI{round: func(ctx context.Context, c *goalCLI, text string, cb chat.StreamCallbacks) error {
		cb.OnGoalVerdict("not yet")
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}}
	g := newGoalHarness(t, cli)
	sess := g.sessions.Get(1)
	go func() { <-started; sess.Cancel() }()
	out := g.turn(t, sess, "/goal something long")

	_, commands, active := cli.snapshot()
	if active || !contains(commands, "/goal clear") {
		t.Errorf("goal left in the CLI after cancel (active=%v, commands=%q)", active, commands)
	}
	if rec := g.h.goal(sess.ID); rec.State != goalCleared {
		t.Errorf("state = %s, want cleared", rec.State)
	}
	if !strings.Contains(out, "Đã dừng và xoá goal") {
		t.Errorf("output:\n%s", out)
	}
}

// A restart cuts a goal off with the CLI still holding it. Before anything
// else runs in that conversation the goal is cleared — otherwise "hello"
// would restart the loop — and /goal resume sets it again.
func TestAGoalARestartCutOffIsClearedBeforeTheNextMessage(t *testing.T) {
	cli := &goalCLI{}
	g := newGoalHarness(t, cli)
	sess := g.sessions.Get(1)
	sess.SetSessionID("cli-1")
	g.h.updateGoal(sess.ID, func(r *goalRecord) {
		*r = goalRecord{SessionID: sess.ID, ChatID: 1, Condition: "ship it", State: goalRunning, SetAt: time.Now()}
	})

	// The next gateway loads the store.
	cut := g.h.SetGoalStore(storage.NewGoalStore(g.sdb))
	if len(cut) != 1 || cut[0].Condition != "ship it" {
		t.Fatalf("interrupted = %+v, want the running goal", cut)
	}
	cli.active = true // the CLI still holds it

	out := g.turn(t, sess, "hello")
	sent, commands, active := cli.snapshot()
	if len(commands) == 0 || commands[0] != "/goal clear" || active {
		t.Fatalf("the goal was not cleared before the message (commands=%q, active=%v)", commands, active)
	}
	if len(sent) != 1 || sent[0] != "hello" {
		t.Errorf("turns = %q", sent)
	}
	if !strings.Contains(out, "/goal resume") {
		t.Errorf("the person was not told how to resume:\n%s", out)
	}
	// Cleared once is cleared: the next message is just a message.
	out = g.turn(t, sess, "hello again")
	if _, commands2, _ := cli.snapshot(); len(commands2) != len(commands) || strings.Contains(out, "/goal resume") {
		t.Errorf("the goal was cleared again on the next message (commands=%q):\n%s", commands2, out)
	}

	g.turn(t, sess, "/goal resume")
	sent, _, _ = cli.snapshot()
	if sent[len(sent)-1] != "/goal ship it" {
		t.Errorf("resume sent %q, want the goal set again", sent[len(sent)-1])
	}
}

// Status and clear are answered without a turn.
func TestGoalStatusAndClearAreNotTurns(t *testing.T) {
	cli := &goalCLI{}
	g := newGoalHarness(t, cli)
	sess := g.sessions.Get(1)
	if out := g.turn(t, sess, "/goal"); !strings.Contains(out, "Chưa có goal") {
		t.Errorf("status without a goal: %q", out)
	}
	sess.SetSessionID("cli-1")
	if out := g.turn(t, sess, "/goal clear"); !strings.Contains(out, "Đã xoá goal") {
		t.Errorf("clear: %q", out)
	}
	if sent, _, _ := cli.snapshot(); len(sent) != 0 {
		t.Errorf("turns = %q, want none", sent)
	}
}

// A memory flush on a conversation that still holds a goal would be taken
// over by it; the goal is cleared first.
func TestAFlushClearsAGoalLeftInTheConversation(t *testing.T) {
	cli := &goalCLI{}
	g := newGoalHarness(t, cli)
	sess := g.sessions.Get(1)
	sess.SetSessionID("cli-1")
	g.h.updateGoal(sess.ID, func(r *goalRecord) {
		*r = goalRecord{SessionID: sess.ID, Condition: "x", State: goalInterrupted, SetAt: time.Now()}
	})
	cli.active = true
	if cleared, err := g.h.quiesceGoal(sess, "m"); cleared == nil || err != nil {
		t.Fatalf("nothing cleared (%v)", err)
	}
	if _, _, active := cli.snapshot(); active {
		t.Error("the CLI still holds the goal")
	}
}

// A goal that is gone with no verdict on record was never judged: it is not
// reported as met.
func TestAGoalWithNoVerdictIsNotMet(t *testing.T) {
	cli := &goalCLI{round: func(ctx context.Context, c *goalCLI, text string, cb chat.StreamCallbacks) error {
		c.mu.Lock()
		c.active = false // the CLI never kept it
		c.mu.Unlock()
		cb.OnText("ok")
		return nil
	}}
	g := newGoalHarness(t, cli)
	sess := g.sessions.Get(1)
	out := g.turn(t, sess, "/goal x")
	if strings.Contains(out, "Goal đạt") {
		t.Errorf("reported met with no verdict:\n%s", out)
	}
	if rec := g.h.goal(sess.ID); rec.State != goalStopped {
		t.Errorf("state = %s, want stopped", rec.State)
	}
}

// A workspace's own Stop hook prints the same kind of line; with no goal
// running it is not a verdict and nothing is counted or cancelled.
func TestAStopHookWithoutAGoalIsNotCounted(t *testing.T) {
	cli := &goalCLI{round: func(ctx context.Context, c *goalCLI, text string, cb chat.StreamCallbacks) error {
		for i := 0; i < 30; i++ {
			cb.OnGoalVerdict("lint first")
		}
		cb.OnText("done")
		return ctx.Err()
	}}
	g := newGoalHarness(t, cli)
	sess := g.sessions.Get(1)
	out := g.turn(t, sess, "hello")
	if strings.Contains(out, "Chưa đạt") || g.h.goal(sess.ID) != nil {
		t.Errorf("a non-goal stop hook was counted:\n%s", out)
	}
}

// A flush into a conversation whose leftover goal could not be cleared would
// be taken over by it: the flush is skipped.
func TestAFlushIsSkippedWhenTheGoalCannotBeCleared(t *testing.T) {
	cli := &goalCLI{clearFails: true}
	g := newGoalHarness(t, cli)
	g.h.memory = memory.NewManager(memory.Config{Enabled: true, Dir: t.TempDir(), FlushTimeout: 5 * time.Second})
	sess := g.sessions.Get(1)
	sess.SetSessionID("cli-1")
	sess.IncrementMessages()
	g.h.updateGoal(sess.ID, func(r *goalRecord) {
		*r = goalRecord{SessionID: sess.ID, Condition: "x", State: goalInterrupted, SetAt: time.Now()}
	})
	g.h.flushSession(1, sess, "test", "m")
	if sent, _, _ := cli.snapshot(); len(sent) != 0 {
		t.Errorf("the flush ran into a conversation holding a goal: %q", sent)
	}
	if rec := g.h.goal(sess.ID); !rec.live() {
		t.Errorf("state = %s; the goal must stay marked as possibly held", rec.State)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
