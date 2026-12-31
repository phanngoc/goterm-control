package claude

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
)

func TestExploreRunsOnTheCheaperModelOnly(t *testing.T) {
	args := exploreArgs("claude-haiku-5-5", "claude-opus-5-6")
	if len(args) != 2 || args[0] != "--agents" {
		t.Fatalf("got %q", args)
	}
	var def map[string]struct {
		Model string   `json:"model"`
		Tools []string `json:"tools"`
	}
	if err := json.Unmarshal([]byte(args[1]), &def); err != nil {
		t.Fatal(err)
	}
	e := def[exploreAgent]
	if e.Model != "claude-haiku-5-5" {
		t.Errorf("model %q", e.Model)
	}
	for _, tool := range e.Tools {
		if tool == "Edit" || tool == "Write" || tool == "Agent" {
			t.Errorf("a read-only agent was given %s", tool)
		}
	}
	for _, c := range [][2]string{
		{"", "claude-opus-5-6"}, {"inherit", "claude-opus-5-6"},
		{"claude-sonnet-5-6", "claude-sonnet-5-6"}, {"claude-sonnet-5-6", "claude-haiku-5-5"},
		{"claude-sonnet-5-6", "some-model"},
	} {
		if got := exploreArgs(c[0], c[1]); got != nil {
			t.Errorf("%v: the CLI's own Explore should run, got %q", c, got)
		}
	}
}

// The turn gets both the definition and the words that send work to it.
func TestATurnIsToldAboutExplore(t *testing.T) {
	short(t, time.Second, 10*time.Second)
	notifyingCLI(t, `case "$*" in *--agents*claude-haiku-5-5*) ;; *) exit 3;; esac
case "$*" in *"Reading through a subagent"*) ;; *) exit 4;; esac
`+resumedInit+`
echo '{"type":"result","is_error":false,"result":"hi","user_message_uuids":["'"$(uuid "$first")"'"]}'`)
	c := New("sys", nil)
	c.SetExploreModel("claude-haiku-5-5")
	if err := c.SendMessage(context.Background(), resumedSession(""), "claude-opus-5-6", "go", "", chat.StreamCallbacks{}); err != nil {
		t.Fatal(err)
	}
}

// A room turn leaves out what its conversation was already told. One that had
// to wait for a compaction says it all: the summary may have dropped it.
func TestATurnThatWaitedForACompactionSaysEverything(t *testing.T) {
	short(t, time.Second, 10*time.Second)
	notifyingCLI(t, `case "$first" in *"question + everything"*) ;; *) exit 3;; esac
`+resumedInit+`
echo '{"type":"result","is_error":false,"result":"hi","user_message_uuids":["'"$(uuid "$first")"'"]}'`)
	sess := resumedSession("s-waited")
	sess.SetFreshPrompt("question + everything")
	done, ok := gate.tryCompact("s-waited")
	if !ok {
		t.Fatal("refused an idle conversation")
	}
	time.AfterFunc(50*time.Millisecond, done)
	if err := New("sys", nil).SendMessage(context.Background(), sess, "m", "question", "", chat.StreamCallbacks{}); err != nil {
		t.Fatal(err)
	}
}
