package gateway

import (
	"github.com/ngocp/goterm-control/internal/coord"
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
