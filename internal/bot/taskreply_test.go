package bot

import (
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
)

// The owner is told on the phone that a task needs a decision. Replying to
// that message has to be the decision — not a new chat with an agent that
// does not know a task is waiting.
func TestAReplyToTheNoticeAnswersTheTask(t *testing.T) {
	db := replyTestDB(t)
	task, err := db.CreateTask(coord.NewTask{CreatedBy: coord.OwnerUserID, AssignedTo: "bomclaw", Title: "đăng video T02"})
	if err != nil {
		t.Fatal(err)
	}
	held, err := db.ClaimTask("bomclaw")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.BlockTaskAsking(held.ID, "bomclaw", held.Attempts, coord.BlockedOnHuman,
		"metadata xong, chưa đăng", "Đăng công khai hay để riêng tư?"); err != nil {
		t.Fatal(err)
	}

	var rung *coord.Task
	h := &Handler{coord: db, agentID: "bomclaw", onTaskAnswer: func(t *coord.Task) { rung = t }}
	h.rememberTaskNotice(7001, task.ID)

	// An ordinary message, and a reply to something else, are not answers.
	if handled, _ := h.taskAnswer(reply(9999, "công khai")); handled {
		t.Fatal("a reply to a message that is not a notice was taken as a task's answer")
	}

	handled, say := h.taskAnswer(reply(7001, "công khai nhé"))
	if !handled || !strings.Contains(say, "chạy tiếp") {
		t.Fatalf("handled=%v say=%q", handled, say)
	}
	got, _ := db.GetTask(task.ID)
	if got.State != coord.TaskSubmitted {
		t.Fatalf("state = %s, want it back in the queue", got.State)
	}
	if !strings.Contains(got.Checkpoint, "công khai nhé") || !strings.Contains(got.Checkpoint, "Đăng công khai hay để riêng tư?") {
		t.Errorf("the next run would not see the question and its answer:\n%s", got.Checkpoint)
	}
	if rung == nil || rung.ID != task.ID {
		t.Error("nobody was rung, so the task waits out a poll")
	}
	if again, err := db.ClaimTask("bomclaw"); err != nil || again.ID != task.ID {
		t.Fatalf("claim after the answer = %v, %v", again, err)
	}

	// A second reply finds nothing waiting, and says so instead of unblocking
	// a running task or starting a chat turn.
	handled, say = h.taskAnswer(reply(7001, "à mà để riêng tư"))
	if !handled || !strings.Contains(say, "không còn chờ") {
		t.Fatalf("second reply: handled=%v say=%q", handled, say)
	}

	// Another bot's message 7001 is another message.
	other := &Handler{coord: db, agentID: "bomclaw2"}
	if handled, _ := other.taskAnswer(reply(7001, "công khai")); handled {
		t.Error("a message id was read across bots")
	}
}
