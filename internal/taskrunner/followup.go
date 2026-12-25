package taskrunner

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/ngocp/goterm-control/internal/billing"
	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/router"
	"github.com/ngocp/goterm-control/internal/session"
	"github.com/ngocp/goterm-control/internal/tools"
	"github.com/ngocp/goterm-control/internal/trace"
)

// Follow-ups: the owner talking into a task's session from the board.
//
// A task that is still going reads them in its next run (followUpSection). A
// task that has finished has no next run, so the agent that ran it answers
// with one turn of its own, resumed in the same CLI session — the way a chat
// continues — and the task stays finished.

// followUpSection is what a run's prompt says about lines the owner typed
// into the task while it waited or ran.
func followUpSection(fs []coord.FollowUp) string {
	if len(fs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n## The owner wrote to you about this task (from the dashboard)\n\n")
	for _, f := range fs {
		fmt.Fprintf(&b, "- %s: %s\n", f.CreatedAt.Local().Format("15:04"), strings.TrimSpace(f.Body))
	}
	b.WriteString("\nThese came after the brief above and take precedence over it where they disagree. " +
		"Act on them in this run, and say in your reply what you did about each.\n")
	return b.String()
}

// steerFollowUps hands the lines the owner typed into a task to the run that
// is already working on it, when the backend can take a message mid-turn.
//
// Until this a line typed into a running task had two fates: wait for the run
// to end — the agent finishes the job as first briefed and reads the
// correction afterwards — or interrupt, which kills the step in flight. Now it
// is read at the model's next step. A line the run can no longer take (it has
// given its last answer) stays queued, and the next run's prompt carries it as
// before.
func (r *Runner) steerFollowUps(taskID string, sess *session.Session) {
	st, ok := r.llm.(chat.Steerer)
	if !ok {
		return
	}
	fs, err := r.db.QueuedFollowUps(taskID)
	if err != nil || len(fs) == 0 {
		return
	}
	var b strings.Builder
	b.WriteString("[The owner wrote this into the task while you were working on it. " +
		"It takes precedence over the brief where they disagree. Take it into account now, " +
		"and say in your reply what you did about it.]\n")
	ids := make([]string, 0, len(fs))
	for _, f := range fs {
		fmt.Fprintf(&b, "- %s: %s\n", f.CreatedAt.Local().Format("15:04"), strings.TrimSpace(f.Body))
		ids = append(ids, f.ID)
	}
	if !st.Steer(sess, b.String()) {
		return
	}
	if err := r.db.DeliverFollowUps(ids, r.cfg.AgentID); err != nil {
		log.Printf("taskrunner: %s: mark steered follow-ups: %v", taskID, err)
	}
	log.Printf("taskrunner: %s: %d line(s) from the owner went into the running turn", taskID, len(ids))
}

// steerTaskMail hands what a peer wrote about this task (`bomclaw msg --task`)
// to the run that is working on it. Until this, mail was read once, at the
// start of a run: a peer's "the API moved to /v2" sent a minute in was read
// by the next run, after this one had built against /v1.
func (r *Runner) steerTaskMail(taskID string, sess *session.Session) {
	st, ok := r.llm.(chat.Steerer)
	if !ok {
		return
	}
	all, err := r.db.Inbox(r.cfg.AgentID, true, 50)
	if err != nil {
		return
	}
	var b strings.Builder
	var ids []string
	for i := len(all) - 1; i >= 0; i-- { // oldest first
		// Mail only: a line in a direct room between agents. A request in a
		// project room that carries this task has a turn of its own.
		if m := all[i]; m.TaskID == taskID && strings.HasPrefix(m.ChannelID, "dm_") {
			if len(ids) == 0 {
				fmt.Fprintf(&b, "[A peer wrote this about the task while you were working on it. Take it into account now. "+
					"If it asks you something, answer it: `bomclaw msg --to <peer> --task %s \"<answer>\"`.]\n", taskID)
			}
			fmt.Fprintf(&b, "- %s: %s\n", m.FromAgent, strings.TrimSpace(m.Body))
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 || !st.Steer(sess, b.String()) {
		return
	}
	if _, err := r.db.MarkRead(r.cfg.AgentID, ids); err != nil {
		log.Printf("taskrunner: %s: mark steered mail read: %v", taskID, err)
	}
	log.Printf("taskrunner: %s: %d line(s) from a peer went into the running turn", taskID, len(ids))
}

// claimFollowUpAndStart answers one follow-up on a finished task, if this
// agent ran one and a slot is free. Same shape as claimAndStart.
func (r *Runner) claimFollowUpAndStart(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case r.slots <- struct{}{}:
	default:
		return false
	}
	releaseGate := func() {}
	if r.cfg.Gate != nil {
		rel, err := r.cfg.Gate.Acquire(ctx)
		if err != nil {
			<-r.slots
			return false
		}
		releaseGate = rel
	}
	f, task, err := r.db.ClaimFollowUp(r.cfg.AgentID, func(taskID string) bool {
		_, busy := r.live.Load(taskID)
		return busy
	})
	if err != nil {
		releaseGate()
		<-r.slots
		if err != coord.ErrNoTask {
			log.Printf("taskrunner: claim follow-up: %v", err)
		}
		return false
	}
	log.Printf("taskrunner: follow-up %s on %s (%s): %s", f.ID, task.ID, task.State, truncate(f.Body, 80))
	r.runs.Add(1)
	go func() {
		defer func() {
			releaseGate()
			<-r.slots
			r.runs.Done()
			r.Poke()
		}()
		r.answerFollowUp(ctx, f, task)
	}()
	return true
}

// answerFollowUp runs one turn in a finished task's session.
func (r *Runner) answerFollowUp(ctx context.Context, f *coord.FollowUp, task *coord.Task) {
	runCtx, cancel := withRunCap(ctx, r.cfg.Timeout)
	defer cancel()

	sess := session.New(taskChatID)
	sess.ID = coord.TaskSessionID(task.ID)
	if p := r.persona.Load(); p != nil {
		sess.SetPersona(*p)
	}
	workspace, _, err := r.db.EnsureTaskWorkspace(task)
	if err != nil {
		log.Printf("taskrunner: follow-up %s: %v — running in this agent's own workspace", f.ID, err)
	}
	sess.SetWorkspace(workspace)
	sess.SetEnv("BOMCLAW_TASK_ID", task.ID)
	if task.ChannelID != "" {
		sess.SetEnv("BOMCLAW_TASK_CHANNEL", task.ChannelID)
	}
	resumed := false
	if ref := coord.ParseSessionRef(task.SessionRef); ref.Provider == r.llm.Name() && ref.SessionID != "" {
		sess.SetSessionID(ref.SessionID)
		sess.SetProvider(ref.Provider)
		if ref.Account != "" {
			sess.SetAccount(ref.Account)
		}
		resumed = true
	}
	prompt := followUpPrompt(task, f, resumed)

	// Which model, whether the workspace can pay, and — what this lane was
	// missing — the sandbox: a follow-up on a customer's task ran on the host
	// with no sandbox scope at all, because only Apply sets it.
	bt, berr := r.cfg.Billing.Plan(runCtx, billing.Input{
		Kind: router.KindTask, ChannelID: task.ChannelID, Session: sess.ID,
		Text: f.Body, Model: r.modelNow(), TaskID: task.ID, Requester: taskRequester(f.Author),
	})
	if berr != nil {
		log.Printf("taskrunner: follow-up %s: %v", f.ID, berr)
		if err := withRetry("finish follow-up "+f.ID, func() error { return r.db.FinishFollowUp(f.ID, coord.FollowUpFailed) }); err != nil {
			log.Printf("taskrunner: %v", err)
		}
		return
	}
	bt.Apply(sess)
	model := bt.Model

	span := r.rec.StartTrace("task follow-up", coord.RunTypeTask, trace.Meta{
		SessionID: sess.ID, Model: model, Provider: r.llm.Name(), ChannelID: task.ChannelID,
	})
	span.SetInputs(prompt)
	if tid := span.TraceID(); tid != "" {
		sess.SetEnv("BOMCLAW_TRACE_ID", tid)
	}

	slog := coord.NewTaskLogWriter(r.db, task.ID, f.ID, r.cfg.AgentID)
	how := "tiếp tục phiên cũ"
	if !resumed {
		how = "phiên mới (phiên cũ không mở lại được)"
	}
	slog.Status("start", fmt.Sprintf("trả lời tin nhắn · %s · %s · %s", r.cfg.AgentID, r.llm.Name(), how))

	sess.MarkRunning(truncate("↩ "+task.Title, 60))
	r.live.Store(task.ID, sess)
	r.emit(task.ID, sess.ID, "started")
	defer func() {
		sess.MarkIdle()
		r.live.Delete(task.ID)
		r.emit(task.ID, sess.ID, "finished")
	}()

	var reply strings.Builder
	call := span.Child(r.llm.Name(), coord.RunTypeLLM)
	callTrace := trace.NewTurn(call)
	sendErr := r.llm.SendMessage(runCtx, sess, model, prompt, "", chat.StreamCallbacks{
		OnTrace: callTrace.Handle,
		OnText: func(chunk string) {
			reply.WriteString(chunk)
			slog.Text(chunk)
		},
		OnThinking: slog.Thinking,
		OnToolCall: func(name, input string) {
			label := chat.ToolLabel(name, input)
			sess.NoteTool(label)
			slog.Tool(label, input)
		},
		OnToolResult: func(name string, res tools.ToolResult) {
			slog.ToolResult(name, res.Output, res.IsError)
		},
	})
	in, out := sess.Tokens()
	call.EndWithTokens(reply.String(), sendErr, in, out)
	span.End(reply.String(), sendErr)
	slog.Close()

	if ref := (coord.SessionRef{Provider: r.llm.Name(), SessionID: sess.GetSessionID(), Account: sess.GetAccount(), ContextTokens: sess.LastContextTokens()}); ref.SessionID != "" {
		if err := r.db.SetTaskSessionRef(task.ID, ref); err != nil {
			log.Printf("taskrunner: follow-up %s: keep session: %v", f.ID, err)
		}
	}
	state := coord.FollowUpAnswered
	if sendErr != nil {
		state = coord.FollowUpFailed
		slog.Status("end:failed", sendErr.Error())
	} else {
		slog.Status("end:answered", "")
	}
	if err := withRetry("finish follow-up "+f.ID, func() error { return r.db.FinishFollowUp(f.ID, state) }); err != nil {
		log.Printf("taskrunner: %v", err)
	}
	if sendErr == nil && f.FromSystem() {
		r.postToThread(task, reply.String())
	}
}

// postToThread puts a follow-up turn's reply in the thread the task belongs
// to. Only for a follow-up nobody typed: the one a deploy or a CI wait leaves
// for the session that started it (gateway/deployresume.go, ciwait.go). A
// person who typed into the drawer reads the answer there; this one is read
// where the work was asked for.
func (r *Runner) postToThread(task *coord.Task, reply string) {
	reply = strings.TrimSpace(reply)
	if reply == "" {
		return
	}
	root, channelID, err := r.db.ConversationThread(task)
	if err != nil || root == "" {
		return
	}
	if _, _, err := r.db.PostMessage(coord.NewChannelMessage{
		ChannelID: channelID, ThreadRoot: root, AuthorKind: coord.MemberAgent, AuthorID: r.cfg.AgentID,
		Body: coord.Quiet(reply), // a report, not a summons
	}); err != nil {
		log.Printf("taskrunner: follow-up reply to %s: %v", root, err)
	}
}

// followUpPrompt frames the owner's line for a turn on a finished task.
//
// A resumed session already remembers the work, so it gets the line and the
// rules. A fresh one — the CLI could not reopen the old conversation — gets
// what the task was and how it ended, or it would answer blind.
func followUpPrompt(t *coord.Task, f *coord.FollowUp, resumed bool) string {
	var b strings.Builder
	switch f.Author {
	case coord.FollowUpFromCI:
		fmt.Fprintf(&b, "[The CI you were waiting for while working on task %s is over. "+
			"The task is %s. Your reply is posted in the task's thread.]\n\n", t.ID, t.State)
	case coord.FollowUpFromDeploy:
		fmt.Fprintf(&b, "[The deploy you started while working on task %s has finished; the gateways restarted, "+
			"which is why your turn ended. The task is %s. Your reply is posted in the task's thread.]\n\n", t.ID, t.State)
	default:
		fmt.Fprintf(&b, "[Owner, from the dashboard, about task %s — it is %s]\n\n", t.ID, t.State)
	}
	b.WriteString(strings.TrimSpace(f.Body))
	b.WriteString("\n\n---\n")
	if !resumed {
		fmt.Fprintf(&b, "Context (your earlier conversation on this task could not be reopened):\n"+
			"Task: %s\n", t.Title)
		if t.Body != "" {
			fmt.Fprintf(&b, "Brief:\n%s\n", truncate(t.Body, 3000))
		}
		if t.Result != "" {
			fmt.Fprintf(&b, "Result you reported:\n%s\n", truncate(t.Result, 3000))
		}
		b.WriteString("\n")
	}
	b.WriteString("This is a follow-up turn, not a new run of the task: the task stays " + t.State +
		". Do not run `bomclaw task done/progress/block` for it. Answer the owner directly — " +
		"in their language, short, readable. If they ask for more work, do it now in this turn " +
		"and say what changed and where.")
	return b.String()
}
