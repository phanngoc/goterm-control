package msgqueue

import (
	"strings"
	"testing"
)

func TestCollectorFreeAgent(t *testing.T) {
	c := NewCollector()

	// Agent is free — should return true
	if !c.TryRun(1, "hello") {
		t.Fatal("expected TryRun to return true when agent is free")
	}

	// Done with no followup
	followup, ok := c.Done(1)
	if ok {
		t.Fatalf("expected no followup, got: %s", followup)
	}
}

func TestCollectorBusyCollects(t *testing.T) {
	c := NewCollector()

	// First message starts execution
	if !c.TryRun(1, "first") {
		t.Fatal("first TryRun should succeed")
	}

	// While busy, new messages are collected
	if c.TryRun(1, "second") {
		t.Fatal("second TryRun should return false (busy)")
	}
	if c.TryRun(1, "third") {
		t.Fatal("third TryRun should return false (busy)")
	}

	// Done returns collected as followup
	followup, ok := c.Done(1)
	if !ok {
		t.Fatal("expected followup from Done")
	}
	if !strings.Contains(followup, "second") || !strings.Contains(followup, "third") {
		t.Fatalf("followup should contain collected messages, got: %s", followup)
	}
}

func TestCollectorDrainLoop(t *testing.T) {
	c := NewCollector()

	// Start execution
	c.TryRun(1, "first")

	// Collect one message
	c.TryRun(1, "second")

	// Done returns followup and stays busy
	followup, ok := c.Done(1)
	if !ok || followup == "" {
		t.Fatal("expected followup")
	}

	// No more collected — Done releases busy
	followup2, ok2 := c.Done(1)
	if ok2 {
		t.Fatalf("expected no more followup, got: %s", followup2)
	}

	// Agent should be free now
	if !c.TryRun(1, "new message") {
		t.Fatal("agent should be free after drain completes")
	}
}

func TestCollectorCancel(t *testing.T) {
	c := NewCollector()

	c.TryRun(1, "first")
	c.TryRun(1, "queued")

	c.Cancel(1)

	followup, ok := c.Done(1)
	if ok {
		t.Fatalf("expected no followup after cancel, got: %s", followup)
	}
}

func TestCollectorIsolatesChats(t *testing.T) {
	c := NewCollector()

	// Chat 1 is busy
	c.TryRun(1, "chat1")
	// Chat 2 should be free
	if !c.TryRun(2, "chat2") {
		t.Fatal("chat 2 should be free while chat 1 is busy")
	}
}

func TestFormatFollowupSingle(t *testing.T) {
	result := formatFollowup([]string{"just one"})
	if result != "just one" {
		t.Fatalf("single message should pass through, got: %s", result)
	}
}

func TestFormatFollowupMultiple(t *testing.T) {
	result := formatFollowup([]string{"first", "second"})
	if !strings.Contains(result, "Queued messages") {
		t.Fatal("multi-message should have queued header")
	}
	if !strings.Contains(result, "Message 1:") || !strings.Contains(result, "Message 2:") {
		t.Fatal("multi-message should number each message")
	}
}

// A message that a running turn takes is done with: it is neither run as a
// turn of its own nor collected to run after.
func TestAMessageTheRunningTurnTakesIsNotQueued(t *testing.T) {
	ran := make(chan string, 4)
	release := make(chan struct{})
	q := New(0, func(chatID int64, text string) {
		ran <- text
		<-release
	})
	defer q.Close()
	var queued []string
	steerable := true
	q.OnBusy(func(chatID int64, text string) bool { return steerable && text != "first" },
		func(chatID int64, text string) { queued = append(queued, text) })

	q.SubmitImmediate(1, "first")
	if got := <-ran; got != "first" {
		t.Fatalf("ran %q", got)
	}
	q.SubmitImmediate(1, "a correction")
	if n := q.PendingCount(1); n != 0 || len(queued) != 0 {
		t.Fatalf("a steered message was also queued (pending=%d, told=%v)", n, queued)
	}

	// The turn can no longer take anything: the next message waits, and its
	// sender is told so.
	steerable = false
	q.SubmitImmediate(1, "one more")
	if n := q.PendingCount(1); n != 1 || len(queued) != 1 || queued[0] != "one more" {
		t.Fatalf("pending=%d told=%v, want the message collected and announced", n, queued)
	}
	close(release)
	if got := <-ran; got != "one more" {
		t.Fatalf("the collected message ran as %q", got)
	}
}

// A message that had to wait must not be overtaken by one sent after it. Once
// something is collected for a chat, what follows waits behind it — even if
// the turn could take a message by then.
func TestALaterMessageDoesNotOvertakeAWaitingOne(t *testing.T) {
	ran := make(chan string, 4)
	release := make(chan struct{})
	q := New(0, func(chatID int64, text string) {
		ran <- text
		<-release
	})
	defer q.Close()
	steerable := false
	var steered []string
	q.OnBusy(func(chatID int64, text string) bool {
		if !steerable || text == "first" {
			return false
		}
		steered = append(steered, text)
		return true
	}, nil)

	q.SubmitImmediate(1, "first")
	<-ran
	q.SubmitImmediate(1, "second") // the turn cannot take it yet: it waits
	steerable = true
	q.SubmitImmediate(1, "third") // by now it could — but "second" is ahead of it
	if len(steered) != 0 {
		t.Fatalf("%q was handed to the running turn ahead of a message sent before it", steered)
	}
	if n := q.PendingCount(1); n != 2 {
		t.Fatalf("pending = %d, want both waiting in order", n)
	}
	close(release)
	if got := <-ran; !strings.Contains(got, "second") || !strings.Contains(got, "third") ||
		strings.Index(got, "second") > strings.Index(got, "third") {
		t.Fatalf("the waiting messages ran as %q, want second then third", got)
	}
}
