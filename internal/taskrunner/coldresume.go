package taskrunner

import (
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

// Not resuming a big conversation whose prompt cache is gone.
//
// A task that waits on its children, on a deploy or on a person comes back
// hours later and --resumes its conversation. By then the provider's prompt
// cache for it has expired — the claude CLI writes it with a one-hour TTL, so
// a cache write costs twice the input price and a read a twentieth of it —
// and the whole conversation is written again before the first word. Every
// later call in that run then reads all of it back.
//
// Measured on 2026-12-18/19 (coord.db runs + credential-state.db): 31 task
// runs resumed after more than an hour, each rewriting 100–340k tokens at the
// start of the turn — $32 of the day's $160 of cache writes, more than every
// fresh session together. Every one of those tasks had a checkpoint, which is
// the note the previous run wrote for exactly this: picking the work up
// without the conversation.
//
// So past both bars, a run starts a fresh session from the checkpoint. Under
// either one, resuming is cheap enough and keeps the agent's full memory of
// what it did.
const (
	// coldAfter is how long after the last run ended its cache is taken to be
	// gone: the CLI's one-hour TTL, counted from the run's end, which is after
	// its last call.
	coldAfter = time.Hour

	// coldResumeTokens is the conversation size above which writing it again
	// costs more than what is lost by not having it. A fresh task session
	// starts at about 45k (the system prompt, tools and the task prompt).
	coldResumeTokens = 100_000

	// coldFreshTag marks a run's trace when it took the fresh session.
	coldFreshTag = "session:cold-fresh"
)

// coldResume reports whether a run should start a fresh session instead of
// resuming ref: its last run ended over coldAfter ago, the conversation was
// over coldResumeTokens, and there is a checkpoint to carry the work over. A
// ref recorded before ContextTokens existed (0) is always resumed.
func coldResume(ref coord.SessionRef, lastEnded time.Time, checkpoint string, now time.Time) bool {
	if ref.ContextTokens < coldResumeTokens || lastEnded.IsZero() || strings.TrimSpace(checkpoint) == "" {
		return false
	}
	return now.Sub(lastEnded) >= coldAfter
}

// lastEnded is when the latest finished run ended; zero when none has.
func lastEnded(runs []coord.TaskRun) time.Time {
	var last time.Time
	for _, r := range runs {
		if r.EndedAt.After(last) {
			last = r.EndedAt
		}
	}
	return last
}

func coldTag(fresh bool) string {
	if fresh {
		return coldFreshTag
	}
	return ""
}

// coldFreshNote follows the checkpoint when a run set the conversation aside.
// The agent remembers nothing the note leaves out, so what it believes about
// the world (a branch, a PR, a deploy) is checked before it is acted on.
const coldFreshNote = "\n\n## This run starts without the previous conversation\n" +
	"It was large and hours old, so it was set aside rather than resumed. The checkpoint " +
	"above is what carries over. Before acting on anything it says about the state of a " +
	"branch, pull request, deploy or file, check that state again — it may have moved since.\n"
