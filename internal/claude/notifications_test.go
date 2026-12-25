package claude

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/session"
)

// Turns the CLI opens on its own (notifications.go in this file's name):
// a background task the model started reports back in a turn nobody typed, and
// that turn's result names no message. Measured against CLI 2.1.327.

// notifyingCLI installs a `claude` that runs body after reading the prompt. $first
// is the prompt line, uuid() pulls its uuid out. Like the real one it exits
// only when stdin closes.
func notifyingCLI(t *testing.T, body string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake CLI is a sh script")
	}
	dir := t.TempDir()
	script := `#!/bin/sh
uuid() { printf '%s' "$1" | sed -n 's/.*"uuid":"\([^"]*\)".*/\1/p'; }
read -r first
` + body + `
cat > /dev/null
`
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// short makes the waits of a held turn test-sized, restoring them afterwards.
func short(t *testing.T, grace, idle time.Duration) {
	t.Helper()
	g, i := exitGrace, idleWait
	exitGrace, idleWait = grace, idle
	t.Cleanup(func() { exitGrace, idleWait = g, i })
}

func runTurn(t *testing.T) (string, time.Duration, error) {
	t.Helper()
	return runTurnFor(t, 20*time.Second)
}

// runTurnFor runs one turn that is stopped after limit, as ■ Dừng would.
func runTurnFor(t *testing.T, limit time.Duration) (string, time.Duration, error) {
	t.Helper()
	c := New("", nil)
	sess := session.New(1)
	var out strings.Builder
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	start := time.Now()
	err := c.SendMessage(ctx, sess, "m", "go", "", chat.StreamCallbacks{
		OnText: func(s string) { out.WriteString(s) },
	})
	return out.String(), time.Since(start), err
}

const (
	initNew    = `echo '{"type":"system","subtype":"init","session_id":"s1","claude_code_version":"2.1.327"}'`
	ownResult  = `echo '{"type":"result","is_error":false,"result":"No response requested."}'`
	ourResult  = `echo '{"type":"result","is_error":false,"result":"ok","user_message_uuids":["'"$(uuid "$first")"'"]}'`
	agentOut   = `echo '{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","task_type":"local_agent"}]}'`
	agentsDone = `echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'`
	notified   = `echo '{"type":"system","subtype":"task_notification","task_id":"a1","status":"completed","summary":"PONG"}'`
)

func say(text string) string {
	return `echo '{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + text + `"}]}}'`
}

// The failure of t_0ff70794 (05/12): a resumed session first answered what it
// still had queued — a dead background agent's notification — in a turn of
// its own. Its result named no message; the turn read it as the answer,
// closed stdin and killed the CLI exitGrace later, mid-way through the real
// prompt. Twice, then the task failed as "empty-exhausted".
func TestATurnTheCLIOpensItselfDoesNotEndOurs(t *testing.T) {
	short(t, 300*time.Millisecond, time.Minute)
	notifyingCLI(t, initNew+"\n"+ownResult+"\nsleep 1.5\n"+say("real answer")+"\n"+ourResult)
	got, _, err := runTurn(t)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "real answer") {
		t.Fatalf("reply = %q: the turn ended on the CLI's own result and lost the answer", got)
	}
}

// The model starts a review agent in the background and ends its turn to wait
// for it. Closing stdin there makes the CLI exit and the agent die with it;
// the turn must stay open until the agent reports back and that is answered.
func TestATurnWaitsForTheAgentsItStarted(t *testing.T) {
	short(t, 300*time.Millisecond, time.Minute)
	notifyingCLI(t, initNew+"\n"+agentOut+"\n"+say("waiting for the review")+"\n"+ourResult+
		"\nsleep 1.5\n"+agentsDone+"\n"+notified+"\n"+say("the review says PONG")+"\n"+ownResult)
	got, took, err := runTurn(t)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "the review says PONG") {
		t.Fatalf("reply = %q: the agent's report was cut off", got)
	}
	if took > 5*time.Second {
		t.Fatalf("took %v: the turn did not end once the report was answered", took)
	}
}

// A notification the CLI folded into our own turn gets no turn of its own:
// with nothing more coming, a quiet CLI lets the turn go.
func TestANotificationFoldedIntoTheTurnDoesNotHoldItForever(t *testing.T) {
	short(t, 300*time.Millisecond, 500*time.Millisecond)
	notifyingCLI(t, initNew+"\n"+notified+"\n"+say("answer")+"\n"+ourResult)
	got, took, err := runTurn(t)
	if err != nil {
		t.Fatal(err)
	}
	if got != "answer" {
		t.Fatalf("reply = %q", got)
	}
	if took > 4*time.Second {
		t.Fatalf("took %v: a quiet CLI held the turn open", took)
	}
}

// An agent still out holds the turn until it reports or a person stops the
// turn: there is no time after which it is left behind.
func TestAnAgentStillOutHoldsTheTurnUntilStopped(t *testing.T) {
	short(t, 300*time.Millisecond, 200*time.Millisecond)
	notifyingCLI(t, initNew+"\n"+agentOut+"\n"+say("waiting")+"\n"+ourResult)
	got, took, _ := runTurnFor(t, 2*time.Second)
	if took < 1900*time.Millisecond {
		t.Fatalf("the turn ended after %v with an agent still out", took)
	}
	if got != "waiting" {
		t.Fatalf("reply = %q", got)
	}
}

// A CLI that does not name what its results answer keeps the old reading:
// a result is the answer, and the turn ends on it.
func TestACLIThatDoesNotNameAnswersStillEnds(t *testing.T) {
	short(t, 300*time.Millisecond, time.Minute)
	notifyingCLI(t, `echo '{"type":"system","subtype":"init","session_id":"s1"}'`+"\n"+say("answer")+"\n"+ownResult)
	got, took, err := runTurn(t)
	if err != nil {
		t.Fatal(err)
	}
	if got != "answer" || took > 3*time.Second {
		t.Fatalf("reply = %q after %v", got, took)
	}
}

func TestVersionAtLeast(t *testing.T) {
	for v, want := range map[string]bool{
		"2.1.327": true, "2.1.328": true, "2.2.0": true, "3.0.0": true,
		"2.1.326": false, "2.0.999": false, "1.9.9": false, "": false, "2.1": false,
		"2.1.327-beta": true,
	} {
		if got := versionAtLeast(v, namesAnswersSince); got != want {
			t.Errorf("versionAtLeast(%q) = %v, want %v", v, got, want)
		}
	}
}
