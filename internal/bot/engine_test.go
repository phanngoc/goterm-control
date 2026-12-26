package bot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/config"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/execution"
	"github.com/ngocp/goterm-control/internal/memory"
	"github.com/ngocp/goterm-control/internal/models"
	"github.com/ngocp/goterm-control/internal/msgqueue"
	"github.com/ngocp/goterm-control/internal/session"
	"github.com/ngocp/goterm-control/internal/storage"
	"github.com/ngocp/goterm-control/internal/trace"
	"github.com/ngocp/goterm-control/internal/transcript"
)

// funcClient is a chat.Client whose turn is whatever the test says.
type funcClient struct {
	mu      sync.Mutex
	calls   int
	memory  []string // the memoryContext each call was handed
	resumed []string // the provider session each call resumed
	send    func(call int, ctx context.Context, sess *session.Session, cb chat.StreamCallbacks) error
	refresh bool
	// steer answers Steer; nil means this backend takes nothing mid-turn.
	steer   func(sess *session.Session, text string) bool
	steered []string
}

func (c *funcClient) Steer(sess *session.Session, text string) bool {
	if c.steer == nil || !c.steer(sess, text) {
		return false
	}
	c.mu.Lock()
	c.steered = append(c.steered, text)
	c.mu.Unlock()
	return true
}

func (c *funcClient) Name() string                { return "stub" }
func (c *funcClient) RefreshesSystemPrompt() bool { return c.refresh }
func (c *funcClient) SendMessage(ctx context.Context, sess *session.Session, modelID,
	userText, memoryContext string, cb chat.StreamCallbacks) error {
	c.mu.Lock()
	c.calls++
	n := c.calls
	c.memory = append(c.memory, memoryContext)
	c.resumed = append(c.resumed, sess.GetSessionID())
	c.mu.Unlock()
	return c.send(n, ctx, sess, cb)
}

type engineFixture struct {
	h    *Handler
	cdb  *coord.DB
	rec  *trace.Recorder
	sess *session.Manager
}

func newEngineFixture(t *testing.T, llm chat.Client, mem memory.Config) *engineFixture {
	t.Helper()
	dir := t.TempDir()
	sdb, err := storage.Open(filepath.Join(dir, "goterm.db"))
	if err != nil {
		t.Fatalf("storage: %v", err)
	}
	t.Cleanup(func() { sdb.Close() })
	cdb, err := coord.Open(filepath.Join(dir, "coord.db"))
	if err != nil {
		t.Fatalf("coord: %v", err)
	}
	t.Cleanup(func() { cdb.Close() })
	rec := trace.New(cdb, "a1")
	sessions := session.NewManager(storage.NewSessionStore(sdb))
	if mem.Dir == "" {
		mem.Dir = dir
	}
	cfg := &config.Config{}
	cfg.Session.Reset.DailyAt = "off"
	h := &Handler{
		sessions:   sessions,
		llm:        llm,
		cfg:        cfg,
		engine:     execution.NewEngine(execution.Hooks{}, 3),
		transcript: transcript.NewWriter(filepath.Join(dir, "transcripts")),
		messages:   storage.NewMessageStore(sdb),
		memory:     memory.NewManager(mem),
		resolver:   models.NewResolver("", nil),
		trace:      rec,
		agentID:    "a1",
	}
	return &engineFixture{h: h, cdb: cdb, rec: rec, sess: sessions}
}

func (f *engineFixture) runs(t *testing.T, traceID string) []coord.Run {
	t.Helper()
	f.rec.Close() // drain the async writer
	runs, err := f.cdb.GetTrace(traceID)
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

// "Where did the first five seconds go" had no answer: the trace had the turn,
// the model call and the tools, and a gap in front of the first tool. Now the
// wait for a lane, the CLI coming up and the wait for the first token are
// spans of their own, and the model call says how big the conversation was.
func TestATraceNamesTheTimeBeforeTheFirstOutput(t *testing.T) {
	llm := &funcClient{send: func(_ int, _ context.Context, sess *session.Session, cb chat.StreamCallbacks) error {
		t0 := time.Now()
		cb.OnPhase(chat.PhaseCLIStart, t0, t0.Add(40*time.Millisecond), "")
		cb.OnPhase(chat.PhaseFirstToken, t0.Add(40*time.Millisecond), t0.Add(90*time.Millisecond), "ttft_ms=50")
		cb.OnText("ok")
		sess.SetSessionID("s1")
		sess.SetLastContextTokens(22807)
		sess.IncrementMessages()
		return nil
	}}
	f := newEngineFixture(t, llm, memory.Config{})
	sess := f.sess.Get(1)

	if _, err := f.h.RunTurn(context.Background(), sess, 1, "m", "hi", &recordingSink{}); err != nil {
		t.Fatal(err)
	}
	runs := f.runs(t, sess.CurrentTrace())

	byName := map[string]coord.Run{}
	for _, r := range runs {
		byName[r.Name] = r
	}
	for _, name := range []string{phaseQueue, chat.PhaseCLIStart, chat.PhaseFirstToken} {
		r, ok := byName[name]
		if !ok {
			t.Fatalf("no %q span in the trace: %+v", name, names(runs))
		}
		if r.RunType != coord.RunTypePhase || r.Status != coord.StatusSuccess {
			t.Errorf("%s recorded as %s/%s, want a finished phase", name, r.RunType, r.Status)
		}
	}
	if got := byName[chat.PhaseFirstToken]; got.Outputs != "ttft_ms=50" || got.DurationMS < 40 || got.DurationMS > 60 {
		t.Errorf("first-token span = %dms %q, want the 50ms the provider reported", got.DurationMS, got.Outputs)
	}
	// The phases hang off the model call they belong to, the queue off the turn.
	if llmRun := byName["stub"]; byName[chat.PhaseCLIStart].ParentRunID != llmRun.ID {
		t.Errorf("cli-start is not under the model call")
	} else if llmRun.ContextTokens != 22807 {
		t.Errorf("model call records context = %d tokens, want 22807", llmRun.ContextTokens)
	}
	if byName[phaseQueue].ParentRunID != byName["turn"].ID {
		t.Errorf("the queue wait is not under the turn")
	}
}

func names(runs []coord.Run) []string {
	var out []string
	for _, r := range runs {
		out = append(out, r.RunType+":"+r.Name)
	}
	return out
}

// The dashboard's stop button calls sess.Cancel. Only a Telegram turn had
// registered a cancel function, so stopping a turn the dashboard itself
// started did nothing. Any turn can be stopped through its session now.
func TestAnyTurnCanBeStoppedThroughItsSession(t *testing.T) {
	started := make(chan struct{})
	llm := &funcClient{send: func(_ int, ctx context.Context, sess *session.Session, cb chat.StreamCallbacks) error {
		cb.OnText("working…")
		close(started)
		<-ctx.Done() // a turn that would never end by itself
		return ctx.Err()
	}}
	f := newEngineFixture(t, llm, memory.Config{})
	sess := f.sess.Get(1)

	done := make(chan *execution.RunResult, 1)
	go func() {
		r, _ := f.h.RunTurn(context.Background(), sess, 1, "m", "a long job", &recordingSink{})
		done <- r
	}()
	<-started
	sess.Cancel()

	select {
	case r := <-done:
		if r == nil || r.Status != execution.RunCanceled {
			t.Fatalf("result = %+v, want canceled", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sess.Cancel did not stop a turn started through RunTurn")
	}
}

// A session whose conversation the provider no longer has failed every turn
// until someone typed /reset. It starts a new conversation instead — once —
// carrying what a new session always carries, and says that it did.
func TestALostConversationStartsANewOneInsteadOfFailingForever(t *testing.T) {
	llm := &funcClient{}
	llm.send = func(call int, _ context.Context, sess *session.Session, cb chat.StreamCallbacks) error {
		if sess.GetSessionID() == "gone" {
			return fmt.Errorf("%w: No conversation found with session ID: gone", chat.ErrSessionNotFound)
		}
		sess.SetSessionID("fresh")
		cb.OnText("here is your answer")
		sess.IncrementMessages()
		return nil
	}
	f := newEngineFixture(t, llm, memory.Config{})
	sess := f.sess.Get(1)
	sess.SetSessionID("gone")
	sess.SetAccount("old-account")

	sink := &recordingSink{}
	r, err := f.h.RunTurn(context.Background(), sess, 1, "m", "còn đó không?", sink)
	if err != nil || r.Status != execution.RunSuccess {
		t.Fatalf("turn = %+v %v, want it to succeed on a new conversation", r, err)
	}
	if llm.calls != 2 || llm.resumed[1] != "" {
		t.Fatalf("calls resumed %q, want a second call on a new conversation", llm.resumed)
	}
	if sess.GetSessionID() != "fresh" {
		t.Errorf("session still points at %q", sess.GetSessionID())
	}
	if sess.GetAccount() != "" {
		t.Errorf("the pin to %q survived although the conversation it pointed at is gone", sess.GetAccount())
	}
	if out := sink.text.String(); !strings.Contains(out, "phiên mới") || !strings.Contains(out, "here is your answer") {
		t.Errorf("the person was shown %q — want the answer and a line saying a new conversation was started", out)
	}
	if strings.Contains(sink.text.String(), "❌") {
		t.Errorf("the recovered turn still reported an error: %q", sink.text.String())
	}
}

// It recovers once. A provider that keeps saying the conversation is missing
// is reporting something else, and the turn has to end rather than loop.
func TestALostConversationIsRetriedOnlyOnce(t *testing.T) {
	llm := &funcClient{send: func(_ int, _ context.Context, sess *session.Session, _ chat.StreamCallbacks) error {
		return fmt.Errorf("%w: still missing", chat.ErrSessionNotFound)
	}}
	f := newEngineFixture(t, llm, memory.Config{})
	sess := f.sess.Get(1)
	sess.SetSessionID("gone")
	r, _ := f.h.RunTurn(context.Background(), sess, 1, "m", "hi", &recordingSink{})
	if llm.calls != 2 || r.Status != execution.RunFailed {
		t.Fatalf("calls = %d, status = %s; want two calls and a failed turn", llm.calls, r.Status)
	}
}

// Memory is handed over on a resumed session only to a backend that can use
// it there, and never with the recent history: that is already in the
// conversation, and saying it twice is how old topics take over a new one.
func TestMemoryOnResumeIsOnlyForBackendsThatRenderAgain(t *testing.T) {
	answer := func(_ int, _ context.Context, sess *session.Session, cb chat.StreamCallbacks) error {
		sess.SetSessionID("s1")
		cb.OnText("ok")
		sess.IncrementMessages()
		return nil
	}
	for _, refresh := range []bool{false, true} {
		llm := &funcClient{send: answer, refresh: refresh}
		f := newEngineFixture(t, llm, memory.Config{Enabled: true})
		if err := f.h.memory.Bootstrap(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.h.memory.MemoryFilePath(), []byte("## User\n- owner prefers pnpm\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		sess := f.sess.Get(1)
		for i := 0; i < 2; i++ {
			if _, err := f.h.RunTurn(context.Background(), sess, 1, "m", "hi", &recordingSink{}); err != nil {
				t.Fatal(err)
			}
		}
		first, second := llm.memory[0], llm.memory[1]
		if !strings.Contains(first, "owner prefers pnpm") {
			t.Fatalf("refresh=%v: the first turn carried no memory", refresh)
		}
		if got := strings.Contains(second, "owner prefers pnpm"); got != refresh {
			t.Errorf("refresh=%v: memory on the resumed turn = %v", refresh, got)
		}
		if strings.Contains(second, "Recent Conversation History") {
			t.Errorf("refresh=%v: the resumed turn was handed history again: %q", refresh, second)
		}
	}
}

// sweepFixture is an engine whose flushes are counted rather than run.
func sweepFixture(t *testing.T) (*engineFixture, *funcClient) {
	t.Helper()
	llm := &funcClient{send: func(_ int, _ context.Context, sess *session.Session, cb chat.StreamCallbacks) error {
		cb.OnText("NO_REPLY")
		sess.IncrementMessages()
		return nil
	}}
	f := newEngineFixture(t, llm, memory.Config{Enabled: true, SoftThresholdTokens: 100_000, FlushTimeout: 5 * time.Second})
	if err := f.h.memory.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	return f, llm
}

// liveSession is a chat session the provider knows, last active at.
func liveSession(f *engineFixture, chatID int64, contextTokens int) *session.Session {
	sess := f.sess.Get(chatID)
	sess.SetSessionID("s-live")
	sess.IncrementMessages()
	sess.SetLastContextTokens(contextTokens)
	f.h.noteChat(chatID)
	return sess
}

// The morning flush used to run in front of the first message of the day.
// The sweeper does it while nobody is waiting, so that message starts on a
// fresh session straight away.
func TestTheDailyRotationHappensBeforeAnyoneAsks(t *testing.T) {
	f, llm := sweepFixture(t)
	f.h.cfg.Session.Reset.DailyAt = "04:00"
	sess := liveSession(f, 7, 50_000)

	// Yesterday evening's session, looked at this morning.
	now := time.Now()
	morning := time.Date(now.Year(), now.Month(), now.Day(), 9, 0, 0, 0, now.Location()).AddDate(0, 0, 1)
	f.h.sweepChat(7, morning)

	if llm.calls != 1 {
		t.Fatalf("the sweep ran %d flush turns, want 1", llm.calls)
	}
	if sess.GetSessionID() != "" {
		t.Fatal("the session was flushed but not reset")
	}
	// And the message that arrives next has nothing left to wait for.
	if f.h.rotateIfDue(7, morning) {
		t.Error("the first message of the day still rotated the session itself")
	}
	if llm.calls != 1 {
		t.Errorf("a second flush ran in front of the message (%d calls)", llm.calls)
	}
}

// Housekeeping never starts on a chat that has a turn, whichever channel the
// turn came from: a reset under a running turn cuts its conversation off.
func TestTheSweeperLeavesABusyChatAlone(t *testing.T) {
	f, llm := sweepFixture(t)
	f.h.cfg.Session.Reset.DailyAt = "04:00"
	sess := liveSession(f, 7, 50_000)
	tomorrow := time.Now().AddDate(0, 0, 2)

	done := f.h.beginTurn(7) // a dashboard turn, say: it never calls MarkRunning
	f.h.sweepChat(7, tomorrow)
	if llm.calls != 0 || sess.GetSessionID() == "" {
		t.Fatalf("the sweeper flushed (%d) or reset a chat with a turn in flight", llm.calls)
	}
	done()
	f.h.sweepChat(7, tomorrow)
	if llm.calls != 1 || sess.GetSessionID() != "" {
		t.Fatalf("once the turn was over the chat was still not rotated (flushes=%d)", llm.calls)
	}
}

// Saving notes at the soft threshold waits for a quiet moment, and runs once.
func TestTheThresholdFlushWaitsForQuiet(t *testing.T) {
	f, llm := sweepFixture(t)
	sess := liveSession(f, 7, 150_000)
	f.h.sweeping.Store(true)

	f.h.sweepChat(7, time.Now()) // the turn only just ended
	if llm.calls != 0 {
		t.Fatalf("flushed %d times while the conversation was still warm", llm.calls)
	}
	f.h.sweepChat(7, time.Now().Add(flushQuiet+time.Second))
	if llm.calls != 1 || !sess.IsMemoryFlushed() {
		t.Fatalf("after %s of quiet: flushes=%d flushed=%v, want one", flushQuiet, llm.calls, sess.IsMemoryFlushed())
	}
	if sess.GetSessionID() == "" {
		t.Error("the threshold flush reset the session; it only saves notes")
	}
	f.h.sweepChat(7, time.Now().Add(time.Hour))
	if llm.calls != 1 {
		t.Errorf("the threshold flush ran again (%d)", llm.calls)
	}
}

// A session past max_context_tokens is rotated — after the chat has been
// quiet for a while, never under a conversation, and not at all unless asked.
func TestAnOversizedSessionIsRotatedOnlyWhenQuiet(t *testing.T) {
	f, llm := sweepFixture(t)
	sess := liveSession(f, 7, 480_000)
	sess.MarkMemoryFlushed() // its threshold flush is long done
	later := time.Now().Add(sizeRotateQuiet + time.Minute)

	f.h.sweepChat(7, later)
	if llm.calls != 0 || sess.GetSessionID() == "" {
		t.Fatal("rotated by size although max_context_tokens is not set")
	}

	f.h.cfg.Session.Reset.MaxContextTokens = 300_000
	f.h.sweepChat(7, time.Now().Add(time.Minute))
	if llm.calls != 0 || sess.GetSessionID() == "" {
		t.Fatal("rotated by size a minute after the last turn")
	}
	f.h.sweepChat(7, later)
	if llm.calls != 1 || sess.GetSessionID() != "" {
		t.Fatalf("an oversized, quiet session was not rotated (flushes=%d)", llm.calls)
	}
}

// A chat nobody has spoken in has no session to keep fresh, and looking must
// not create one.
func TestTheSweeperDoesNotInventSessions(t *testing.T) {
	f, _ := sweepFixture(t)
	f.h.noteChat(99)
	f.h.sweepChat(99, time.Now())
	if id := f.sess.ActiveSessionID(99); id != "" {
		t.Fatalf("sweeping an unknown chat created session %s", id)
	}
}

// A line that arrives while a turn runs goes into that turn, and is kept in
// the conversation's record where it was said — not appended after the reply
// as though it had come later.
func TestALineSentMidTurnIsHandedToTheTurnAndRecorded(t *testing.T) {
	midTurn := make(chan struct{})
	resume := make(chan struct{})
	llm := &funcClient{steer: func(*session.Session, string) bool { return true }}
	llm.send = func(_ int, _ context.Context, sess *session.Session, cb chat.StreamCallbacks) error {
		sess.SetSessionID("s1")
		cb.OnToolCall("Bash", `{"command":"deploy staging"}`)
		close(midTurn)
		<-resume
		cb.OnText("deployed to production")
		sess.IncrementMessages()
		return nil
	}
	f := newEngineFixture(t, llm, memory.Config{})
	sess := f.sess.Get(1)

	if f.h.SteerTurn(sess, "too early") {
		t.Fatal("steered a conversation with no turn in flight")
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := f.h.RunTurn(context.Background(), sess, 1, "m", "deploy to staging", &recordingSink{}); err != nil {
			t.Error(err)
		}
	}()
	<-midTurn
	if !f.h.SteerTurn(sess, "production, not staging") {
		t.Fatal("the running turn refused the line")
	}
	close(resume)
	<-done

	if len(llm.steered) != 1 || llm.steered[0] != "production, not staging" {
		t.Fatalf("the backend was handed %q", llm.steered)
	}
	msgs, err := f.h.messages.LoadHistory(sess.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range msgs {
		got = append(got, m.Role+":"+m.Content)
	}
	want := []string{"user:deploy to staging", "user:production, not staging", "assistant:deployed to production"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("history = %q, want %q", got, want)
	}
	if f.h.SteerTurn(sess, "after") {
		t.Fatal("steered a turn that had ended")
	}
}

// A memory flush runs on the conversation's session, but it is not the
// conversation: a line typed while it runs must wait for a turn, not be
// swallowed by the note-taking.
func TestAMemoryFlushIsNotSteered(t *testing.T) {
	inFlush := make(chan struct{})
	release := make(chan struct{})
	llm := &funcClient{steer: func(*session.Session, string) bool { return true }}
	llm.send = func(_ int, _ context.Context, sess *session.Session, cb chat.StreamCallbacks) error {
		close(inFlush)
		<-release
		cb.OnText("NO_REPLY")
		sess.IncrementMessages()
		return nil
	}
	f := newEngineFixture(t, llm, memory.Config{Enabled: true, FlushTimeout: 5 * time.Second})
	if err := f.h.memory.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	sess := liveSession(f, 7, 50_000)

	done := make(chan struct{})
	go func() { defer close(done); f.h.flushSession(7, sess, "test", "m") }()
	<-inFlush
	if f.h.SteerTurn(sess, "what about the tests?") {
		t.Error("a line typed during a memory flush was handed to the flush")
	}
	close(release)
	<-done
}

// A backend that cannot be steered leaves everything as it was.
func TestABackendWithoutSteeringQueuesAsBefore(t *testing.T) {
	f := newEngineFixture(t, &scriptedClient{}, memory.Config{})
	if f.h.SteerTurn(f.sess.Get(1), "hello") {
		t.Fatal("steered through a backend that has no Steer")
	}
}

// A flush that ran and failed is not retried by the sweeper. It used to be,
// every minute: a model turn on the whole session each time, with every
// incoming message waiting behind it. The rotation goes ahead without the
// notes, as the inline rotation always has.
func TestAFailedRotationFlushIsNotRetriedForever(t *testing.T) {
	llm := &funcClient{send: func(_ int, _ context.Context, _ *session.Session, _ chat.StreamCallbacks) error {
		return fmt.Errorf("claude error: You've hit your limit")
	}}
	f := newEngineFixture(t, llm, memory.Config{Enabled: true, SoftThresholdTokens: 100_000, FlushTimeout: 5 * time.Second})
	if err := f.h.memory.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	f.h.cfg.Session.Reset.DailyAt = "04:00"
	sess := liveSession(f, 7, 50_000)
	now := time.Now()
	morning := time.Date(now.Year(), now.Month(), now.Day(), 4, 1, 0, 0, now.Location()).AddDate(0, 0, 1)
	for i := 0; i < 10; i++ {
		f.h.sweepChat(7, morning.Add(time.Duration(i)*time.Minute))
	}
	if llm.calls != 1 {
		t.Fatalf("ten sweeps ran %d flush turns, want one attempt", llm.calls)
	}
	if sess.GetSessionID() != "" {
		t.Fatal("the session was left un-rotated after its flush failed")
	}
}

// The sweeper resets the session it flushed. A /new during the flush makes a
// different session the active one, and that one must be left alone.
func TestTheSweeperResetsTheSessionItFlushed(t *testing.T) {
	f, llm := sweepFixture(t)
	f.h.cfg.Session.Reset.DailyAt = "04:00"
	old := liveSession(f, 7, 50_000)
	var fresh *session.Session
	llm.send = func(_ int, _ context.Context, sess *session.Session, cb chat.StreamCallbacks) error {
		// Mid-flush, the person starts a new session.
		var err error
		if fresh, err = f.sess.NewSession(7); err != nil {
			return err
		}
		fresh.SetSessionID("s-fresh")
		cb.OnText("NO_REPLY")
		sess.IncrementMessages()
		return nil
	}
	f.h.sweepChat(7, time.Now().AddDate(0, 0, 2))
	if old.GetSessionID() != "" {
		t.Error("the flushed session was not reset")
	}
	if fresh == nil || fresh.GetSessionID() != "s-fresh" {
		t.Fatal("the session opened during the flush was wiped instead")
	}
}

// "cancel", then the new instruction straight after. The cancelled turn's
// process is still alive for a moment; the instruction must not be written
// into it and acknowledged as handed over. It waits for a turn of its own.
func TestACancelledTurnTakesNothingMore(t *testing.T) {
	midTurn := make(chan struct{})
	unwound := make(chan struct{})
	llm := &funcClient{steer: func(*session.Session, string) bool { return true }}
	llm.send = func(_ int, ctx context.Context, sess *session.Session, cb chat.StreamCallbacks) error {
		sess.SetSessionID("s1")
		cb.OnToolCall("Bash", `{"command":"long job"}`)
		close(midTurn)
		<-ctx.Done()
		<-unwound // the process takes a moment to die
		return ctx.Err()
	}
	f := newEngineFixture(t, llm, memory.Config{})
	sess := f.sess.Get(1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = f.h.RunTurn(context.Background(), sess, 1, "m", "a long job", &recordingSink{})
	}()
	<-midTurn
	sess.Cancel()
	if f.h.SteerTurn(sess, "do this instead") {
		t.Error("a line was handed to a turn that had just been cancelled")
	}
	close(unwound)
	<-done
}

// tgReply is a Telegram message sent in reply to message id of.
func tgReply(chatID int64, of int, text string) *tgbotapi.Message {
	return &tgbotapi.Message{
		Chat: &tgbotapi.Chat{ID: chatID}, Text: text,
		ReplyToMessage: &tgbotapi.Message{MessageID: of},
	}
}

// The yes is given where the question arrived: a reply to the notice. "ok"
// opens the gate once; anything else is a no, and is the reason the agent
// hears. A reply to anything else is none of the gate's business.
func TestAReplyToAnApprovalNoticeDecidesIt(t *testing.T) {
	f := newEngineFixture(t, &funcClient{}, memory.Config{})
	f.h.coord, f.h.agentID = f.cdb, "a1"
	f.h.queue = msgqueue.New(time.Hour, func(int64, string) {})
	t.Cleanup(f.h.queue.Close)
	now := time.Now()

	file := func(cmd string, notice int) *coord.Approval {
		t.Helper()
		a, _, _, err := f.cdb.CheckApproval("a1", "push to main", cmd, "", now, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.cdb.SetMeta(approvalNoticeKey("a1", notice), a.ID); err != nil {
			t.Fatal(err)
		}
		return a
	}

	if handled, _ := f.h.approvalAnswer(tgReply(1, 999, "ok")); handled {
		t.Fatal("a reply to some other message was taken as an approval")
	}

	yes := file("git push origin main", 101)
	handled, say := f.h.approvalAnswer(tgReply(1, 101, "OK."))
	if !handled || !strings.Contains(say, "Đã duyệt") {
		t.Fatalf("handled=%v say=%q", handled, say)
	}
	if _, allowed, _, _ := f.cdb.CheckApproval("a1", "push to main", "git push origin main", "", now.Add(time.Minute), 0); !allowed {
		t.Fatal("replying ok did not open the gate")
	}
	if got, _ := f.cdb.GetApproval(yes.ID); got.DecidedBy != coord.OwnerUserID {
		t.Errorf("decided by %q", got.DecidedBy)
	}

	no := file("git push --force origin main", 102)
	handled, say = f.h.approvalAnswer(tgReply(1, 102, "khoan, chưa review"))
	if !handled || !strings.Contains(say, "từ chối") {
		t.Fatalf("handled=%v say=%q", handled, say)
	}
	got, _ := f.cdb.GetApproval(no.ID)
	if got.State != coord.ApprovalDenied || got.Reason != "khoan, chưa review" {
		t.Fatalf("a hesitant reply left the request %s (%q) — only a clear yes may open the gate", got.State, got.Reason)
	}

	// Answered already: said so, not decided again.
	if handled, say := f.h.approvalAnswer(tgReply(1, 102, "ok")); !handled || !strings.Contains(say, "đã được trả lời") {
		t.Fatalf("a second answer: handled=%v say=%q", handled, say)
	}
}
