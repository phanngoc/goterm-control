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
// `task show` read. A task that ends — done, fail, close, cancel — leaves the
// stage (trigger tasks_stage_ends_v1); the PR stays, as the record of what
// delivered it.
//
// The PR is always kept as a full link, https://github.com/<owner>/<name>/pull/<n>
// (NormalizePRURL): the board renders it as a link labelled "PR", so it must
// not be able to point anywhere else.

// StageReview is a ticket whose PR is waiting for a review.
const StageReview = "review"

// maxPRURL bounds what is read: a link, not a document.
const maxPRURL = 500

// NormalizePRURL checks a PR link and returns it in the one form kept:
// https://github.com/<owner>/<name>/pull/<n>. Anything else — another host,
// http, credentials or a port in it, whitespace — is refused; a trailing
// /files, query or fragment is dropped.
func NormalizePRURL(in string) (string, error) {
	s := strings.TrimSpace(in)
	bad := func() (string, error) {
		return "", fmt.Errorf("coord: %q is not a GitHub PR link (https://github.com/<owner>/<repo>/pull/<n>)", truncateRunes(in, 80))
	}
	if s == "" || len(s) > maxPRURL || strings.IndexFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
		return bad()
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Opaque != "" {
		return bad()
	}
	if host := strings.ToLower(u.Hostname()); host != "github.com" && host != "www.github.com" {
		return bad()
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 4 || parts[2] != "pull" {
		return bad()
	}
	repo, err := ParseGitHubRepo(parts[0] + "/" + parts[1])
	if err != nil {
		return bad()
	}
	n, ok := prNumber(parts[3])
	if !ok {
		return bad()
	}
	return prLink(repo, n), nil
}

// prNumber reads a PR number: digits only, no sign, no leading zero.
func prNumber(s string) (int, bool) {
	if s == "" || len(s) > 9 || s[0] == '0' {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n > 0
}

func prLink(repo string, n int) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", repo, n)
}

// ResolvePR turns what `task review --pr` was given into the link to keep
// (NormalizePRURL): a link as it is; "owner/name#123" against that repo; a
// bare "123" or "#123" against a repo of the task's project. originRepo is
// the GitHub repo of `git remote origin` in the folder the command was typed
// in ("" for none — the caller refuses an origin that is not GitHub): it
// picks among the project's repos when it is one of them, and decides alone
// only for a task with no project repos. Otherwise the project's primary repo
// is used — a run's folder may well sit in an unrelated repo (runs/ is inside
// goterm-shared). With no repo at all a number is refused: it does not say
// which repo.
func (db *DB) ResolvePR(channelID, originRepo, pr string) (string, error) {
	pr = strings.TrimSpace(pr)
	if pr == "" {
		return "", fmt.Errorf("coord: say which PR is in review (--pr <url | number>)")
	}
	if len(pr) > maxPRURL {
		return "", fmt.Errorf("coord: the PR reference is %d characters (max %d) — give its link", len(pr), maxPRURL)
	}
	if strings.Contains(pr, "://") {
		return NormalizePRURL(pr)
	}
	notPR := fmt.Errorf("coord: %q is not a PR — give its link, its number, or owner/name#number", truncateRunes(pr, 80))
	if i := strings.Index(pr, "#"); i > 0 {
		repo, err := ParseGitHubRepo(pr[:i])
		if err != nil || strings.Count(pr[:i], "/") != 1 {
			return "", notPR
		}
		n, ok := prNumber(pr[i+1:])
		if !ok {
			return "", notPR
		}
		return prLink(repo, n), nil
	}
	n, ok := prNumber(strings.TrimPrefix(pr, "#"))
	if !ok {
		return "", notPR
	}
	var project []string // GitHub repos of the task's project, primary first
	if channelID != "" {
		if repos, err := db.ListRepos(channelID); err == nil {
			for _, r := range repos {
				if r.Provider == "" || r.Provider == "github" {
					project = append(project, r.Repo)
				}
			}
		}
	}
	repo := ""
	switch {
	case originRepo != "" && len(project) == 0:
		repo = originRepo
	case originRepo != "":
		repo = project[0]
		for _, r := range project {
			if strings.EqualFold(r, originRepo) {
				repo = r
				break
			}
		}
	case len(project) > 0:
		repo = project[0]
	}
	if repo == "" {
		return "", fmt.Errorf("coord: PR %d of which repo? This folder has no GitHub `git remote origin` and the "+
			"task's project has no repo — give its link or owner/name#%d", n, n)
	}
	if _, err := ParseGitHubRepo(repo); err != nil {
		return "", err
	}
	return prLink(repo, n), nil
}

// SetTaskReview marks an open task as waiting for the review of pr — a PR
// link, kept as NormalizePRURL gives it (the CLI turns a number into one with
// ResolvePR first) — and returns it. Not fenced: the holder says it from its
// run, a person from the dashboard, and either is the same fact. Marking it
// again replaces the PR — a second PR for the same ticket is the one now in
// review.
func (db *DB) SetTaskReview(taskID, byAgent, pr string) (*Task, error) {
	t, err := db.GetTask(taskID)
	if err != nil {
		return nil, err
	}
	if isTerminal(t.State) {
		return nil, fmt.Errorf("coord: %s is %s — a finished task has nothing left in review", taskID, t.State)
	}
	link, err := NormalizePRURL(pr)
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
