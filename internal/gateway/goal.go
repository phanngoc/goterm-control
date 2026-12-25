package gateway

import (
	"context"
	"strings"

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

// turnContext is what a room turn runs in: canceled with a cause by a person
// or the credit cap, and otherwise with no deadline — a turn runs until it is
// done. A /goal is the one exception, and only when claude.goal_timeout says
// so (off by default since 2026-12-25: a goal already stops at
// goal_max_turns and at the credit cap). end releases both.
func (w *MentionWatcher) turnContext(parent context.Context, goal bool) (ctx context.Context, cancel context.CancelCauseFunc, end func()) {
	base, stop := parent, context.CancelFunc(func() {})
	if goal && w.deps.GoalTimeout > 0 {
		base, stop = context.WithTimeout(parent, w.deps.GoalTimeout)
	}
	ctx, cancel = context.WithCancelCause(base)
	return ctx, cancel, func() { cancel(nil); stop() }
}
