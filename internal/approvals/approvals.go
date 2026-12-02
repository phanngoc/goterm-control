// Package approvals is the gate in front of commands an operator has decided
// need a person's yes: the rules, the hook that enforces them inside an
// agent's CLI, and the answer that hook gives.
//
// The store is coord's (coord/approvals.go). This package is everything that
// has to agree on what a rule is — the gateway that installs the hook, the
// `bomclaw approve check` the hook runs, and the config that names the rules.
package approvals

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/plugins"
)

// Rule puts shell commands matching a pattern behind an approval.
type Rule struct {
	// Name is what the person is shown: "push to main", "deploy to production".
	Name string `yaml:"name" json:"name"`
	// Match is a regular expression searched for anywhere in the command.
	Match string `yaml:"match" json:"match"`
}

// Policy is what a turn carries into the CLI: the rules and how long a yes
// lasts.
type Policy struct {
	Rules []Rule `json:"rules"`
	TTL   int    `json:"ttl_minutes,omitempty"`
	// DB is the coordination database the requests are filed in, when it is
	// not the default one.
	DB string `json:"db,omitempty"`
}

// PolicyEnv carries the policy to the hook, as JSON.
const PolicyEnv = "BOMCLAW_APPROVAL_POLICY"

// HookName is the name the gate's hook runs under, as a plugin would.
const HookName = "approvals"

// Validate rejects rules that could not gate anything, so a typo in a config
// stops the gateway at start rather than leaving a gate that never closes.
func Validate(rules []Rule) error {
	for i, r := range rules {
		if strings.TrimSpace(r.Name) == "" {
			return fmt.Errorf("security.approvals.rules[%d]: name is required", i)
		}
		if strings.TrimSpace(r.Match) == "" {
			return fmt.Errorf("security.approvals.rules[%d] (%s): match is required", i, r.Name)
		}
		if _, err := regexp.Compile(r.Match); err != nil {
			return fmt.Errorf("security.approvals.rules[%d] (%s): match is not a regular expression: %v", i, r.Name, err)
		}
	}
	return nil
}

// Matching returns the first rule a command falls under.
//
// The command is read the way the shell will read it, not the way it was
// typed: a backslash at the end of a line continues the command, and a
// pattern's "." does not cross a newline — "git push \<newline> origin main"
// walked straight past a rule for pushing to main.
func Matching(rules []Rule, command string) (Rule, bool) {
	flat := coord.NormalizeCommand(command)
	for _, r := range rules {
		re, err := regexp.Compile(r.Match)
		if err != nil {
			continue // Validate refused it at start; a hook does not crash on it
		}
		if re.MatchString(flat) || re.MatchString(command) {
			return r, true
		}
	}
	return Rule{}, false
}

// Guard adds the gate to a turn's toolkit: a fail-closed hook before every
// shell command, and the policy it reads. With no rules it changes nothing —
// no hook is installed and the CLI runs exactly as it did.
func Guard(kit *plugins.Kit, p Policy) *plugins.Kit {
	if kit == nil || len(p.Rules) == 0 {
		return kit
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return kit
	}
	if kit.Env == nil {
		kit.Env = map[string]string{}
	}
	kit.Env[PolicyEnv] = string(raw)
	kit.Hooks = append(kit.Hooks, plugins.Hook{
		Plugin: HookName, Event: plugins.PreTool, Match: "bash",
		Run: plugins.ShellQuote(plugins.HookBin()) + " approve check",
		Dir: kit.AgentWorkspace, Timeout: 15,
		// A gate that opens when it cannot decide is not a gate.
		FailClosed: true,
	})
	return kit
}

// PolicyFromEnv reads the policy a turn was given.
func PolicyFromEnv() (Policy, error) {
	var p Policy
	raw := os.Getenv(PolicyEnv)
	if raw == "" {
		return p, nil
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return p, fmt.Errorf("unreadable %s: %w", PolicyEnv, err)
	}
	return p, nil
}

// Check answers one shell command: let it through, or refuse it and say what
// the agent should do instead. told is the request a person has to hear
// about, when this call filed one.
//
// thread is the room line the turn is answering, when it is a room turn.
func Check(db *coord.DB, p Policy, agentID, taskID, thread, command string, now time.Time) (d plugins.HookDecision, told *coord.Approval, err error) {
	rule, gated := Matching(p.Rules, command)
	if !gated {
		return plugins.HookDecision{}, nil, nil
	}
	ttl := time.Duration(p.TTL) * time.Minute
	a, allowed, fresh, err := db.CheckApprovalIn(agentID, rule.Name, command, taskID, thread, now, ttl)
	if err != nil {
		return d, nil, err
	}
	if allowed {
		return plugins.HookDecision{}, nil, nil
	}
	if fresh {
		told = a
	}
	if a.State == coord.ApprovalDenied {
		why := a.Reason
		if why == "" {
			why = "no reason given"
		}
		return plugins.HookDecision{Decision: "deny", Reason: fmt.Sprintf(
			"The person refused this command (%s): %s. Do not run it, and do not look for another "+
				"way to do the same thing. Carry on with what does not need it, or say what is blocked.",
			rule.Name, why)}, told, nil
	}
	next := "Say in your reply exactly what you want to run and why, then stop: the person will answer."
	if taskID != "" {
		next = fmt.Sprintf("Park the task for it: `bomclaw task block --on human --ask \"Duyệt chạy: %s ?\" "+
			"--note \"<why it is needed, and what is done so far>\"`. When the task comes back approved, "+
			"run this exact command again.", oneLine(command, 120))
	}
	return plugins.HookDecision{Decision: "deny", Reason: fmt.Sprintf(
		"This command needs the person's approval before it runs (rule: %s). A request has been filed "+
			"(%s) and they are being told. Do not rephrase the command or reach the same effect another "+
			"way — that is the thing being asked about. %s", rule.Name, a.ID, next)}, told, nil
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		s = string(r[:max-1]) + "…"
	}
	return strings.ReplaceAll(s, `"`, `'`)
}
