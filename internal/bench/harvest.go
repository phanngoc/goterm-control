package bench

import (
	"fmt"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
)

// Harvesting a replay suite from what actually went wrong.
//
// The two suites this package shipped with are saturated — every agent scores
// ten of ten on them — so they no longer say whether a change to a prompt or
// to the turn engine made anything better. The next signal has to come from
// work the agents really got wrong, and that is already written down: goals a
// reader sent back, tasks that ran out of attempts, runs the owner stopped to
// say something else.
//
// Harvest turns those into cases. It cannot turn them into a benchmark by
// itself, and does not pretend to: a real task ran against a real project in
// a state nobody recorded, and "completed" without a check is the agent's
// word for it — which is exactly what this package refuses to take. So every
// harvested case is a draft: the task as it was given, what went wrong, and
// an empty setup and check for a person (or an agent asked to) to write.
// Validate rejects drafts, so a half-finished case cannot be scored by
// accident; `bench run --skip-drafts` runs the ones that have been finished.

// CaseSource says where a harvested case came from.
type CaseSource struct {
	TaskID string    `json:"task_id"`
	Signal string    `json:"signal"` // coord.FailureRejected | FailureExhausted | FailureInterrupted
	Detail string    `json:"detail,omitempty"`
	At     time.Time `json:"at"`
	Agent  string    `json:"agent,omitempty"`
	Room   string    `json:"room,omitempty"`
	// Seen is how many times this work went wrong on record, when more than
	// once: the firings of one schedule, or one task failing two ways.
	Seen int `json:"seen,omitempty"`
}

// maxDetail bounds how much of a checker's finding or a failure's result
// travels into the suite file.
const maxDetail = 1200

// Harvest builds a draft suite from the failures recorded since a point in
// time. A task that went wrong more than one way becomes one case, carrying
// its most recent signal.
func Harvest(db *coord.DB, since time.Time, limit int) (*Suite, error) {
	failures, err := db.Failures(since, limit)
	if err != nil {
		return nil, err
	}
	s := &Suite{Name: "replay-drafts-" + time.Now().Format("2006-01-02")}
	seen := map[string]int{}
	for _, f := range failures {
		t := f.Task
		// One case per piece of work. A schedule that failed every morning
		// for a week is one lesson, not seven: its firings share a case, the
		// most recent one standing for the rest.
		key := t.ID
		if t.ScheduleID != "" {
			key = "schedule:" + t.ScheduleID
		}
		if i, ok := seen[key]; ok {
			s.Cases[i].Source.Seen++
			if f.At.After(s.Cases[i].Source.At) {
				n := s.Cases[i].Source.Seen
				s.Cases[i].Source = sourceOf(f)
				s.Cases[i].Source.Seen = n
			}
			continue
		}
		seen[key] = len(s.Cases)
		c := Case{
			ID:         "replay-" + shortTaskID(t.ID),
			Kind:       KindAutonomous,
			Title:      t.Title,
			Body:       t.Body,
			Acceptance: t.Acceptance,
			Draft:      true,
			Source:     sourceOf(f),
		}
		// Criteria that named their own checks give the case a head start:
		// the commands that should pass, still needing a setup to run in.
		if checks := coord.Checks(t.Acceptance); len(checks) > 0 {
			c.Check = strings.Join(checks, " && ")
		}
		s.Cases = append(s.Cases, c)
	}
	return s, nil
}

func sourceOf(f coord.Failure) *CaseSource {
	agent := f.Task.ClaimedBy
	if agent == "" {
		agent = f.Task.AssignedTo
	}
	detail := strings.TrimSpace(f.Detail)
	if r := []rune(detail); len(r) > maxDetail {
		detail = string(r[:maxDetail]) + "…"
	}
	return &CaseSource{TaskID: f.Task.ID, Signal: f.Signal, Detail: detail, At: f.At, Agent: agent, Room: f.Task.ChannelID, Seen: 1}
}

func shortTaskID(id string) string {
	id = strings.TrimPrefix(id, "t_")
	if i := strings.IndexByte(id, '-'); i > 0 {
		return id[:i]
	}
	return id
}

// Ready returns the suite without its drafts.
func (s *Suite) Ready() *Suite {
	out := &Suite{Name: s.Name}
	for _, c := range s.Cases {
		if !c.Draft {
			out.Cases = append(out.Cases, c)
		}
	}
	return out
}

// HarvestSummary is the harvest in a few lines, for the terminal.
func HarvestSummary(s *Suite) string {
	counts := map[string]int{}
	for _, c := range s.Cases {
		if c.Source != nil {
			counts[c.Source.Signal]++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d case(s) from real work that went wrong: %d sent back by a reader or its checks, "+
		"%d out of attempts, %d stopped by the owner.\n", len(s.Cases),
		counts[coord.FailureRejected], counts[coord.FailureExhausted], counts[coord.FailureInterrupted])
	for _, c := range s.Cases {
		src := c.Source
		times := ""
		if src.Seen > 1 {
			times = fmt.Sprintf(" ×%d", src.Seen)
		}
		fmt.Fprintf(&b, "- %s  [%s%s · %s]  %s\n", c.ID, src.Signal, times, src.At.Local().Format("02/01"), firstLine(c.Title, 70))
	}
	b.WriteString("Every case is a draft: write its setup and check, remove \"draft\", then `bomclaw bench run --suite <file> --skip-drafts`.\n")
	return b.String()
}

func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if r := []rune(s); len(r) > max {
		s = string(r[:max-1]) + "…"
	}
	return s
}
