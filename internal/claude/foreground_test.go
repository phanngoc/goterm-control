package claude

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/session"
)

// Background work dies with the turn's process, so a turn must not start any.
func TestTurnsRunWithBackgroundTasksOff(t *testing.T) {
	t.Setenv("CLAUDE_CODE_DISABLE_BACKGROUND_TASKS", "")
	os.Unsetenv("CLAUDE_CODE_DISABLE_BACKGROUND_TASKS")
	fakeCLI(t, `{"type":"result","is_error":false,"result":""}`)
	// The fake records its environment next to its arguments.
	dir := filepath.Dir(lookPath(t))
	envFile := filepath.Join(dir, "env")
	script, _ := os.ReadFile(filepath.Join(dir, "claude"))
	os.WriteFile(filepath.Join(dir, "claude"), []byte(strings.Replace(string(script), "#!/bin/sh\n", "#!/bin/sh\nenv > "+envFile+"\n", 1)), 0o700)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := New("", nil).SendMessage(ctx, session.New(1), "m", "hi", "", chat.StreamCallbacks{}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(envFile)
	if !strings.Contains(string(b), "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1") {
		t.Error("the turn's CLI may start background work that dies with the turn")
	}
}

func lookPath(t *testing.T) string {
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if p := filepath.Join(d, "claude"); fileExists(p) {
			return p
		}
	}
	t.Fatal("fake claude not on PATH")
	return ""
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }
