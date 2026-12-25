package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/deploy"
)

// Watching CI so that no turn has to.
//
// A turn that pushed a pull request runs `bomclaw ci wait` and ends
// (coord/ciwaits.go says why). This is the other half: the agent's own gateway
// looks at the checks every CIWatchInterval and, when they are done, opens the
// same session again with handBack — a room turn in its thread, a task run in
// its task session.
//
//	red                  → reopened with the failing checks and the end of their log
//	green                → reopened, to go on
//	green, --merge       → merged at the commit that was checked, then reopened
//	green, --deploy all  → merged, then deploy.sh, whose own hand-back reopens it
//	                       once the new build is up (deployresume.go)
//	anything else        → reopened with what it was: a new commit on the branch,
//	                       the pull request closed, no checks at all, too long
//
// What a turn may leave to be done while nobody is looking is a list of two —
// merge this commit, run deploy.sh — and not a command of its own: this runs
// in the gateway, outside the sandbox the turn runs in.

const (
	// CIWatchInterval is how often a waiting pull request is looked at. Three
	// calls a look: well under GitHub's 5,000 an hour with ten waiting.
	CIWatchInterval = 20 * time.Second
	// ciSettle is how long after the wait began an answer is believed: GitHub
	// registers the checks of a push one workflow at a time, and shows a job
	// run again as failed until the new run is queued.
	ciSettle = 30 * time.Second
	// ciNoChecks is how long a commit may go without a single check.
	ciNoChecks = 3 * time.Minute
	// ciPatience is how long checks may take before the session is told they
	// are not done. A runner stuck in GitHub's queue can sit there for hours.
	ciPatience = 90 * time.Minute
	// ciDeployPatience is how long a deploy may take to come back: the build,
	// up to DEPLOY_WAIT for running turns, the restart.
	ciDeployPatience = 30 * time.Minute
	// ciMaxErrors in a row (about ten minutes) of GitHub not answering.
	ciMaxErrors = 30
	// ciLogLines is how much of a failing job's log goes to the session.
	ciLogLines = 30
)

// CIWatcher moves one agent's CI waits.
type CIWatcher struct {
	db      *coord.DB
	agentID string
	// Gated says whether an approval rule holds a command back. A merge or a
	// deploy a person must approve is not done here behind their back.
	Gated func(command string) (rule string, gated bool)

	now       func() time.Time
	runDeploy func(w coord.CIWait) (out string, code int, err error)
	deploys   sync.WaitGroup

	mu       sync.Mutex
	errs     map[string]int // looks that failed in a row, by wait
	deferred map[string]int // deploys told to come back later, by wait
}

// NewCIWatcher watches the waits of agentID.
func NewCIWatcher(db *coord.DB, agentID string) *CIWatcher {
	return &CIWatcher{db: db, agentID: agentID, now: time.Now, runDeploy: runDeployScript,
		errs: map[string]int{}, deferred: map[string]int{}}
}

// Start looks until ctx ends.
func (c *CIWatcher) Start(ctx context.Context) {
	go func() {
		t := time.NewTicker(CIWatchInterval)
		defer t.Stop()
		for {
			c.Look(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// Look moves every wait that can move.
func (c *CIWatcher) Look(ctx context.Context) {
	waits, err := c.db.LiveCIWaits(c.agentID)
	if err != nil {
		log.Printf("ci wait: %v", err)
		return
	}
	for _, w := range waits {
		if ctx.Err() != nil {
			return
		}
		c.look(ctx, w)
	}
	// A task parked with nothing left to wait for would stay parked.
	stranded, err := c.db.StrandedCITasks(c.agentID)
	if err != nil {
		log.Printf("ci wait: %v", err)
	}
	for _, id := range stranded {
		if ok, err := c.db.WakeTaskOnCI(id, "[ci] The CI wait of this task ended without an outcome reaching it (canceled, or it was "+
			"over before the run ended). Look at the pull request and go on."); err != nil {
			log.Printf("ci wait: %v", err)
		} else if ok {
			NotifyAgents(c.db, c.agentID, "", "about "+id+", no longer waiting for CI")
		}
	}
}

func (c *CIWatcher) look(ctx context.Context, w coord.CIWait) {
	age := c.now().Sub(w.UpdatedAt)
	switch w.State {
	case coord.CIDeploying:
		// deploy.sh hands `all` back itself. This is for the one that never does.
		if age > ciDeployPatience {
			c.back(w, fmt.Sprintf("⚠️ %s đã merge, deploy chạy từ %s mà không báo kết quả.", ciName(w), w.UpdatedAt.Local().Format("15:04")),
				"xem `~/.bomclaw/logs/deploy-*.log` và commit đang chạy; chưa lên thì chạy lại `~/.bomclaw/deploy.sh "+w.Deploy+"`, rồi báo lại.")
		}
		return
	case coord.CIMerged:
		c.deploy(w)
		return
	}
	if w.TaskID != "" && w.MentionID == "" {
		if t, err := c.db.GetTask(w.TaskID); err == nil && (t.State == coord.TaskCanceled || t.State == coord.TaskRejected) {
			c.move(w, w.State, coord.CIDone, "the task was "+t.State)
			return
		}
	}

	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	s, err := readCI(ctx, w)
	if ctx.Err() != nil && err != nil {
		err = ctx.Err()
	}
	if err != nil {
		n := c.count(c.errs, w.ID)
		log.Printf("ci wait: %s: %v (%d in a row)", ciRef(w), err, n)
		if n >= ciMaxErrors {
			c.back(w, "⚠️ Không đọc được CI của "+ciName(w)+": "+truncateLine(err.Error(), 200),
				"kiểm `gh auth status` và PR, rồi chờ lại hoặc báo lại.")
		}
		return
	}
	c.forget(c.errs, w.ID)

	fresh := c.now().Sub(w.CreatedAt) < ciSettle
	again := fmt.Sprintf("`bomclaw ci wait %d%s`", w.PR, ciFlags(w))
	switch {
	case s.Merged && s.Head == w.SHA && w.Merge:
		c.merged(w, s.MergeSHA) // ours, cut off before it was written down; or someone was faster
	case s.Merged:
		c.back(w, "ℹ️ "+ciName(w)+" đã được merge trong lúc chờ CI.", "làm tiếp phần còn lại.")
	case s.Closed:
		c.back(w, "ℹ️ "+ciName(w)+" đã bị đóng mà không merge.", "xem vì sao, rồi báo lại.")
	case s.Head != w.SHA:
		c.back(w, fmt.Sprintf("ℹ️ %s có commit mới `%s`; CI đang chờ là của `%s`. Chưa merge gì.", ciName(w), short(s.Head), short(w.SHA)),
			"nếu commit đó là của bạn thì chờ lại bằng "+again+".")
	case len(s.Failed) > 0 && fresh:
		// A job run again keeps its old answer until GitHub has queued it.
	case len(s.Failed) > 0:
		c.back(w, c.redText(ctx, w, s),
			"đọc log, sửa, push, rồi chờ lại bằng "+again+". Lỗi không do thay đổi này (runner hỏng, test chập chờn) thì chạy lại job và chờ lại.")
	case s.Total == 0 && c.now().Sub(w.CreatedAt) > ciNoChecks:
		c.back(w, "⚠️ "+ciName(w)+" không có check nào chạy. Chưa merge gì.", "xem repo có CI cho nhánh này không, rồi tự quyết bước tiếp theo.")
	case s.Total == 0 || len(s.Pending) > 0 || fresh:
		if c.now().Sub(w.CreatedAt) > ciPatience {
			c.back(w, fmt.Sprintf("⌛ CI của %s chưa xong sau %d phút: %s. Chưa merge gì.", ciName(w), int(ciPatience/time.Minute), strings.Join(s.Pending, ", ")),
				"xem job kẹt ở đâu, rồi chờ lại bằng "+again+" hoặc báo lại.")
		}
	case w.Merge:
		c.merge(ctx, w)
	default:
		c.back(w, fmt.Sprintf("✅ CI xanh: %s, %d check.", ciName(w), s.Total), "làm tiếp phần còn lại.")
	}
}

// merge merges the commit whose checks passed, and nothing else: GitHub
// refuses when the head has moved.
func (c *CIWatcher) merge(ctx context.Context, w coord.CIWait) {
	if rule, gated := c.gated(fmt.Sprintf("gh pr merge %d --merge", w.PR)); gated {
		c.back(w, "✅ CI xanh: "+ciName(w)+". Chưa merge: luật `"+rule+"` cần người duyệt.", "chạy `gh pr merge` để xin duyệt.")
		return
	}
	if w.State != coord.CIMerging && !c.move(w, w.State, coord.CIMerging, "") {
		return // canceled just now
	}
	w.State = coord.CIMerging
	var res struct {
		SHA string `json:"sha"`
	}
	err := GitHubAPI(ctx, http.MethodPut, fmt.Sprintf("repos/%s/pulls/%d/merge", w.Repo, w.PR),
		map[string]string{"sha": w.SHA, "merge_method": "merge"}, &res)
	if err != nil && ctx.Err() != nil {
		return // cut off by a restart or a timeout: the next look sees whether it went through
	}
	if err != nil {
		// It may have gone through and only the answer been lost.
		if s, serr := readCI(ctx, w); serr == nil && s.Merged && s.Head == w.SHA {
			c.merged(w, s.MergeSHA)
			return
		}
		c.back(w, "⚠️ CI xanh nhưng không merge được "+ciName(w)+": "+truncateLine(err.Error(), 300),
			"thường là xung đột với main: cập nhật nhánh, push, rồi chờ lại bằng "+fmt.Sprintf("`bomclaw ci wait %d%s`", w.PR, ciFlags(w))+".")
		return
	}
	c.merged(w, res.SHA)
}

// merged is what follows a merge: the deploy, or the session.
func (c *CIWatcher) merged(w coord.CIWait, sha string) {
	log.Printf("ci wait: %s merged as %s", ciRef(w), short(sha))
	if w.Deploy == "" {
		c.back(w, fmt.Sprintf("✅ CI xanh, đã merge %s: `%s`.", ciName(w), short(sha)), "làm tiếp phần còn lại, rồi báo kết quả.")
		return
	}
	if c.move(w, w.State, coord.CIMerged, "merged as "+sha) {
		w.State = coord.CIMerged
		c.deploy(w)
	}
}

// deploy runs deploy.sh for a merged wait, beside the loop: the build takes
// minutes and other waits must not stand behind it.
func (c *CIWatcher) deploy(w coord.CIWait) {
	if rule, gated := c.gated("~/.bomclaw/deploy.sh " + w.Deploy); gated {
		c.back(w, "✅ Đã merge "+ciName(w)+". Chưa deploy: luật `"+rule+"` cần người duyệt.", "chạy `~/.bomclaw/deploy.sh "+w.Deploy+"` để xin duyệt.")
		return
	}
	if !c.move(w, coord.CIMerged, coord.CIDeploying, "") {
		return
	}
	w.State = coord.CIDeploying
	c.deploys.Add(1)
	go func() {
		defer c.deploys.Done()
		out, code, err := c.runDeploy(w)
		rerun := "`~/.bomclaw/deploy.sh " + w.Deploy + "`"
		switch {
		case err == nil && code == 0 && w.Deploy == "all":
			log.Printf("ci wait: %s: deploy handed over to its restart", ciRef(w))
		case err == nil && code == 0:
			c.back(w, "🚀 CI xanh, đã merge và deploy dashboard: "+ciName(w)+".", "kiểm thay đổi trên bot.bomclaw.org, rồi báo lại ngắn gọn: đã kiểm gì, thấy gì.")
		case err == nil && code == deployBusy && c.count(c.deferred, w.ID) < ciMaxErrors:
			// Another deploy is building or restarting: the next look tries again.
			c.move(w, coord.CIDeploying, coord.CIMerged, "another deploy is under way")
		default:
			if err != nil {
				out = strings.TrimSpace(out + "\n" + err.Error())
			}
			c.back(w, "⚠️ Đã merge "+ciName(w)+" nhưng deploy hỏng, bản đang chạy vẫn là bản cũ:\n\n"+fence(lastLines(out, ciLogLines)),
				"xem lỗi, sửa hoặc chạy lại "+rerun+", rồi báo lại.")
		}
	}()
}

// back opens the session again and ends the wait. In that order: a crash in
// between tells a session twice, the other way round it is never told.
func (c *CIWatcher) back(w coord.CIWait, text, ask string) {
	r, err := handBack(c.db, DeployWaiter{Agent: w.AgentID, TaskID: w.TaskID, MentionID: w.MentionID}, coord.FollowUpFromCI, text,
		func(agent string) string {
			return "↩ @" + agent + " — phiên đang chờ CI này được mở lại: " + ask
		})
	if err != nil {
		n := c.count(c.errs, "back:"+w.ID)
		log.Printf("ci wait: %s: %v", ciRef(w), err)
		if n < ciMaxErrors && !errors.Is(err, coord.ErrNotFound) {
			return // looked at again next time
		}
	} else {
		log.Printf("ci wait: %s: back to %s: %s", ciRef(w), r, firstLine(text))
	}
	c.move(w, w.State, coord.CIDone, firstLine(text))
	c.forget(c.errs, w.ID)
	c.forget(c.errs, "back:"+w.ID)
	c.forget(c.deferred, w.ID)
}

func (c *CIWatcher) move(w coord.CIWait, from, to, note string) bool {
	ok, err := c.db.MoveCIWait(w.ID, from, to, note)
	if err != nil {
		log.Printf("ci wait: %v", err)
	}
	return ok
}

func (c *CIWatcher) gated(command string) (string, bool) {
	if c.Gated == nil {
		return "", false
	}
	return c.Gated(command)
}

func (c *CIWatcher) count(m map[string]int, id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	m[id]++
	return m[id]
}

func (c *CIWatcher) forget(m map[string]int, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(m, id)
}

// ── what GitHub says ────────────────────────────────────────────────────

// PullRequest is what a wait needs to know of a pull request.
type PullRequest struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	State  string `json:"state"` // open | closed
	Merged bool   `json:"merged"`
	Draft  bool   `json:"draft"`
	// MergeSHA before the merge is GitHub's trial merge; only read when Merged.
	MergeSHA string `json:"merge_commit_sha"`
	Head     struct {
		SHA string `json:"sha"`
		Ref string `json:"ref"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

// GetPullRequest reads one pull request.
func GetPullRequest(ctx context.Context, repo string, pr int) (*PullRequest, error) {
	var p PullRequest
	if err := GitHubAPI(ctx, http.MethodGet, fmt.Sprintf("repos/%s/pulls/%d", repo, pr), nil, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

type ciCheck struct {
	Name  string
	URL   string
	JobID int64 // of a GitHub Actions job; 0 for anything else
	Why   string
}

type ciStatus struct {
	Head     string
	Merged   bool
	MergeSHA string
	Closed   bool
	Total    int
	Failed   []ciCheck
	Pending  []string
}

// readCI reads the pull request and every check of the commit w waits on.
func readCI(ctx context.Context, w coord.CIWait) (*ciStatus, error) {
	p, err := GetPullRequest(ctx, w.Repo, w.PR)
	if err != nil {
		return nil, err
	}
	s := &ciStatus{Head: p.Head.SHA, Merged: p.Merged, MergeSHA: p.MergeSHA, Closed: p.State == "closed" && !p.Merged}
	if s.Merged || s.Closed || s.Head != w.SHA {
		return s, nil // the checks no longer decide anything
	}
	var runs struct {
		Total int `json:"total_count"`
		Runs  []struct {
			ID         int64  `json:"id"`
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			URL        string `json:"html_url"`
			App        struct {
				Slug string `json:"slug"`
			} `json:"app"`
		} `json:"check_runs"`
	}
	if err := GitHubAPI(ctx, http.MethodGet, fmt.Sprintf("repos/%s/commits/%s/check-runs?per_page=100", w.Repo, w.SHA), nil, &runs); err != nil {
		return nil, err
	}
	s.Total = len(runs.Runs)
	for _, r := range runs.Runs {
		switch {
		case r.Status != "completed":
			s.Pending = append(s.Pending, r.Name)
		case r.Conclusion == "success" || r.Conclusion == "neutral" || r.Conclusion == "skipped":
		default:
			f := ciCheck{Name: r.Name, URL: r.URL, Why: r.Conclusion}
			if r.App.Slug == "github-actions" {
				f.JobID = r.ID
			}
			s.Failed = append(s.Failed, f)
		}
	}
	if runs.Total > len(runs.Runs) {
		s.Pending = append(s.Pending, fmt.Sprintf("%d check chưa đọc", runs.Total-len(runs.Runs))) // never merge on half the picture
	}
	if len(s.Failed) > 0 || len(s.Pending) > 0 {
		return s, nil
	}
	// All the checks there are have passed. Two places can still hold more: a
	// workflow whose next job has not been created yet, and services that
	// report the older commit statuses.
	var flows struct {
		Runs []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"workflow_runs"`
	}
	if err := GitHubAPI(ctx, http.MethodGet, fmt.Sprintf("repos/%s/actions/runs?head_sha=%s&per_page=50", w.Repo, w.SHA), nil, &flows); err != nil {
		return nil, err
	}
	for _, f := range flows.Runs {
		if f.Status != "completed" {
			s.Pending = append(s.Pending, f.Name)
		}
	}
	var combined struct {
		Statuses []struct {
			Context string `json:"context"`
			State   string `json:"state"`
			URL     string `json:"target_url"`
		} `json:"statuses"`
	}
	if err := GitHubAPI(ctx, http.MethodGet, fmt.Sprintf("repos/%s/commits/%s/status?per_page=100", w.Repo, w.SHA), nil, &combined); err != nil {
		return nil, err
	}
	s.Total += len(combined.Statuses)
	for _, st := range combined.Statuses {
		switch st.State {
		case "success":
		case "pending":
			s.Pending = append(s.Pending, st.Context)
		default:
			s.Failed = append(s.Failed, ciCheck{Name: st.Context, URL: st.URL, Why: st.State})
		}
	}
	return s, nil
}

// redText names what failed and shows the end of the first failing job's log,
// so the session starts at the error instead of at fetching it.
func (c *CIWatcher) redText(ctx context.Context, w coord.CIWait, s *ciStatus) string {
	var b strings.Builder
	fmt.Fprintf(&b, "❌ CI đỏ: %s.\n", ciName(w))
	for _, f := range s.Failed {
		fmt.Fprintf(&b, "\n- `%s`: %s", f.Name, f.Why)
		if f.URL != "" {
			fmt.Fprintf(&b, " ([log](%s))", f.URL)
		}
	}
	if len(s.Pending) > 0 {
		fmt.Fprintf(&b, "\n- còn chạy: %s", strings.Join(s.Pending, ", "))
	}
	for _, f := range s.Failed {
		if f.JobID == 0 {
			continue
		}
		raw, err := GitHubJobLog(ctx, w.Repo, f.JobID)
		if err != nil {
			log.Printf("ci wait: log of %s: %v", f.Name, err)
			continue
		}
		if tail := failingLines(raw, ciLogLines); tail != "" {
			fmt.Fprintf(&b, "\n\n`%s`:\n\n%s", f.Name, fence(tail))
			break
		}
	}
	return b.String()
}

// GitHubJobLog fetches the plain-text log of one Actions job. A var for tests.
var GitHubJobLog = func(ctx context.Context, repo string, job int64) (string, error) {
	path := fmt.Sprintf("repos/%s/actions/jobs/%d/logs", repo, job)
	if tok := firstNonEmptyStr(deploy.Lookup("GITHUB_TOKEN"), deploy.Lookup("GH_TOKEN")); tok != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/"+path, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+tok) // dropped by net/http on the redirect to storage
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			return "", fmt.Errorf("github %s: %s", path, resp.Status)
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		return string(b), err
	}
	gh := ghBinary()
	if gh == "" {
		return "", fmt.Errorf("no GitHub access")
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, gh, "api", path)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("gh api %s: %v %s", path, err, truncateLine(stderr.String(), 200))
	}
	return stdout.String(), nil
}

var (
	logStamp   = regexp.MustCompile(`^\x{FEFF}?\d{4}-\d\d-\d\dT[\d:.]+Z ?`)
	logColor   = regexp.MustCompile("\x1b\\[[0-9;]*[A-Za-z]")
	logFailure = regexp.MustCompile(`^\s*--- FAIL: |^panic: `)
	// logNoise is what a passing package prints: in a red `go test ./...` the
	// failure is somewhere above fifty of these.
	logNoise = regexp.MustCompile(`^(ok\s+\S+\s|\?\s+\S+\s+\[no test files\]|\s+\S+\s+coverage: |##\[(group|endgroup)\])`)
)

// failingLines is the part of a job's log that says why it failed: from its
// first failing test, or else the lines up to its last ##[error], without
// timestamps, colours and passing packages.
func failingLines(raw string, n int) string {
	var lines []string
	end := 0
	for _, l := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		l = strings.TrimRight(logColor.ReplaceAllString(logStamp.ReplaceAllString(l, ""), ""), " \t")
		if l == "" || logNoise.MatchString(l) {
			continue
		}
		if r := []rune(l); len(r) > 300 {
			l = string(r[:300]) + "…"
		}
		lines = append(lines, l)
		if strings.HasPrefix(l, "##[error]") {
			end = len(lines)
		}
	}
	if end > 0 {
		lines = lines[:end]
	}
	// A Go test names its failure and then lets every other package talk: the
	// first failure is where to start. Anything else ends with its error.
	for i, l := range lines {
		if logFailure.MatchString(l) {
			lines = lines[i:]
			if len(lines) > n {
				lines = append(lines[:n:n], "…")
			}
			return strings.Join(lines, "\n")
		}
	}
	return lastLines(strings.Join(lines, "\n"), n)
}

// fence quotes a log in a message: its @names wake nobody, and its own fences
// do not end the block.
func fence(s string) string {
	return "```\n" + strings.ReplaceAll(coord.Quiet(s), "```", "'''") + "\n```"
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// ciRef is a pull request in a log line.
func ciRef(w coord.CIWait) string { return fmt.Sprintf("%s#%d", w.Repo, w.PR) }

// ciName is a pull request in a line of a thread.
func ciName(w coord.CIWait) string {
	name := fmt.Sprintf("[%s#%d](https://github.com/%s/pull/%d)", w.Repo[strings.LastIndex(w.Repo, "/")+1:], w.PR, w.Repo, w.PR)
	if w.Title != "" {
		name += " “" + coord.Quiet(truncateLine(w.Title, 80)) + "”"
	}
	return name
}

func ciFlags(w coord.CIWait) string {
	f := ""
	if w.Merge {
		f += " --merge"
	}
	if w.Deploy != "" {
		f += " --deploy " + w.Deploy
	}
	return f
}

// CIThen says what follows green, for the turn that asked and the ones after it.
func CIThen(w coord.CIWait) string {
	switch {
	case w.Deploy != "":
		return "merge, then deploy.sh " + w.Deploy
	case w.Merge:
		return "merge"
	}
	return "nothing: back to the session"
}

// ── deploy.sh ───────────────────────────────────────────────────────────

// deployBusy is deploy.sh's exit code for "another deploy is at it; run this
// again in a minute".
const deployBusy = 3

func liveDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".bomclaw")
}

// DeployRepo is the one repository deploy.sh ships: the origin of the worktree
// it builds in. Empty on a machine that has no deploy.sh.
func DeployRepo(ctx context.Context) string {
	if _, err := os.Stat(filepath.Join(liveDir(), "deploy.sh")); err != nil {
		return ""
	}
	return deploy.RemoteRepo(ctx, filepath.Join(liveDir(), "build"))
}

// runDeployScript runs deploy.sh as the session that waited, so its restart
// hands the outcome back there. In a session of its own and writing to a file:
// the restart it causes, or somebody else's, must not take the build with it.
func runDeployScript(w coord.CIWait) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if repo := DeployRepo(ctx); !strings.EqualFold(repo, w.Repo) {
		return "", 0, fmt.Errorf("deploy.sh ships %q, not %s", repo, w.Repo)
	}
	logDir := filepath.Join(liveDir(), "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return "", 0, err
	}
	path := filepath.Join(logDir, "ci-"+w.ID+".log")
	out, err := os.Create(path)
	if err != nil {
		return "", 0, err
	}
	defer out.Close()
	cmd := exec.Command("/bin/sh", filepath.Join(liveDir(), "deploy.sh"), w.Deploy)
	cmd.Env = append(os.Environ(), "BOMCLAW_AGENT_ID="+w.AgentID, "BOMCLAW_TASK_ID="+w.TaskID,
		"BOMCLAW_MENTION_ID="+w.MentionID, "BOMCLAW_PROJECT="+w.Project)
	cmd.Stdout, cmd.Stderr = out, out
	ownSession(cmd)
	err = cmd.Run()
	said, _ := os.ReadFile(path)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return string(said), exit.ExitCode(), nil
	}
	return string(said), 0, err
}

// ── what the turns are told ─────────────────────────────────────────────

// trustedRoom reports whether a room is the operator's own, where `bomclaw ci`
// runs.
func (w *MentionWatcher) trustedRoom(channelID string) bool {
	ws, err := w.deps.Coord.ChannelWorkspace(channelID)
	return err == nil && coord.Trusted(ws)
}

// ciWaits tells a turn what its thread still waits on: the person may be
// asking about it, or changing their mind.
func (w *MentionWatcher) ciWaits(thread string) string {
	waits, err := w.deps.Coord.ThreadCIWaits(w.deps.AgentID, thread)
	if err != nil || len(waits) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Waiting for CI in this thread\n\n")
	for _, cw := range waits {
		fmt.Fprintf(&b, "- `%s` %s at `%s`, %s since %s; when green: %s\n",
			cw.ID, ciName(cw), short(cw.SHA), cw.State, cw.CreatedAt.Local().Format("15:04"), CIThen(cw))
	}
	b.WriteString("\nThis goes on by itself. If what was just said means it should not, run `bomclaw ci cancel <id>` first.\n\n")
	return b.String()
}

// dropCIWaits forgets what a turn left waiting when a person stopped it.
func (w *MentionWatcher) dropCIWaits(m coord.ChannelMessage, turnErr error) {
	if !errors.Is(turnErr, ErrRoomStopped) {
		return
	}
	if err := w.deps.Coord.CancelTurnCIWaits("", m.ID); err != nil {
		log.Printf("mentions: %v", err)
	}
}
