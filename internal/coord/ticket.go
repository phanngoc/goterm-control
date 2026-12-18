package coord

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Tickets: the workflow on the board (task-flow, steps 1–2). A ticket has a
// level — epic > story > task — and waits in the backlog until it is ready to
// be worked on; `task start` is the gate out of the backlog.
//
// The level used to live only in the title, as a "[Story] …" prefix. It is a
// column now so the gate and the board can read it, and the prefix stays: it
// is what a person scanning a list of titles sees, and what every ticket made
// before the column still carries (backfillTaskLevels reads it back out).

// Ticket levels. "" is a task that is not a ticket: no gate, no prefix.
const (
	LevelEpic  = "epic"
	LevelStory = "story"
	LevelTask  = "task"
)

// levelPrefix is the title prefix of each level, in the case people write it.
var levelPrefix = map[string]string{
	LevelEpic:  "[Epic]",
	LevelStory: "[Story]",
	LevelTask:  "[Task]",
}

// levelOrder is the order levels are tried in, so lookups are deterministic.
var levelOrder = []string{LevelEpic, LevelStory, LevelTask}

// PlanTitle is the title of the artifact that holds a ticket's plan. Any
// artifact of the task with this title counts, whatever command put it there;
// the newest is the current plan.
const PlanTitle = "plan"

// titleSpace is the leading whitespace a prefix may sit behind. The SQL
// backfill trims the same set, so the two agree on every title.
const titleSpace = " \t\r\n"

// LevelFromTitle reads a ticket level out of a title prefix — "[Story] x" is a
// story, in any case, behind any leading whitespace. "" when there is none.
func LevelFromTitle(title string) string {
	t := strings.ToLower(strings.TrimLeft(title, titleSpace))
	for _, l := range levelOrder {
		if strings.HasPrefix(t, "["+l+"]") {
			return l
		}
	}
	return ""
}

// normalizeLevel settles a new task's level and title. A level given adds its
// prefix to a title that has none; no level given takes it from the prefix, so
// a ticket opened the old way ("[Story] x", no flag) gets the same level the
// backfill would give it. A prefix that names a different level is refused
// rather than guessed at.
func normalizeLevel(level, title string) (string, string, error) {
	l := strings.ToLower(strings.TrimSpace(level))
	if l != "" {
		if _, ok := levelPrefix[l]; !ok {
			return "", "", fmt.Errorf("coord: level must be epic, story or task (got %q)", level)
		}
	}
	fromTitle := LevelFromTitle(title)
	switch {
	case l == "":
		return fromTitle, title, nil
	case fromTitle == "":
		return l, levelPrefix[l] + " " + strings.TrimLeft(title, titleSpace), nil
	case fromTitle == l:
		return l, title, nil
	default:
		return "", "", fmt.Errorf("coord: the title says %s but the level is %s — drop the prefix or make them agree",
			levelPrefix[fromTitle], l)
	}
}

// levelBackfillKey is the meta row holding the last tasks.rowid the level
// backfill has looked at.
const levelBackfillKey = "tasks_level_backfill_rowid"

// backfillTaskLevels gives every ticket that predates the level column the
// level its title prefix names. It runs on every open, but only over the rows
// added since the last run (rowid above the watermark in meta): the first
// open does the whole table, later ones see only what an older binary wrote
// in the meantime — a deploy restarts the gateways one by one — and an open
// with nothing new writes nothing. Only rows whose level is still empty are
// touched, so overlapping runs agree. updated_at is left alone: reading a
// level out of a title is not the ticket moving.
//
// The watermark is the max rowid read BEFORE the update, so a row inserted
// while it runs sits above it and is looked at next time. A watermark above
// every rowid means they were renumbered (VACUUM does that to a table without
// an INTEGER PRIMARY KEY) or the newest rows deleted; it starts over from 0.
func (db *DB) backfillTaskLevels() error {
	var max int64
	if err := db.conn.QueryRow(`SELECT coalesce(max(rowid), 0) FROM tasks`).Scan(&max); err != nil {
		return err
	}
	var mark int64
	var raw string
	switch err := db.conn.QueryRow(`SELECT value FROM meta WHERE key = ?`, levelBackfillKey).Scan(&raw); {
	case err == nil:
		mark, _ = strconv.ParseInt(raw, 10, 64)
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	if mark > max {
		mark = 0
	}
	if mark == max {
		return nil
	}
	var whens, likes []string
	var whenArgs, likeArgs []any
	for _, l := range levelOrder {
		cond := `ltrim(title, ?) LIKE ?`
		whens = append(whens, `WHEN `+cond+` THEN ?`)
		whenArgs = append(whenArgs, titleSpace, "["+l+"]%", l)
		likes = append(likes, cond)
		likeArgs = append(likeArgs, titleSpace, "["+l+"]%")
	}
	// LIKE is case-insensitive for ASCII in SQLite, which is the rule here;
	// '[' and ']' are not LIKE wildcards.
	args := append(append(whenArgs, mark), likeArgs...)
	if _, err := db.conn.Exec(`UPDATE tasks SET level = CASE `+strings.Join(whens, " ")+` ELSE level END
		WHERE rowid > ? AND level = '' AND (`+strings.Join(likes, " OR ")+`)`, args...); err != nil {
		return err
	}
	_, err := db.conn.Exec(`INSERT INTO meta (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, levelBackfillKey, fmt.Sprint(max))
	return err
}

// StartGateError is a `task start` refused: what the ticket still lacks, each
// item with the command that supplies it.
type StartGateError struct {
	TaskID  string
	Level   string
	Missing []string
}

func (e *StartGateError) Error() string {
	return fmt.Sprintf("coord: %s (%s) cannot start yet — missing:\n  - %s",
		e.TaskID, e.Level, strings.Join(e.Missing, "\n  - "))
}

// StartTask moves a ticket from the backlog into the queue, where agents claim
// it. The gate depends on the level: a task needs its plan (an artifact titled
// "plan") and its acceptance criteria; an epic or a story needs at least one
// child, i.e. to have been split. A task with no level has no gate.
//
// Anything missing is refused with a *StartGateError naming all of it at once,
// so the caller fixes everything in one go rather than one refusal at a time.
func (db *DB) StartTask(taskID, byAgent string) (*Task, error) {
	t, err := db.GetTask(taskID)
	if err != nil {
		return nil, err
	}
	// An epic or story leaves the backlog by itself the moment it is split
	// (parkOnChildren): it waits on its children, which is what starting it
	// would have led to. Starting it is then already done, not an error — the
	// workflow written before that (sub, then start) still runs.
	if t.State == TaskBlocked && t.BlockedOn == BlockedOnChildren && (t.Level == LevelEpic || t.Level == LevelStory) {
		return t, nil
	}
	if t.State != TaskBacklog {
		return nil, fmt.Errorf("coord: %s is %s, not in the backlog — only a backlog ticket is started", taskID, t.State)
	}
	missing, err := db.StartMissing(t)
	if err != nil {
		return nil, err
	}
	if len(missing) > 0 {
		return nil, &StartGateError{TaskID: taskID, Level: t.Level, Missing: missing}
	}
	now := time.Now()
	// Guarded on the state read above, so two starts move it once. The lease
	// is set to now: the queue reads "lease in the past" as free.
	res, err := db.conn.Exec(`UPDATE tasks SET state = ?, lease_until = ?, updated_at = ?
		WHERE id = ? AND state = ?`, TaskSubmitted, ts(now), ts(now), taskID, TaskBacklog)
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", taskID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, fmt.Errorf("coord: %s moved on before it could be started — check its state", taskID)
	}
	_ = db.appendEvent(taskID, byAgent, TaskBacklog, TaskSubmitted, "started by "+byAgent)
	db.releaseBacklogWaits(taskID, byAgent)
	return db.GetTask(taskID)
}

// StartMissing lists what t lacks before it may leave the backlog, each item
// with the command that supplies it. Empty means `task start` will pass.
func (db *DB) StartMissing(t *Task) ([]string, error) {
	var missing []string
	switch t.Level {
	case LevelTask:
		ok, err := db.HasPlan(t.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			missing = append(missing, fmt.Sprintf(
				"a plan, as an artifact titled %q: bomclaw task plan --id %s --file plan.md", PlanTitle, t.ID))
		}
		if strings.TrimSpace(t.Acceptance) == "" {
			missing = append(missing, fmt.Sprintf(
				"acceptance criteria: bomclaw task accept --id %s --acceptance \"1. …\"", t.ID))
		}
	case LevelEpic, LevelStory:
		var n int
		if err := db.conn.QueryRow(`SELECT count(*) FROM tasks WHERE parent_id = ? AND state NOT IN (?, ?)`,
			t.ID, TaskCanceled, TaskRejected).Scan(&n); err != nil {
			return nil, fmt.Errorf("children of %s: %w", t.ID, err)
		}
		if n == 0 {
			next := LevelTask
			if t.Level == LevelEpic {
				next = LevelStory
			}
			missing = append(missing, fmt.Sprintf(
				"at least one child ticket — split it first: bomclaw task sub --parent %s --level %s --backlog --title … --body … --acceptance …",
				t.ID, next))
		}
	}
	return missing, nil
}

// BacklogChildren returns the children of parentID still in the backlog,
// oldest first, and how many of its children are open at all. A parent that
// blocks on children which are all in the backlog waits until someone starts
// them — nothing else will wake it — so `task block` says so.
func (db *DB) BacklogChildren(parentID string) (backlog []string, open int, err error) {
	children, err := db.Children(parentID)
	if err != nil {
		return nil, 0, err
	}
	for _, c := range children {
		if isTerminal(c.State) {
			continue
		}
		open++
		if c.State == TaskBacklog {
			backlog = append(backlog, c.ID)
		}
	}
	return backlog, open, nil
}

// HasPlan reports whether the task has produced a plan artifact with
// something in it: text (preview holds the trimmed start of the content, so a
// whitespace-only file has none) or a link to where the plan lives.
func (db *DB) HasPlan(taskID string) (bool, error) {
	var n int
	if err := db.conn.QueryRow(`SELECT count(*) FROM artifacts WHERE task_id = ? AND lower(trim(title)) = ?
		AND (preview != '' OR (kind = ? AND url != ''))`,
		taskID, PlanTitle, ArtifactLink).Scan(&n); err != nil {
		return false, fmt.Errorf("plan of %s: %w", taskID, err)
	}
	return n > 0, nil
}

// PutPlan files content as the task's plan: a new artifact titled "plan" —
// a new version when there already is one, the newest being current — and a
// "plan updated" event on the task. It returns the artifact and its version.
func (db *DB) PutPlan(taskID, byAgent string, content []byte, filename string) (*Artifact, int, error) {
	if len(bytes.TrimSpace(content)) == 0 {
		return nil, 0, fmt.Errorf("coord: the plan is empty")
	}
	var prior int
	if err := db.conn.QueryRow(`SELECT count(*) FROM artifacts WHERE task_id = ? AND lower(trim(title)) = ?`,
		taskID, PlanTitle).Scan(&prior); err != nil {
		return nil, 0, fmt.Errorf("plan of %s: %w", taskID, err)
	}
	if strings.TrimSpace(filename) == "" {
		filename = "plan.md"
	}
	a, err := db.PutArtifact(NewArtifact{
		TaskID: taskID, Kind: ArtifactDocument, Title: PlanTitle, Filename: filename,
		ContentType: "text/markdown", Content: content, CreatedBy: byAgent,
	})
	if err != nil {
		return nil, 0, err
	}
	version := prior + 1
	state := ""
	if t, err := db.GetTask(taskID); err == nil {
		state = t.State
	}
	_ = db.appendEvent(taskID, byAgent, state, state, fmt.Sprintf("plan updated (v%d): %s", version, a.ID))
	return a, version, nil
}
