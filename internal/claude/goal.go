package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/credentials"
	"github.com/ngocp/goterm-control/internal/execution"
	"github.com/ngocp/goterm-control/internal/fsguard"
	"github.com/ngocp/goterm-control/internal/session"
)

// The CLI's /goal, as the gateway drives it (chat/goal.go).
//
// Measured against CLI 2.1.327, in this file's terms:
//   - /goal sent as a stream-json user message works exactly as typed, and the
//     whole loop — every turn the judge sends back — is one process and one
//     result line.
//   - --disable-slash-commands answers "/goal isn't available in this
//     environment." without a model call. A goal already set keeps running on
//     a turn that has the flag: the hook lives in the session.
//   - A "not met" verdict reaches stdout as a user message whose text begins
//     "Stop hook feedback:\n[<condition>]: <reason>". A met verdict prints
//     nothing; the CLI's own transcript records every verdict, met or not, as
//     a goal_status attachment, which is where LastGoalVerdict reads it.
//   - The judge cannot count turns: "or stop after N turns" in a condition is
//     read as unproven forever. A turn cap has to be counted by the gateway.

// allowSlashCommands drops --disable-slash-commands, for the turn that sets a
// goal and for the /goal commands that are not turns.
func allowSlashCommands(args []string) []string {
	out := args[:0:0]
	for _, a := range args {
		if a != "--disable-slash-commands" {
			out = append(out, a)
		}
	}
	return out
}

const goalFeedbackPrefix = "Stop hook feedback:\n["

// goalFeedback reads the judge's reason out of the message the CLI feeds the
// model when a goal is not met yet.
func goalFeedback(text string) (string, bool) {
	if !strings.HasPrefix(text, goalFeedbackPrefix) {
		return "", false
	}
	rest := text[len(goalFeedbackPrefix):]
	i := strings.Index(rest, "]: ")
	if i < 0 {
		return "", false
	}
	reason := strings.TrimSpace(rest[i+len("]: "):])
	reason = strings.TrimPrefix(reason, "Condition not met: ")
	return reason, true
}

// judgeUsage is what a call's per-model usage adds up to beyond the agent's
// own usage: the calls the CLI made on its own account, which on a goal turn
// is the judge. models is nil when the call's share is not known (ledger.go).
func judgeUsage(models map[string]cliModelUsage, own *cliUsage) (in, out int) {
	for _, m := range models {
		in += m.InputTokens + m.CacheReadInputTokens + m.CacheCreationInputTokens
		out += m.OutputTokens
	}
	if len(models) > 0 && own != nil {
		in -= own.contextTokens()
		out -= own.OutputTokens
	}
	return max(in, 0), max(out, 0)
}

// GoalCommand runs a /goal line that is not a turn in sess's conversation;
// see chat.Goaler.
func (c *Client) GoalCommand(ctx context.Context, sess *session.Session, modelID, line string) (string, error) {
	sid := sess.GetSessionID()
	if sid == "" {
		return "", nil
	}
	leave, _, err := gate.enter(ctx, sid)
	if err != nil {
		return "", err
	}
	defer leave()
	acct, err := c.account(sess)
	if err != nil {
		return "", err
	}
	args := allowSlashCommands(buildArgs(modelID, sid, false, ""))
	if modelID == "" {
		args = dropFlag(args, "--model")
	}
	args = append(args, isolationArgs(c.settingSources, c.effort)...)
	args = append(args, economyArgs(c.disallowed)...)

	cmd := fsguard.CommandContext(ctx, claudeBin, args...)
	execution.Detach(cmd)
	// The CLI files a conversation under the folder it ran in; resumed from
	// anywhere else it is not found.
	if dir := chat.WorkspaceFor(sess, c.workspace); dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = credentials.ApplyEnv(filteredEnv(envVarsToRemove), acct)
	// A customer's conversation lives in its sandbox (its HOME), and the
	// command runs there too, like every other run of it.
	sandboxed, err := mustSandbox(sess)
	if err != nil {
		return "", err
	}
	if sandboxed {
		done, err := intoSandbox(sess, cmd, args)
		if err != nil {
			return "", err
		}
		defer done()
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start claude: %w", err)
	}
	defer execution.Track(cmd)()
	defer func() { _ = execution.KillGroup(cmd.Process); _ = cmd.Wait() }()

	turn := &liveTurn{stdin: stdin, pending: map[string]bool{}}
	defer turn.abort()
	if !turn.send(line) {
		return "", fmt.Errorf("could not hand %q to the CLI: %s", line, strings.TrimSpace(stderr.String()))
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 1024*1024), 4*1024*1024)
	for scanner.Scan() {
		var ev streamEvent
		if json.Unmarshal(scanner.Bytes(), &ev) != nil || ev.Type != "result" {
			continue
		}
		if ev.IsError {
			return "", cliError(sid, ev.Result, ev.Errors, stderr.String())
		}
		return strings.TrimSpace(ev.Result), nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return "", cliError(sid, "the CLI ended without answering "+line, nil, stderr.String())
}

// dropFlag removes flag and the value after it.
func dropFlag(args []string, flag string) []string {
	out := args[:0:0]
	for i := 0; i < len(args); i++ {
		if args[i] == flag {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// LastGoalVerdict reads the judge's last verdict from the CLI's own record of
// sess's conversation; see chat.Goaler.
func (c *Client) LastGoalVerdict(sess *session.Session) (chat.GoalVerdict, bool) {
	sid := sess.GetSessionID()
	if sid == "" {
		return chat.GoalVerdict{}, false
	}
	acct, err := c.account(sess)
	if err != nil {
		return chat.GoalVerdict{}, false
	}
	matches, _ := filepath.Glob(filepath.Join(cliConfigDir(acct), "projects", "*", sid+".jsonl"))
	for _, path := range matches {
		if v, ok := lastGoalStatus(path); ok {
			return v, true
		}
	}
	return chat.GoalVerdict{}, false
}

// cliConfigDir is where the CLI keeps its state when run under acct.
func cliConfigDir(acct credentials.Account) string {
	for _, kv := range credentials.ApplyEnv(nil, acct) {
		if v, ok := strings.CutPrefix(kv, "CLAUDE_CONFIG_DIR="); ok && v != "" {
			return v
		}
	}
	if v := os.Getenv("CLAUDE_CONFIG_DIR"); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude")
}

// lastGoalStatus is the last verdict on the most recent goal in one CLI
// transcript. The record the CLI writes when a goal is set ("sentinel") is not
// a verdict; it marks where the latest goal's verdicts begin.
func lastGoalStatus(path string) (chat.GoalVerdict, bool) {
	f, err := os.Open(path)
	if err != nil {
		return chat.GoalVerdict{}, false
	}
	defer f.Close()
	var (
		last  chat.GoalVerdict
		found bool
	)
	r := bufio.NewReaderSize(f, 256*1024)
	marker := []byte(`"goal_status"`)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, marker) {
			var rec struct {
				Attachment struct {
					Type     string `json:"type"`
					Met      bool   `json:"met"`
					Sentinel bool   `json:"sentinel"`
					Reason   string `json:"reason"`
				} `json:"attachment"`
			}
			if json.Unmarshal(line, &rec) == nil && rec.Attachment.Type == "goal_status" {
				if rec.Attachment.Sentinel {
					// A goal was set here: verdicts before it were about
					// an earlier goal.
					last, found = chat.GoalVerdict{}, false
				} else {
					last = chat.GoalVerdict{Met: rec.Attachment.Met, Reason: rec.Attachment.Reason}
					found = true
				}
			}
		}
		if err == io.EOF || err != nil {
			break
		}
	}
	return last, found
}
