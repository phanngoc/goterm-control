package coord

import (
	"fmt"
	"strings"
)

// Schedule list states a screen filters on. "" is every schedule.
const (
	ScheduleStateEnabled  = "enabled"  // switched on and still due to fire
	ScheduleStateDisabled = "disabled" // switched off by a person or by the failure ladder
	ScheduleStateFailing  = "failing"  // the last firing failed: the streak is above zero
)

// MaxSchedulePage caps one page of schedules or runs, whatever a caller asks.
const MaxSchedulePage = 200

// ScheduleQuery is one page of the schedules screen.
type ScheduleQuery struct {
	// ChannelID scopes to one project; NoChannel asks for the machine-wide
	// ones; "" is every project.
	ChannelID string
	// Search matches the name and the payload (a command line, a task title),
	// case-insensitively, as a substring.
	Search string
	// State is "", or one of the ScheduleState* values.
	State string
	// PayloadKind is "", or agent / command / heartbeat.
	PayloadKind string
	Limit       int // default 20, at most MaxSchedulePage
	Offset      int
}

// SchedulePage is a page of schedules and how many match in all.
type SchedulePage struct {
	Schedules []Schedule `json:"schedules"`
	Total     int        `json:"total"`
	Limit     int        `json:"limit"`
	Offset    int        `json:"offset"`
}

// QuerySchedules filters and pages the schedules, in the order ListSchedules
// uses: enabled first, then soonest.
func (db *DB) QuerySchedules(q ScheduleQuery) (*SchedulePage, error) {
	limit, offset := pageBounds(q.Limit, q.Offset)

	var where []string
	var args []any
	switch q.ChannelID {
	case "":
	case NoChannel:
		where = append(where, `channel_id = ''`)
	default:
		where = append(where, `channel_id = ?`)
		args = append(args, q.ChannelID)
	}
	switch q.State {
	case "":
	case ScheduleStateEnabled:
		where = append(where, `enabled = 1`)
	case ScheduleStateDisabled:
		where = append(where, `enabled = 0`)
	case ScheduleStateFailing:
		where = append(where, `consecutive_failures > 0`)
	default:
		return nil, fmt.Errorf("coord: schedule state %q must be enabled, disabled or failing", q.State)
	}
	switch q.PayloadKind {
	case "":
	case PayloadAgent, PayloadCommand, PayloadHeartbeat:
		where = append(where, `payload_kind = ?`)
		args = append(args, q.PayloadKind)
	default:
		return nil, fmt.Errorf("coord: payload kind %q must be agent, command or heartbeat", q.PayloadKind)
	}
	if s := strings.TrimSpace(q.Search); s != "" {
		like := "%" + likeEscape(strings.ToLower(s)) + "%"
		where = append(where, `(lower(name) LIKE ? ESCAPE '\' OR lower(payload) LIKE ? ESCAPE '\')`)
		args = append(args, like, like)
	}
	cond := ""
	if len(where) > 0 {
		cond = ` WHERE ` + strings.Join(where, ` AND `)
	}

	page := &SchedulePage{Schedules: []Schedule{}, Limit: limit, Offset: offset}
	if err := db.conn.QueryRow(`SELECT count(*) FROM schedules`+cond, args...).Scan(&page.Total); err != nil {
		return nil, fmt.Errorf("count schedules: %w", err)
	}
	rows, err := db.conn.Query(`SELECT `+scheduleCols+` FROM schedules`+cond+
		` ORDER BY enabled DESC, next_run_at, name LIMIT ? OFFSET ?`,
		append(args, limit, offset)...)
	if err != nil {
		return nil, fmt.Errorf("query schedules: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		s, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		page.Schedules = append(page.Schedules, *s)
	}
	return page, rows.Err()
}

// RunPage is a page of one schedule's firings, with how many there are of
// each status — the history panel's filter chips show those counts.
type RunPage struct {
	Runs   []ScheduleRun  `json:"runs"`
	Total  int            `json:"total"` // matching Status
	Counts map[string]int `json:"counts"`
	Limit  int            `json:"limit"`
	Offset int            `json:"offset"`
}

// ScheduleRunsPage lists a schedule's firings newest first. status "" is every
// status. The history is only as long as schedules.run_retention_days keeps.
func (db *DB) ScheduleRunsPage(scheduleID, status string, limit, offset int) (*RunPage, error) {
	limit, offset = pageBounds(limit, offset)
	switch status {
	case "", ScheduleRunPending, ScheduleRunOK, ScheduleRunFailed, ScheduleRunSkipped:
	default:
		return nil, fmt.Errorf("coord: run status %q must be pending, ok, failed or skipped", status)
	}

	page := &RunPage{Runs: []ScheduleRun{}, Counts: map[string]int{}, Limit: limit, Offset: offset}
	crows, err := db.conn.Query(`SELECT status, count(*) FROM schedule_runs
		WHERE schedule_id = ? GROUP BY status`, scheduleID)
	if err != nil {
		return nil, fmt.Errorf("count schedule runs: %w", err)
	}
	all := 0
	for crows.Next() {
		var st string
		var n int
		if err := crows.Scan(&st, &n); err != nil {
			crows.Close()
			return nil, fmt.Errorf("count schedule runs: %w", err)
		}
		page.Counts[st] = n
		all += n
	}
	crows.Close()
	if err := crows.Err(); err != nil {
		return nil, err
	}
	page.Total = all
	if status != "" {
		page.Total = page.Counts[status]
	}

	q := `SELECT id, schedule_id, task_id, started_at, ended_at, status, exit_code, output
		FROM schedule_runs WHERE schedule_id = ?`
	args := []any{scheduleID}
	if status != "" {
		q += ` AND status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY started_at DESC LIMIT ? OFFSET ?`
	rows, err := db.conn.Query(q, append(args, limit, offset)...)
	if err != nil {
		return nil, fmt.Errorf("schedule runs page: %w", err)
	}
	defer rows.Close()
	runs, err := scanScheduleRuns(rows)
	if err != nil {
		return nil, err
	}
	page.Runs = runs
	return page, nil
}

func pageBounds(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = 20
	}
	if limit > MaxSchedulePage {
		limit = MaxSchedulePage
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// likeEscape makes % and _ in a search mean themselves under ESCAPE '\'.
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
