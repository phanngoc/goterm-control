package taskrunner

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/session"
)

// A run's conversation lands in task_log, and a line the owner types while a
// task is open goes into its next run's prompt — once.
func TestRunLogsItsSessionAndReadsTheOwnersFollowUps(t *testing.T) {
	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", AssignedTo: "a2", Title: "scout"})
	if _, err := db.AddFollowUp(created.ID, "owner", "chỉ lấy video Nhật", false); err != nil {
		t.Fatal(err)
	}
	llm := &stubLLM{reply: "Đã lọc video Nhật."}
	r := newRunner(db, llm)
	if !r.claimAndRun(context.Background()) {
		t.Fatal("no work")
	}
	if p := llm.seen(); len(p) != 1 || !strings.Contains(p[0], "chỉ lấy video Nhật") {
		t.Fatalf("the follow-up did not reach the run's prompt: %v", p)
	}
	fs, _ := db.FollowUps(created.ID)
	if len(fs) != 1 || fs[0].State != coord.FollowUpDelivered {
		t.Fatalf("follow-up: %+v", fs)
	}
	entries, _ := db.TaskLog(created.ID, 0, 0)
	kinds := []string{}
	for _, e := range entries {
		kinds = append(kinds, e.Kind+":"+e.Label)
	}
	got := strings.Join(kinds, ",")
	for _, want := range []string{"user:", "status:start", "prompt:", "text:", "status:end:completed"} {
		if !strings.Contains(got, want) {
			t.Errorf("log is missing %q: %s", want, got)
		}
	}
}

// On a finished task, the agent that ran it answers in the same CLI session
// and the task stays finished.
func TestFollowUpOnFinishedTaskResumesItsSession(t *testing.T) {
	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", AssignedTo: "a2", Title: "scout"})
	llm := &stubLLM{reply: "3 ý."}
	r := newRunner(db, llm)
	if !r.claimAndRun(context.Background()) {
		t.Fatal("no work")
	}
	if _, err := db.AddFollowUp(created.ID, "owner", "ý 2 rõ hơn?", false); err != nil {
		t.Fatal(err)
	}
	llm.mu.Lock()
	llm.reply = "Ý 2: Mướp chê bánh ngọt vì gen Tas1r2."
	llm.mu.Unlock()

	if !r.claimFollowUpAndStart(context.Background()) {
		t.Fatal("the follow-up was not picked up")
	}
	waitRuns(t, r)

	sessions := llm.seenSessions()
	if len(sessions) != 2 || sessions[1] != "stub-session" {
		t.Fatalf("follow-up did not resume the task's session: %v", sessions)
	}
	if p := llm.seen()[1]; !strings.Contains(p, "ý 2 rõ hơn?") || !strings.Contains(p, "follow-up turn") {
		t.Fatalf("prompt: %s", p)
	}
	task, _ := db.GetTask(created.ID)
	if task.State != coord.TaskCompleted || task.Result != "3 ý." {
		t.Fatalf("a follow-up moved the task: %s %q", task.State, task.Result)
	}
	fs, _ := db.FollowUps(created.ID)
	if fs[0].State != coord.FollowUpAnswered {
		t.Fatalf("follow-up state %s", fs[0].State)
	}
	entries, _ := db.TaskLog(created.ID, 0, 0)
	last := entries[len(entries)-1]
	if last.Kind != coord.LogStatus || last.Label != "end:answered" {
		t.Fatalf("last entry %+v", last)
	}
	var answered bool
	for _, e := range entries {
		if e.Kind == coord.LogText && strings.Contains(e.Content, "Tas1r2") && e.RunID == fs[0].ID {
			answered = true
		}
	}
	if !answered {
		t.Fatal("the answer is not in the session log")
	}
}

// waitRuns waits for goroutine-started runs (claim*AndStart) to finish.
func waitRuns(t *testing.T, r *Runner) {
	t.Helper()
	done := make(chan struct{})
	go func() { r.runs.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("follow-up turn did not finish")
	}
}

// The owner cuts into a run in flight: it stops, the task goes back to the
// same agent, and the next run resumes the same session from their line.
func TestOwnerInterruptStopsTheRunAndSteersTheNext(t *testing.T) {
	old := steerPoll
	steerPoll = 20 * time.Millisecond
	t.Cleanup(func() { steerPoll = old })

	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", AssignedTo: "a2", Title: "scout"})
	llm := &stubLLM{reply: "đang làm…", delay: 3 * time.Second}
	llm.hook = func(ctx context.Context, sess *session.Session, cb chat.StreamCallbacks) {
		go func() {
			time.Sleep(50 * time.Millisecond)
			_, _ = db.AddFollowUp(created.ID, "owner", "dừng, chỉ làm video Nhật", true)
		}()
	}
	r := newRunner(db, llm)
	start := time.Now()
	if !r.claimAndRun(context.Background()) {
		t.Fatal("no work")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the run was not interrupted")
	}
	task, _ := db.GetTask(created.ID)
	if task.State != coord.TaskSubmitted || task.AssignedTo != "a2" {
		t.Fatalf("after steer: %s assigned %q", task.State, task.AssignedTo)
	}
	entries, _ := db.TaskLog(created.ID, 0, 0)
	if last := entries[len(entries)-1]; last.Label != "end:steered" {
		t.Fatalf("last entry %+v", last)
	}

	llm.mu.Lock()
	llm.delay, llm.hook, llm.reply = 0, nil, "Đã chuyển sang video Nhật."
	llm.mu.Unlock()
	if !r.claimAndRun(context.Background()) {
		t.Fatal("the steered task was not picked up again")
	}
	prompts, sessions := llm.seen(), llm.seenSessions()
	if !strings.Contains(prompts[1], "dừng, chỉ làm video Nhật") {
		t.Fatalf("the steer did not reach the next run: %s", prompts[1])
	}
	if sessions[1] != "stub-session" {
		t.Fatalf("next run did not resume the session: %v", sessions)
	}
	if fs, _ := db.FollowUps(created.ID); fs[0].State != coord.FollowUpDelivered || fs[0].Mode != coord.FollowUpInterrupt {
		t.Fatalf("follow-up: %+v", fs[0])
	}
}

// steerableLLM is a stubLLM whose run in flight can be handed a line.
type steerableLLM struct {
	stubLLM
	smu     sync.Mutex
	accept  bool
	steered []string
}

func (s *steerableLLM) Steer(sess *session.Session, text string) bool {
	s.smu.Lock()
	defer s.smu.Unlock()
	if !s.accept {
		return false
	}
	s.steered = append(s.steered, text)
	return true
}

func (s *steerableLLM) got() []string {
	s.smu.Lock()
	defer s.smu.Unlock()
	return append([]string(nil), s.steered...)
}

// A line the owner types into a running task, without asking to interrupt it,
// is read by that run at its next step. It used to wait for the run to end:
// the agent finished the job as first briefed and saw the correction after.
func TestALineTypedIntoARunningTaskReachesTheRunInFlight(t *testing.T) {
	old := steerPoll
	steerPoll = 20 * time.Millisecond
	t.Cleanup(func() { steerPoll = old })

	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", AssignedTo: "a2", Title: "scout"})
	llm := &steerableLLM{accept: true}
	llm.reply, llm.delay = "xong, chỉ video Nhật", 400*time.Millisecond
	llm.hook = func(ctx context.Context, sess *session.Session, cb chat.StreamCallbacks) {
		_, _ = db.AddFollowUp(created.ID, "owner", "chỉ làm video Nhật thôi", false)
	}
	r := newRunner(db, llm)
	if !r.claimAndRun(context.Background()) {
		t.Fatal("no work")
	}

	got := llm.got()
	if len(got) != 1 || !strings.Contains(got[0], "chỉ làm video Nhật thôi") {
		t.Fatalf("the run in flight was handed %q, want the owner's line", got)
	}
	if !strings.Contains(got[0], "while you were working") {
		t.Errorf("the line arrived without saying it was added mid-run: %q", got[0])
	}
	fs, _ := db.FollowUps(created.ID)
	if len(fs) != 1 || fs[0].State != coord.FollowUpDelivered {
		t.Fatalf("follow-up after steering: %+v", fs)
	}
	// The run was not interrupted: it finished as itself.
	if task, _ := db.GetTask(created.ID); task.State != coord.TaskCompleted {
		t.Fatalf("task = %s, want it completed by the same run", task.State)
	}
}

// A run that can no longer take a line leaves it queued, and the next run's
// prompt carries it — exactly as before there was steering.
func TestALineTheRunCannotTakeWaitsForTheNextRun(t *testing.T) {
	old := steerPoll
	steerPoll = 20 * time.Millisecond
	t.Cleanup(func() { steerPoll = old })

	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", AssignedTo: "a2", Title: "scout"})
	llm := &steerableLLM{accept: false}
	llm.reply, llm.delay = "xong", 200*time.Millisecond
	llm.hook = func(ctx context.Context, sess *session.Session, cb chat.StreamCallbacks) {
		_, _ = db.AddFollowUp(created.ID, "owner", "thêm phụ đề", false)
	}
	r := newRunner(db, llm)
	if !r.claimAndRun(context.Background()) {
		t.Fatal("no work")
	}
	fs, _ := db.FollowUps(created.ID)
	if len(fs) != 1 || fs[0].State != coord.FollowUpQueued {
		t.Fatalf("a line the run refused was marked %s — it would never be read", fs[0].State)
	}
}

// What a peer writes about a task reaches the run that is working on it,
// instead of waiting in the inbox for the next run to open it.
func TestPeerMailAboutARunningTaskReachesTheRun(t *testing.T) {
	old := steerPoll
	steerPoll = 20 * time.Millisecond
	t.Cleanup(func() { steerPoll = old })

	db := testDB(t)
	for _, id := range []string{"a1", "a2"} {
		if err := db.RegisterAgent(coord.Agent{ID: id, DisplayName: id}); err != nil {
			t.Fatal(err)
		}
	}
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", AssignedTo: "a2", Title: "client cho API"})
	llm := &steerableLLM{accept: true}
	llm.reply, llm.delay = "xong, dùng /v2", 400*time.Millisecond
	llm.hook = func(ctx context.Context, sess *session.Session, cb chat.StreamCallbacks) {
		if _, err := db.SendMessage("a1", "a2", created.ID, "API đã chuyển sang /v2"); err != nil {
			t.Error(err)
		}
		// And a line that is about nothing in particular stays in the inbox.
		if _, err := db.SendMessage("a1", "a2", "", "chiều nay họp nhé"); err != nil {
			t.Error(err)
		}
	}
	r := newRunner(db, llm)
	if !r.claimAndRun(context.Background()) {
		t.Fatal("no work")
	}
	got := llm.got()
	if len(got) != 1 || !strings.Contains(got[0], "API đã chuyển sang /v2") || !strings.Contains(got[0], "a1") {
		t.Fatalf("the run was handed %q, want the peer's line about this task", got)
	}
	if strings.Contains(got[0], "họp") {
		t.Errorf("mail that is not about the task was pushed into it: %q", got[0])
	}
	left, _ := db.Inbox("a2", true, 10)
	if len(left) != 1 || left[0].TaskID != "" {
		t.Fatalf("unread after the run = %+v, want only the unrelated line", left)
	}
}

// The follow-up a deploy leaves on the task whose run started it (gateway/
// deployresume.go): answered in the task's session like any other, told it
// is the deploy coming back, and the answer also goes to the task's thread,
// where the person who asked is reading.
func TestADeploysFollowUpIsAnsweredInTheTaskThread(t *testing.T) {
	db := testDB(t)
	root, _, err := db.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID,
		Body: "refactor rồi deploy",
	})
	if err != nil {
		t.Fatal(err)
	}
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "owner", AssignedTo: "a2", Title: "refactor"})
	if err := db.BindThreadToTask(root.ID, created.ID); err != nil {
		t.Fatal(err)
	}
	llm := &stubLLM{reply: "3 PR merged; deploy chạy."}
	r := newRunner(db, llm)
	if !r.claimAndRun(context.Background()) {
		t.Fatal("no work")
	}
	if _, err := db.AddFollowUp(created.ID, coord.FollowUpFromDeploy, "[deploy] 🚀 Deploy xong: `abc` · health 4/4.", false); err != nil {
		t.Fatal(err)
	}
	llm.mu.Lock()
	llm.reply = "Đã kiểm trên bot.bomclaw.org: lượt bị cắt chạy tiếp đúng thread."
	llm.mu.Unlock()
	if !r.claimFollowUpAndStart(context.Background()) {
		t.Fatal("the deploy's follow-up was not picked up")
	}
	waitRuns(t, r)

	if s := llm.seenSessions(); len(s) != 2 || s[1] != "stub-session" {
		t.Fatalf("not resumed in the task's session: %v", s)
	}
	if p := llm.seen()[1]; !strings.Contains(p, "deploy you started") || strings.Contains(p, "[Owner") {
		t.Errorf("the turn was not told it is the deploy coming back:\n%s", p)
	}
	thread, _ := db.ThreadMessages(root.ID)
	found := false
	for _, m := range thread {
		if m.AuthorID == "a2" && strings.Contains(m.Body, "chạy tiếp đúng thread") {
			found = true
		}
	}
	if !found {
		t.Errorf("the check-back is not in the task's thread: %+v", thread)
	}
}

// A person's follow-up is answered in the drawer, as before.
func TestAPersonsFollowUpStaysInTheDrawer(t *testing.T) {
	db := testDB(t)
	root, _, _ := db.PostMessage(coord.NewChannelMessage{
		ChannelID: coord.GeneralChannelID, AuthorKind: coord.MemberUser, AuthorID: coord.OwnerUserID, Body: "scout",
	})
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "owner", AssignedTo: "a2", Title: "scout"})
	_ = db.BindThreadToTask(root.ID, created.ID)
	llm := &stubLLM{reply: "xong"}
	r := newRunner(db, llm)
	r.claimAndRun(context.Background())
	_, _ = db.AddFollowUp(created.ID, "owner", "ý 2?", false)
	llm.mu.Lock()
	llm.reply = "ý 2 là thế này"
	llm.mu.Unlock()
	if !r.claimFollowUpAndStart(context.Background()) {
		t.Fatal("no follow-up")
	}
	waitRuns(t, r)
	thread, _ := db.ThreadMessages(root.ID)
	for _, m := range thread {
		if strings.Contains(m.Body, "ý 2 là thế này") {
			t.Errorf("a drawer answer was posted in the thread: %+v", m)
		}
	}
}

// A run names its CLI session the moment the CLI does, so a restart that
// cuts it off resumes the conversation — even on the task's first run.
func TestARunNotesItsSessionBeforeItEnds(t *testing.T) {
	db := testDB(t)
	created, _ := db.CreateTask(coord.NewTask{CreatedBy: "a1", AssignedTo: "a2", Title: "việc dài"})
	midRun := make(chan string, 1)
	llm := &stubLLM{reply: "xong", hook: func(ctx context.Context, sess *session.Session, cb chat.StreamCallbacks) {
		t, _ := db.GetTask(created.ID)
		midRun <- coord.ParseSessionRef(t.SessionRef).SessionID
	}}
	r := newRunner(db, llm)
	if !r.claimAndRun(context.Background()) {
		t.Fatal("no work")
	}
	if got := <-midRun; got != "stub-session" {
		t.Errorf("session ref mid-run = %q, want the one the CLI just named", got)
	}
}
