package msgqueue

import (
	"strings"
	"time"
)

// Queue is the coordinator that wires Layer 1 (debouncer) and Layer 2 (collector).
// It provides a single Submit entry point for incoming user messages.
type Queue struct {
	debouncer *Debouncer
	collector *Collector
	execute   func(chatID int64, text string) // callback that runs the Claude pipeline

	// steer, when set, is offered every message before it is run or
	// collected. True means it was handed to a turn already in flight and is
	// done with; false means there was no such turn and the message goes on
	// as before.
	steer func(chatID int64, text string) bool
	// queued, when set, is told about a message that had to wait for the
	// turn in flight to end.
	queued func(chatID int64, text string)
}

// OnBusy sets what happens to a message that arrives while a turn is running:
// steer is tried first, and queued is told when the message was collected for
// later instead. Either may be nil. Set once, before any message arrives.
func (q *Queue) OnBusy(steer func(chatID int64, text string) bool, queued func(chatID int64, text string)) {
	q.steer, q.queued = steer, queued
}

// New creates a message queue with the given debounce delay and execution callback.
// The execute callback is called with the combined message text when it's time
// to run the agent. It blocks until the agent finishes.
func New(debounceDelay time.Duration, execute func(chatID int64, text string)) *Queue {
	q := &Queue{
		collector: NewCollector(),
		execute:   execute,
	}

	q.debouncer = NewDebouncer(debounceDelay, func(chatID int64, texts []string) {
		combined := strings.Join(texts, "\n")
		q.tryExecute(chatID, combined)
	})

	return q
}

// Submit sends a message through the debouncer → collector → execute pipeline.
func (q *Queue) Submit(chatID int64, text string) {
	q.debouncer.Submit(chatID, text)
}

// SubmitImmediate bypasses the debouncer and sends directly to the collector.
// Use for commands or media that shouldn't wait for the debounce delay.
func (q *Queue) SubmitImmediate(chatID int64, text string) {
	q.debouncer.Flush(chatID) // flush any pending debounced messages first
	q.tryExecute(chatID, text)
}

// Cancel clears collected messages for chatID.
func (q *Queue) Cancel(chatID int64) {
	q.collector.Cancel(chatID)
}

// PendingCount returns how many messages are waiting in the collector for chatID.
func (q *Queue) PendingCount(chatID int64) int {
	return q.collector.PendingCount(chatID)
}

// Close stops the debouncer.
func (q *Queue) Close() {
	q.debouncer.Close()
}

// tryExecute attempts to run the agent. If busy, the collector holds the message.
// When the agent finishes, any collected followups are drained and re-executed.
func (q *Queue) tryExecute(chatID int64, text string) {
	// A turn in flight takes the message itself, whichever channel started
	// that turn — which is why this is not gated on the collector being busy.
	//
	// Not when something is already waiting for this chat, though: a message
	// collected a moment ago (the turn could not take it yet) must not be
	// overtaken by one that arrives after it. Then this one waits too, and
	// they run in the order they were sent.
	if q.steer != nil && q.collector.PendingCount(chatID) == 0 && q.steer(chatID, text) {
		return
	}
	if !q.collector.TryRun(chatID, text) {
		// agent busy — message collected for later
		if q.queued != nil {
			q.queued(chatID, text)
		}
		return
	}

	go q.runAndDrain(chatID, text)
}

// runAndDrain executes the message and drains any followup collected during execution.
func (q *Queue) runAndDrain(chatID int64, text string) {
	q.execute(chatID, text)

	// Drain loop: if messages were collected while busy, execute them
	for {
		followup, ok := q.collector.Done(chatID)
		if !ok {
			return
		}
		q.execute(chatID, followup)
	}
}
