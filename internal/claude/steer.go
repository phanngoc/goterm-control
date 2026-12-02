package claude

import (
	"encoding/json"
	"io"
	"strings"
	"sync"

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
	if len(answered) == 0 {
		// A CLI that does not say. It answered what it had.
		t.pending = map[string]bool{}
	}
	for _, id := range answered {
		delete(t.pending, id)
	}
	if len(t.pending) > 0 {
		return false
	}
	t.end()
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
