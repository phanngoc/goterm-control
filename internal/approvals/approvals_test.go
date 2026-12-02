package approvals

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/plugins"
)

var testRules = []Rule{
	{Name: "push to main", Match: `git\s+push\b.*\b(main|master)\b`},
	{Name: "deploy to production", Match: `\bvercel\b.*--prod\b`},
}

func testDB(t *testing.T) *coord.DB {
	t.Helper()
	db, err := coord.Open(filepath.Join(t.TempDir(), "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestOnlyTheCommandsARuleNamesAreGated(t *testing.T) {
	for cmd, want := range map[string]string{
		"git push origin main":                   "push to main",
		"cd repo && git push -u origin master":   "push to main",
		"git push origin feat/steering":          "",
		"git status && git log --oneline -3":     "",
		"vercel deploy --prod --yes":             "deploy to production",
		"vercel deploy":                          "",
		"echo 'never git push to main directly'": "push to main", // a pattern cannot read intent; the rule is the operator's to tighten
		"git push \\\n  origin main":             "push to main", // a continued line is one command
		"npx vercel \\\n --prod":                 "deploy to production",
	} {
		r, gated := Matching(testRules, cmd)
		if got := r.Name; got != want || gated != (want != "") {
			t.Errorf("%q → rule %q (gated=%v), want %q", cmd, got, gated, want)
		}
	}
}

// A rule that cannot compile, or names nothing, stops the gateway at start.
func TestBadRulesAreRefusedUpFront(t *testing.T) {
	if err := Validate(testRules); err != nil {
		t.Fatalf("good rules refused: %v", err)
	}
	for _, bad := range [][]Rule{
		{{Name: "", Match: "git push"}},
		{{Name: "push", Match: ""}},
		{{Name: "push", Match: "git push ("}},
	} {
		if err := Validate(bad); err == nil {
			t.Errorf("%+v validated", bad)
		}
	}
}

// With no rules there is no gate: nothing is added to the turn at all.
func TestNoRulesInstallsNothing(t *testing.T) {
	kit := &plugins.Kit{AgentWorkspace: t.TempDir()}
	Guard(kit, Policy{})
	if len(kit.Hooks) != 0 || len(kit.Env) != 0 {
		t.Fatalf("an empty policy changed the turn: hooks=%+v env=%v", kit.Hooks, kit.Env)
	}
	if Guard(nil, Policy{Rules: testRules}) != nil {
		t.Fatal("a turn with no kit was given one")
	}
}

// With rules, every turn carries a fail-closed hook in front of its shell
// commands, and the policy for that hook to read.
func TestRulesInstallAFailClosedHookBeforeTheShell(t *testing.T) {
	kit := &plugins.Kit{AgentWorkspace: t.TempDir()}
	Guard(kit, Policy{Rules: testRules, TTL: 10})
	if len(kit.Hooks) != 1 {
		t.Fatalf("hooks = %+v", kit.Hooks)
	}
	h := kit.Hooks[0]
	if h.Event != plugins.PreTool || h.Match != "bash" || !h.FailClosed || !strings.HasSuffix(h.Run, " approve check") {
		t.Fatalf("hook = %+v, want a fail-closed pre-tool hook on the shell running `approve check`", h)
	}
	t.Setenv(PolicyEnv, kit.Env[PolicyEnv])
	got, err := PolicyFromEnv()
	if err != nil || len(got.Rules) != 2 || got.TTL != 10 {
		t.Fatalf("the hook would read %+v (%v)", got, err)
	}
}

// What the agent is told at each stage: refused and told how to wait; let
// through once after a yes; refused for good after a no.
func TestTheGateAnswersTheAgent(t *testing.T) {
	db := testDB(t)
	p := Policy{Rules: testRules}
	now := time.Now()

	// Not gated: no opinion, nothing filed.
	d, told, err := Check(db, p, "bomclaw", "", "", "git status", now)
	if err != nil || d.Decision != "" || told != nil {
		t.Fatalf("an ungated command got %+v told=%v err=%v", d, told, err)
	}

	// Gated, inside a task: refused, filed, and the agent is told to park.
	d, told, err = Check(db, p, "bomclaw", "t_42", "", "git push origin main", now)
	if err != nil || d.Decision != "deny" || told == nil {
		t.Fatalf("first try: %+v told=%v err=%v", d, told, err)
	}
	for _, want := range []string{"push to main", told.ID, "task block --on human", "Do not rephrase"} {
		if !strings.Contains(d.Reason, want) {
			t.Errorf("the refusal does not say %q:\n%s", want, d.Reason)
		}
	}
	// Asking again files nothing new and pages nobody again.
	if _, again, _ := Check(db, p, "bomclaw", "t_42", "", "git push origin main", now.Add(time.Minute)); again != nil {
		t.Fatal("a retry filed a second request")
	}

	if _, _, _, err := db.ResolveApproval(told.ID, true, "ngoc", "", now.Add(2*time.Minute), 0); err != nil {
		t.Fatal(err)
	}
	if d, _, _ := Check(db, p, "bomclaw", "t_42", "", "git push origin main", now.Add(3*time.Minute)); d.Decision != "" {
		t.Fatalf("an approved command was still refused: %+v", d)
	}
	if d, _, _ := Check(db, p, "bomclaw", "t_42", "", "git push origin main", now.Add(4*time.Minute)); d.Decision != "deny" {
		t.Fatal("one yes let the command through twice")
	}

	// In a conversation there is no task to park: the agent is told to say so.
	d, told, _ = Check(db, p, "bomclaw", "", "", "vercel deploy --prod", now)
	if !strings.Contains(d.Reason, "then stop") || strings.Contains(d.Reason, "task block") {
		t.Errorf("a chat turn was told to park a task it does not have:\n%s", d.Reason)
	}
	if _, _, _, err := db.ResolveApproval(told.ID, false, "ngoc", "chưa review xong", now.Add(time.Minute), 0); err != nil {
		t.Fatal(err)
	}
	d, _, _ = Check(db, p, "bomclaw", "", "", "vercel deploy --prod", now.Add(2*time.Minute))
	if d.Decision != "deny" || !strings.Contains(d.Reason, "chưa review xong") || !strings.Contains(d.Reason, "refused") {
		t.Fatalf("after a no the agent was told: %+v", d)
	}
}

// A request made from a task that then parked itself on a person is that
// task's question: the yes puts the task back in the queue with the answer.
func TestApprovingReleasesTheTaskThatAsked(t *testing.T) {
	db := testDB(t)
	if err := db.RegisterAgent(coord.Agent{ID: "bomclaw", DisplayName: "bomclaw"}); err != nil {
		t.Fatal(err)
	}
	task, _ := db.CreateTask(coord.NewTask{Title: "ship v2", CreatedBy: "owner", AssignedTo: "bomclaw"})
	c, err := db.ClaimTask("bomclaw")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_, told, err := Check(db, Policy{Rules: testRules}, "bomclaw", task.ID, "", "git push origin main", now)
	if err != nil || told == nil {
		t.Fatalf("check: %v %v", told, err)
	}
	if err := db.BlockTaskAsking(c.ID, "bomclaw", c.Attempts, coord.BlockedOnHuman, "PR đã xanh", "Duyệt chạy: git push origin main ?"); err != nil {
		t.Fatal(err)
	}

	_, released, _, err := db.ResolveApproval(told.ID, true, "ngoc", "", now.Add(time.Minute), 0)
	if err != nil || released == nil || released.ID != task.ID {
		t.Fatalf("released = %+v %v, want the task that asked", released, err)
	}
	back, err := db.ClaimTask("bomclaw")
	if err != nil || back.ID != task.ID {
		t.Fatalf("the task did not come back: %+v %v", back, err)
	}
	if !strings.Contains(back.Checkpoint, "Approved") || !strings.Contains(back.Checkpoint, "git push origin main") {
		t.Errorf("the run that resumes is not told it may go ahead: %q", back.Checkpoint)
	}
}
