package claude

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/session"
)

// steerableCLI is a `claude` that behaves like the real one on stream-json
// input, as far as steering is concerned: it starts a tool on the first
// message, reads a second message while that "runs", answers both in one
// result that names them, and exits when stdin is closed. Every message it
// reads is appended to the returned file.
func steerableCLI(t *testing.T, afterResult string) (inbox string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake CLI is a sh script")
	}
	dir := t.TempDir()
	inbox = filepath.Join(dir, "inbox")
	script := `#!/bin/sh
uuid() { printf '%s' "$1" | sed -n 's/.*"uuid":"\([^"]*\)".*/\1/p'; }
text() { printf '%s' "$1" | sed -n 's/.*"content":"\(.*\)"}}$/\1/p'; }
read -r first
text "$first" >> ` + inbox + `; echo >> ` + inbox + `
echo '{"type":"system","subtype":"init","session_id":"s1"}'
echo '{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"sleep 6"}}]}}'
read -r second
text "$second" >> ` + inbox + `; echo >> ` + inbox + `
echo '{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}'
echo '{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"did both: '"$(text "$second")"'"}]}}'
echo '{"type":"result","is_error":false,"result":"ok","user_message_uuids":["'"$(uuid "$first")"'","'"$(uuid "$second")"'"]}'
` + afterResult + `
cat > /dev/null
`
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return inbox
}

// What a person types while the agent works reaches the turn that is running,
// instead of waiting for it to finish the job as first asked.
func TestAMessageSentMidTurnReachesTheRunningTurn(t *testing.T) {
	inbox := steerableCLI(t, "")
	c := New("", nil)
	sess := session.New(1)

	if c.Steer(sess, "too early") {
		t.Fatal("steered a session with no turn in flight")
	}

	var out strings.Builder
	var mu sync.Mutex
	steered := make(chan bool, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := c.SendMessage(ctx, sess, "m", "deploy to staging", "", chat.StreamCallbacks{
		OnText: func(s string) { mu.Lock(); out.WriteString(s); mu.Unlock() },
		OnToolCall: func(name, input string) {
			// The agent is busy in a tool. The person changes their mind.
			steered <- c.Steer(sess, "wait - production, not staging")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !<-steered {
		t.Fatal("Steer refused a turn that was mid-tool")
	}
	if got := out.String(); got != "did both: wait - production, not staging" {
		t.Fatalf("answer = %q, want the one that had read the correction", got)
	}
	got, _ := os.ReadFile(inbox)
	if string(got) != "deploy to staging\nwait - production, not staging\n" {
		t.Fatalf("the CLI read:\n%s", got)
	}
	// The turn is over: its process is gone and nothing is left to steer.
	if c.Steer(sess, "one more thing") {
		t.Fatal("steered a turn that had already finished")
	}
}

// A message that arrives after the model's last step is answered by a further
// turn in the same process, and SendMessage waits for that answer rather than
// returning with a message written and never read.
func TestAMessageSentAfterTheLastStepIsStillAnswered(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake CLI is a sh script")
	}
	dir := t.TempDir()
	// Two results: the first answers only the first message; the second
	// message is read afterwards and gets a result of its own.
	script := `#!/bin/sh
uuid() { printf '%s' "$1" | sed -n 's/.*"uuid":"\([^"]*\)".*/\1/p'; }
read -r first
echo '{"type":"system","subtype":"init","session_id":"s1"}'
echo '{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"x"}}]}}'
read -r second
echo '{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"first answer"}]}}'
echo '{"type":"result","is_error":false,"result":"ok","user_message_uuids":["'"$(uuid "$first")"'"]}'
echo '{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"second answer"}]}}'
echo '{"type":"result","is_error":false,"result":"ok","user_message_uuids":["'"$(uuid "$second")"'"]}'
cat > /dev/null
`
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	c := New("", nil)
	sess := session.New(1)
	var out strings.Builder
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := c.SendMessage(ctx, sess, "m", "one", "", chat.StreamCallbacks{
		OnText:     func(s string) { out.WriteString(s) },
		OnToolCall: func(string, string) { c.Steer(sess, "two") },
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "first answer\n\nsecond answer" {
		t.Fatalf("answers = %q, want both, apart", got)
	}
}

// Once its last answer is in, a CLI that fails to exit is not the turn's
// problem: the turn has its answer, and must not report a kill as a failure.
func TestACLIThatLingersAfterItsAnswerDoesNotFailTheTurn(t *testing.T) {
	steerableCLI(t, "exit 143")
	c := New("", nil)
	sess := session.New(1)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := c.SendMessage(ctx, sess, "m", "go", "", chat.StreamCallbacks{
		OnToolCall: func(string, string) { c.Steer(sess, "and this") },
	})
	if err != nil {
		t.Fatalf("a non-zero exit after the final result failed the turn: %v", err)
	}
}

// The launch asks for stream-json on the way in as well as out; without it
// stdin is a prompt, not a conversation.
func TestTurnsAreLaunchedWithStreamingInput(t *testing.T) {
	args := strings.Join(buildArgs("m", "", true, ""), " ")
	if !strings.Contains(args, "--input-format stream-json") {
		t.Fatalf("args = %s", args)
	}
}

// With stdin open the CLI treats this process as its host, and would wait on
// it to answer a permission prompt. Nobody answers those here, so none may be
// asked.
func TestNoPromptCanWaitOnAHostThatIsNotThere(t *testing.T) {
	args := strings.Join(buildArgs("m", "", true, ""), " ")
	if !strings.Contains(args, "--permission-prompts none") {
		t.Fatalf("args = %s", args)
	}
}

// A line the person was told had been handed to the turn must not vanish
// because that attempt died: the attempt that replaces it carries the line.
func TestASteeredLineSurvivesTheAttemptDying(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake CLI is a sh script")
	}
	dir := t.TempDir()
	prompts := filepath.Join(dir, "prompts")
	marker := filepath.Join(dir, "died-once")
	// First run: start a tool, read the steered line, then get killed before
	// answering. Second run: answer whatever prompt it was given.
	script := `#!/bin/sh
text() { printf '%s' "$1" | sed -n 's/.*"content":"\(.*\)"}}$/\1/p'; }
read -r first
text "$first" >> ` + prompts + `; echo >> ` + prompts + `
echo '{"type":"system","subtype":"init","session_id":"s1"}'
if [ ! -f ` + marker + ` ]; then
  touch ` + marker + `
  echo '{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"x"}}]}}'
  read -r second
  exit 143
fi
echo '{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}'
echo '{"type":"result","is_error":false,"result":"ok"}'
cat > /dev/null
`
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	c := New("", nil)
	sess := session.New(1)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	steered := false
	err := c.SendMessage(ctx, sess, "m", "deploy to staging", "", chat.StreamCallbacks{
		OnToolCall: func(string, string) {
			if !steered {
				steered = c.Steer(sess, "production, not staging")
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !steered {
		t.Fatal("the first attempt refused the line")
	}
	got, _ := os.ReadFile(prompts)
	lines := strings.Split(strings.TrimSpace(string(got)), "\n")
	if len(lines) < 2 {
		t.Fatalf("the turn was not retried:\n%s", got)
	}
	retry := strings.Join(lines[1:], "\n")
	if !strings.Contains(retry, "production, not staging") {
		t.Fatalf("the retry was launched without the line the person had added:\n%s", retry)
	}
}
