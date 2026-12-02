package coord

import (
	"testing"
	"time"
)

// waitingTask is a task its agent stopped to ask about.
func waitingTask(t *testing.T, db *DB, agent, title, question string) *Task {
	t.Helper()
	created, err := db.CreateTask(NewTask{Title: title, CreatedBy: "owner", AssignedTo: agent})
	if err != nil {
		t.Fatal(err)
	}
	c, err := db.ClaimTask(agent)
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != created.ID {
		t.Fatalf("%s claimed %s, want %s", agent, c.ID, created.ID)
	}
	if err := db.BlockTaskAsking(c.ID, agent, c.Attempts, BlockedOnHuman, "evidence so far", question); err != nil {
		t.Fatal(err)
	}
	return created
}

// "What is waiting for me?" has one answer, across every room and agent, with
// the question each task is actually asking — and nothing that is merely
// waiting on its own sub-tasks.
func TestWhatIsWaitingOnAPersonIsOneList(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")
	a := waitingTask(t, db, "bomclaw", "deploy tank-battle", "Deploy lên production hay staging?")
	b := waitingTask(t, db, "bomclaw2", "dọn customers.csv", "Giữ dữ liệu khách hàng mấy năm?")

	// Parked on children: nobody's question.
	parent, _ := db.CreateTask(NewTask{Title: "viewer", CreatedBy: "owner", AssignedTo: "bomclaw"})
	c, _ := db.ClaimTask("bomclaw")
	if err := db.BlockTask(c.ID, "bomclaw", c.Attempts, BlockedOnChildren, "waiting for two"); err != nil {
		t.Fatal(err)
	}

	list, err := db.WaitingOnPerson(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("waiting = %d entries, want the two questions and not %s", len(list), parent.ID)
	}
	if list[0].Task.ID != a.ID || list[1].Task.ID != b.ID {
		t.Errorf("order = %s, %s; want the longest-waiting first", list[0].Task.ID, list[1].Task.ID)
	}
	if list[0].Question != "Deploy lên production hay staging?" || list[0].Agent != "bomclaw" {
		t.Errorf("entry = %+v, want the question as asked and who carries on", list[0])
	}
	st, err := db.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if st.WaitingOnPerson != 2 {
		t.Errorf("the badge says %d, want 2", st.WaitingOnPerson)
	}

	// Answering takes it off the list.
	if err := db.UnblockTask(a.ID, "owner", "staging trước"); err != nil {
		t.Fatal(err)
	}
	if list, _ = db.WaitingOnPerson(10); len(list) != 1 || list[0].Task.ID != b.ID {
		t.Fatalf("after answering one: %+v", list)
	}
}

// A question nobody answered is asked once more — by the agent whose question
// it is, and once per wait.
func TestAWaitingTaskIsRemindedOncePerWait(t *testing.T) {
	db := testDB(t)
	registerTestAgents(t, db, "bomclaw", "bomclaw2")
	task := waitingTask(t, db, "bomclaw", "deploy", "production hay staging?")
	now := time.Now()

	if due, _ := db.DueReminders("bomclaw", 6*time.Hour, now.Add(time.Hour), 10); len(due) != 0 {
		t.Fatalf("reminded after one hour of a six-hour wait: %+v", due)
	}
	later := now.Add(7 * time.Hour)
	if due, _ := db.DueReminders("bomclaw2", 6*time.Hour, later, 10); len(due) != 0 {
		t.Fatalf("a peer was handed the reminder for a task it does not hold: %+v", due)
	}
	due, err := db.DueReminders("bomclaw", 6*time.Hour, later, 10)
	if err != nil || len(due) != 1 || due[0].ID != task.ID {
		t.Fatalf("due = %+v %v, want the waiting task", due, err)
	}

	// Three gateways sweep; one asks.
	first, _ := db.MarkReminded(task.ID, later)
	second, _ := db.MarkReminded(task.ID, later)
	if !first || second {
		t.Fatalf("mark reminded: first=%v second=%v, want exactly one winner", first, second)
	}
	if due, _ := db.DueReminders("bomclaw", 6*time.Hour, later.Add(24*time.Hour), 10); len(due) != 0 {
		t.Fatalf("reminded a second time for the same wait: %+v", due)
	}

	// Answered, run again, stopped again: that is a new wait.
	if err := db.UnblockTask(task.ID, "owner", "staging"); err != nil {
		t.Fatal(err)
	}
	c, err := db.ClaimTask("bomclaw")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.BlockTaskAsking(c.ID, "bomclaw", c.Attempts, BlockedOnHuman, "", "còn domain thì sao?"); err != nil {
		t.Fatal(err)
	}
	if due, _ := db.DueReminders("bomclaw", 6*time.Hour, time.Now().Add(7*time.Hour), 10); len(due) != 1 {
		t.Fatalf("a second wait is not due a reminder of its own: %+v", due)
	}

	// Off means off.
	if due, _ := db.DueReminders("bomclaw", 0, time.Now().Add(100*time.Hour), 10); len(due) != 0 {
		t.Fatalf("reminders are disabled but %d were due", len(due))
	}
}
