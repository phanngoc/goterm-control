package claude

import "os"

// A turn is one CLI process, and the process ends with the turn: the gateway
// closes stdin once the last result is in. Anything the model started in the
// background — a Bash command with run_in_background, a subagent launched
// async — dies with it. The model does not know that. It does what it would
// in an interactive session: hands work to the background, ends its turn to
// wait for the notification, and the notification never comes. On
// 2026-12-05 a review subagent in #arcade was killed this way three times in
// a row; the task's last two runs each resumed it, ended the turn waiting,
// and were counted as empty replies until the task failed.
//
// CLAUDE_CODE_DISABLE_BACKGROUND_TASKS takes the choice away. Measured
// against CLI 2.1.327: with it set, Bash has no run_in_background parameter
// at all, and an Agent call asked to run in the background runs in the
// foreground and returns its report inside the turn.
//
// BOMCLAW_ALLOW_BACKGROUND_TASKS=1 leaves the CLI's default, for a CLI where
// this turns out to break something.
func foregroundOnlyEnv() []string {
	if os.Getenv("BOMCLAW_ALLOW_BACKGROUND_TASKS") == "1" || os.Getenv("CLAUDE_CODE_DISABLE_BACKGROUND_TASKS") != "" {
		return nil
	}
	return []string{"CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1"}
}
