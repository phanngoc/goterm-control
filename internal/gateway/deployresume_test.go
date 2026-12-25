package gateway

import (
	"context"
	"strings"
	"testing"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/execution"
	"github.com/ngocp/goterm-control/internal/session"
)

var deployDone = DeployOutcome{Text: "🚀 Deploy xong: `abc123 fix` · gateway + dashboard health 4/4.", OK: true}

// The case the owner hit on 2026-12-25: a turn merges, runs deploy.sh all,
// and ends so the gateways can restart. When they are back the deploy goes
// back into that conversation — a line in its thread, addressed to it — and
// the next turn there runs on the same CLI session, told what came of it.
func TestADeployGoesBackToTheThreadThatRanIt(t *testing.T) {
	turn := &recordingTurn{reply: "đã merge, deploy đang chờ restart", newID: "cli-D"}
	turn.duringTurn = func(s TurnSink) { s.NoteTool("Bash(scripts/deploy.sh all)") }
	deps, cdb := mentionTestDeps(t, turn)
	w := NewMentionWatcher(deps)

	ask := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 sửa lỗi resume rồi deploy")
	w.sweep(context.Background())
	if turn.count() != 1 {
		t.Fatalf("turns = %d before the deploy", turn.count())
	}

	got, err := ResumeAfterDeploy(cdb, DeployWaiter{Agent: "bomclaw2", MentionID: ask.ID}, deployDone)
	if err != nil {
		t.Fatal(err)
	}
	if got.ThreadID != ask.ID || got.ChannelID != coord.GeneralChannelID || got.FollowUp != "" {
		t.Fatalf("went to %+v, want the thread it was asked in", got)
	}
	left, _ := cdb.UnreadMentions(coord.MemberAgent, "bomclaw2", 10)
	if len(left) != 1 || left[0].ID != got.MessageID {
		t.Fatalf("unread for the agent = %+v, want the deploy's line addressed to it", left)
	}

	turn.reply = "đã kiểm trên bot.bomclaw.org: resume chạy"
	w.sweep(context.Background())
	if turn.count() != 2 {
		t.Fatalf("turns = %d: the deploy did not wake the session that ran it", turn.count())
	}
	turn.mu.Lock()
	resumed, prompt := turn.resumed[1], turn.prompts[1]
	turn.mu.Unlock()
	if resumed != "cli-D" {
		t.Errorf("resumed %q, want the CLI session that ran the deploy", resumed)
	}
	if !strings.Contains(prompt, "Deploy xong") || !strings.Contains(prompt, "kiểm") {
		t.Errorf("the resumed turn was not told the outcome and what to do:\n%s", prompt)
	}
	thread, _ := cdb.ThreadMessages(ask.ID)
	last := thread[len(thread)-1]
	if last.AuthorID != "bomclaw2" || !strings.Contains(last.Body, "resume chạy") {
		t.Errorf("the check-back is not the last word in the thread: %+v", last)
	}

	// The turn's own record, named as the task: same thread.
	ids, _ := cdb.ThreadTaskIDs(ask.ID)
	if len(ids) == 0 {
		t.Fatal("the turn opened no record")
	}
	again, err := ResumeAfterDeploy(cdb, DeployWaiter{Agent: "bomclaw2", TaskID: ids[0]}, deployDone)
	if err != nil {
		t.Fatal(err)
	}
	if again.ThreadID != ask.ID || again.FollowUp != "" {
		t.Errorf("a room turn's record went to %+v, want its thread", again)
	}
}

// A task run that ran the deploy and finished the task: the outcome is a
// follow-up, which its agent answers in one more turn on the task's session.
func TestADeployGoesBackToTheTaskSessionThatRanIt(t *testing.T) {
	deps, cdb := mentionTestDeps(t, &recordingTurn{})
	_ = deps
	task, err := cdb.CreateTask(coord.NewTask{CreatedBy: "owner", AssignedTo: "bomclaw2", Title: "refactor + deploy"})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := cdb.ClaimTask("bomclaw2")
	if err != nil {
		t.Fatal(err)
	}
	run, err := cdb.StartRun(claimed.ID, "bomclaw2", claimed.Attempts, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cdb.FinishRun(run.ID, coord.RunOutcome{Liveness: coord.RunCompleted, Result: "3 PR merged, deploy chạy",
		SessionRef: coord.SessionRef{Provider: "claude", SessionID: "cli-T"}}); err != nil {
		t.Fatal(err)
	}

	got, err := ResumeAfterDeploy(cdb, DeployWaiter{Agent: "bomclaw2", TaskID: task.ID}, deployDone)
	if err != nil {
		t.Fatal(err)
	}
	if got.TaskID != task.ID || got.FollowUp == "" {
		t.Fatalf("went to %+v, want a follow-up on the task", got)
	}
	f, back, err := cdb.ClaimFollowUp("bomclaw2", nil)
	if err != nil {
		t.Fatalf("the agent that ran it has nothing to answer: %v", err)
	}
	if f.Author != coord.FollowUpFromDeploy || !strings.Contains(f.Body, "Deploy xong") {
		t.Errorf("follow-up = %+v", f)
	}
	if back.State != coord.TaskCompleted {
		t.Errorf("the task moved to %s; a follow-up must leave it as it is", back.State)
	}
	if ref := coord.ParseSessionRef(back.SessionRef); ref.SessionID != "cli-T" {
		t.Errorf("the session to resume is %+v", ref)
	}
}

// canceledTurn is the turn engine stopping a turn because the gateway is
// going down and saying so in the result, not the error (bot.runClaude).
type canceledTurn struct{ started chan struct{} }

func (c *canceledTurn) RunTurn(ctx context.Context, sess *session.Session, chatID int64,
	modelID, userText string, sink TurnSink) (*execution.RunResult, error) {
	sess.SetSessionID("cli-C")
	sink.NoteTool("Bash(go test ./...)")
	sink.Write("đang chạy test")
	close(c.started)
	<-ctx.Done()
	return &execution.RunResult{Status: execution.RunCanceled}, nil
}

// Such a turn landed as an answer: half a reply in the thread, the line
// marked read, nothing for the next gateway to resume.
func TestATurnCanceledByShutdownWithNoErrorIsStillResumable(t *testing.T) {
	cut := &canceledTurn{started: make(chan struct{})}
	deps, cdb := mentionTestDeps(t, &recordingTurn{})
	deps.Turn = cut
	deps.Sessions = session.NewManager(nil)

	ask := ownerSays(t, cdb, coord.GeneralChannelID, "", "@bomclaw2 chạy test toàn bộ")
	gw, shutdown := context.WithCancel(context.Background())
	w := NewMentionWatcher(deps)
	w.dispatch(gw)
	<-cut.started
	shutdown()
	w.turns.Wait()

	if left, _ := cdb.UnreadMentions(coord.MemberAgent, "bomclaw2", 10); len(left) != 1 || left[0].ID != ask.ID {
		t.Fatalf("unread after shutdown = %+v, want the line left for the next gateway", left)
	}
	if rec := cdb.OpenMentionRecord(ask.ID, "bomclaw2"); rec == nil {
		t.Error("the record was closed; the next gateway has nothing to resume")
	}
	thread, _ := cdb.ThreadMessages(ask.ID)
	for _, m := range thread[1:] {
		if strings.Contains(m.Body, "đang chạy test") {
			t.Errorf("half an answer landed in the thread: %q", m.Body)
		}
	}
}
