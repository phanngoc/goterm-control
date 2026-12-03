package chat

import (
	"context"
	"strings"

	"github.com/ngocp/goterm-control/internal/session"
)

// A goal is a condition the agent keeps working toward, turn after turn, until
// a separate judge says it holds. The Claude CLI has this built in (/goal): a
// session-scoped Stop hook that, after every turn, asks a small model whether
// the condition is met and, if not, sends the agent back to work with the
// reason. The gateway does not re-implement the judge; it lets the command
// through and keeps account of what the CLI does with it (bot/goal.go).

// GoalKind is what a /goal line asks for.
type GoalKind string

const (
	GoalSet    GoalKind = "set"    // /goal <condition>
	GoalStatus GoalKind = "status" // /goal
	GoalClear  GoalKind = "clear"  // /goal clear (and the CLI's aliases)
	// GoalResume sets again the goal a restart or a cancel stopped. The CLI
	// has no such command; the gateway turns it into a set.
	GoalResume GoalKind = "resume"
)

// GoalCommand is a parsed /goal line.
type GoalCommand struct {
	Kind GoalKind
	// Condition is what the judge reads, with any check: lines taken out.
	Condition string
	// Checks are the commands written as "check: <command>" lines under the
	// condition. The judge cannot run anything; the gateway runs these once
	// the judge says the condition holds, and a failing one sends the agent
	// back to work.
	Checks []string
}

// MaxGoalCondition is the CLI's own limit on a condition.
const MaxGoalCondition = 4000

// maxGoalChecks matches coord.MaxChecks without importing coord.
const maxGoalChecks = 8

// ParseGoal reads text as a /goal command. The second result is false for
// anything else, including "/goals" and a /goal in the middle of a message.
//
// Telegram adds the bot's name to a command typed in a group ("/goal@bot");
// that suffix is dropped.
func ParseGoal(text string) (GoalCommand, bool) {
	t := strings.TrimSpace(text)
	if !strings.HasPrefix(t, "/goal") {
		return GoalCommand{}, false
	}
	rest := t[len("/goal"):]
	if strings.HasPrefix(rest, "@") {
		end := strings.IndexFunc(rest, func(r rune) bool { return r == ' ' || r == '\n' || r == '\t' })
		if end < 0 {
			end = len(rest)
		}
		rest = rest[end:]
	}
	if rest != "" && rest[0] != ' ' && rest[0] != '\n' && rest[0] != '\t' {
		return GoalCommand{}, false // "/goals", "/goalkeeper"
	}
	rest = strings.TrimSpace(rest)
	switch strings.ToLower(rest) {
	case "":
		return GoalCommand{Kind: GoalStatus}, true
	case "clear", "stop", "off", "reset", "none", "cancel":
		return GoalCommand{Kind: GoalClear}, true
	case "resume":
		return GoalCommand{Kind: GoalResume}, true
	}
	var cond []string
	var checks []string
	for _, line := range strings.Split(rest, "\n") {
		trimmed := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*• "))
		if len(trimmed) >= len("check:") && strings.EqualFold(trimmed[:len("check:")], "check:") {
			if cmd := strings.TrimSpace(strings.Trim(strings.TrimSpace(trimmed[len("check:"):]), "`")); cmd != "" && len(checks) < maxGoalChecks {
				checks = append(checks, cmd)
			}
			continue
		}
		cond = append(cond, line)
	}
	return GoalCommand{Kind: GoalSet, Condition: strings.TrimSpace(strings.Join(cond, "\n")), Checks: checks}, true
}

// GoalLine is the line that sets condition on the CLI.
func GoalLine(condition string) string { return "/goal " + condition }

// GoalVerdict is the judge's last word on a goal, as the CLI recorded it.
type GoalVerdict struct {
	Met    bool
	Reason string
}

// Goaler is a Client whose CLI keeps goals itself.
type Goaler interface {
	// GoalCommand runs a /goal line that is not a turn — status or clear — in
	// sess's conversation and returns what the CLI answered. No model call
	// is made. A session the CLI has never seen has no goal; the answer is
	// then "" with no error.
	GoalCommand(ctx context.Context, sess *session.Session, modelID, line string) (string, error)
	// LastGoalVerdict is the last verdict the judge gave in sess's
	// conversation. ok is false when there is none to read.
	LastGoalVerdict(sess *session.Session) (v GoalVerdict, ok bool)
}

// GoalActive reads the CLI's answer to a bare /goal.
func GoalActive(statusReply string) bool {
	return strings.HasPrefix(strings.TrimSpace(statusReply), "Goal active")
}
