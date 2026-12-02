package coord

import (
	"strings"
	"testing"
	"time"
)

// The whole life of a gated command: refused and filed, refused again while
// it waits (without filing twice), allowed exactly once after a yes, and
// refused again the next time.
func TestAnApprovalCoversOneRunOfOneCommand(t *testing.T) {
	db := testDB(t)
	now := time.Now()
	const cmd = "git push origin main"

	a, allowed, fresh, err := db.CheckApproval("bomclaw", "push to main", cmd, "t_1", now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if allowed || !fresh || a.State != ApprovalPending {
		t.Fatalf("first try: allowed=%v fresh=%v state=%s, want a new pending request", allowed, fresh, a.State)
	}

	// The agent tries again before anybody has answered. Whitespace is not a
	// different command.
	again, allowed, fresh, _ := db.CheckApproval("bomclaw", "push to main", "git  push origin   main", "t_1", now.Add(time.Minute), 0)
	if allowed || fresh || again.ID != a.ID {
		t.Fatalf("retry while pending: allowed=%v fresh=%v id=%s, want the same request, still waiting", allowed, fresh, again.ID)
	}
	if pending, _ := db.PendingApprovals(10); len(pending) != 1 {
		t.Fatalf("%d pending requests for one command", len(pending))
	}

	// A different command — even a nearly identical one — is its own request,
	// and so is the same command from another agent.
	other, _, fresh, _ := db.CheckApproval("bomclaw", "push to main", "git push --force origin main", "", now, 0)
	if !fresh || other.ID == a.ID {
		t.Fatal("a different command rode on another command's request")
	}
	peer, _, fresh, _ := db.CheckApproval("bomclaw2", "push to main", cmd, "", now, 0)
	if !fresh || peer.ID == a.ID {
		t.Fatal("one agent's request covered another agent")
	}

	decided, err := db.DecideApproval(a.ID, true, "ngoc", "ok, đã review", now.Add(2*time.Minute), 0)
	if err != nil || decided.State != ApprovalApproved || decided.DecidedBy != "ngoc" {
		t.Fatalf("decide: %+v %v", decided, err)
	}
	if _, err := db.DecideApproval(a.ID, false, "ngoc", "", now.Add(3*time.Minute), 0); err == nil {
		t.Fatal("an approval was decided twice")
	}

	used, allowed, _, _ := db.CheckApproval("bomclaw", "push to main", cmd, "t_1", now.Add(4*time.Minute), 0)
	if !allowed || used.ID != a.ID || used.State != ApprovalUsed {
		t.Fatalf("after a yes: allowed=%v state=%s, want the run allowed and the yes spent", allowed, used.State)
	}
	next, allowed, fresh, _ := db.CheckApproval("bomclaw", "push to main", cmd, "t_1", now.Add(5*time.Minute), 0)
	if allowed || !fresh || next.ID == a.ID {
		t.Fatal("one yes allowed the command a second time")
	}
}

// A yes runs out, and a no is remembered for a while but not forever.
func TestApprovalsExpire(t *testing.T) {
	db := testDB(t)
	now := time.Now()
	ttl := 30 * time.Minute

	a, _, _, _ := db.CheckApproval("bomclaw", "deploy prod", "vercel --prod", "", now, ttl)
	if _, err := db.DecideApproval(a.ID, true, "ngoc", "", now, ttl); err != nil {
		t.Fatal(err)
	}
	late, allowed, fresh, _ := db.CheckApproval("bomclaw", "deploy prod", "vercel --prod", "", now.Add(ttl+time.Minute), ttl)
	if allowed || !fresh || late.ID == a.ID {
		t.Fatalf("a yes from %s ago still opened the gate", ttl+time.Minute)
	}

	b, _, _, _ := db.CheckApproval("bomclaw", "push to main", "git push origin main", "", now, ttl)
	if _, err := db.DecideApproval(b.ID, false, "ngoc", "chưa review", now, ttl); err != nil {
		t.Fatal(err)
	}
	refused, allowed, fresh, _ := db.CheckApproval("bomclaw", "push to main", "git push origin main", "", now.Add(time.Minute), ttl)
	if allowed || fresh || refused.State != ApprovalDenied || refused.Reason != "chưa review" {
		t.Fatalf("a minute after a no: %+v fresh=%v — the agent must hear the no, not file again", refused, fresh)
	}
	_, _, fresh, _ = db.CheckApproval("bomclaw", "push to main", "git push origin main", "", now.Add(ttl+time.Minute), ttl)
	if !fresh {
		t.Fatal("an old no still blocked a new request")
	}
}

// The gateway tells the person about a new request, once, and only the
// gateway of the agent that asked.
func TestANewRequestIsAnnouncedOnceByItsOwnAgent(t *testing.T) {
	db := testDB(t)
	now := time.Now()
	a, _, _, _ := db.CheckApproval("bomclaw", "push to main", "git push origin main", "", now, 0)

	if got, _ := db.UnannouncedApprovals("bomclaw2", now); len(got) != 0 {
		t.Fatalf("a peer's gateway was handed the request: %+v", got)
	}
	got, err := db.UnannouncedApprovals("bomclaw", now)
	if err != nil || len(got) != 1 || got[0].ID != a.ID {
		t.Fatalf("unannounced = %+v %v", got, err)
	}
	if again, _ := db.UnannouncedApprovals("bomclaw", now); len(again) != 0 {
		t.Fatalf("announced twice: %+v", again)
	}
	st, err := db.Stats()
	if err != nil || st.WaitingOnPerson != 1 {
		t.Fatalf("the badge says %d (%v), want the pending approval counted", st.WaitingOnPerson, err)
	}
}

// A yes belongs to the work it was given for. The same command from the same
// agent in another task is another question.
func TestAYesForOneTaskIsNotAYesForAnother(t *testing.T) {
	db := testDB(t)
	now := time.Now()
	const cmd = "git push origin main"
	a, _, _, _ := db.CheckApproval("bomclaw", "push to main", cmd, "t_landing", now, 0)
	if _, err := db.DecideApproval(a.ID, true, "ngoc", "", now, 0); err != nil {
		t.Fatal(err)
	}
	other, allowed, fresh, _ := db.CheckApproval("bomclaw", "push to main", cmd, "t_billing", now.Add(time.Minute), 0)
	if allowed || !fresh || other.ID == a.ID {
		t.Fatal("a yes given for one task opened the gate in another")
	}
	if _, allowed, _, _ := db.CheckApproval("bomclaw", "push to main", cmd, "t_landing", now.Add(time.Minute), 0); !allowed {
		t.Fatal("the task the yes was for could not use it")
	}
}

// A command continued across lines is the command it is.
func TestACommandIsNormalizedBeforeItIsCompared(t *testing.T) {
	if got := NormalizeCommand("git push \\\n   origin   main"); got != "git push origin main" {
		t.Fatalf("normalized = %q", got)
	}
	db := testDB(t)
	now := time.Now()
	a, _, _, _ := db.CheckApproval("bomclaw", "push to main", "git push origin main", "", now, 0)
	same, _, fresh, _ := db.CheckApproval("bomclaw", "push to main", "git push \\\n  origin main", "", now, 0)
	if fresh || same.ID != a.ID {
		t.Fatal("the same command, wrapped, was treated as a different one")
	}
}

// The answer goes back to the turn that asked. A room turn asked from a
// thread: the decision is posted there, addressed to the agent, so the
// conversation that asked is the one that carries on — not the person's
// private chat with the agent, in another folder.
func TestTheAnswerGoesBackToTheThreadThatAsked(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")
	ask, _, err := db.PostMessage(NewChannelMessage{
		ChannelID: GeneralChannelID, AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: "@bomclaw2 deploy bản mới",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.MarkMentionsRead(MemberAgent, "bomclaw2", []string{ask.ID}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	a, _, _, err := db.CheckApprovalIn("bomclaw2", "deploy prod", "vercel --prod", "", ask.ID, now, 0)
	if err != nil {
		t.Fatal(err)
	}

	_, released, wake, err := db.ResolveApproval(a.ID, true, "ngoc", "", now.Add(time.Minute), 0)
	if err != nil {
		t.Fatal(err)
	}
	if released != nil || len(wake) != 1 || wake[0] != "bomclaw2" {
		t.Fatalf("released=%v wake=%v, want the asking agent rung in its thread", released, wake)
	}
	waiting, _ := db.UnreadMentions(MemberAgent, "bomclaw2", 10)
	if len(waiting) != 1 || ThreadKey(waiting[0]) != ask.ID || !strings.Contains(waiting[0].Body, "vercel --prod") {
		t.Fatalf("the agent has %+v waiting, want the decision in the thread it asked from", waiting)
	}
}

// A task anyone may claim, parked on an approval, comes back to the agent the
// yes was given to. Another agent would be refused and ask all over again.
func TestAnApprovedTaskComesBackToTheAgentThatAsked(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")
	task, _ := db.CreateTask(NewTask{Title: "ship", CreatedBy: "owner"}) // unassigned
	c, err := db.ClaimTask("bomclaw2")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	a, _, _, _ := db.CheckApproval("bomclaw2", "push to main", "git push origin main", task.ID, now, 0)
	if err := db.BlockTaskAsking(c.ID, "bomclaw2", c.Attempts, BlockedOnHuman, "", "Duyệt chạy: git push origin main ?"); err != nil {
		t.Fatal(err)
	}
	_, released, wake, err := db.ResolveApproval(a.ID, true, "ngoc", "", now.Add(time.Minute), 0)
	if err != nil || released == nil || len(wake) != 1 || wake[0] != "bomclaw2" {
		t.Fatalf("released=%+v wake=%v err=%v", released, wake, err)
	}
	if _, err := db.ClaimTask("bomclaw"); err != ErrNoTask {
		t.Fatalf("another agent could claim the task the yes was given to bomclaw2 for (%v)", err)
	}
	if back, err := db.ClaimTask("bomclaw2"); err != nil || back.ID != task.ID {
		t.Fatalf("the agent that asked did not get its task back: %+v %v", back, err)
	}
}

// The task asks the same thing the approval notice does, so the person is
// asked twice. Answering the task answers the approval: a plain yes approves,
// anything else is the reason for a no.
func TestAnsweringTheTaskAnswersItsApproval(t *testing.T) {
	db := testDB(t)
	now := time.Now()
	yes, _, _, _ := db.CheckApproval("bomclaw", "push to main", "git push origin main", "t_a", now, 0)
	no, _, _, _ := db.CheckApproval("bomclaw", "deploy prod", "vercel --prod", "t_b", now, 0)

	if n, err := db.AnswerApprovalsOf("t_a", "owner", "OK", now, 0); err != nil || n != 1 {
		t.Fatalf("answered %d (%v)", n, err)
	}
	if got, _ := db.GetApproval(yes.ID); got.State != ApprovalApproved {
		t.Fatalf("\"OK\" to the task left its approval %s", got.State)
	}
	if n, err := db.AnswerApprovalsOf("t_b", "owner", "khoan đã, mai deploy", now, 0); err != nil || n != 1 {
		t.Fatalf("answered %d (%v)", n, err)
	}
	if got, _ := db.GetApproval(no.ID); got.State != ApprovalDenied || got.Reason != "khoan đã, mai deploy" {
		t.Fatalf("a hesitant answer left the approval %s (%q)", got.State, got.Reason)
	}
	if n, _ := db.AnswerApprovalsOf("t_none", "owner", "ok", now, 0); n != 0 {
		t.Fatalf("answered %d approvals of a task that has none", n)
	}
}
