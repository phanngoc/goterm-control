// Package reporter closes the return leg of a delegated task: it tells the
// person who asked what came of work their agent handed to a peer.
//
// The queue is a pull system — "poll, claim, run, report. The database is the
// source of truth" — and that reasoning was only ever applied to the executor.
// The requester had no loop at all, so a peer's result landed in tasks.result
// and stopped there: no query read it back, and Bot.Notify had exactly one
// producer in the tree (the scheduler). This is the missing half.
//
// It is deliberately the same shape as scheduler.settle, which already does
// this job for scheduled work: list what I delegated, ask whether it finished,
// win a compare-and-set so only one gateway delivers, then notify.
//
// # Why this is its own loop
//
// The two loops that already tick are both the wrong host. taskrunner starts
// only when tasks.auto_claim is true and scheduler only when schedules.enabled
// is true — and a gateway delegates precisely because it does not run the work
// itself, so it is exactly the gateway with both switched off. This one starts
// wherever the coordination database is open, the same condition that already
// mounts /api/tasks/poke "even when this agent does not claim tasks".
package reporter

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

// maxResultChars bounds one delivery. Telegram rejects a message over 4096
// characters outright, and a truncated result the user can follow up on beats a
// send that fails silently.
const maxResultChars = 3500

// Config tunes the loop. Zero values take the defaults noted.
type Config struct {
	AgentID string
	Tick    time.Duration // how often to look for finished work; default 30s
	Batch   int           // most reports to deliver per tick; default 20
}

func (c *Config) defaults() {
	if c.Tick <= 0 {
		c.Tick = 30 * time.Second
	}
	if c.Batch <= 0 {
		c.Batch = 20
	}
}

// Reporter is the loop. Create with New, wire SetNotify, then Start.
type Reporter struct {
	db  *coord.DB
	cfg Config

	notify func(text string) error // deliver a line to the owner; nil = log only
	// wake rings agents a report named — the return leg of a hand-off
	// (coord.SetTaskReturn). Nil leaves them to their own poll.
	wake func(agents []string)
	now  func() time.Time // test seam
	poke chan struct{}
	work sync.WaitGroup
}

// New builds a reporter. It does nothing until Start.
func New(db *coord.DB, cfg Config) *Reporter {
	cfg.defaults()
	return &Reporter{
		db:   db,
		cfg:  cfg,
		now:  time.Now,
		poke: make(chan struct{}, 1),
	}
}

// SetNotify installs the delivery path — in the gateway, the owner's Telegram.
func (r *Reporter) SetNotify(fn func(text string) error) {
	if r == nil {
		return
	}
	r.notify = fn
}

// SetWake registers who rings the agents a report named.
func (r *Reporter) SetWake(fn func(agents []string)) {
	if r != nil {
		r.wake = fn
	}
}

// Poke asks for a tick now, so a result does not wait out the interval. Safe to
// call on a nil Reporter, which is what a gateway without coord has.
func (r *Reporter) Poke() {
	if r == nil {
		return
	}
	select {
	case r.poke <- struct{}{}:
	default:
	}
}

// Start runs the loop until ctx ends. The first tick is immediate: results that
// arrived while this gateway was down are still owed a report.
func (r *Reporter) Start(ctx context.Context) {
	if r == nil {
		return
	}
	if r.notify == nil {
		log.Printf("reporter: no delivery path (no Telegram on this gateway) — " +
			"delegated results are left for a peer that has one")
		return
	}
	log.Printf("reporter: reporting delegated results as %s every %s", r.cfg.AgentID, r.cfg.Tick)
	r.work.Add(1)
	go func() {
		defer r.work.Done()
		t := time.NewTicker(r.cfg.Tick)
		defer t.Stop()
		r.Tick()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-r.poke:
			}
			r.Tick()
		}
	}()
}

// Wait blocks until the loop has stopped. Used by tests and shutdown.
func (r *Reporter) Wait() {
	if r == nil {
		return
	}
	r.work.Wait()
}

// Tick is one pass: deliver the outcome of every finished task this agent
// delegated and nobody has reported yet. Exported so tests can drive it.
func (r *Reporter) Tick() {
	if r == nil || r.db == nil {
		return
	}

	// A gateway that cannot reach the owner must not touch the queue. Claiming
	// a report here would mark it delivered and then write it to a log nobody
	// reads, while the peer that does have Telegram never sees it again — the
	// marker makes silence permanent. Leaving it untouched costs nothing: any
	// gateway with a delivery path picks it up on its next tick.
	if r.notify == nil {
		return
	}

	pending, err := r.db.PendingReports(r.cfg.AgentID, r.cfg.Batch)
	if err != nil {
		log.Printf("reporter: %v", err)
		return
	}

	for i := range pending {
		task := pending[i]

		// A cancel is a person stopping the work, from the CLI or the board
		// (`task cancel` is the only door, and it is theirs). Telling them
		// what they just did costs their attention and gives them nothing, so
		// it is marked delivered without a message. The board still shows it.
		if task.State == coord.TaskCanceled {
			if _, err := r.db.MarkReported(task.ID, r.now()); err != nil {
				log.Printf("reporter: %v", err)
			}
			continue
		}

		// Win the delivery before sending, never after. The other order would
		// send twice from two gateways and mark once.
		claimedAt := r.now()
		won, err := r.db.MarkReported(task.ID, claimedAt)
		if err != nil {
			log.Printf("reporter: %v", err)
			continue
		}
		if !won {
			continue // a peer got there first
		}

		// And give the claim back if the send fails. Claiming first is what
		// prevents three gateways reporting the same result three times, but
		// on its own it turns one failed send into permanent silence: the task
		// is marked delivered and nothing will ever look at it again.
		if err := r.notify(Format(&task)); err != nil {
			log.Printf("reporter: deliver %s: %v — releasing it for the next tick", task.ID, err)
			if err := r.db.UnmarkReported(task.ID, claimedAt); err != nil {
				log.Printf("reporter: %v", err)
			}
			continue
		}
		r.reportToThread(&task)
		log.Printf("reporter: delivered %s (%s) for task %s", task.State, task.ClaimedBy, task.ID)
	}
}

// reportToThread puts the outcome back where the work was asked for. A task
// that came out of a conversation has someone waiting in that conversation,
// and making them go and watch a board for the answer to a question they asked
// in a room is how a team stops using the room.
//
// Best effort, and deliberately after the owner's notification: the delivery
// is already claimed by then, so a failure here costs a thread post, never the
// report itself. It rides on that same claim, so two gateways cannot both post.
//
// Authored by the agent that ran the task rather than the one reporting — the
// reader wants to know who did the work. An agent's line in a thread wakes
// nobody, which is right: this is an answer, not a summons.
func (r *Reporter) reportToThread(t *coord.Task) {
	rootID, channelID, err := r.db.TaskThread(t.ID)
	if err != nil {
		log.Printf("reporter: thread of %s: %v", t.ID, err)
		return
	}
	if rootID == "" {
		return // not work that came out of a conversation
	}
	author := t.ClaimedBy
	if author == "" {
		author = r.cfg.AgentID
	}
	body := coord.Quiet(Format(t)) + r.artifactIndex(t)
	msg := coord.NewChannelMessage{ChannelID: channelID, ThreadRoot: rootID, AuthorID: author, Body: body}
	// The return leg: the agent that handed this work off asked to be called
	// back with the result. That is the one report that is also a summons —
	// asked for explicitly, per task, by the agent it wakes.
	if back := r.db.TaskReturn(t.ID); back != "" && back != author {
		msg.Notify = []coord.Member{{Kind: coord.MemberAgent, ID: back}}
	}
	_, named, err := r.db.PostMessage(msg)
	if err != nil {
		log.Printf("reporter: report %s into thread %s: %v", t.ID, rootID, err)
		return
	}
	if len(named) > 0 {
		log.Printf("reporter: %s is back for %v", t.ID, named)
		if r.wake != nil {
			r.wake(named)
		}
	}
}

// artifactIndex lists what the task produced, by id.
//
// A result that says "the report is done" and stops leaves the reader to go
// and find it. The ids are what make it findable later — from the thread, from
// Telegram, and by the next agent asked to look at it.
func (r *Reporter) artifactIndex(t *coord.Task) string {
	arts, err := r.db.TaskArtifacts(t.ID)
	if err != nil || len(arts) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n📎 ")
	for i, a := range arts {
		if i > 0 {
			b.WriteString(" · ")
		}
		fmt.Fprintf(&b, "`%s` %s", a.ID, a.Title)
	}
	return b.String()
}

// Format writes the line the owner sees.
//
// It leads with the outcome rather than the title because the outcome is what
// the reader is waiting for, and names the agent that ran it: with two agents
// on one machine, "done" without a name does not say whose work finished.
//
// Laid out the way Claude Code ends a turn: a status line you can read at a
// glance (outcome · who · which task), the title on its own line, then the
// result. The room is read in Vietnamese, so the status is too.
func Format(t *coord.Task) string {
	var b strings.Builder

	icon, label := "⚠️", stateLabel(t.State)
	switch t.State {
	case coord.TaskCompleted:
		icon = "✅"
	case coord.TaskFailed:
		icon = "⛔"
	}
	title := t.Title
	if rest, ok := strings.CutPrefix(title, "Verify: "); ok {
		label, title = "Kiểm tra "+strings.ToLower(label), rest
		if t.State == coord.TaskCompleted {
			label = "Kiểm tra: đạt"
		} else if t.State == coord.TaskRejected {
			label = "Kiểm tra: chưa đạt"
		}
	}

	fmt.Fprintf(&b, "%s %s", icon, label)
	if by := ranBy(t); by != "" {
		fmt.Fprintf(&b, " · %s", by)
	}
	if t.ID != "" {
		fmt.Fprintf(&b, " · `%s`", ShortID(t.ID))
	}
	if t.FailReason != "" {
		fmt.Fprintf(&b, " (%s)", t.FailReason)
	}
	fmt.Fprintf(&b, "\n%s", title)

	if result := strings.TrimSpace(t.Result); result != "" {
		fmt.Fprintf(&b, "\n\n%s", truncate(result, maxResultChars))
	} else {
		b.WriteString("\n\n_(xong nhưng không ghi kết quả)_")
	}

	return b.String()
}

// stateLabel is a task state in the room's words. The English state is kept
// in brackets nowhere: the board shows it, the reader here wants the meaning.
func stateLabel(s string) string {
	switch s {
	case coord.TaskCompleted:
		return "Xong"
	case coord.TaskFailed:
		return "Thất bại"
	case coord.TaskRejected:
		return "Bị từ chối"
	case coord.TaskCanceled:
		return "Đã huỷ"
	}
	return s
}

// ShortID is a task id cut to what a person reads: t_46c52741 instead of the
// full UUID. The full id stays on the message's task link.
func ShortID(id string) string {
	if i := strings.IndexByte(id, '-'); i > 0 {
		return id[:i]
	}
	return id
}

// ranBy names the agent that executed the task, or nothing when it died before
// anyone claimed it — in which case saying "by ”" would be worse than silence.
func ranBy(t *coord.Task) string {
	if t.ClaimedBy != "" {
		return t.ClaimedBy
	}
	return ""
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}
