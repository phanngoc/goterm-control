package coord

import (
	"fmt"
	"strings"
	"time"
)

// Checks a machine can run.
//
// A finished goal is read by a peer against its criteria (verify.go). That is
// the third rung of what a check can be worth: a different context holding
// the bar. The first rung — a command that either passes or does not — was
// left to whether the reader felt like running anything, and with three
// agents on one model the reader shares the doer's optimism.
//
// So criteria may say how to settle themselves. A line of the acceptance text
// that begins with "check:" is a shell command, run in the project folder
// when the goal is declared done, before anybody reads anything:
//
//	1) trang landing tải dưới 2 giây
//	2) có test cho phần lọc
//	check: go test ./...
//	check: curl -sf http://localhost:3000/health
//
// A command that exits non-zero sends the goal back with its output, without
// spending a reader on work that does not build. When they all pass, the
// reader is told so and can spend its attention on what no command can judge.

// MaxChecks bounds how many commands one goal's criteria may ask for.
const MaxChecks = 8

// Checks returns the commands a goal's criteria say settle it.
func Checks(acceptance string) []string {
	var out []string
	for _, line := range strings.Split(acceptance, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*• "))
		if len(line) < len("check:") || !strings.EqualFold(line[:len("check:")], "check:") {
			continue
		}
		if cmd := strings.TrimSpace(strings.Trim(strings.TrimSpace(line[len("check:"):]), "`")); cmd != "" {
			out = append(out, cmd)
		}
		if len(out) == MaxChecks {
			break
		}
	}
	return out
}

// CheckResult is how one check ended.
type CheckResult struct {
	Command  string
	ExitCode int
	// Output is the tail of what the command printed.
	Output string
	// Problem is set when the command could not be judged by its exit code:
	// it ran out of time, or could not be started.
	Problem string
	// Skipped is set when the command was deliberately not run, and says
	// why. A skipped check settles nothing either way: it is left to the
	// reader like any criterion no command covers.
	Skipped string
}

// Passed reports whether the command leaves the goal standing: it ran and
// succeeded, or was not run at all.
func (r CheckResult) Passed() bool {
	return r.Skipped != "" || (r.Problem == "" && r.ExitCode == 0)
}

// ChecksPassed reports whether every check passed.
func ChecksPassed(results []CheckResult) bool {
	for _, r := range results {
		if !r.Passed() {
			return false
		}
	}
	return true
}

// FormatChecks renders results as they are shown to a reader or a doer:
// each command with how it ended, and the output of the ones that failed.
func FormatChecks(results []CheckResult) string {
	var b strings.Builder
	for _, r := range results {
		switch {
		case r.Skipped != "":
			fmt.Fprintf(&b, "- `%s` → not run: %s\n", r.Command, r.Skipped)
		case r.Problem != "":
			fmt.Fprintf(&b, "- `%s` → %s\n", r.Command, r.Problem)
		case r.ExitCode == 0:
			fmt.Fprintf(&b, "- `%s` → pass\n", r.Command)
		default:
			fmt.Fprintf(&b, "- `%s` → exit %d\n", r.Command, r.ExitCode)
		}
		if !r.Passed() && strings.TrimSpace(r.Output) != "" {
			b.WriteString("  ```\n")
			for _, line := range strings.Split(strings.TrimSpace(r.Output), "\n") {
				b.WriteString("  " + line + "\n")
			}
			b.WriteString("  ```\n")
		}
	}
	return b.String()
}

// CheckerID is who a verification settled by machine checks is recorded
// under. It is not an agent, so nothing ever claims a task addressed to it.
const CheckerID = "checks"

func checksClaimKey(goalID string) string { return "checks_claim:" + goalID }

// ClaimChecks lets one gateway run a goal's checks. Every gateway sweeps for
// goals to verify, and three of them running the same test suite in the same
// folder at once would be three wrong answers. A claim older than stale is
// taken over: the gateway that held it died mid-run.
func (db *DB) ClaimChecks(goalID string, now time.Time, stale time.Duration) (bool, error) {
	key := checksClaimKey(goalID)
	res, err := db.conn.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO NOTHING`, key, ts(now))
	if err != nil {
		return false, fmt.Errorf("claim checks of %s: %w", goalID, err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return true, nil
	}
	res, err = db.conn.Exec(`UPDATE meta SET value = ? WHERE key = ? AND value < ?`,
		ts(now), key, ts(now.Add(-stale)))
	if err != nil {
		return false, fmt.Errorf("take over checks of %s: %w", goalID, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ReleaseChecks gives a claim back without a verdict, for checks that were cut
// short rather than finished.
func (db *DB) ReleaseChecks(goalID string) error {
	_, err := db.conn.Exec(`DELETE FROM meta WHERE key = ?`, checksClaimKey(goalID))
	return err
}

// RejectByChecks records that a goal's own checks failed: a verification,
// already rejected, with the commands and their output as its words. From
// there it is an ordinary rejection — RejectedVerifications finds it and
// FollowUpRejection opens the rework that carries those words.
func (db *DB) RejectByChecks(goal Task, results []CheckResult) (*Task, error) {
	v, err := db.CreateTask(NewTask{
		ContextID:  goal.ContextID,
		ChannelID:  goal.ChannelID,
		ParentID:   goal.ID,
		Kind:       KindVerify,
		CreatedBy:  "system",
		AssignedTo: CheckerID,
		Title:      "Verify: " + goal.Title,
		Body:       "The goal's own checks, run by the system when it was declared done.",
	})
	if err != nil {
		return nil, err
	}
	words := "Chưa đạt: lệnh kiểm tra của chính tiêu chí không qua.\n" + FormatChecks(results)
	now := time.Now()
	if _, err := db.conn.Exec(`UPDATE tasks SET state = ?, claimed_by = ?, result = ?, updated_at = ?
		WHERE id = ? AND state = ?`, TaskRejected, CheckerID, words, ts(now), v.ID, TaskSubmitted); err != nil {
		return nil, fmt.Errorf("reject %s by checks: %w", goal.ID, err)
	}
	if err := db.appendEvent(v.ID, CheckerID, TaskSubmitted, TaskRejected, "checks failed"); err != nil {
		return nil, err
	}
	return db.GetTask(v.ID)
}

// WorkFolder is where a goal's work was done, when it was done in a project:
// the folder its checks run in and a reader has to stand in.
func (db *DB) WorkFolder(goal Task) string { return db.workFolder(goal) }
