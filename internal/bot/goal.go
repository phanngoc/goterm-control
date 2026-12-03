package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/session"
	"github.com/ngocp/goterm-control/internal/taskrunner"
)

// /goal in chat: the Claude CLI's own goal loop, with the gateway around it.
//
// The CLI does the work that matters — after every turn a separate small model
// reads the conversation and says whether the condition holds, and if not the
// agent goes on with the reason in hand. What the CLI does not do, and what
// this file does:
//
//   - let the command through. Agent turns run with --disable-slash-commands;
//     the client drops the flag for the turn that sets a goal (claude/goal.go).
//   - show each verdict where the person is watching, and start a new message
//     for the round it opens.
//   - count. The CLI has no turn cap and its judge cannot count turns, so the
//     gateway stops a goal after claude.goal_max_turns verdicts.
//   - run the condition's check: lines once the judge says it holds. The judge
//     reads; it does not run anything.
//   - hand a goal the judge gave up on, or that ran out of turns, to a person:
//     an entry in "Chờ bạn" (coord.CreateWaitingTask).
//   - never leave a goal behind. The goal lives in the CLI conversation, not
//     in the process: a killed turn keeps it, and the next ordinary message in
//     that conversation — a memory flush included — starts the loop again.
//     Every way a goal turn ends clears it, and a goal a restart cut off is
//     cleared before anything else runs in its conversation.

// GoalStore persists the gateway's account of each session's goal.
// storage.GoalStore satisfies it.
type GoalStore interface {
	Put(sessionID, value string) error
	All() (map[string]string, error)
}

type goalState string

const (
	goalRunning goalState = "running" // a turn is working on it
	goalMet     goalState = "met"
	// goalStopped is a goal that ended unmet: the judge gave up, the agent
	// stalled, the checks kept failing or the turn broke. It waits on a person.
	goalStopped goalState = "stopped"
	goalCapped  goalState = "capped" // ran out of turns; waits on a person
	goalCleared goalState = "cleared"
	// goalInterrupted is a goal whose turn the gateway lost — a restart, a
	// crash — and which the CLI may still hold. Cleared before the next turn
	// on its session runs; /goal resume sets it again.
	goalInterrupted goalState = "interrupted"
	// goalPaused is an interrupted goal once it has been cleared from the
	// CLI: nothing holds it any more, and /goal resume sets it again.
	goalPaused goalState = "paused"
)

// maxGoalReworks is how many times failing checks send a met goal back.
const maxGoalReworks = 2

// goalRecord is one session's goal, as the gateway knows it.
type goalRecord struct {
	SessionID  string    `json:"session_id"`
	ChatID     int64     `json:"chat_id"`
	Channel    string    `json:"channel,omitempty"` // the room, for a goal set in one
	Condition  string    `json:"condition"`
	Checks     []string  `json:"checks,omitempty"`
	State      goalState `json:"state"`
	Verdicts   int       `json:"verdicts"` // "not met yet", so far
	LastReason string    `json:"last_reason,omitempty"`
	Reworks    int       `json:"reworks,omitempty"`
	JudgeIn    int       `json:"judge_in,omitempty"`
	JudgeOut   int       `json:"judge_out,omitempty"`
	TaskID     string    `json:"task_id,omitempty"` // the "Chờ bạn" entry
	SetAt      time.Time `json:"set_at"`
	UpdatedAt  time.Time `json:"updated_at"`

	// capped is set by the verdict that reaches the cap, before the turn is
	// cancelled, so the cancellation reads as the cap and not as a person.
	capped bool
}

// live reports whether the CLI may still hold this goal.
func (g *goalRecord) live() bool { return g.State == goalRunning || g.State == goalInterrupted }

// SetGoalStore attaches persistence and loads what it holds. A goal recorded
// as running belonged to a gateway that is gone; it is marked interrupted, and
// the sessions it was in are returned so the owner can be told.
func (h *Handler) SetGoalStore(store GoalStore) []*goalRecord {
	h.goalsMu.Lock()
	defer h.goalsMu.Unlock()
	h.goalStore = store
	h.goals = map[string]*goalRecord{}
	all, err := store.All()
	if err != nil {
		log.Printf("goal: load: %v", err)
		return nil
	}
	var cut []*goalRecord
	for id, raw := range all {
		var g goalRecord
		if json.Unmarshal([]byte(raw), &g) != nil {
			continue
		}
		g.SessionID = id
		if g.State == goalRunning {
			g.State = goalInterrupted
			g.UpdatedAt = time.Now()
			h.persistGoalLocked(&g)
			c := g
			cut = append(cut, &c)
		}
		h.goals[id] = &g
	}
	return cut
}

// SetGate names the approval rule a command falls under, for a goal's check:
// lines: a check runs with nobody asked, so a gated command is never one.
func (h *Handler) SetGate(gated func(command string) (rule string, gated bool)) { h.gated = gated }

func (h *Handler) persistGoalLocked(g *goalRecord) {
	if h.goalStore == nil {
		return
	}
	b, _ := json.Marshal(g)
	if err := h.goalStore.Put(g.SessionID, string(b)); err != nil {
		log.Printf("goal: save %s: %v", g.SessionID, err)
	}
}

// goal returns a copy of sess's goal record, or nil.
func (h *Handler) goal(sessionID string) *goalRecord {
	h.goalsMu.Lock()
	defer h.goalsMu.Unlock()
	g, ok := h.goals[sessionID]
	if !ok {
		return nil
	}
	c := *g
	return &c
}

// updateGoal applies fn to sess's record and saves it.
func (h *Handler) updateGoal(sessionID string, fn func(g *goalRecord)) *goalRecord {
	h.goalsMu.Lock()
	defer h.goalsMu.Unlock()
	if h.goals == nil {
		h.goals = map[string]*goalRecord{}
	}
	g, ok := h.goals[sessionID]
	if !ok {
		g = &goalRecord{SessionID: sessionID}
		h.goals[sessionID] = g
	}
	fn(g)
	g.UpdatedAt = time.Now()
	h.persistGoalLocked(g)
	c := *g
	return &c
}

// goalRunningOn reports whether a turn on sess is working on a goal.
func (h *Handler) goalRunningOn(sessionID string) bool {
	g := h.goal(sessionID)
	return g != nil && g.State == goalRunning
}

func (h *Handler) goaler() (chat.Goaler, bool) {
	g, ok := h.llm.(chat.Goaler)
	return g, ok
}

// goalTimeout bounds a /goal line that is not a turn. It makes no model call;
// the CLI takes a couple of seconds to come up and answer.
const goalCommandTimeout = 45 * time.Second

// clearCLIGoal clears whatever goal the CLI holds in sess's conversation.
func (h *Handler) clearCLIGoal(sess *session.Session, modelID string) error {
	gl, ok := h.goaler()
	if !ok || sess.GetSessionID() == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), goalCommandTimeout)
	defer cancel()
	_, err := gl.GoalCommand(ctx, sess, modelID, "/goal clear")
	return err
}

// quiesceGoal makes sure the CLI holds no goal in sess's conversation that no
// turn is driving, before something else runs in it. It reports what it
// cleared (nil when there was nothing), and an error when there was a goal
// and it could not be cleared — the CLI may still hold it then.
func (h *Handler) quiesceGoal(sess *session.Session, modelID string) (*goalRecord, error) {
	g := h.goal(sess.ID)
	if g == nil || !g.live() {
		return nil, nil
	}
	if err := h.clearCLIGoal(sess, modelID); err != nil {
		log.Printf("goal: clear the goal left in %s: %v", sess.ID, err)
		return nil, err
	}
	log.Printf("goal: cleared the goal left in %s (%s)", sess.ID, g.State)
	return h.updateGoal(sess.ID, func(g *goalRecord) { g.State = goalPaused; g.capped = false }), nil
}

// goalPrelude runs before a turn. For a /goal line it either answers it
// outright (done) or returns the text the CLI must get to set the goal, along
// with the record the turn now drives. For anything else it clears a goal the
// conversation was left holding, and says so.
func (h *Handler) goalPrelude(sess *session.Session, modelID, userText string, sink TurnSink) (text string, g *goalRecord, done bool) {
	gc, isGoal := chat.ParseGoal(userText)
	if !isGoal {
		if left := h.goal(sess.ID); left != nil && left.live() {
			cleared, err := h.quiesceGoal(sess, modelID)
			if err != nil {
				// The message still runs — the turn cap still counts any
				// verdict it brings — but the person should know why the
				// agent may go back to an old goal.
				sink.Write("_⚠️ Không xoá được goal cũ còn trong phiên (" + oneLine(err.Error(), 120) + "); nếu agent quay lại làm goal đó, gõ `/goal clear`._\n\n")
			}
			if cleared != nil {
				sink.Write(fmt.Sprintf("_⏸ Goal «%s» bị cắt ngang ở lần chạy trước và đã được xoá khỏi phiên, nên tin này chạy như bình thường. Gõ `/goal resume` để đặt lại._\n\n",
					shortGoal(cleared.Condition)))
			}
		}
		return userText, nil, false
	}

	gl, ok := h.goaler()
	if !ok {
		sink.Write(fmt.Sprintf("⚠️ `/goal` cần provider claude; agent này chạy %s.", h.llm.Name()))
		return "", nil, true
	}
	switch gc.Kind {
	case chat.GoalStatus:
		sink.Write(h.goalStatusText(sess))
		return "", nil, true
	case chat.GoalClear:
		prev := h.goal(sess.ID)
		ctx, cancel := context.WithTimeout(context.Background(), goalCommandTimeout)
		reply, err := gl.GoalCommand(ctx, sess, modelID, "/goal clear")
		cancel()
		if err != nil {
			sink.Write("⚠️ Không xoá được goal: " + err.Error())
			return "", nil, true
		}
		if prev != nil {
			h.updateGoal(sess.ID, func(g *goalRecord) {
				if g.live() {
					g.State = goalCleared
				}
			})
		}
		if reply == "" {
			reply = "No goal set"
		}
		sink.Write("🧹 Đã xoá goal. _(" + reply + ")_")
		return "", nil, true
	case chat.GoalResume:
		prev := h.goal(sess.ID)
		if prev == nil || prev.Condition == "" {
			sink.Write("ℹ️ Phiên này chưa có goal nào để chạy lại.")
			return "", nil, true
		}
		if prev.State == goalRunning {
			sink.Write("ℹ️ Goal đang chạy rồi.")
			return "", nil, true
		}
		gc = chat.GoalCommand{Kind: chat.GoalSet, Condition: prev.Condition, Checks: prev.Checks}
	}

	if gc.Condition == "" {
		sink.Write("⚠️ `/goal` cần một điều kiện, ví dụ: `/goal go test ./... chạy qua`")
		return "", nil, true
	}
	if n := len([]rune(gc.Condition)); n > chat.MaxGoalCondition {
		sink.Write(fmt.Sprintf("⚠️ Điều kiện dài %d ký tự; CLI nhận tối đa %d.", n, chat.MaxGoalCondition))
		return "", nil, true
	}
	channel := ""
	for _, t := range sess.GetTraceTags() {
		if c, ok := strings.CutPrefix(t, "channel:"); ok {
			channel = c
		}
	}
	now := time.Now()
	rec := h.updateGoal(sess.ID, func(g *goalRecord) {
		*g = goalRecord{SessionID: sess.ID, ChatID: sess.ChatID, Channel: channel,
			Condition: gc.Condition, Checks: gc.Checks, State: goalRunning, SetAt: now}
	})
	return chat.GoalLine(gc.Condition), rec, false
}

// goalCap is how many "not met yet" verdicts a goal gets.
func (h *Handler) goalCap() int {
	if h.cfg != nil && h.cfg.Claude.GoalMaxTurns > 0 {
		return h.cfg.Claude.GoalMaxTurns
	}
	return 20
}

// noteVerdict records a "not met yet" and shows it. It reports whether the
// goal has now used up its turns.
func (h *Handler) noteVerdict(sess *session.Session, reason string, sink TurnSink) (capped bool) {
	// A workspace's own Stop hook prints the same kind of line. Only a goal
	// this gateway is driving is counted.
	if !h.goalRunningOn(sess.ID) {
		return false
	}
	limit := h.goalCap()
	g := h.updateGoal(sess.ID, func(g *goalRecord) {
		g.Verdicts++
		g.LastReason = reason
		if g.Verdicts >= limit {
			g.capped = true
		}
	})
	sink.Write(fmt.Sprintf("\n\n↻ _Chưa đạt (%d/%d): %s_", g.Verdicts, limit, oneLine(reason, 400)))
	if mb, ok := sink.(chat.MessageBreaker); ok {
		mb.Break()
	} else {
		sink.Write("\n\n")
	}
	return g.capped
}

// settleGoal decides how a goal turn that ended normally came out. It returns
// the text of one more round when the goal's checks failed and it has rounds
// left, or "" when the goal is over.
func (h *Handler) settleGoal(ctx context.Context, sess *session.Session, modelID string, sink TurnSink) string {
	gl, ok := h.goaler()
	g := h.goal(sess.ID)
	if !ok || g == nil {
		return ""
	}
	cctx, cancel := context.WithTimeout(context.Background(), goalCommandTimeout)
	status, err := gl.GoalCommand(cctx, sess, modelID, "/goal")
	cancel()
	if err != nil {
		log.Printf("goal: status of %s: %v", sess.ID, err)
	}
	if err != nil || chat.GoalActive(status) {
		// The turn ended with the goal still set: the CLI gave up blocking
		// a model that stopped acting (it ends the turn after a run of
		// verdicts with no tool call), or the status could not be read.
		// Either way nothing is driving it any more.
		if cerr := h.clearCLIGoal(sess, modelID); cerr != nil {
			// Still held, possibly: left live, so the next turn or flush
			// in this conversation clears it before running.
			log.Printf("goal: clear stalled goal in %s: %v", sess.ID, cerr)
			h.updateGoal(sess.ID, func(g *goalRecord) { g.State = goalInterrupted })
			sink.Write("\n\n⏸ _Goal dừng mà chưa đạt, và chưa xoá được khỏi phiên; nó sẽ được xoá trước tin kế tiếp._")
			return ""
		}
		if g.capped {
			// The cap's cancel lost the race to the turn's own end.
			h.goalNeedsPerson(sess, sink, goalCapped,
				fmt.Sprintf("hết %d lượt mà chưa đạt. Lần chấm cuối: %s", h.goalCap(), g.LastReason))
			return ""
		}
		h.goalNeedsPerson(sess, sink, goalStopped,
			"agent dừng lại mà goal chưa đạt: "+g.LastReason)
		return ""
	}

	verdict, known := gl.LastGoalVerdict(sess)
	switch {
	case !known:
		// Not set any more, and no verdict of this goal on record: the CLI
		// may never have set it (hooks off in the workspace, an old CLI).
		// "Met" would be a claim nobody made.
		h.goalNeedsPerson(sess, sink, goalStopped, "goal không còn trong phiên nhưng không có kết luận nào của judge — có thể CLI chưa từng đặt nó")
		return ""
	case !verdict.Met:
		// Not set any more, and the last word was not "met": the judge
		// concluded it cannot be met.
		h.goalNeedsPerson(sess, sink, goalStopped, "judge kết luận không thể đạt: "+verdict.Reason)
		return ""
	}
	reason := verdict.Reason
	if len(g.Checks) > 0 {
		dir := chat.WorkspaceFor(sess, h.cfg.Claude.Workspace)
		sink.Write(fmt.Sprintf("\n\n🔎 _Judge nói đạt — chạy %d check…_", len(g.Checks)))
		results := taskrunner.RunChecks(ctx, dir, g.Checks, h.gated)
		if ctx.Err() != nil {
			// Stopped while the checks ran. The judge had already cleared
			// the goal, so there is nothing left in the CLI to clear.
			h.updateGoal(sess.ID, func(g *goalRecord) { g.State = goalCleared })
			sink.Write("\n\n🛑 _Dừng trong lúc chạy check._")
			return ""
		}
		if !coord.ChecksPassed(results) {
			report := coord.FormatChecks(results)
			if g.Reworks >= maxGoalReworks {
				h.goalNeedsPerson(sess, sink, goalStopped,
					fmt.Sprintf("check vẫn trượt sau %d lần làm lại:\n%s", g.Reworks, report))
				return ""
			}
			h.updateGoal(sess.ID, func(g *goalRecord) { g.Reworks++ })
			sink.Write("\n\n🔁 _Check trượt — goal được đặt lại để agent sửa:_\n" + report)
			if mb, ok := sink.(chat.MessageBreaker); ok {
				mb.Break()
			}
			return chat.GoalLine(reworkCondition(g.Condition, report))
		}
		sink.Write(" ✅")
	}
	g = h.updateGoal(sess.ID, func(g *goalRecord) { g.State = goalMet; g.LastReason = reason })
	line := fmt.Sprintf("\n\n✅ *Goal đạt* sau %d lần chấm", g.Verdicts+1)
	if reason != "" {
		line += ": _" + oneLine(reason, 400) + "_"
	}
	sink.Write(line)
	return ""
}

// reworkCondition is the condition again, with what the checks said, within
// the CLI's length limit. The judge reads it too, so it knows the bar.
func reworkCondition(cond, report string) string {
	extra := "\n\nThe gateway ran this goal's checks after the judge said it was met, and they failed. " +
		"The goal is met only once they pass:\n" + report
	room := chat.MaxGoalCondition - len([]rune(cond)) - 1
	if room <= 0 {
		return cond
	}
	if r := []rune(extra); len(r) > room {
		extra = string(r[:room])
	}
	return cond + extra
}

// endGoalTurn settles a goal whose turn was cut short: cancelled by a person,
// stopped at the cap, timed out, or broken by an error. The CLI still holds
// the goal; it is cleared so that the next message in the conversation is not
// taken over by it.
func (h *Handler) endGoalTurn(sess *session.Session, modelID string, sink TurnSink, why error) {
	g := h.goal(sess.ID)
	if g == nil || g.State != goalRunning {
		return
	}
	if err := h.clearCLIGoal(sess, modelID); err != nil {
		// Left running: the next turn in this conversation, or the next
		// start of the gateway, clears it before anything else.
		log.Printf("goal: clear after the turn ended in %s: %v", sess.ID, err)
		h.updateGoal(sess.ID, func(g *goalRecord) { g.State = goalInterrupted })
		return
	}
	switch {
	case g.capped:
		h.goalNeedsPerson(sess, sink, goalCapped,
			fmt.Sprintf("hết %d lượt mà chưa đạt. Lần chấm cuối: %s", h.goalCap(), g.LastReason))
	case why != nil:
		h.goalNeedsPerson(sess, sink, goalStopped, "lượt bị lỗi: "+oneLine(why.Error(), 300))
	default:
		h.updateGoal(sess.ID, func(g *goalRecord) { g.State = goalCleared })
		sink.Write("\n\n🛑 _Đã dừng và xoá goal._")
	}
}

// goalNeedsPerson ends a goal unmet and puts it in front of a person: in the
// conversation, and in "Chờ bạn", where an answer sends it on as a task with
// the goal as its criteria.
func (h *Handler) goalNeedsPerson(sess *session.Session, sink TurnSink, state goalState, why string) {
	g := h.updateGoal(sess.ID, func(g *goalRecord) { g.State = state })
	head := "⛔ *Goal dừng, cần bạn*"
	if state == goalCapped {
		head = "⏹ *Goal chạm trần lượt, cần bạn*"
	}
	msg := fmt.Sprintf("\n\n%s — %s", head, oneLine(why, 600))
	if h.coord != nil {
		acceptance := g.Condition
		for _, c := range g.Checks {
			acceptance += "\ncheck: " + c
		}
		t, err := h.coord.CreateWaitingTask(coord.NewTask{
			CreatedBy:  h.agentID,
			AssignedTo: h.agentID,
			Title:      "Goal: " + shortGoal(g.Condition),
			Body: fmt.Sprintf("A /goal set in chat (session %s) ended without being met after %d verdicts.\n\n"+
				"Goal:\n%s\n\nWhy it stopped: %s\n\nWork from the current state of the workspace; "+
				"the person's answer below says how to go on.", g.SessionID, g.Verdicts, g.Condition, why),
			Acceptance: acceptance,
			ChannelID:  g.Channel,
		}, "Goal «"+shortGoal(g.Condition)+"» dừng: "+oneLine(why, 300)+" — trả lời để chạy tiếp, hoặc huỷ task.")
		if err != nil {
			log.Printf("goal: waiting entry for %s: %v", sess.ID, err)
		} else {
			h.updateGoal(sess.ID, func(g *goalRecord) { g.TaskID = t.ID })
			msg += fmt.Sprintf("\n_Đã đưa vào Chờ bạn (%s) — trả lời ở đó để agent làm tiếp như một task, hoặc gõ `/goal resume`._", t.ID)
		}
	}
	sink.Write(msg)
}

// goalStatusText is the answer to a bare /goal, and the goal part of /status.
func (h *Handler) goalStatusText(sess *session.Session) string {
	g := h.goal(sess.ID)
	if g == nil || g.Condition == "" {
		return "🎯 Chưa có goal. Đặt bằng `/goal <điều kiện>`; thêm dòng `check: <lệnh>` để gateway chạy lệnh đó trước khi báo đạt."
	}
	return goalLabel(g, h.goalCap())
}

// goalLabel is the one-glance state of a goal: what, where it stands, why.
func goalLabel(g *goalRecord, limit int) string {
	state := map[goalState]string{
		goalRunning:     "🔄 đang chạy",
		goalMet:         "✅ đạt",
		goalStopped:     "⛔ dừng, chờ bạn",
		goalCapped:      "⏹ chạm trần, chờ bạn",
		goalCleared:     "🧹 đã xoá",
		goalInterrupted: "⏸ bị cắt ngang (gõ /goal resume)",
		goalPaused:      "⏸ tạm dừng (gõ /goal resume)",
	}[g.State]
	var b strings.Builder
	fmt.Fprintf(&b, "🎯 *Goal:* %s\n%s · %d/%d lần chấm chưa đạt · %s",
		oneLine(g.Condition, 300), state, g.Verdicts, limit, time.Since(g.SetAt).Truncate(time.Second))
	if len(g.Checks) > 0 {
		fmt.Fprintf(&b, "\nCheck: `%s`", strings.Join(g.Checks, "`, `"))
	}
	if g.LastReason != "" {
		fmt.Fprintf(&b, "\nLần chấm gần nhất: _%s_", oneLine(g.LastReason, 300))
	}
	if g.JudgeIn+g.JudgeOut > 0 {
		fmt.Fprintf(&b, "\nJudge đã dùng: %d token vào · %d ra", g.JudgeIn, g.JudgeOut)
	}
	if g.TaskID != "" {
		fmt.Fprintf(&b, "\nChờ bạn: %s", g.TaskID)
	}
	return b.String()
}

// GoalLabel is the goal state of a session for the dashboard; "" without one.
func (h *Handler) GoalLabel(sessionID string) string {
	g := h.goal(sessionID)
	if g == nil || g.Condition == "" {
		return ""
	}
	return goalLabel(g, h.goalCap())
}

// announceInterruptedGoals tells the owner which goals a restart cut off.
func (h *Handler) announceInterruptedGoals(cut []*goalRecord, owners []int64) {
	for _, g := range cut {
		text := fmt.Sprintf("⏸ Goal «%s» đang chạy thì gateway khởi động lại. Nó sẽ được xoá khỏi phiên trước tin kế tiếp, để không tự chạy lại. Gõ `/goal resume` trong cuộc trò chuyện đó để chạy tiếp.",
			shortGoal(g.Condition))
		targets := []int64{g.ChatID}
		if g.Channel != "" || g.ChatID <= 0 {
			// A room's goal: the room's conversation is not a Telegram chat.
			text = fmt.Sprintf("⏸ Goal «%s» trong phòng %s đang chạy thì gateway khởi động lại. Nó sẽ được xoá trước tin kế tiếp trong thread đó; nhắn `/goal resume` trong thread để chạy tiếp.",
				shortGoal(g.Condition), g.Channel)
			targets = owners
		}
		for _, id := range targets {
			if h.bot != nil {
				h.sendText(id, text)
			}
		}
	}
}

func shortGoal(cond string) string { return oneLine(cond, 80) }

// oneLine flattens s to a single line of at most n runes.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// GoalSummary is one goal for a status reader.
type GoalSummary struct {
	SessionID, Channel, Condition, State, LastReason, TaskID string
	Verdicts, MaxTurns, JudgeIn, JudgeOut                    int
	SetAt, UpdatedAt                                         time.Time
}

// Goals lists the goals worth showing: those running or waiting on a person
// or on a resume, and any other that changed within recent. Newest first.
func (h *Handler) Goals(recent time.Duration) []GoalSummary {
	h.goalsMu.Lock()
	defer h.goalsMu.Unlock()
	out := make([]GoalSummary, 0, len(h.goals))
	for _, g := range h.goals {
		open := g.live() || g.State == goalStopped || g.State == goalCapped || g.State == goalPaused
		if !open && time.Since(g.UpdatedAt) > recent {
			continue
		}
		out = append(out, GoalSummary{SessionID: g.SessionID, Channel: g.Channel, Condition: g.Condition,
			State: string(g.State), LastReason: g.LastReason, TaskID: g.TaskID, Verdicts: g.Verdicts,
			MaxTurns: h.goalCap(), JudgeIn: g.JudgeIn, JudgeOut: g.JudgeOut, SetAt: g.SetAt, UpdatedAt: g.UpdatedAt})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out
}
