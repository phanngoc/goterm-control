package gateway

import (
	"fmt"
	"log"
	"strings"

	"github.com/ngocp/goterm-control/internal/coord"
)

// Handing a deploy back to the session that ran it.
//
// `scripts/deploy.sh all` restarts every gateway, so the turn that runs it
// cannot see it through: the script builds and signs in the foreground, tells
// the turn to end, and restarts once the turns are done. Until 2026-12-25
// that was the end of it — the outcome went to the room as one line, the
// session that asked for the deploy never heard back, and nobody checked the
// new build on the live site. The task's session pane said "đã dừng".
//
// Now the script writes down who ran it (agent, $BOMCLAW_TASK_ID,
// $BOMCLAW_MENTION_ID) and, once the gateways answer again, hands the outcome
// back into that same session with `bomclaw deploy resume`:
//
//   - a room turn: a line in its thread, addressed to its agent. The next turn
//     there resumes the thread's CLI session — the one that ran the deploy —
//     and its answer lands in the thread, where the person asked.
//   - a task run (or a follow-up turn on one): a follow-up on the task. A task
//     that is finished is answered by its agent in one more turn on the same
//     CLI session (taskrunner/followup.go), and the reply also goes to the
//     task's thread; an open one reads it in its next run.
//
// The same rule handleTaskFollowUp applies to a person typing into a task: a
// room turn's conversation is its thread, a run's is its task session.

// DeployWaiter is a session that started a deploy and ended its turn so the
// gateways could restart.
type DeployWaiter struct {
	Agent     string // $BOMCLAW_AGENT_ID of the turn
	TaskID    string // $BOMCLAW_TASK_ID: a task run or a follow-up turn
	MentionID string // $BOMCLAW_MENTION_ID: a room turn, the line it answered
}

// DeployOutcome is what the restart came to.
type DeployOutcome struct {
	Text string // the line the room gets: "🚀 Deploy xong: `abc123 …` · health 4/4."
	OK   bool   // every gateway and the dashboard answer health
	Log  string // the restart's log file
}

// DeployResumed says where an outcome went.
type DeployResumed struct {
	ChannelID string // set when it went to a thread
	ThreadID  string
	MessageID string
	TaskID    string // set when it went to a task session
	FollowUp  string // the follow-up there; empty for a task that was parked on CI and runs again
}

func (r DeployResumed) String() string {
	if r.FollowUp != "" {
		return fmt.Sprintf("follow-up %s on %s", r.FollowUp, r.TaskID)
	}
	if r.TaskID != "" {
		return "task " + r.TaskID + ", back in its queue"
	}
	return fmt.Sprintf("thread %s in %s (%s)", r.ThreadID, r.ChannelID, r.MessageID)
}

// deployAsk is what the resumed session is asked to do.
func deployAsk(agent string, o DeployOutcome) string {
	if o.OK {
		return fmt.Sprintf("↩ @%s — phiên đã chạy deploy này được mở lại: kiểm thay đổi vừa ship trên bản "+
			"đang chạy (bot.bomclaw.org, log gateway), rồi báo lại ngắn gọn: đã kiểm gì, thấy gì.", agent)
	}
	log := ""
	if o.Log != "" {
		log = " (`" + o.Log + "`)"
	}
	return fmt.Sprintf("↩ @%s — phiên đã chạy deploy này được mở lại: deploy chưa trọn, xem log restart%s "+
		"và log gateway, xử lý hoặc rollback, rồi báo lại.", agent, log)
}

// ResumeAfterDeploy hands a deploy's outcome back to the session in w.
func ResumeAfterDeploy(db *coord.DB, w DeployWaiter, o DeployOutcome) (DeployResumed, error) {
	r, err := handBack(db, w, "deploy", o.Text, func(agent string) string { return deployAsk(agent, o) })
	if err != nil {
		return r, err
	}
	// A deploy the CI watcher started (ciwait.go) ends here too.
	if err := db.CloseDeployedCIWaits(w.Agent, w.TaskID, w.MentionID); err != nil {
		log.Printf("deploy resume: %v", err)
	}
	return r, nil
}

// handBack opens a session that ended its turn to wait for something — a
// deploy, CI — with what came of it. text is the outcome as the thread should
// read it, ask what the session is to do now, what the name of the thing.
func handBack(db *coord.DB, w DeployWaiter, what, text string, ask func(agent string) string) (DeployResumed, error) {
	if db == nil {
		return DeployResumed{}, errNoCoord()
	}
	fail := func(err error) (DeployResumed, error) { return DeployResumed{}, fmt.Errorf("%s resume: %w", what, err) }
	if w.MentionID != "" {
		m, err := db.GetMessage(w.MentionID)
		if err != nil {
			return fail(fmt.Errorf("line %s: %w", w.MentionID, err))
		}
		if w.Agent == "" {
			return fail(fmt.Errorf("line %s: no agent", w.MentionID))
		}
		return handBackToThread(db, m.ChannelID, coord.ThreadKey(*m), w.Agent, what, text, ask(w.Agent))
	}
	if w.TaskID == "" {
		return fail(fmt.Errorf("neither a task nor a line to go back to"))
	}
	t, err := db.GetTask(w.TaskID)
	if err != nil {
		return fail(fmt.Errorf("task %s: %w", w.TaskID, err))
	}
	agent := t.ClaimedBy
	if agent == "" {
		agent = w.Agent
	}
	// A room turn's record: its conversation is the thread, not a task
	// session (handleTaskFollowUp makes the same call for a person).
	if t.Kind == coord.KindMention && !t.HandedOff() {
		root, ch, err := db.ConversationThread(t)
		if err != nil {
			return DeployResumed{}, err
		}
		if root != "" {
			return handBackToThread(db, ch, root, agent, what, text, ask(agent))
		}
	}
	body := "[" + what + "] " + strings.TrimSpace(text) + "\n\n" + ask(agent)
	// Parked on CI: the run goes on where it stopped, with this in its notes.
	woken, err := db.WakeTaskOnCI(t.ID, body)
	if err != nil {
		return fail(err)
	}
	if woken {
		NotifyAgents(db, agent, "", "about the "+what+" its task waited for ("+t.ID+")")
		return DeployResumed{TaskID: t.ID}, nil
	}
	f, err := db.AddFollowUp(t.ID, what, body, false)
	if err != nil {
		return fail(fmt.Errorf("follow-up on %s: %w", t.ID, err))
	}
	ring := agent
	if t.State == coord.TaskSubmitted && t.AssignedTo != "" {
		ring = t.AssignedTo
	}
	NotifyAgents(db, ring, "", "about the "+what+" it started ("+t.ID+")")
	return DeployResumed{TaskID: t.ID, FollowUp: f.ID}, nil
}

// handBackToThread posts the outcome in a thread, addressed to agent: its next
// turn there resumes the thread's session. Signed by the agent itself, as the
// deploy's room line always was; an explicit Notify is how an agent addresses
// itself (PostMessage).
func handBackToThread(db *coord.DB, channelID, root, agent, what, text, ask string) (DeployResumed, error) {
	msg, wake, err := db.PostMessage(coord.NewChannelMessage{
		ChannelID: channelID, ThreadRoot: root,
		AuthorKind: coord.MemberAgent, AuthorID: agent,
		Body:   strings.TrimSpace(text) + "\n\n" + ask,
		Notify: []coord.Member{{Kind: coord.MemberAgent, ID: agent}},
	})
	if err != nil {
		return DeployResumed{}, fmt.Errorf("%s resume: post in %s: %w", what, root, err)
	}
	// The same job going on, not another round between agents.
	if err := db.RefundThreadTurn(root, agent); err != nil {
		log.Printf("%s resume: %v", what, err)
	}
	for _, who := range wake {
		NotifyAgents(db, who, "", "about the "+what+" it started")
	}
	return DeployResumed{ChannelID: channelID, ThreadID: root, MessageID: msg.ID}, nil
}
