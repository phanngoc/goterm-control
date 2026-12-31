package claude

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/session"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// The CLI reports a conversation's running total; a turn is charged its own
// share of it.
func TestLedgerChargesTheDifference(t *testing.T) {
	l := &costLedger{last: map[string]spent{}}
	u := func(in int) map[string]cliModelUsage { return map[string]cliModelUsage{"m": {InputTokens: in}} }
	step := func(name, id string, fresh bool, total float64, in int, est, want float64, wantIn int) {
		t.Helper()
		got, per := l.book(id, fresh, total, u(in), est)
		if !near(got, want) {
			t.Errorf("%s: cost %.4f, want %.4f", name, got, want)
		}
		if per["m"].InputTokens != wantIn {
			t.Errorf("%s: input %d, want %d", name, per["m"].InputTokens, wantIn)
		}
	}
	step("first turn", "a", true, 0.25, 100, 0.24, 0.25, 100)
	step("resumed", "a", false, 0.28, 130, 0.03, 0.03, 30)
	step("second result of the same process", "a", false, 0.30, 150, 0.02, 0.02, 20)
	// Gateway restarted: no last total, and 9.40 is not what this turn cost.
	step("unknown baseline", "b", false, 9.40, 9000, 0.40, 0.40, 0)
	step("then known again", "b", false, 9.90, 9500, 0.50, 0.50, 500)
	// Another thread in the folder took the CLI's saved total: it counts anew.
	step("counting afresh, lower", "b", false, 0.52, 500, 0.50, 0.52, 500)
	step("counting afresh, higher", "b", false, 0.80, 900, 0.79, 0.80, 900)
	step("no price", "c", false, 5, 1, 0, 0, 0)
}

func TestCompactionAndTurnsKeepOutOfEachOther(t *testing.T) {
	g := &sessionGate{turns: map[string]int{}, compacting: map[string]chan struct{}{}}
	leave, _, err := g.enter(context.Background(), "s")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := g.tryCompact("s"); ok {
		t.Fatal("compacted under a running turn")
	}
	leave()
	done, ok := g.tryCompact("s")
	if !ok {
		t.Fatal("refused an idle conversation")
	}
	if _, ok := g.tryCompact("s"); ok {
		t.Fatal("two compactions at once")
	}
	if other, _, err := g.enter(context.Background(), "other"); err != nil {
		t.Fatal(err)
	} else {
		other()
	}
	short, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := g.enter(short, "s"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a stopped turn kept waiting: %v", err)
	}
	in := make(chan struct{})
	go func() {
		leave, waited, _ := g.enter(context.Background(), "s")
		leave()
		if !waited {
			t.Error("the turn was not told it had waited")
		}
		close(in)
	}()
	select {
	case <-in:
		t.Fatal("a turn ran during the compaction")
	case <-time.After(30 * time.Millisecond):
	}
	done()
	select {
	case <-in:
	case <-time.After(2 * time.Second):
		t.Fatal("the turn never got its go")
	}
}

func TestSettingsKeepThePluginsHooks(t *testing.T) {
	if got := cliSettings("", 0); got != "" {
		t.Errorf("nothing to say, said %q", got)
	}
	if got := cliSettings(`{"hooks":{}}`, -1); got != `{"hooks":{}}` {
		t.Errorf("got %q", got)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(cliSettings(`{"hooks":{"PreToolUse":[1]}}`, 10000)), &m); err != nil {
		t.Fatal(err)
	}
	if m["bashOutputMaxChars"] != 10000.0 || m["hooks"] == nil {
		t.Errorf("got %v", m)
	}
}

const resumedInit = `echo '{"type":"system","subtype":"init","session_id":"s9","claude_code_version":"2.1.357"}'`

func resumedSession(id string) *session.Session {
	s := session.New(1)
	s.SetSessionID(id)
	s.SetProvider(ProviderName)
	return s
}

// /compact is answered by a result that names no message: the run ends on it
// all the same, and reports both sizes.
func TestCompactEndsOnItsResult(t *testing.T) {
	short(t, time.Second, 10*time.Second)
	notifyingCLI(t, `case "$*" in *disable-slash-commands*) exit 3;; esac
case "$first" in *'"content":"/compact"'*) ;; *) exit 4;; esac
`+resumedInit+`
echo '{"type":"system","subtype":"status","status":"compacting"}'
echo '{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"manual","pre_tokens":250000,"post_tokens":4000}}'
echo '{"type":"result","is_error":false,"result":"","total_cost_usd":7.5,"usage":{}}'`)
	c := New("sys", nil)
	sess := resumedSession("s-compact")
	start := time.Now()
	got, err := c.Compact(context.Background(), sess, "claude-opus-5-6", "", chat.StreamCallbacks{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Before != 250000 || got.After != 4000 {
		t.Errorf("got %+v", got)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("held open for %s", took)
	}
	if sess.LastContextTokens() != 4000 {
		t.Errorf("context = %d", sess.LastContextTokens())
	}
	// No last total to compare with: 250k read at 0.20 and 4k written at 20.
	if _, _, cost := sess.Usage(); !near(cost, 0.05+0.08) {
		t.Errorf("cost = %.4f, want 0.13 and never the conversation's 7.50", cost)
	}
}

func TestCompactThatDidNothingIsAnError(t *testing.T) {
	short(t, time.Second, 10*time.Second)
	notifyingCLI(t, resumedInit+`
echo '{"type":"result","is_error":false,"result":"Not enough messages to compact.","total_cost_usd":0.1}'`)
	if _, err := New("", nil).Compact(context.Background(), resumedSession("s-none"), "m", "", chat.StreamCallbacks{}); err == nil {
		t.Fatal("reported a compaction that did not happen")
	}
}

// A request's output is known when its response ends, not when it begins.
func TestGenerationOutputIsTheFinalCount(t *testing.T) {
	notifyingCLI(t, resumedInit+`
echo '{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":5,"output_tokens":2}}}'
echo '{"type":"stream_event","event":{"type":"message_delta","delta":{},"usage":{"output_tokens":640}}}'
echo '{"type":"result","is_error":false,"result":"hi","user_message_uuids":["'"$(uuid "$first")"'"]}'`)
	var out, metered int
	sess := resumedSession("s-out")
	sess.SetMeter(func(_ string, _, o, _, _, _ int) { metered += o })
	err := New("", nil).SendMessage(context.Background(), sess, "m", "go", "", chat.StreamCallbacks{
		OnTrace: func(ev chat.TraceEvent) {
			if ev.Kind == chat.TraceGenEnd {
				out = ev.Usage.Output
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out != 640 || metered != 640 {
		t.Errorf("traced %d, metered %d, want 640", out, metered)
	}
}

func TestDisallowedToolsAreOneArgument(t *testing.T) {
	got := economyArgs([]string{"Workflow", "ListAgents"})
	if strings.Join(got, " ") != "--disallowedTools=Workflow,ListAgents" {
		t.Errorf("got %q", got)
	}
	if economyArgs(nil) != nil {
		t.Error("an empty list must leave the flag out")
	}
}

// Typed by a person, "/compact" is a message: nothing tells them what it did.
func TestATypedCompactIsNotTheCommand(t *testing.T) {
	notifyingCLI(t, `case "$*" in *disable-slash-commands*) ;; *) exit 3;; esac
`+resumedInit+`
echo '{"type":"result","is_error":false,"result":"hi","user_message_uuids":["'"$(uuid "$first")"'"]}'`)
	if err := New("", nil).SendMessage(context.Background(), resumedSession("s-typed"), "m", "/compact", "", chat.StreamCallbacks{}); err != nil {
		t.Fatal(err)
	}
}

// A tool can finish while the response that asked for it is still asking for
// the next one. It is one request all the same.
func TestAToolFinishingEarlyDoesNotSplitTheRequest(t *testing.T) {
	notifyingCLI(t, resumedInit+`
echo '{"type":"stream_event","event":{"type":"message_start"}}'
echo '{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}],"usage":{"input_tokens":5,"output_tokens":2}}}'
echo '{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}'
echo '{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"tool_use","id":"t2","name":"Bash","input":{}}],"usage":{"input_tokens":5,"output_tokens":2}}}'
echo '{"type":"stream_event","event":{"type":"message_delta","delta":{},"usage":{"output_tokens":90}}}'
echo '{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"ok"}]}}'
echo '{"type":"result","is_error":false,"result":"hi","user_message_uuids":["'"$(uuid "$first")"'"]}'`)
	var starts, ends, out int
	err := New("", nil).SendMessage(context.Background(), resumedSession("s-early"), "m", "go", "", chat.StreamCallbacks{
		OnTrace: func(ev chat.TraceEvent) {
			switch ev.Kind {
			case chat.TraceGenStart:
				starts++
			case chat.TraceGenEnd:
				ends++
				out += ev.Usage.Output
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if starts != 1 || ends != 1 || out != 90 {
		t.Errorf("%d started, %d ended, %d output; want one request of 90", starts, ends, out)
	}
}
