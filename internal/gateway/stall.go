package gateway

import (
	"fmt"
	"log"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/execution"
)

// Noticing a turn that has gone quiet.
//
// A turn has no time limit (2026-12-25), so nothing ends one that is stuck.
// The owner chose to be told rather than have it killed: a turn waiting on
// `gh pr checks --watch`, a deploy or a long sleep looks just like a hang. So
// a turn that has streamed nothing AND whose CLI process group has used next
// to no CPU for turns.stall_notice_minutes gets a line on its card — "⚠️ 30
// phút không có tiến độ — bấm ■ Dừng nếu treo" — and a row the Infra page's
// alerts read (coord.TurnStalls, source turn_stalled). Anything it does after
// that takes both away. ■ Dừng is the way out, as for any turn.

var (
	// stallCheckEvery is how often a turn is looked at.
	stallCheckEvery = time.Minute
	// stallCPUShare is the share of one core a quiet turn's processes must
	// use between two looks to count as working then. A rate, not a total:
	// an idle CLI still ticks over a little, and over half an hour a little
	// adds up. A build or a test run uses far more than this.
	stallCPUShare = 0.02
	// groupCPU reads a process group's CPU time (a test replaces it).
	groupCPU = execution.GroupCPU
)

// WatchStall looks at the turn every stallCheckEvery and says so on its card
// once it has been quiet for after (Deps.StallNotice). pid is the CLI process
// of the turn (0 when not known: the stream alone decides). Off when after
// <= 0.
func (t *RoomTurn) WatchStall(pid func() int, after time.Duration) {
	if after <= 0 {
		return
	}
	opened := time.Now()
	every, share, cpu := stallCheckEvery, stallCPUShare, groupCPU
	go func() {
		tick := time.NewTicker(every)
		defer tick.Stop()
		var (
			prev     time.Duration // CPU at the last look
			prevAt   time.Time
			worked   = opened // the last look that found the processes working
			prevSeen bool
		)
		for {
			select {
			case <-t.unwatch:
				return
			case now := <-tick.C:
				if p := pid(); p > 0 {
					if c, err := cpu(p); err == nil {
						if prevSeen && float64(c-prev) >= share*float64(now.Sub(prevAt)) {
							worked = now
						}
						prev, prevAt, prevSeen = c, now, true
					}
				}
				last := t.sink.quietSince(opened)
				if worked.After(last) {
					last = worked
				}
				if quiet := now.Sub(last); quiet >= after {
					t.markStalled(last, quiet)
				} else {
					t.clearStalled()
				}
			}
		}
	}()
}

// stallNotice is the line a quiet turn's card shows.
func stallNotice(quiet time.Duration) string {
	return fmt.Sprintf("⚠️ %d phút không có tiến độ — bấm ■ Dừng nếu treo", int(quiet.Minutes()))
}

func (t *RoomTurn) markStalled(since time.Time, quiet time.Duration) {
	first := t.sink.setStalled(since, stallNotice(quiet))
	if !first {
		return
	}
	log.Printf("room turn: %s quiet since %s", t.root.ID, since.Format(time.TimeOnly))
	t.log.Status("stall", stallNotice(quiet))
	s := coord.TurnStall{MessageID: t.root.ID, AgentID: t.deps.AgentID, ChannelID: t.root.ChannelID,
		ThreadRoot: t.threadRoot, Since: since}
	if t.progress != nil {
		s.ProgressID = t.progress.ID
	}
	if task := t.Task(); task != nil {
		s.TaskID = task.ID
	}
	if err := t.deps.Coord.NoteTurnStall(s); err != nil {
		log.Printf("room turn: %v", err)
	}
}

func (t *RoomTurn) clearStalled() {
	if t.sink.setStalled(time.Time{}, "") {
		log.Printf("room turn: %s moving again", t.root.ID)
		t.log.Status("unstall", "có tiến độ trở lại")
		t.deps.Coord.ClearTurnStall(t.root.ID)
	}
}
