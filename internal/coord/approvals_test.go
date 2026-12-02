package coord

import (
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
