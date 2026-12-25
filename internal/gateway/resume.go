package gateway

import (
	"context"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/execution"
)

// Resuming a turn a restart cut off.
//
// A deploy restarts every gateway, and a turn has no time limit any more, so a
// restart landing in the middle of one is the ordinary case, not the rare one.
// Until 2026-12-25 such a turn went to the task queue (one lane, one task at a
// time), where it could wait hours behind another task to finish a job that
// needed minutes. Now it carries on where it was asked:
//
//   - shutdown kills the CLI and leaves the line unread (RoomTurn.Abandon);
//   - at startup, coord.ReleaseInterruptedRuns closes the run but keeps the
//     record working, with a fresh lease, when its line is still unread;
//   - the watcher dispatches at once when it starts (Start), finds the line,
//     and answer sees the open record (coord.OpenMentionRecord): the turn runs
//     again in the same thread, on the same CLI session — written down the
//     moment the CLI named it (Session.OnSessionID) — and under the same
//     record, told that it was cut off and to check what is done first.
//
// A thread's turn cap, and a line older than a day with no open record, still
// end it; the record is then closed rather than left working.
//
// What 2026-12-25 found when nothing had ever been resumed this way:
//
//   - scripts/deploy.sh stopped the gateways with `launchctl stop`, which an
//     agent's sandbox refuses ("Not privileged"), and then ran pkill on the
//     CLIs — of gateways still up. Every turn still running failed instead
//     of being cut off: half an answer posted, the line read, nothing left.
//     The script now restarts with `kickstart -k` (SIGTERM, the graceful
//     stop) and only kills CLIs left orphaned.
//   - the turn engine may report a stopped turn as a canceled result with no
//     error; cutByShutdown reads both.
//   - a task run noted its CLI session only when it ended, and went back to
//     the queue for anyone; it notes it when the CLI names it now
//     (coord.NoteTaskSession) and goes back to the agent holding it.
//   - the turn that runs the deploy ends on purpose and was never resumed:
//     deployresume.go hands the outcome back to it.

// resumeNote is put in front of the prompt of a turn that resumes one a
// restart cut off. Not for a /goal: that must stay first to be a command.
const resumeNote = "[The gateway restarted while you were answering this, and your turn was cut off mid-work. " +
	"This turn resumes it, in the same thread and the same conversation. Check what is already done — " +
	"files, branches, PRs, deploys — before redoing anything, then finish the request and reply as you " +
	"would have.]\n\n"

// resumedSession is the CLI session the cut-off turn's record names, when it
// belongs to provider; "" otherwise.
func resumedSession(t *coord.Task, provider string) string {
	if t == nil {
		return ""
	}
	ref := coord.ParseSessionRef(t.SessionRef)
	if ref.SessionID == "" || (ref.Provider != "" && ref.Provider != provider) {
		return ""
	}
	return ref.SessionID
}

// cutByShutdown says whether a turn ended because the gateway is stopping
// (gw is the gateway's own context) rather than because it finished or failed.
//
// Not "the error is context.Canceled": the turn engine may report a turn it
// stopped as a canceled result with no error at all (bot.runClaude), and
// that turn then landed as an answer — half a reply in the thread, the line
// marked read, nothing left to resume. A turn that did finish while the
// gateway was going down still counts as finished.
func cutByShutdown(gw context.Context, res *execution.RunResult, err error) bool {
	if gw.Err() == nil {
		return false
	}
	return err != nil || res == nil || res.Status == execution.RunCanceled
}
