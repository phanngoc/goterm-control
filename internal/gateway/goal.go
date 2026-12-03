package gateway

import (
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
)

// /goal in a room (bot/goal.go runs it). A line like "@bomclaw /goal the
// tests pass" sets a goal on the thread's conversation: the agent works on it
// turn after turn, a judge checks the condition after each, and the thread
// shows every verdict.

// goalLine is the /goal command in a room line, with the @mentions in front of
// it taken off. False when the line is not one.
func goalLine(body string) (string, bool) {
	t := strings.TrimSpace(body)
	for strings.HasPrefix(t, "@") {
		i := strings.IndexAny(t, " \n\t")
		if i < 0 {
			return "", false
		}
		t = strings.TrimSpace(t[i:])
	}
	if _, ok := chat.ParseGoal(t); !ok {
		return "", false
	}
	return t, true
}

// defaultGoalTimeout bounds a room's /goal when the config says nothing.
const defaultGoalTimeout = 2 * time.Hour

// turnTimeout is how long one room turn may run.
func (w *MentionWatcher) turnTimeout(goal bool) time.Duration {
	if !goal {
		return mentionTurnTimeout
	}
	if w.deps.GoalTimeout > 0 {
		return w.deps.GoalTimeout
	}
	return defaultGoalTimeout
}
