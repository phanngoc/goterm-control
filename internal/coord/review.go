package coord

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Review: the workflow's step 4 (task-flow), on the board. A ticket whose PR
// is waiting for a review is still open — it is not done until the review is
// answered and it is merged — so review is not a state of its own: the claim
// query, the sweeps and every report keep reading the state they always did.
// It is a stage beside the state, with the PR it is about, which the board and
// `task show` read. Completing the task clears the stage; the PR stays, as
// the record of what delivered it.

// StageReview is a ticket whose PR is waiting for a review.
const StageReview = "review"

// maxPRURL bounds what is stored: a link, not a document.
const maxPRURL = 500

// ResolvePR turns what `task review --pr` was given into the link to keep: a
// URL as it is; "123" or "#123" against the project's primary GitHub repo, or
// as "#123" when the project has none; "owner/name#123" against that repo.
func (db *DB) ResolvePR(channelID, pr string) (string, error) {
	pr = strings.TrimSpace(pr)
	if pr == "" {
		return "", fmt.Errorf("coord: say which PR is in review (--pr <url | number>)")
	}
	if len(pr) > maxPRURL {
		return "", fmt.Errorf("coord: the PR reference is %d characters (max %d) — give its link", len(pr), maxPRURL)
	}
	if strings.Contains(pr, "://") {
		u, err := url.Parse(pr)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return "", fmt.Errorf("coord: %q is not an http(s) link", pr)
		}
		return pr, nil
	}
	repo := ""
	num := strings.TrimPrefix(pr, "#")
	if i := strings.LastIndex(pr, "#"); i > 0 {
		r, err := ParseGitHubRepo(pr[:i])
		if err != nil {
			return "", err
		}
		repo, num = r, pr[i+1:]
	}
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 {
		return "", fmt.Errorf("coord: %q is not a PR — give its link, its number, or owner/name#number", pr)
	}
	if repo == "" && channelID != "" {
		// Primary first (ListRepos' order); a project whose repos are all
		// secondary still has one the number most likely belongs to.
		if repos, err := db.ListRepos(channelID); err == nil {
			for _, r := range repos {
				if r.Provider == "" || r.Provider == "github" {
					repo = r.Repo
					break
				}
			}
		}
	}
	if repo == "" {
		return fmt.Sprintf("#%d", n), nil
	}
	return fmt.Sprintf("https://github.com/%s/pull/%d", repo, n), nil
}

// SetTaskReview marks an open task as waiting for the review of pr (see
// ResolvePR) and returns it. Not fenced: the holder says it from its run, a
// person from the dashboard, and either is the same fact. Marking it again
// replaces the PR — a second PR for the same ticket is the one now in review.
func (db *DB) SetTaskReview(taskID, byAgent, pr string) (*Task, error) {
	t, err := db.GetTask(taskID)
	if err != nil {
		return nil, err
	}
	if isTerminal(t.State) {
		return nil, fmt.Errorf("coord: %s is %s — a finished task has nothing left in review", taskID, t.State)
	}
	link, err := db.ResolvePR(t.ChannelID, pr)
	if err != nil {
		return nil, err
	}
	now := ts(time.Now())
	res, err := db.conn.Exec(`UPDATE tasks SET stage = ?, pr_url = ?, updated_at = ?
		WHERE id = ? AND state NOT IN (?, ?, ?, ?)`,
		StageReview, link, now, taskID, TaskCompleted, TaskFailed, TaskCanceled, TaskRejected)
	if err != nil {
		return nil, fmt.Errorf("review %s: %w", taskID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, fmt.Errorf("coord: %s finished before the review could be recorded", taskID)
	}
	_ = db.appendEvent(taskID, byAgent, t.State, t.State, "review: "+link)
	return db.GetTask(taskID)
}

// ClearTaskReview takes a task out of review without finishing it — the
// review asked for changes, or the PR was closed — and returns it. The PR
// link stays. Clearing a task that is not in review is a no-op.
func (db *DB) ClearTaskReview(taskID, byAgent string) (*Task, error) {
	t, err := db.GetTask(taskID)
	if err != nil {
		return nil, err
	}
	if t.Stage == "" {
		return t, nil
	}
	res, err := db.conn.Exec(`UPDATE tasks SET stage = '', updated_at = ? WHERE id = ? AND stage != ''`,
		ts(time.Now()), taskID)
	if err != nil {
		return nil, fmt.Errorf("end review of %s: %w", taskID, err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		_ = db.appendEvent(taskID, byAgent, t.State, t.State, "review ended (stage cleared)")
	}
	return db.GetTask(taskID)
}
