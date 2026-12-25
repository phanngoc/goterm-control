package claude

import (
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ngocp/goterm-control/internal/session"
)

// Steering: a message for a turn that is already running.
//
// A turn used to get its prompt on stdin and then have stdin closed, so
// whatever a person typed while the agent worked could only wait: the turn
// finished the job as first asked, and the correction ran afterwards as a
// second job. The CLI's stream-json input keeps stdin open instead. A message
// written to it while the model is between steps is read at the next step —
// after the tool calls in flight finish — and answered together with the
// first; one written after the model's last step starts a further turn in the
// same process. Measured against CLI 2.1.327: a line sent 3.5s into a
// six-second Bash call was folded into the answer the moment the call ended.
//
// The process is still one per turn. Keeping it alive between turns would
// save its start-up, which measures 0.4–0.8s here; being able to redirect a
// twenty-minute job is the part worth having.

// liveTurn is a turn's CLI process, as far as steering needs to know it.
type liveTurn struct {
	mu    sync.Mutex
	stdin io.WriteCloser
	// pending holds the messages written and not yet answered. Every result
	// line names the messages it answers; stdin closes — and the CLI exits —
	// when a result leaves none.
	pending map[string]bool
	closed  bool
	// steered is every message after the first, in the order written, so
	// what an attempt that died never answered can be handed to the next.
	steered []steeredLine
	opened  bool

	// The CLI also opens turns of its own, in the same process: when a
	// background task the model started (an Agent with run_in_background, a
	// background Bash) finishes, it tells the model in a turn nobody typed,
	// whose result line names no message — measured against CLI 2.1.327
	// (notifications.go). namesAnswers says this CLI names the messages a
	// result answers, so a result naming none answers none of ours.
	namesAnswers bool
	// agents is how many background agents are running, as the CLI's last
	// background_tasks_changed line listed them. While one runs, the turn
	// stays open even after our messages are answered: stdin closing makes
	// the CLI exit and the agent dies with it, work lost.
	agents int
	// owed counts the task notifications the CLI has not yet answered in a
	// turn of its own. A result naming none clears it.
	owed int
	// lingering is since when our messages are all answered but the turn is
	// held open for agents or a notification (zero when it is not).
	lingering time.Time
}

type steeredLine struct{ id, text string }

// userLine is one message on the CLI's stream-json input.
type userLine struct {
	Type    string `json:"type"`
	UUID    string `json:"uuid"`
	Message struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"message"`
}

// send writes one user message to the turn. False means the turn is past
// taking any: nothing was written.
func (t *liveTurn) send(text string) bool {
	line := userLine{Type: "user", UUID: uuid.NewString()}
	line.Message.Role, line.Message.Content = "user", text
	b, err := json.Marshal(line)
	if err != nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	if _, err := t.stdin.Write(append(b, '\n')); err != nil {
		return false
	}
	t.pending[line.UUID] = true
	if t.opened {
		t.steered = append(t.steered, steeredLine{line.UUID, text})
	}
	t.opened = true // the first message is the prompt itself
	return true
}

// unanswered is what was steered in and no result has answered.
func (t *liveTurn) unanswered() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []string
	for _, l := range t.steered {
		if t.pending[l.id] {
			out = append(out, l.text)
		}
	}
	return out
}

// settle takes a result line's word for which messages it answered and
// reports whether the turn is over. When it is, stdin is closed under the same
// lock that send takes: a message either makes it in before the close and is
// answered, or is refused and queued by the caller — never written into a
// process that is on its way out.
func (t *liveTurn) settle(answered []string) (over bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(answered) > 0 {
		t.namesAnswers = true
	} else {
		// The CLI answered something of its own: a background task reporting
		// back, or what a resumed session still had queued. Ending the turn
		// on it closed stdin while our prompt was still being worked on, and
		// the run was killed exitGrace later with nothing said — twice, then
		// "empty-exhausted" (t_0ff70794, 05/12).
		t.owed = 0
		if !t.namesAnswers {
			// A CLI that does not say. It answered what it had.
			t.pending = map[string]bool{}
		}
	}
	for _, id := range answered {
		delete(t.pending, id)
	}
	if len(t.pending) > 0 {
		return false
	}
	if t.agents > 0 || t.owed > 0 {
		// Ours are answered, but an agent is still out, or its report has
		// not had its turn yet: that turn's result will settle this.
		if t.lingering.IsZero() {
			t.lingering = time.Now()
		}
		return false
	}
	t.end()
	return true
}

// noteInit reads the CLI's version off its init line. One recent enough to
// name what its results answer is known to before its first result — which,
// on a resumed session, can be a turn of its own.
func (t *liveTurn) noteInit(version string) {
	if !versionAtLeast(version, namesAnswersSince) {
		return
	}
	t.mu.Lock()
	t.namesAnswers = true
	t.mu.Unlock()
}

// noteAgents takes the CLI's list of running background tasks: how many of
// them are agents.
func (t *liveTurn) noteAgents(n int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.agents = n
	if n == 0 && len(t.pending) == 0 && !t.closed && t.lingering.IsZero() {
		// Ours were answered while the agent ran; it is done now. Its report
		// opens a turn whose result settles this, and the idle check covers a
		// CLI that has nothing more to say.
		t.lingering = time.Now()
	}
}

// noteNotification counts a background task's report, which the CLI answers
// in a turn of its own unless it folds it into the turn running.
func (t *liveTurn) noteNotification() {
	t.mu.Lock()
	t.owed++
	t.mu.Unlock()
}

// A held turn whose CLI says nothing for idleWait had its notification folded
// into the turn already, so nothing more is coming.
//
// A turn waiting for its background agents is held for as long as they are
// out: a turn has no time limit (2026-12-25), and an agent let go here would
// have its result answered by nobody. One that never comes back shows on the
// card as a turn with no progress (gateway stall.go), and ■ Dừng ends it.
var idleWait = 10 * time.Second

// overstayed says whether a turn held open should be let go now, given when
// the CLI last wrote a line.
func (t *liveTurn) overstayed(now, lastLine time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.lingering.IsZero() || len(t.pending) > 0 {
		return false
	}
	if t.agents > 0 {
		return false // until they report, or a person stops the turn
	}
	quiet := lastLine
	if t.lingering.After(quiet) {
		quiet = t.lingering
	}
	return now.Sub(quiet) >= idleWait
}

// ended says whether stdin was closed — by an answer, a let-go or an abort.
func (t *liveTurn) ended() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.closed
}

// namesAnswersSince is the first CLI known to put user_message_uuids on its
// result lines; older ones keep the old reading of a result that names none.
var namesAnswersSince = [3]int{2, 1, 327}

func versionAtLeast(v string, min [3]int) bool {
	parts := strings.SplitN(strings.TrimSpace(v), ".", 3)
	if len(parts) != 3 {
		return false
	}
	for i, p := range parts {
		if j := strings.IndexFunc(p, func(r rune) bool { return r < '0' || r > '9' }); j >= 0 {
			p = p[:j]
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return false
		}
		if n != min[i] {
			return n > min[i]
		}
	}
	return true
}

func (t *liveTurn) end() {
	if !t.closed {
		t.closed = true
		_ = t.stdin.Close()
	}
}

// abort closes the turn to further messages, whatever is pending.
func (t *liveTurn) abort() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.end()
}

// Steer hands text to the turn running on sess, to be read at the model's next
// step. It reports false when there is no turn to hand it to — nothing is
// running on that session, or the turn has given its last answer — and the
// caller should treat the message as it would have before: queue it.
func (c *Client) Steer(sess *session.Session, text string) bool {
	if sess == nil || strings.TrimSpace(text) == "" {
		return false
	}
	v, ok := c.live.Load(sess.ID)
	if !ok {
		return false
	}
	return v.(*liveTurn).send(text)
}
