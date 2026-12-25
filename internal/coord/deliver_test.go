package coord

import (
	"errors"
	"testing"
)

// A queued line keeps its mark wherever it is read — the room, the thread,
// the agent's unread list, a single fetch — until a turn takes it up.
func TestAQueuedLineKeepsItsMarkUntilATurnTakesIt(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	root, _, err := db.PostMessage(NewChannelMessage{ChannelID: GeneralChannelID,
		AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: "@bomclaw deploy staging"})
	if err != nil {
		t.Fatal(err)
	}
	q, _, err := db.PostMessage(NewChannelMessage{ChannelID: GeneralChannelID, ThreadRoot: root.ID,
		AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: "sau đó deploy production", Deliver: DeliverQueue,
		Notify: []Member{{Kind: MemberAgent, ID: "bomclaw"}}})
	if err != nil {
		t.Fatal(err)
	}
	if q.Deliver != DeliverQueue {
		t.Fatalf("posted line: deliver %q", q.Deliver)
	}

	thread, _ := db.ThreadMessages(root.ID)
	if len(thread) != 2 || thread[0].Deliver != "" || thread[1].Deliver != DeliverQueue {
		t.Fatalf("thread: %+v", thread)
	}
	unread, _ := db.UnreadMentions(MemberAgent, "bomclaw", 10)
	if len(unread) != 2 || unread[0].ID != q.ID || unread[0].Deliver != DeliverQueue {
		t.Fatalf("unread: %+v", unread)
	}
	if got, _ := db.GetMessage(q.ID); got.Deliver != DeliverQueue {
		t.Fatalf("get: %+v", got)
	}

	if err := db.ClearDeliver(q.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.GetMessage(q.ID); got.Deliver != "" {
		t.Fatalf("cleared, still %q", got.Deliver)
	}
	// Clearing is about the mark, not the mention: it still waits for its turn.
	if unread, _ := db.UnreadMentions(MemberAgent, "bomclaw", 10); len(unread) != 2 {
		t.Fatalf("clearing the mark read the line: %+v", unread)
	}

	if _, _, err := db.PostMessage(NewChannelMessage{ChannelID: GeneralChannelID,
		AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: "x", Deliver: "later"}); err == nil {
		t.Fatal("an unknown delivery was stored")
	}
}

// A follow-up queued with "later" is not one a running run takes in (the
// steer path), but the next run's prompt still carries it.
func TestALaterFollowUpWaitsForTheNextRun(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	task, _ := db.CreateTask(NewTask{CreatedBy: "owner", AssignedTo: "bomclaw", Title: "scout"})
	steer, err := db.AddFollowUpMode(task.ID, "owner", "đổi sang tiếng Anh", FollowUpQueue)
	if err != nil {
		t.Fatal(err)
	}
	later, err := db.AddFollowUpMode(task.ID, "owner", "xong thì viết README", FollowUpLater)
	if err != nil {
		t.Fatal(err)
	}
	if later.Mode != FollowUpLater {
		t.Fatalf("mode %q", later.Mode)
	}
	now, _ := db.QueuedFollowUps(task.ID)
	if len(now) != 1 || now[0].ID != steer.ID {
		t.Fatalf("the steer path would take %+v, want only the steered line", now)
	}
	if db.WantsInterrupt(task.ID) {
		t.Fatal("a queued line interrupts the run")
	}
	next, err := db.TakeFollowUps(task.ID, "bomclaw")
	if err != nil || len(next) != 2 {
		t.Fatalf("next run takes %v %+v, want both", err, next)
	}
	if _, err := db.AddFollowUpMode(task.ID, "owner", "x", "soon"); err == nil {
		t.Fatal("an unknown mode was stored")
	}
}

// On a finished task a queued line is answered by a follow-up turn, like any.
func TestALaterFollowUpOnAFinishedTaskGetsItsTurn(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	task, _ := db.CreateTask(NewTask{CreatedBy: "owner", AssignedTo: "bomclaw", Title: "scout"})
	claimed, err := db.ClaimTask("bomclaw")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddFollowUpMode(task.ID, "owner", "rồi tóm tắt lại", FollowUpLater); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishTask(task.ID, "bomclaw", TaskCompleted, "xong", claimed.Attempts); err != nil {
		t.Fatal(err)
	}
	f, _, err := db.ClaimFollowUp("bomclaw", nil)
	if errors.Is(err, ErrNoTask) || err != nil || f.Body != "rồi tóm tắt lại" {
		t.Fatalf("claim: %v %+v", err, f)
	}
}

// A ■ Dừng left behind by a run that ended before it looked has no words: it
// is cleared when the next run takes its follow-ups, but it is not a line of
// that run's prompt, and a finished task never answers it with a turn.
func TestAStopRowIsNeitherAPromptLineNorAFollowUpTurn(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw")
	task, err := db.CreateTask(NewTask{CreatedBy: "owner", AssignedTo: "bomclaw", Title: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddStop(task.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if !db.StopPending("", task.ID) {
		t.Fatal("StopPending does not see the stop")
	}
	if _, err := db.AddFollowUp(task.ID, "owner", "đổi sang v2", false); err != nil {
		t.Fatal(err)
	}
	fs, err := db.TakeFollowUps(task.ID, "bomclaw")
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 1 || fs[0].Body != "đổi sang v2" {
		t.Fatalf("TakeFollowUps = %+v, want only the line with words", fs)
	}
	if db.StopPending(task.ID) {
		t.Fatal("the stale stop was not cleared by the run that started")
	}

	// On a finished task the stop is never claimed as a follow-up turn.
	if err := db.AddStop(task.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.Exec(`UPDATE tasks SET state = ?, claimed_by = ? WHERE id = ?`, TaskCompleted, "bomclaw", task.ID); err != nil {
		t.Fatal(err)
	}
	if f, _, err := db.ClaimFollowUp("bomclaw", nil); err != ErrNoTask {
		t.Fatalf("ClaimFollowUp = %+v, %v; want ErrNoTask for a stop row", f, err)
	}
}
