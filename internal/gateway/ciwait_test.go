package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/session"
)

const testSHA = "aaaaaaaa11111111aaaaaaaa11111111aaaaaaaa"

// fakeGitHub is one pull request and its checks.
type fakeGitHub struct {
	mu       sync.Mutex
	head     string
	state    string
	merged   bool
	checks   []map[string]any
	flows    []map[string]any
	statuses []map[string]any
	down     error
	mergeErr error
	merges   []map[string]string
}

func check(id int, name, status, conclusion string) map[string]any {
	return map[string]any{"id": id, "name": name, "status": status, "conclusion": conclusion,
		"html_url": "https://github.com/x/job/" + name, "app": map[string]any{"slug": "github-actions"}}
}

func (g *fakeGitHub) call(_ context.Context, method, path string, in, out any) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.down != nil {
		return g.down
	}
	var v any
	switch {
	case method == http.MethodPut && strings.HasSuffix(path, "/pulls/420/merge"):
		if g.mergeErr != nil {
			return g.mergeErr
		}
		g.merges = append(g.merges, in.(map[string]string))
		g.merged, g.state = true, "closed"
		v = map[string]any{"sha": "bbbbbbbb2222", "merged": true}
	case strings.HasSuffix(path, "/pulls/420"):
		v = map[string]any{"number": 420, "title": "ci wait", "state": g.state, "merged": g.merged, "merge_commit_sha": "bbbbbbbb2222",
			"head": map[string]any{"sha": g.head, "ref": "feat/ci-wait"}, "base": map[string]any{"ref": "main"}}
	case strings.Contains(path, "/check-runs"):
		v = map[string]any{"total_count": len(g.checks), "check_runs": g.checks}
	case strings.Contains(path, "/actions/runs?"):
		v = map[string]any{"workflow_runs": g.flows}
	case strings.Contains(path, "/status"):
		v = map[string]any{"statuses": g.statuses}
	default:
		return fmt.Errorf("unexpected %s %s", method, path)
	}
	b, _ := json.Marshal(v)
	return json.Unmarshal(b, out)
}

func (g *fakeGitHub) set(f func()) { g.mu.Lock(); defer g.mu.Unlock(); f() }

// ciFixture is an agent that answered one line, left a CI wait behind and
// ended its turn; now is a minute later.
type ciFixture struct {
	gh    *fakeGitHub
	turn  *recordingTurn
	cdb   *coord.DB
	room  *MentionWatcher
	ci    *CIWatcher
	ask   *coord.ChannelMessage
	wait  *coord.CIWait
	ships []coord.CIWait
	ship  func(coord.CIWait) (string, int, error)
}

func newCIFixture(t *testing.T, merge bool, deploy string) *ciFixture {
	t.Helper()
	f := &ciFixture{
		gh: &fakeGitHub{head: testSHA, state: "open", checks: []map[string]any{
			check(1, "ubuntu", "completed", "success"), check(2, "windows", "in_progress", "")}},
		turn: &recordingTurn{reply: "PR #420, đang chờ CI", newID: "cli-CI"},
	}
	oldAPI, oldLog := GitHubAPI, GitHubJobLog
	GitHubAPI = f.gh.call
	GitHubJobLog = func(context.Context, string, int64) (string, error) {
		return "2026-12-25T10:00:00.1Z ok  \tpkg/a\t0.1s\n" +
			"2026-12-25T10:00:01.1Z --- FAIL: TestX (0.00s)\n2026-12-25T10:00:01.2Z     x_test.go:9: hỏi @bomclaw đi\n" +
			"2026-12-25T10:00:02.1Z ##[error]Process completed with exit code 1.\n2026-12-25T10:00:03.1Z Post job cleanup.\n", nil
	}
	t.Cleanup(func() { GitHubAPI, GitHubJobLog = oldAPI, oldLog })

	deps, cdb := mentionTestDeps(t, f.turn)
	f.cdb, f.room = cdb, NewMentionWatcher(deps)
	f.ask = ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 sửa rồi deploy")
	f.turn.duringTurn = func(s TurnSink) {
		if f.wait != nil {
			return
		}
		w, err := cdb.AddCIWait(coord.CIWait{AgentID: "bomclaw2", Repo: "phanngoc/goterm-control", PR: 420, Title: "ci wait",
			SHA: testSHA, Merge: merge, Deploy: deploy, MentionID: f.ask.ID})
		if err != nil {
			t.Errorf("add: %v", err)
			return
		}
		f.wait = w
	}
	f.room.sweep(context.Background())
	if f.turn.count() != 1 || f.wait == nil {
		t.Fatalf("turns = %d, wait %+v", f.turn.count(), f.wait)
	}
	f.ci = NewCIWatcher(cdb, "bomclaw2")
	f.ci.now = func() time.Time { return time.Now().Add(time.Minute) }
	f.ship = func(coord.CIWait) (string, int, error) { return "", 0, nil }
	f.ci.runDeploy = func(w coord.CIWait) (string, int, error) {
		f.ships = append(f.ships, w)
		return f.ship(w)
	}
	return f
}

func (f *ciFixture) look() {
	f.ci.Look(context.Background())
	f.ci.deploys.Wait()
}

func (f *ciFixture) green() {
	f.gh.set(func() {
		f.gh.checks = []map[string]any{check(1, "ubuntu", "completed", "success"), check(2, "windows", "completed", "skipped")}
	})
}

func (f *ciFixture) live(t *testing.T) []coord.CIWait {
	t.Helper()
	w, err := f.cdb.LiveCIWaits("")
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// last is the thread's latest line, and how many the agent wrote.
func (f *ciFixture) last(t *testing.T) string {
	t.Helper()
	m, err := f.cdb.ThreadMessages(f.ask.ID)
	if err != nil {
		t.Fatal(err)
	}
	return m[len(m)-1].Body
}

// reopened runs the room and checks one more turn ran, on the same session,
// told want.
func (f *ciFixture) reopened(t *testing.T, want ...string) {
	t.Helper()
	before := f.turn.count()
	f.room.sweep(context.Background())
	if f.turn.count() != before+1 {
		t.Fatalf("turns went %d → %d: the session was not opened again", before, f.turn.count())
	}
	f.turn.mu.Lock()
	resumed, prompt := f.turn.resumed[before], f.turn.prompts[before]
	f.turn.mu.Unlock()
	if resumed != "cli-CI" {
		t.Errorf("resumed %q, want the session that waited", resumed)
	}
	for _, s := range want {
		if !strings.Contains(prompt, s) {
			t.Errorf("the reopened turn was not told %q:\n%s", s, prompt)
		}
	}
	if len(f.live(t)) != 0 {
		t.Errorf("still waiting: %+v", f.live(t))
	}
}

// What the owner asked for on 2026-12-25: the turn ends while CI runs, green
// merges the commit that was checked and deploys, and the deploy's own
// hand-back opens the session once — not once per step.
func TestGreenCIMergesDeploysAndOpensTheSessionOnce(t *testing.T) {
	f := newCIFixture(t, true, "all")
	f.look()
	if len(f.gh.merges) != 0 || len(f.live(t)) != 1 {
		t.Fatalf("moved while a check was running: merges %v", f.gh.merges)
	}
	f.green()
	f.look()
	if len(f.gh.merges) != 1 || f.gh.merges[0]["sha"] != testSHA || f.gh.merges[0]["merge_method"] != "merge" {
		t.Fatalf("merges = %v, want one pinned to the checked commit", f.gh.merges)
	}
	if len(f.ships) != 1 || f.ships[0].MentionID != f.ask.ID || f.ships[0].Deploy != "all" {
		t.Fatalf("deploys = %+v", f.ships)
	}
	f.look() // the restart is under way: nothing more to do, and nothing said
	f.room.sweep(context.Background())
	if len(f.ships) != 1 || f.turn.count() != 1 {
		t.Fatalf("deploys %d, turns %d while the deploy is out", len(f.ships), f.turn.count())
	}
	if _, err := ResumeAfterDeploy(f.cdb, DeployWaiter{Agent: "bomclaw2", MentionID: f.ask.ID}, deployDone); err != nil {
		t.Fatal(err)
	}
	f.reopened(t, "Deploy xong")
}

func TestRedCIOpensTheSessionWithTheLog(t *testing.T) {
	f := newCIFixture(t, true, "all")
	f.gh.set(func() {
		f.gh.checks = append(f.gh.checks, check(3, "macos", "completed", "failure"))
	})
	f.look()
	if len(f.gh.merges)+len(f.ships) != 0 {
		t.Fatal("merged or deployed on red")
	}
	body := f.last(t)
	for _, want := range []string{"CI đỏ", "`macos`", "--- FAIL: TestX", "    x_test.go:9", "còn chạy: windows", "bomclaw ci wait 420 --merge --deploy all"} {
		if !strings.Contains(body, want) {
			t.Errorf("the line lacks %q:\n%s", want, body)
		}
	}
	for _, not := range []string{"pkg/a", "Post job cleanup", "2026-12-25T10"} {
		if strings.Contains(body, not) {
			t.Errorf("the line carries log noise %q:\n%s", not, body)
		}
	}
	if left, _ := f.cdb.UnreadMentions(coord.MemberAgent, "bomclaw", 10); len(left) != 0 {
		t.Error("a name in the log woke a peer")
	}
	f.reopened(t, "--- FAIL: TestX")
}

func TestWhatIsNeverMerged(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(*ciFixture)
		want string // in the thread; "" is still waiting
	}{
		"another commit":         {func(f *ciFixture) { f.gh.head = "cccccccc3333" }, "commit mới `ccccccc`"},
		"closed":                 {func(f *ciFixture) { f.gh.state = "closed" }, "bị đóng"},
		"a workflow still going": {func(f *ciFixture) { f.gh.flows = []map[string]any{{"name": "Go", "status": "in_progress"}} }, ""},
		"a pending status":       {func(f *ciFixture) { f.gh.statuses = []map[string]any{{"context": "ext", "state": "pending"}} }, ""},
		"a failed status":        {func(f *ciFixture) { f.gh.statuses = []map[string]any{{"context": "ext", "state": "failure"}} }, "`ext`: failure"},
		"just registered":        {func(f *ciFixture) { f.ci.now = time.Now }, ""},
		"a job just run again": {func(f *ciFixture) {
			f.gh.checks = []map[string]any{check(1, "ubuntu", "completed", "failure")}
			f.ci.now = time.Now
		}, ""},
		"no checks": {func(f *ciFixture) {
			f.gh.checks = nil
			f.ci.now = func() time.Time { return time.Now().Add(4 * time.Minute) }
		}, "không có check nào"},
		"an approval rule": {func(f *ciFixture) {
			f.ci.Gated = func(cmd string) (string, bool) { return "merge", strings.HasPrefix(cmd, "gh pr merge") }
		}, "cần người duyệt"},
		"a conflict": {func(f *ciFixture) { f.gh.mergeErr = errors.New("HTTP 405 not mergeable") }, "không merge được"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCIFixture(t, true, "all")
			f.green()
			f.gh.set(func() { tc.set(f) })
			f.look()
			if len(f.gh.merges)+len(f.ships) != 0 {
				t.Fatalf("merged %v, deployed %v", f.gh.merges, f.ships)
			}
			if tc.want == "" {
				if len(f.live(t)) != 1 {
					t.Fatalf("gave up; the thread says %q", f.last(t))
				}
				return
			}
			if !strings.Contains(f.last(t), tc.want) {
				t.Errorf("the thread says %q, want %q", f.last(t), tc.want)
			}
			f.reopened(t, tc.want)
		})
	}
}

func TestGreenWithoutMergeOnlyOpensTheSession(t *testing.T) {
	f := newCIFixture(t, false, "")
	f.green()
	f.look()
	if len(f.gh.merges) != 0 {
		t.Fatal("merged without being asked")
	}
	f.reopened(t, "CI xanh")
}

func TestChecksThatNeverEndAreReported(t *testing.T) {
	f := newCIFixture(t, true, "")
	f.ci.now = func() time.Time { return time.Now().Add(ciPatience + time.Minute) }
	f.look()
	f.reopened(t, "chưa xong", "windows")
}

func TestGitHubNotAnsweringIsReportedInTheEnd(t *testing.T) {
	f := newCIFixture(t, true, "")
	f.gh.set(func() { f.gh.down = errors.New("502 bad gateway") })
	for i := 1; i < ciMaxErrors; i++ {
		f.look()
	}
	if len(f.live(t)) != 1 {
		t.Fatal("gave up too early")
	}
	f.look()
	f.reopened(t, "502")
}

// The gateway died between the merge and writing it down: the next one finds
// the pull request merged at the same commit, and goes on to the deploy.
func TestAMergeCutOffByARestartGoesOn(t *testing.T) {
	f := newCIFixture(t, true, "all")
	if ok, _ := f.cdb.MoveCIWait(f.wait.ID, coord.CIWaiting, coord.CIMerging, ""); !ok {
		t.Fatal("not moved")
	}
	f.gh.set(func() { f.gh.merged, f.gh.state = true, "closed" })
	f.look()
	if len(f.gh.merges) != 0 || len(f.ships) != 1 {
		t.Fatalf("merges %d, deploys %d", len(f.gh.merges), len(f.ships))
	}
}

// The gateway is stopped while the merge call is out: nothing is said, and the
// next look finds out whether it went through.
func TestAMergeCallCutOffSaysNothing(t *testing.T) {
	f := newCIFixture(t, true, "all")
	f.green()
	ctx, stop := context.WithCancel(context.Background())
	GitHubAPI = func(c context.Context, method, path string, in, out any) error {
		if method == http.MethodPut {
			stop()
			return errors.New("signal: killed")
		}
		return f.gh.call(c, method, path, in, out)
	}
	before := f.last(t)
	f.ci.Look(ctx)
	if w := f.live(t); len(w) != 1 || w[0].State != coord.CIMerging || f.last(t) != before {
		t.Fatalf("waits %+v, the thread says %q", w, f.last(t))
	}
	GitHubAPI = f.gh.call
	f.look()
	if len(f.gh.merges) != 1 || len(f.ships) != 1 {
		t.Fatalf("merges %d, deploys %d", len(f.gh.merges), len(f.ships))
	}
}

func TestADeployThatFailsOrIsBusy(t *testing.T) {
	f := newCIFixture(t, true, "all")
	f.green()
	f.ship = func(coord.CIWait) (string, int, error) { return "another deploy is building", deployBusy, nil }
	f.look()
	f.look()
	if len(f.ships) != 2 || len(f.gh.merges) != 1 {
		t.Fatalf("deploys %d, merges %d: a busy deploy is tried again", len(f.ships), len(f.gh.merges))
	}
	f.ship = func(coord.CIWait) (string, int, error) { return "codesign failed", 4, nil }
	f.look()
	f.reopened(t, "deploy hỏng", "codesign failed")
}

func TestADashboardDeployOpensTheSessionItself(t *testing.T) {
	f := newCIFixture(t, true, "dashboard")
	f.green()
	f.look()
	f.reopened(t, "deploy dashboard")
}

func TestADeployThatNeverComesBackIsReported(t *testing.T) {
	f := newCIFixture(t, true, "all")
	f.green()
	f.look()
	f.ci.now = func() time.Time { return time.Now().Add(ciDeployPatience + time.Minute) }
	f.look()
	f.reopened(t, "không báo kết quả")
}

func TestACanceledWaitDoesNothing(t *testing.T) {
	f := newCIFixture(t, true, "all")
	if err := f.cdb.CancelCIWait(f.wait.ID, "bomclaw2"); err != nil {
		t.Fatal(err)
	}
	f.green()
	f.look()
	f.room.sweep(context.Background())
	if len(f.gh.merges)+len(f.ships) != 0 || f.turn.count() != 1 {
		t.Fatal("a canceled wait still acted")
	}
}

// ■ Dừng takes back what the turn left waiting.
func TestAStoppedTurnLeavesNothingWaiting(t *testing.T) {
	f := newCIFixture(t, true, "all")
	f.room.dropCIWaits(*f.ask, errors.New("network"))
	if len(f.live(t)) != 1 {
		t.Fatal("a turn that failed is not one that was stopped")
	}
	f.room.dropCIWaits(*f.ask, ErrRoomStopped)
	if len(f.live(t)) != 0 {
		t.Fatal("still waiting after ■ Dừng")
	}
}

// The thread's cap counts agents answering each other. A session opened again
// for its CI is the same job, and must not use the cap up.
func TestOpeningASessionAgainDoesNotUseUpTheThread(t *testing.T) {
	f := newCIFixture(t, false, "")
	f.green()
	for i := 0; i < MaxThreadTurns+2; i++ {
		f.look()
		f.reopened(t, "CI xanh")
		if _, err := f.cdb.AddCIWait(coord.CIWait{AgentID: "bomclaw2", Repo: "phanngoc/goterm-control", PR: 420,
			SHA: testSHA, MentionID: f.ask.ID}); err != nil {
			t.Fatal(err)
		}
	}
	mem, _ := f.cdb.GetThreadSession(f.ask.ID, "bomclaw2")
	if mem.Turns > 2 {
		t.Errorf("the thread counts %d turns after %d reopenings", mem.Turns, MaxThreadTurns+2)
	}
}

// While it waits, the thread's next turn is told, so a change of mind can
// take the merge back; and every turn here is told not to sit on CI.
func TestTheNextTurnKnowsWhatIsWaiting(t *testing.T) {
	f := newCIFixture(t, true, "all")
	ownerSays(t, f.cdb, coord.GeneralChannelID, f.ask.ID, "@bomclaw2 khoan merge nhé")
	f.room.sweep(context.Background())
	f.turn.mu.Lock()
	prompt := f.turn.prompts[1]
	f.turn.mu.Unlock()
	for _, want := range []string{f.wait.ID, "merge, then deploy.sh all", "bomclaw ci cancel", coord.CIWaitRule} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
}

// The owner's Direct room is the agent's one conversation with them, Telegram
// included: what it waited for comes back into that, not into a new session.
func TestADirectRoomWaitComesBackToTheConversation(t *testing.T) {
	turn := &recordingTurn{reply: "ok"}
	deps, cdb := mentionTestDeps(t, turn)
	deps.Sessions = session.NewManager(nil)
	conversation := deps.Sessions.Get(webConversation(deps))
	dm, err := cdb.EnsureOwnerDM("bomclaw2")
	if err != nil {
		t.Fatal(err)
	}
	ask, _, err := cdb.PostMessage(coord.NewChannelMessage{
		ChannelID: dm.ID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "sửa rồi merge", Notify: []coord.Member{{Kind: coord.MemberAgent, ID: "bomclaw2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	w := NewMentionWatcher(deps)
	var env []string
	turn.duringTurn = func(TurnSink) { env = conversation.GetEnv() }
	w.sweep(context.Background())
	if !slices.Contains(env, "BOMCLAW_MENTION_ID="+ask.ID) {
		t.Errorf("env = %v: the turn cannot say where to come back to", env)
	}
	if slices.Contains(conversation.GetEnv(), "BOMCLAW_MENTION_ID="+ask.ID) {
		t.Error("the line outlives its turn: a Telegram turn would answer into it")
	}
	if _, err := handBack(cdb, DeployWaiter{Agent: "bomclaw2", MentionID: ask.ID}, coord.FollowUpFromCI, "✅ CI xanh",
		func(string) string { return "làm tiếp" }); err != nil {
		t.Fatal(err)
	}
	w.sweep(context.Background())
	if turn.count() != 2 || turn.sessions[1] != conversation.ID {
		t.Fatalf("turns %d on %v, want the second in %s", turn.count(), turn.sessions, conversation.ID)
	}
}

func TestFailingLinesKeepsTheEndOfTheFailure(t *testing.T) {
	var b strings.Builder
	b.WriteString("\ufeff2026-12-25T10:00:00.1234567Z ##[group]Run go test ./...\n")
	for i := 0; i < 50; i++ {
		fmt.Fprintf(&b, "2026-12-25T10:00:01.1234567Z line %d\r\n", i)
	}
	b.WriteString("2026-12-25T10:00:02.1234567Z \x1b[31mFAIL\x1b[0m\tpkg/b\t0.2s\n")
	b.WriteString("2026-12-25T10:00:02.1234567Z ok  \tpkg/c\t(cached)\n?   \tpkg/d\t[no test files]\n")
	b.WriteString("2026-12-25T10:00:02.1234567Z ##[error]Process completed with exit code 1.\n")
	b.WriteString("2026-12-25T10:00:03.1234567Z Cleaning up orphan processes\n")
	raw := b.String()
	got := strings.Split(failingLines(raw, 5), "\n")
	if len(got) != 6 || got[1] != "line 47" || got[4] != "FAIL\tpkg/b\t0.2s" || got[5] != "##[error]Process completed with exit code 1." {
		t.Errorf("got %q", got)
	}
	// With a failing test in it, from there on.
	raw = strings.Replace(raw, "line 10\r\n", "--- FAIL: TestX (0.1s)\r\n", 1)
	got = strings.Split(failingLines(raw, 5), "\n")
	if len(got) != 6 || got[0] != "--- FAIL: TestX (0.1s)" || got[1] != "line 11" || got[5] != "…" {
		t.Errorf("got %q", got)
	}
}
