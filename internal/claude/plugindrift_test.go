package claude

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/plugins"
	"github.com/ngocp/goterm-control/internal/session"
	"github.com/ngocp/goterm-control/internal/skills"
)

// A resumed conversation replays the prompt it began with, while the MCP
// servers are this turn's. Turning a plugin on for the project between two
// turns must reach the conversation as a note on its next message — once.
func TestAResumedTurnIsToldItsPluginsChanged(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture requires POSIX")
	}
	dir := t.TempDir()
	stdinFile := filepath.Join(dir, "stdin")
	script := "#!/bin/sh\nhead -n1 > " + stdinFile + "\ncat <<'JSONL'\n" +
		`{"type":"system","subtype":"init","session_id":"s-1"}` + "\n" +
		`{"type":"result","is_error":false,"result":""}` + "\nJSONL\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ws := t.TempDir()
	plugin := func(name string) *plugins.Plugin {
		return &plugins.Plugin{Manifest: plugins.Manifest{Name: name}, Kind: plugins.KindPlugin, Status: plugins.Active,
			SkillList: []skills.Skill{{Name: name, Path: "/s/" + name + "/SKILL.md"}}}
	}
	current := &plugins.Kit{AgentWorkspace: ws, Plugins: []*plugins.Plugin{plugin("wiki")}}
	c := New("", nil)
	c.plugins = func(string) *plugins.Kit { return current }
	sess := session.New(1)
	stdin := func() string {
		t.Helper()
		send(t, c, sess, chat.StreamCallbacks{})
		b, err := os.ReadFile(stdinFile)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	if got := stdin(); strings.Contains(got, "[system]") {
		t.Fatalf("a new conversation's prompt is written from its kit; no note: %s", got)
	}
	if sess.GetSessionID() != "s-1" {
		t.Fatalf("session id = %q", sess.GetSessionID())
	}
	if got := stdin(); strings.Contains(got, "[system]") {
		t.Fatalf("nothing changed, nothing said: %s", got)
	}

	current = &plugins.Kit{AgentWorkspace: ws, Plugins: []*plugins.Plugin{plugin("publish"), plugin("wiki")}}
	got := stdin()
	if !strings.Contains(got, "now loaded: publish") || !strings.Contains(got, "/s/publish/SKILL.md") {
		t.Fatalf("the change did not reach the resumed conversation: %s", got)
	}
	if got := stdin(); strings.Contains(got, "[system]") {
		t.Fatalf("said once: %s", got)
	}
}
