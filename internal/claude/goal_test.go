package claude

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/session"
)

// The flag that keeps the operator's skills out of agent turns also refuses
// /goal. The turn that sets a goal is the one turn without it.
func TestOnlyTheGoalTurnLiftsTheSlashCommandFlag(t *testing.T) {
	argsFile := fakeCLI(t, `{"type":"result","is_error":false,"result":""}`)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	for _, tc := range []struct {
		text    string
		allowed bool
	}{
		{"/goal the tests pass", true},
		{"hello", false},
		{"/goal", false}, // status is answered by GoalCommand, never a turn
	} {
		if err := New("", nil).SendMessage(ctx, session.New(1), "m", tc.text, "", chat.StreamCallbacks{}); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(argsFile)
		disabled := strings.Contains(string(b), "--disable-slash-commands")
		if disabled == tc.allowed {
			t.Errorf("%q: --disable-slash-commands present = %v, want %v", tc.text, disabled, !tc.allowed)
		}
	}
}

// A "not met yet" verdict, in the shape CLI 2.1.327 printed it, reaches the
// turn; and the judge's tokens are told apart from the agent's.
func TestAGoalVerdictReachesTheTurn(t *testing.T) {
	fakeCLI(t,
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Goal set: steps.txt has a, b, c"}]},"parent_tool_use_id":null}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"I added a."}]},"parent_tool_use_id":null}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"Stop hook feedback:\n[steps.txt has a, b, c]: steps.txt currently contains only 'a'; b and c are missing."}]},"parent_tool_use_id":null,"isSynthetic":true}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Added b and c."}]},"parent_tool_use_id":null}`,
		`{"type":"result","is_error":false,"result":"Added b and c.","usage":{"input_tokens":6,"cache_creation_input_tokens":8737,"cache_read_input_tokens":47943,"output_tokens":776},"modelUsage":{"claude-haiku-5-5":{"inputTokens":10,"outputTokens":1064,"cacheReadInputTokens":47943,"cacheCreationInputTokens":15761}}}`,
	)
	var verdicts []string
	var judgeIn, judgeOut int
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err := New("", nil).SendMessage(ctx, session.New(1), "m", "/goal steps.txt has a, b, c", "", chat.StreamCallbacks{
		OnGoalVerdict: func(r string) { verdicts = append(verdicts, r) },
		OnGoalUsage:   func(in, out int) { judgeIn, judgeOut = in, out },
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"steps.txt currently contains only 'a'; b and c are missing."}
	if !slices.Equal(verdicts, want) {
		t.Fatalf("verdicts = %q, want %q", verdicts, want)
	}
	// 10+47943+15761 − (6+47943+8737) = 7028 in; 1064 − 776 = 288 out.
	if judgeIn != 7028 || judgeOut != 288 {
		t.Errorf("judge usage = %d in / %d out, want 7028 / 288", judgeIn, judgeOut)
	}
}

func TestGoalFeedback(t *testing.T) {
	for in, want := range map[string]string{
		"Stop hook feedback:\n[x]: Condition not met: y": "y",
		"Stop hook feedback:\n[a [b]]: because":          "because",
	} {
		if got, ok := goalFeedback(in); !ok || got != want {
			t.Errorf("goalFeedback(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"hello", "Stop hook feedback:\nsomething else"} {
		if _, ok := goalFeedback(in); ok {
			t.Errorf("goalFeedback(%q) read a verdict out of a line that has none", in)
		}
	}
}

// A met verdict prints nothing on stdout; the CLI's own transcript has it.
func TestLastGoalVerdictReadsTheCLITranscript(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	proj := filepath.Join(dir, "projects", "-tmp-work")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	lines := strings.Join([]string{
		`{"type":"attachment","attachment":{"type":"goal_status","met":false,"sentinel":true,"condition":"c"}}`,
		`{"type":"user","message":{"role":"user","content":"unrelated"}}`,
		`{"type":"attachment","attachment":{"type":"goal_status","met":false,"condition":"c","reason":"not yet"}}`,
		`{"type":"attachment","attachment":{"type":"goal_status","met":true,"condition":"c","reason":"all three lines are there"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(proj, "sid-1.jsonl"), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	sess := session.New(1)
	sess.SetSessionID("sid-1")
	v, ok := New("", nil).LastGoalVerdict(sess)
	if !ok || !v.Met || v.Reason != "all three lines are there" {
		t.Fatalf("LastGoalVerdict = %+v, %v; want the met verdict", v, ok)
	}
	// A goal set after that one has no verdict yet: the earlier "met" is
	// not its verdict.
	f, _ := os.OpenFile(filepath.Join(proj, "sid-1.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"type":"attachment","attachment":{"type":"goal_status","met":false,"sentinel":true,"condition":"d"}}` + "\n")
	f.Close()
	if v, ok := New("", nil).LastGoalVerdict(sess); ok {
		t.Fatalf("a new goal inherited the old goal's verdict: %+v", v)
	}
	sess.SetSessionID("sid-unknown")
	if _, ok := New("", nil).LastGoalVerdict(sess); ok {
		t.Error("a conversation with no transcript produced a verdict")
	}
}

func TestGoalCommandAnswersWithoutATurn(t *testing.T) {
	argsFile := fakeCLI(t,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Goal active: c (not yet evaluated)"}]},"parent_tool_use_id":null}`,
		`{"type":"result","is_error":false,"num_turns":0,"result":"Goal active: c (not yet evaluated)"}`,
	)
	sess := session.New(1)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c := New("", nil)
	if got, err := c.GoalCommand(ctx, sess, "m", "/goal"); err != nil || got != "" {
		t.Fatalf("a session the CLI never saw: %q, %v; want no goal and no call", got, err)
	}
	sess.SetSessionID("sid-1")
	got, err := c.GoalCommand(ctx, sess, "m", "/goal")
	if err != nil || got != "Goal active: c (not yet evaluated)" {
		t.Fatalf("GoalCommand = %q, %v", got, err)
	}
	b, _ := os.ReadFile(argsFile)
	args := string(b)
	if strings.Contains(args, "--disable-slash-commands") || !strings.Contains(args, "--resume sid-1") {
		t.Errorf("args = %s; want the session resumed with slash commands allowed", args)
	}
	if sess.GetMessageCount() != 0 {
		t.Error("a /goal command counted as a turn")
	}
}
