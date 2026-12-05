package claude

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/session"
)

// fakeCLI puts a `claude` on PATH that records its arguments and prints the
// given stream-json lines. The lines in these tests are the shapes CLI 2.1.327
// printed for a real turn (trimmed), not shapes guessed from documentation.
func fakeCLI(t *testing.T, lines ...string) (argsFile string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture requires POSIX")
	}
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	var script strings.Builder
	script.WriteString("#!/bin/sh\necho \"$@\" > " + argsFile + "\ncat <<'JSONL'\n")
	for _, l := range lines {
		script.WriteString(l + "\n")
	}
	script.WriteString("JSONL\n")
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script.String()), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argsFile
}

func send(t *testing.T, c *Client, sess *session.Session, cb chat.StreamCallbacks) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := c.SendMessage(ctx, sess, "test", "hi", "", cb); err != nil {
		t.Fatal(err)
	}
}

// The answer used to arrive a block at a time: a person watched "Thinking…"
// until a whole paragraph was finished, although the CLI had been printing its
// deltas all along. Each delta is handed on as it comes, and the finished
// block that follows it is not said a second time.
func TestTheAnswerStreamsAsItIsWritten(t *testing.T) {
	fakeCLI(t,
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"stream_event","event":{"type":"message_start"},"parent_tool_use_id":null,"ttft_ms":412}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text"}},"parent_tool_use_id":null}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"The `+"`"+`echo hi`+"`"+` "}},"parent_tool_use_id":null}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"command ran."}},"parent_tool_use_id":null}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"The `+"`"+`echo hi`+"`"+` command ran."}]},"parent_tool_use_id":null}`,
		`{"type":"stream_event","event":{"type":"content_block_stop","index":0},"parent_tool_use_id":null}`,
		// A second block in the same turn starts clean.
		`{"type":"stream_event","event":{"type":"content_block_start","index":1,"content_block":{"type":"text"}},"parent_tool_use_id":null}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":" Nothing else."}},"parent_tool_use_id":null}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":" Nothing else."}]},"parent_tool_use_id":null}`,
		`{"type":"result","is_error":false,"result":"ok"}`,
	)

	var chunks []string
	send(t, New("", nil), session.New(1), chat.StreamCallbacks{
		OnText: func(s string) { chunks = append(chunks, s) },
	})
	want := []string{"The `echo hi` ", "command ran.", " Nothing else."}
	if !slices.Equal(chunks, want) {
		t.Fatalf("text chunks = %q, want the deltas and nothing twice: %q", chunks, want)
	}
}

// A subagent the model starts writes its own answer, which is the model's
// business: only its tool calls are part of this conversation. Its deltas must
// not be spliced into the reply the person is reading.
func TestASubagentsDraftIsNotTheAnswer(t *testing.T) {
	fakeCLI(t,
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text"}},"parent_tool_use_id":"toolu_1"}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"subagent notes"}},"parent_tool_use_id":"toolu_1"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"subagent notes"}]},"parent_tool_use_id":"toolu_1"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"the real answer"}]},"parent_tool_use_id":null}`,
		`{"type":"result","is_error":false,"result":"ok"}`,
	)
	var text strings.Builder
	send(t, New("", nil), session.New(1), chat.StreamCallbacks{OnText: func(s string) { text.WriteString(s) }})
	if text.String() != "the real answer" {
		t.Fatalf("text = %q, want only the conversation's own answer", text.String())
	}
}

// The size of a conversation is what its latest call carried. The result
// line's usage is summed over every call of the turn, so two calls on a 23k
// context read as 46k — and the "context is large, save notes now" flush fired
// on the first turn of every session, then never again when it mattered.
func TestContextSizeIsTheLastCallNotTheTurnsSum(t *testing.T) {
	fakeCLI(t,
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"echo hi"}}],"usage":{"input_tokens":2,"cache_read_input_tokens":20443,"cache_creation_input_tokens":2256,"output_tokens":16}},"parent_tool_use_id":null}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"hi"}]}}`,
		// A subagent's call is its own context, not this conversation's.
		`{"type":"assistant","message":{"role":"assistant","content":[],"usage":{"input_tokens":9,"cache_read_input_tokens":900000,"cache_creation_input_tokens":0,"output_tokens":1}},"parent_tool_use_id":"toolu_9"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":2,"cache_read_input_tokens":22699,"cache_creation_input_tokens":108,"output_tokens":2}},"parent_tool_use_id":null}`,
		`{"type":"result","is_error":false,"result":"done","usage":{"input_tokens":4,"cache_read_input_tokens":43142,"cache_creation_input_tokens":2364,"output_tokens":120}}`,
	)
	sess := session.New(1)
	send(t, New("", nil), sess, chat.StreamCallbacks{})
	if got, want := sess.LastContextTokens(), 2+22699+108; got != want {
		t.Fatalf("context = %d tokens, want the last call's %d (the turn's sum is %d)", got, want, 4+43142+2364)
	}
}

// A CLI that reports no usage per call still leaves the turn's sum to go on.
func TestContextSizeFallsBackToTheTurnsSum(t *testing.T) {
	fakeCLI(t,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`,
		`{"type":"result","is_error":false,"result":"done","usage":{"input_tokens":4,"cache_read_input_tokens":100,"cache_creation_input_tokens":6,"output_tokens":1}}`,
	)
	sess := session.New(1)
	send(t, New("", nil), sess, chat.StreamCallbacks{})
	if got := sess.LastContextTokens(); got != 110 {
		t.Fatalf("context = %d, want the result line's 110 when nothing better was reported", got)
	}
}

// Where the seconds before the first visible output go: the CLI coming up,
// then the model's first token. Both are reported once, in order, so a trace
// can show them instead of one unexplained gap.
func TestStartUpPhasesAreReported(t *testing.T) {
	fakeCLI(t,
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"system","subtype":"status","status":"requesting"}`,
		`{"type":"stream_event","event":{"type":"message_start"},"parent_tool_use_id":null,"ttft_ms":412}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"a"}]}}`,
		`{"type":"stream_event","event":{"type":"message_start"},"parent_tool_use_id":null,"ttft_ms":300}`,
		`{"type":"result","is_error":false,"result":"a"}`,
	)
	type seen struct {
		name, note string
		d          time.Duration
	}
	var phases []seen
	send(t, New("", nil), session.New(1), chat.StreamCallbacks{
		OnPhase: func(name string, start, end time.Time, note string) {
			phases = append(phases, seen{name, note, end.Sub(start)})
		},
	})
	if len(phases) != 2 || phases[0].name != chat.PhaseCLIStart || phases[1].name != chat.PhaseFirstToken {
		t.Fatalf("phases = %+v, want cli-start then first-token, once each", phases)
	}
	if phases[1].note != "ttft_ms=412" {
		t.Errorf("first-token note = %q, want the CLI's own figure for the first call", phases[1].note)
	}
	for _, p := range phases {
		if p.d < 0 {
			t.Errorf("%s ran backwards: %s", p.name, p.d)
		}
	}
}

// The operator's own Claude Code setup — their CLAUDE.md, hooks, plugins —
// belongs to their interactive sessions. An agent turn names the settings
// files it wants, and says what effort to run at instead of inheriting it.
func TestOperatorSettingsStayOutOfAgentTurns(t *testing.T) {
	argsFile := fakeCLI(t, `{"type":"result","is_error":false,"result":""}`)

	c := New("", nil)
	c.SetIsolation("project,local", "xhigh")
	send(t, c, session.New(1), chat.StreamCallbacks{})
	args, _ := os.ReadFile(argsFile)
	for _, want := range []string{"--setting-sources project,local", "--effort xhigh"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("CLI not launched with %q: %s", want, args)
		}
	}

	// Unset leaves the CLI's defaults alone, for an install that wants them.
	send(t, New("", nil), session.New(1), chat.StreamCallbacks{})
	args, _ = os.ReadFile(argsFile)
	for _, flag := range []string{"--setting-sources", "--effort"} {
		if strings.Contains(string(args), flag) {
			t.Errorf("%s passed although nothing was configured: %s", flag, args)
		}
	}
}

// Memory goes to the CLI on a resumed session too. The CLI ignores it while it
// replays the prompt it recorded — and uses it the moment a compaction makes
// it render the prompt again.
func TestMemoryIsOfferedOnResumeForTheNextCompaction(t *testing.T) {
	argsFile := fakeCLI(t, `{"type":"result","is_error":false,"result":""}`)
	sess := session.New(1)
	sess.SetSessionID("11111111-1111-1111-1111-111111111111")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := New("base prompt", nil).SendMessage(ctx, sess, "test", "hi", "\n\n## Memory\nowner prefers pnpm", chat.StreamCallbacks{}); err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(argsFile)
	if !strings.Contains(string(args), "--resume 11111111") || !strings.Contains(string(args), "owner prefers pnpm") {
		t.Fatalf("a resumed turn was launched without the memory it was given: %s", args)
	}
}

// When a stream breaks, the CLI falls back to a whole response, and the block
// that arrives is not a continuation of the deltas already handed on. The
// block is the answer: it must reach the person in full, whatever fragment
// was shown before it.
func TestABlockThatIsNotWhatWasStreamedIsStillDelivered(t *testing.T) {
	fakeCLI(t,
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text"}},"parent_tool_use_id":null}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello wor"}},"parent_tool_use_id":null}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Here is the complete answer."}]},"parent_tool_use_id":null}`,
		`{"type":"result","is_error":false,"result":"Here is the complete answer."}`,
	)
	var text strings.Builder
	send(t, New("", nil), session.New(1), chat.StreamCallbacks{OnText: func(s string) { text.WriteString(s) }})
	if !strings.HasSuffix(text.String(), "Here is the complete answer.") {
		t.Fatalf("the answer was lost: the person saw %q", text.String())
	}
}
