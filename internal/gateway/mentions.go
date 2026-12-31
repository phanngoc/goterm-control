package gateway

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ngocp/goterm-control/internal/billing"
	"github.com/ngocp/goterm-control/internal/router"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/execution"
	"github.com/ngocp/goterm-control/internal/session"
	"github.com/ngocp/goterm-control/internal/skills"
)

// Answering a mention.
//
// Posting already recorded the mention and rang the named agent's doorbell.
// What nothing did was convert "you were named" into "run a turn": the
// doorbell wakes the claim loop, and the claim loop only reads the tasks
// table, so an agent sat awake beside an unread mention forever.
//
// The conversion here is deliberately a CHAT turn and not a task. A task is a
// unit of work on a board, with a lease, attempts and a result; answering
// "are you there" is none of those, and a board that fills up with greetings
// stops showing the work. More to the point, every task run is its own prompt:
// an agent answering that way would not remember what it said a minute ago,
// which is the one thing a conversation requires. So a mention runs through
// the same turn engine Telegram and the dashboard use, under a session kept
// per thread — and work that turns out to be real gets a task of its own,
// opened by the agent, which is where the board belongs.
const (
	// channelChatID namespaces channel sessions away from real Telegram chats
	// and from task sessions (-1), so nothing in the session manager collides.
	// Each thread's session is still its own lane (session.LaneKey).
	channelChatID = session.ChannelChatID

	// MaxThreadTurns caps one conversation. A names B, B answers naming A,
	// and neither is misbehaving — there is simply nothing inside a
	// conversation that says stop, so the stop has to be a number.
	MaxThreadTurns = 6

	// MentionsPerSweep is how many unread mentions one look reads. It no
	// longer bounds how many turns start: turns.room_parallel does that
	// (dispatch.go). It is wide so that lines waiting behind a busy thread
	// do not hide a new question in another one.
	MentionsPerSweep = 50

	// StaleMention is where answering becomes worse than not answering.
	// Replying to yesterday's "are you there" is its own kind of broken.
	StaleMention = 24 * time.Hour

	// mentionPoll is the fallback for a doorbell that never rang — a peer
	// that was down, a poke that lost its race with this process starting.
	mentionPoll = 30 * time.Second

	// MaxThreadMessageRunes is how much of one message travels into the prompt.
	// The old figure was 400, which cut a colleague's analysis off mid-sentence
	// and handed the next agent a question whose premise was missing.
	MaxThreadMessageRunes = 4000

	// MaxThreadContextRunes bounds the whole quoted thread, because a room
	// that has been busy all day must still fit in front of a model.
	MaxThreadContextRunes = 24000

	// MaxProjectBriefRunes bounds how much of a project's AGENTS.md travels
	// into every prompt. It is read before every turn in the room, so a brief
	// that grows into a manual costs on each one; past this the agent reads
	// the file itself.
	MaxProjectBriefRunes = 6000
)

// A room turn has no time limit. Until 2026-12-25 one was cut at eight
// minutes, killed, and handed to the task queue, where the rest of it could
// wait hours behind another task for the few minutes it still needed (16 cuts
// in the month before, 10 of them waiting 1.6 to 11 hours). The limit was
// there because the watcher answered one mention at a time; now threads run
// side by side (dispatch.go), a turn runs until it is done, and only a person
// (■ Dừng, steering), the credit cap or the gateway stopping end one early —
// and a stop by the gateway is picked up again in the thread (resume.go).

// MentionWatcher answers the mentions addressed to one agent.
//
// It answers each conversation in turn and conversations side by side
// (dispatch.go): a room thread is one conversation, the owner's Direct room
// another. Until 2026-12-25 it answered one mention at a time, which is why a
// reply had to be cut at eight minutes — a long one held up every other
// question the agent had.
type MentionWatcher struct {
	deps Deps
	poke chan struct{}
	mu   sync.Mutex // one dispatch at a time: reading the unread list and deciding what starts
	live sync.Map   // message id -> *session.Session, for StatusResult.Runs

	// persona is set when the watcher answers for a workspace's own agent
	// (hosted.go) rather than for this gateway's: every turn speaks as it,
	// on model when that is set.
	hosted atomic.Pointer[hostedSpec]

	// Conversations with a turn dispatched (dispatch.go). convs maps a
	// conversation to the line being answered in it; roomBusy counts the
	// room threads among them, against turns.room_parallel.
	cmu      sync.Mutex
	convs    map[string]string
	roomBusy int
	waiting  map[string]string // line waiting for a slot → its "chờ slot" card ("" if none)
	yielded  map[string]bool   // lines passed over on the next dispatch (yield)
	turns    sync.WaitGroup    // every dispatched turn
	advanced atomic.Int64      // turns that ran or cleared their line

	// Steering (roomsteer.go): the turns in flight by conversation, the lines
	// that went into one, and the lock that keeps a line from being both
	// steered and swept.
	running sync.Map // conversation key -> *runningTurn
	steered sync.Map
	steerMu sync.Mutex
}

// NewMentionWatcher returns nil when this gateway cannot answer — no shared
// database, or no turn engine — so the caller can start it unconditionally.
func NewMentionWatcher(deps Deps) *MentionWatcher {
	if deps.Coord == nil || deps.Turn == nil || deps.AgentID == "" {
		return nil
	}
	return &MentionWatcher{deps: deps, poke: make(chan struct{}, 1), convs: map[string]string{},
		waiting: map[string]string{}, yielded: map[string]bool{}}
}

// NewHostedMentionWatcher answers the mentions of a workspace's own agent p,
// through this gateway's turn engine. deps are the gateway's; the agent's id
// replaces its own everywhere the watcher reads or writes as itself.
func NewHostedMentionWatcher(deps Deps, p session.Persona, model string) *MentionWatcher {
	deps.AgentID = p.AgentID
	deps.ProviderName = "claude"
	w := NewMentionWatcher(deps)
	if w == nil {
		return nil
	}
	w.SetPersona(p, model)
	return w
}

// hostedSpec is who a hosted agent's watcher answers as, swapped whole when
// its admins change it so a turn never reads half of an edit.
type hostedSpec struct {
	persona session.Persona
	model   string
}

// SetPersona changes the agent the watcher speaks as from its next turn.
func (w *MentionWatcher) SetPersona(p session.Persona, model string) {
	if w != nil {
		w.hosted.Store(&hostedSpec{persona: p, model: model})
	}
}

// Poke asks for a sweep now. Non-blocking and coalescing: two mentions
// arriving together are one sweep, and a full channel means a sweep is
// already coming.
func (w *MentionWatcher) Poke() {
	if w == nil {
		return
	}
	select {
	case w.poke <- struct{}{}:
	default:
	}
	// A line meant for a turn in flight goes into it now, not after the
	// dispatch the signal asks for.
	if w.anyRunning() {
		go w.steerRunning()
	}
}

// ring asks for a dispatch without steering: a turn that just ended rings, so
// the line waiting behind it in its thread, or for its slot, starts now.
func (w *MentionWatcher) ring() {
	select {
	case w.poke <- struct{}{}:
	default:
	}
}

// Live is the channel turns running right now. Everything that runs has to be
// visible from one place: the tray reads it to keep the Mac awake, and a reply
// the Mac slept through is a reply nobody got.
func (w *MentionWatcher) Live() []*session.Session {
	if w == nil {
		return nil
	}
	var out []*session.Session
	w.live.Range(func(_, v any) bool {
		out = append(out, v.(*session.Session))
		return true
	})
	return out
}

// Start dispatches on every doorbell and every poll until ctx ends.
func (w *MentionWatcher) Start(ctx context.Context) {
	if w == nil {
		return
	}
	log.Printf("mentions: answering mentions of %s in channels", w.deps.AgentID)
	go func() {
		t := time.NewTicker(mentionPoll)
		defer t.Stop()
		// At once, not at the first poll: a turn the last restart cut off
		// resumes now (resume.go), and lines that came in while the gateway
		// was down are answered. No turn of ours is running yet, so no
		// stall notice of ours is true any more.
		w.deps.Coord.ClearTurnStallsOf(w.deps.AgentID)
		w.dispatch(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-w.poke:
			}
			w.dispatch(ctx)
		}
	}()
}

// answer runs one turn for one mention and posts the reply where the mention
// was, in conversation key (dispatch.go). Every exit path but a few clears
// the mention: one that stays unread after being looked at would be answered
// again on the next sweep, forever. The few are the ones meant to be looked
// at again — shutdown, a workspace at its concurrent turns, the thread's
// memory unreadable. It reports whether the look changed anything: a turn ran
// or the line was cleared.
func (w *MentionWatcher) answer(ctx context.Context, m coord.ChannelMessage, key string) (advanced bool) {
	clear := func(why string) {
		advanced = true
		if _, err := w.deps.Coord.MarkMentionsRead(coord.MemberAgent, w.deps.AgentID, []string{m.ID}); err != nil {
			log.Printf("mentions: clear %s: %v", m.ID, err)
		}
		if why != "" {
			log.Printf("mentions: %s (%s)", why, m.ID)
		}
	}

	// A turn on this line that a restart cut off, to be resumed (resume.go).
	resumed := w.deps.Coord.OpenMentionRecord(m.ID, w.deps.AgentID)

	// Old is old unless a turn on it was still working when the gateway
	// stopped: a long job asked yesterday is resumed, not dropped.
	if age := time.Since(m.CreatedAt); age > StaleMention && resumed == nil {
		w.deps.Coord.CloseStaleMentionTask(m.ID, w.deps.AgentID)
		clear(fmt.Sprintf("skipped a mention %s old", age.Round(time.Hour)))
		return
	}

	if w.isOwnerDirect(m) {
		w.answerDirect(ctx, m, key, resumed)
		return true
	}

	thread := coord.ThreadKey(m)
	mem, err := w.deps.Coord.GetThreadSession(thread, w.deps.AgentID)
	if err != nil {
		log.Printf("mentions: thread session %s: %v", thread, err)
		return false
	}
	if mem.Turns >= MaxThreadTurns {
		w.sayCapReached(m, thread)
		w.deps.Coord.CloseOpenMentionTask(m.ID, w.deps.AgentID, "the thread reached its turn cap before the turn could resume")
		clear(fmt.Sprintf("thread %s is at its %d-turn cap", thread, MaxThreadTurns))
		return
	}
	sess := session.New(channelChatID)
	sess.ID = "ch_" + thread
	hosted := w.hosted.Load()
	if hosted != nil {
		// One gateway carries many agents: each keeps its own conversation
		// of a thread, and speaks as itself in it.
		sess.ID += "_" + hosted.persona.AgentID
	}
	// The manager owns the database row, and messages has a foreign key to it.
	// Without this the turn ran, the reply arrived, and both the question and
	// the answer were dropped on the floor with a log line nobody was reading.
	if w.deps.Sessions != nil {
		sess = w.deps.Sessions.Adopt(sess)
	}
	if hosted != nil {
		sess.SetPersona(hosted.persona) // after Adopt: that may hand back the live session
	}
	// Answering a project's room means working in that project's folder. A
	// room with no project works in its own folder when its workspace has a
	// tree (a customer's: coord/layout.go), and otherwise leaves this empty:
	// the agent works where it always has.
	if c, err := w.deps.Coord.GetChannel(m.ChannelID); err == nil {
		dir, derr := w.deps.Coord.EnsureRoomDir(c)
		if derr != nil {
			log.Printf("mentions: folder of %s: %v", m.ChannelID, derr)
			clear("room folder: " + derr.Error())
			return
		}
		sess.SetWorkspace(dir)
	}
	// What this turn is, for its trace. Without these the trace of a channel
	// reply had a session id and nothing tying it to the room — so from a line
	// in a channel there was no way to open the trace it produced, which is the
	// first thing anyone wants when a reply comes out wrong.
	sess.SetTraceTags("channel:"+m.ChannelID, "message:"+m.ID, "thread:"+thread)
	// Resuming is what makes turn 2 remember turn 1. A ref from the other CLI
	// — after a provider switch — is simply not used; only the CLI that owns
	// a session can resume it.
	if mem.SessionID != "" && mem.Provider == w.deps.ProviderName {
		sess.SetSessionID(mem.SessionID)
		sess.SetProvider(mem.Provider)
	} else if ref := resumedSession(resumed, w.deps.ProviderName); ref != "" {
		sess.SetSessionID(ref) // written on the record before the thread's memory was
		sess.SetProvider(w.deps.ProviderName)
	}

	// A /goal is a job of many turns, not a reply: it goes to the CLI as
	// typed rather than wrapped in the room's context — the CLI only sees a
	// command at the start of a message.
	goalText, isGoal := goalLine(m.Body)
	turnCtx, cancel, endTurn := w.turnContext(ctx, isGoal)
	defer endTurn()

	// Build the prompt BEFORE announcing anything. The progress line is a
	// message from this agent, so posting it first would make the thread look
	// as though this agent had just spoken — and "what was said while you were
	// away" would come back empty every time. A test caught exactly that.
	// Which model, and whether the workspace can pay for it (billing). A
	// refusal is said in the thread; nothing runs.
	bt, berr := w.deps.Billing.Plan(ctx, billing.Input{
		Kind: router.KindRoom, ChannelID: m.ChannelID, Session: sess.ID, Text: m.Body,
		HasFiles: strings.Contains(m.Body, "/files/"), Goal: isGoal, Model: w.warmModel(sess.ID),
		Requester: requesterOf(m), TaskID: m.TaskID,
	})
	if berr != nil {
		if _, _, perr := w.deps.Coord.PostMessage(coord.NewChannelMessage{
			ChannelID: m.ChannelID, ThreadRoot: thread, AuthorKind: coord.MemberAgent, AuthorID: w.deps.AgentID,
			Body: "_⛔ " + berr.Error() + "_", Mirror: true,
		}); perr != nil {
			log.Printf("mentions: credit notice in %s: %v", thread, perr)
		}
		clear("credit: " + berr.Error())
		return
	}
	// The plan's concurrent turns: one more waits for the next sweep, unread.
	release, ok := w.deps.Billing.Slot(bt)
	if !ok {
		log.Printf("mentions: %s waits — workspace %s is at its %d concurrent turns", m.ID, bt.Workspace, bt.Plan.Concurrency)
		return false
	}
	defer release()
	bt.Apply(sess)

	// The standing sections this conversation already holds are left out; all
	// of them go in when it may not have read them (brief.go).
	var given map[string]string
	if resumed == nil {
		given = givenBrief(mem.Brief, sess.GetSessionID())
	}
	prompt, full, brief := w.compose(m, mem, thread, given)
	if isGoal {
		prompt, full = goalText, ""
	} else if bt.Decision.Keyword != router.KeyNone {
		// The keyword was for the router, not the model.
		prompt = strings.Replace(prompt, strings.TrimSpace(m.Body), bt.Text, 1)
		full = strings.Replace(full, strings.TrimSpace(m.Body), bt.Text, 1)
	}
	if resumed != nil && !isGoal {
		prompt = resumeNote + prompt
	}
	sess.SetFreshPrompt(full)
	defer sess.SetFreshPrompt("")
	compactions := sess.Compactions()

	// Everything the room sees — the progress line, the task a long turn
	// becomes, its session log, the answer — is the RoomTurn's (roomturn.go).
	w.takeQueued(m)
	rt := OpenRoomTurn(w.deps, m, thread, sess.CurrentTrace)
	rt.WatchInterrupts(cancel)
	rt.WatchStall(sess.PID, w.deps.StallNotice)
	rt.TrackSession(sessionRefOf(w.deps, sess))
	if resumed != nil {
		rt.Resume()
	}
	// The thread's session is written down the moment the CLI names it, not
	// only when the turn ends: a restart then resumes even a first turn.
	sess.OnSessionID(func(id string) {
		if err := w.deps.Coord.NoteThreadSession(thread, w.deps.AgentID, w.deps.ProviderName, id); err != nil {
			log.Printf("mentions: note thread session %s: %v", thread, err)
		}
		rt.NoteSession()
	})
	defer sess.OnSessionID(nil)
	bt.Arm(sess, cancel)
	rt.Bill(bt, sess)
	// `bomclaw artifact put` with no --task files under this mention's task.
	sess.SetEnv("BOMCLAW_MENTION_ID", m.ID)

	sess.MarkRunning("channel: " + truncateLine(m.Body, 40))
	w.live.Store(m.ID, sess)
	w.running.Store(key, &runningTurn{messageID: m.ID, thread: thread, channelID: m.ChannelID, sess: sess, turn: rt})
	res, err := w.deps.Turn.RunTurn(turnCtx, sess, sess.ChatID, bt.Model, prompt, rt.Sink())
	w.running.Delete(key)
	advanced = true
	sess.MarkIdle()
	if sess.Compactions() != compactions {
		// The CLI compacted the conversation: the summary does not keep the
		// standing sections, whatever becomes of this turn.
		w.saveBrief(thread, "")
	}
	w.live.Delete(m.ID)
	// A turn killed by shutdown is not an answered question: leave the
	// mention unread so the next gateway picks it up (resume.go).
	if cutByShutdown(ctx, res, err) {
		log.Printf("mentions: %s interrupted by shutdown — leaving it unread for the next run", m.ID)
		rt.Abandon()
		return false
	}
	if err != nil {
		if cause := context.Cause(turnCtx); errors.Is(cause, ErrRoomSteered) || errors.Is(cause, ErrRoomStopped) || errors.Is(cause, billing.ErrCreditCap) {
			err = cause
		}
		log.Printf("mentions: turn for %s: %v", m.ID, err)
		w.dropCIWaits(m, err)
		rt.Finish(rt.Sink().Text(), err)
		w.saveThread(thread, sess)
		w.saveBrief(thread, "") // it may not have been read
		clear("")
		return
	}
	if rt.Finish(rt.Sink().Text(), nil) == "" {
		clear("turn produced nothing to say")
		return
	}

	w.saveThread(thread, sess)
	if sess.Compactions() == compactions && !isGoal {
		held := "" // a turn cut short may not have read its prompt
		if res != nil && res.Status == execution.RunSuccess {
			held = briefRecord{Session: sess.GetSessionID(), Sections: brief}.String()
		}
		w.saveBrief(thread, held)
	}
	clear("")
	return
}

// takeQueued drops the "queued" mark of a line a turn is taking up now: it is
// being answered, so it is no longer waiting for anything (and the room stops
// showing it as queued). Only here, when the turn really starts — a line that
// goes back to waiting (no slot yet) must stay unsteerable.
func (w *MentionWatcher) takeQueued(m coord.ChannelMessage) {
	if m.Deliver == "" {
		return
	}
	if err := w.deps.Coord.ClearDeliver(m.ID); err != nil {
		log.Printf("mentions: %v", err)
	}
}

// sessionRefOf names the CLI session sess runs in, read when called — after
// the turn, when the CLI has assigned one.
func sessionRefOf(deps Deps, sess *session.Session) func() coord.SessionRef {
	return func() coord.SessionRef {
		return coord.SessionRef{Provider: deps.ProviderName, SessionID: sess.GetSessionID(), Account: sess.GetAccount()}
	}
}

func (w *MentionWatcher) saveThread(key string, sess *session.Session) {
	if err := w.deps.Coord.SaveThreadSession(key, w.deps.AgentID, w.deps.ProviderName, sess.GetSessionID()); err != nil {
		log.Printf("mentions: save thread session %s: %v", key, err)
	}
}

func (w *MentionWatcher) saveBrief(key, brief string) {
	if err := w.deps.Coord.SaveThreadBrief(key, w.deps.AgentID, brief); err != nil {
		log.Printf("mentions: %v", err)
	}
}

// warmModel is the model for the next turn of a conversation: the default,
// unless the conversation's cache is still warm on the default before it.
func (w *MentionWatcher) warmModel(sessionID string) string {
	want := w.model()
	if w.hosted.Load() != nil || w.deps.Resolver == nil {
		return want // a workspace's agent runs on the model its admins chose
	}
	return w.deps.Coord.WarmModel(w.deps.AgentID, sessionID, want, func(m string) bool { return w.deps.Resolver.Lookup(m) != nil })
}

func (w *MentionWatcher) model() string {
	if h := w.hosted.Load(); h != nil && h.model != "" {
		return h.model
	}
	if w.deps.Resolver == nil {
		return ""
	}
	return w.deps.Resolver.Default()
}

// speaker names who wrote a line: an agent by its id, a person by username —
// with several people in a room, "the owner" is no longer everyone.
func (w *MentionWatcher) speaker(m coord.ChannelMessage) string {
	if m.AuthorKind != coord.MemberUser {
		return m.AuthorID
	}
	return w.deps.Coord.PersonLabel(m.AuthorID)
}

// alsoNamed tells the agent who else that line woke.
//
// Each named agent answers in its own turn and sees none of the others'
// replies until they land, so without this every one of them answers the
// whole question as though it had been asked alone: three answers to one ask,
// or two agents each announcing they will open the same task. Nothing here
// forces a division of labour — a claim would, and may yet be needed — but an
// agent that knows it is one of three has what it needs to take a part, or to
// step back in a line.
func (w *MentionWatcher) alsoNamed(m coord.ChannelMessage) string {
	named, err := w.deps.Coord.MentionedAgents(m.ID)
	if err != nil {
		return ""
	}
	var others []string
	for _, id := range named {
		if id != w.deps.AgentID && id != m.AuthorID {
			others = append(others, "@"+id)
		}
	}
	if len(others) == 0 {
		return ""
	}
	return fmt.Sprintf("## Also named in that line: %s\n\n"+
		"Each of you answers separately and cannot see the others' replies until they are posted. "+
		"So do not answer as if you were asked alone: say which part you are taking, and keep to it. "+
		"If another of them is plainly the better fit for all of it, say so in one line and leave it "+
		"to them — two answers to one question cost the reader twice. Do not open a task for work "+
		"another of them may be opening too; if a task is needed, the first one named opens it.\n\n",
		coord.Quiet(strings.Join(others, ", ")))
}

// capNotice is the one line a thread gets when this agent stops answering in
// it. The cap exists so agents cannot answer each other forever, and it used
// to take effect in silence: a person who named the agent a seventh time got
// nothing, and nothing saying why.
const capNoticePrefix = "⏸ "

func (w *MentionWatcher) sayCapReached(m coord.ChannelMessage, key string) {
	thread, err := w.deps.Coord.ThreadMessages(key)
	if err != nil {
		return
	}
	for _, t := range thread {
		if t.AuthorID == w.deps.AgentID && strings.HasPrefix(t.Body, capNoticePrefix) {
			return // said once already
		}
	}
	body := fmt.Sprintf("%s_%s đã trả lời %d lượt trong thread này và dừng ở đây — mức trần để các agent không "+
		"trả lời nhau mãi. Muốn tiếp tục: mở một thread mới, hoặc giao thành task._",
		capNoticePrefix, w.deps.AgentID, MaxThreadTurns)
	if _, _, err := w.deps.Coord.PostMessage(coord.NewChannelMessage{
		ChannelID: m.ChannelID, ThreadRoot: key, AuthorKind: coord.MemberAgent, AuthorID: w.deps.AgentID,
		Body: body, Mirror: true,
	}); err != nil {
		log.Printf("mentions: cap notice in %s: %v", key, err)
	}
}

// prompt carries the three things the agent cannot look up: what was said and
// by whom, that its reply is posted into this thread rather than spoken to a
// user, and what to do when the ask turns out to be bigger than a reply.
//
// given is the standing sections the conversation already holds: they are left
// out of prompt. full has them all, for a conversation that turns out to be
// gone, and is "" when prompt already does. sums is what the conversation holds
// once it has read prompt.
func (w *MentionWatcher) compose(m coord.ChannelMessage, mem *coord.ThreadSession, key string, given map[string]string) (prompt, full string, sums map[string]string) {
	head := w.promptHead(m, mem, key)
	sections := w.standing(m, key)
	prompt = head + renderBrief(sections, given)
	if len(given) > 0 {
		full = head + renderBrief(sections, nil)
	}
	return prompt, full, briefSums(sections)
}

// promptHead is the part of the prompt that is about this turn.
func (w *MentionWatcher) promptHead(m coord.ChannelMessage, mem *coord.ThreadSession, key string) string {
	var b strings.Builder
	channel := m.ChannelID
	if c, err := w.deps.Coord.GetChannel(m.ChannelID); err == nil {
		channel = "#" + c.Name
	}

	if mem.Turns > 0 {
		fmt.Fprintf(&b, "You were named again in %s (your turn %d of %d in this thread).\n\n",
			channel, mem.Turns+1, MaxThreadTurns)
	} else {
		fmt.Fprintf(&b, "You were named in %s, a room you share with the other agents and the people of this workspace.\n\n", channel)
	}

	b.WriteString(w.threadContext(m, mem))

	fmt.Fprintf(&b, "## %s said\n\n%s\n\n", w.speaker(m), strings.TrimSpace(m.Body))
	b.WriteString(w.alsoNamed(m))
	b.WriteString(w.alsoWorkingHere(m))
	b.WriteString(BOPBrief(w.deps, m))
	b.WriteString(w.threadArtifacts(m))
	b.WriteString(w.blockedTask(m))
	b.WriteString(w.ciWaits(key))
	if w.trustedRoom(m.ChannelID) {
		// On every turn, not with the standing sections: a turn that forgets it
		// holds a room for as long as CI takes.
		b.WriteString(coord.CIWaitRule + "\n\n")
	}
	return b.String()
}

// standing is the part that is the same on every turn of a thread until
// somebody changes it.
func (w *MentionWatcher) standing(m coord.ChannelMessage, key string) []briefSection {
	return []briefSection{
		{name: "project", title: "the project's brief", text: w.project(m.ChannelID)},
		{name: "clock", title: "work on a clock", text: w.schedulesFor(m.ChannelID)},
		// Who is online changes by the minute and is not worth the list again.
		{name: "roster", title: "the other agents", text: w.roster(m.ChannelID, true), stamp: w.roster(m.ChannelID, false)},
		{name: "answer", title: "how to answer", text: w.howToAnswer(m, key)},
	}
}

func (w *MentionWatcher) howToAnswer(m coord.ChannelMessage, key string) string {
	var b strings.Builder
	b.WriteString("## How to answer\n\n")
	b.WriteString("Reply in plain prose. What you write is posted into that thread as your " +
		"message — it is not spoken to a user in a chat window, and nobody sees a preamble " +
		"about what you are about to do.\n")
	b.WriteString("Each line in this room costs whoever reads it. Lead with the answer or the result; " +
		"skip restating the question, progress narration and offers of further help. Ask a person " +
		"something only when you cannot reasonably choose yourself, and then ask one concrete question.\n")
	b.WriteString("Name an agent with @ only when you actually need it to act: @ is a doorbell " +
		"and wakes that agent.\n")
	fmt.Fprintf(&b, "Anything you produce that outlives this message — a report, a patch, a "+
		"page — attach it with `bomclaw artifact put --task <task> --file <path> --title <what it is>`. "+
		"A path in prose is findable for about a day; an artifact is findable by id, survives the file "+
		"moving, and is what the next agent asked to review it will open.\n")
	b.WriteString("This turn has no time limit: do the whole request here, in this turn — the change, " +
		"the tests, the PR, the merge, the deploy, and the report back in this thread. A long job does not " +
		"need a task to be allowed to finish.\n")
	fmt.Fprintf(&b, "Open a task only when you are asked for one, or to hand a part to a peer: ONE task for "+
		"the whole request — not one per step, and none for its review or its deploy; "+
		"whoever takes it does those too. Work nobody asked for is a line in your reply, not a task. Open it with "+
		"`bomclaw task new --thread %s --acceptance \"<what makes this done>\"`. "+
		"The --thread is what keeps the work attached to this conversation: the thread shows "+
		"the task it produced, and the result is posted back here when it finishes, so nobody "+
		"has to watch the board for an answer they asked for in a room. The board is for work; "+
		"this room is for talking about it. If YOU need that result to carry on here — you are "+
		"handing a part to a peer with `--to` and will put the pieces together — add `--wake-me`: "+
		"you are named in this thread when it finishes. Without it the result is posted and nobody "+
		"is woken, which is right whenever the person can take it from there.\n\n", key)
	b.WriteString("The --acceptance is what turns a task into a goal, and it is worth the thirty " +
		"seconds. Write the criteria as the person would judge them — numbered, checkable, in " +
		"their words rather than yours. They are what the agent doing the work is measured " +
		"against and what it is read against at the end. A task " +
		"without them finishes when somebody says it is finished. Where a command can settle a " +
		"criterion, put it on a line of its own as `check: <command>` — it is run in the project " +
		"folder when the work is declared done, and a failing one sends the work back by itself.\n\n" +
		"You are not agreeing to do it yourself by opening it: any agent may claim it, and the " +
		"one that does carries it to the end.\n")
	return b.String()
}

// project describes the room as what it is: a piece of work with a folder, a
// goal, and people who have decided who does what.
//
// The brief comes from AGENTS.md in the project folder rather than from a
// column, because the agents edit it the way they edit anything else and it
// belongs in the thing it describes. An agent that reads it before working is
// an agent that does not have to ask what the project is for.
func (w *MentionWatcher) project(channelID string) string {
	c, err := w.deps.Coord.GetChannel(channelID)
	if err != nil || c.Workspace == "" {
		return "" // a room that is only a room
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## Dự án: %s\n\n", c.Name)
	if c.Purpose != "" {
		fmt.Fprintf(&b, "%s\n\n", c.Purpose)
	}
	fmt.Fprintf(&b, "Thư mục của dự án là `%s` — source, artifact, mọi thứ các agent làm ra đều ở đó. "+
		"Làm việc bên trong nó, đừng rải ra workspace riêng của bạn: người khác và agent khác sẽ đi tìm ở đây.\n\n",
		c.Workspace)

	// Where the code is: the repos linked to the room, primary first.
	b.WriteString(w.deps.Coord.RepoBrief(channelID))

	if brief := strings.TrimSpace(w.deps.Coord.ProjectBrief(channelID)); brief != "" {
		b.WriteString("### " + coord.AgentsFile + " của dự án\n\n")
		b.WriteString(truncateRunes(brief, MaxProjectBriefRunes))
		b.WriteString("\n\n")
	} else {
		fmt.Fprintf(&b, "Dự án chưa có `%s`. Nếu bạn hiểu đủ để viết, viết giúp — "+
			"mục tiêu, thành phần, ai lo mảng nào.\n\n", coord.AgentsFile)
	}
	return b.String()
}

// alsoWorkingHere tells a turn that another turn of this agent is working in
// the same project right now. Threads run side by side (dispatch.go), and two
// turns of one agent in one project folder share its checkout: one switching
// the branch under the other is the way that goes wrong.
func (w *MentionWatcher) alsoWorkingHere(m coord.ChannelMessage) string {
	c, err := w.deps.Coord.GetChannel(m.ChannelID)
	if err != nil || c.Workspace == "" {
		return "" // not a project: no shared folder to step on
	}
	var others []string
	w.running.Range(func(_, v any) bool {
		if rt := v.(*runningTurn); !rt.direct && rt.channelID == m.ChannelID && rt.thread != coord.ThreadKey(m) {
			others = append(others, "`"+rt.thread+"`")
		}
		return true
	})
	if len(others) == 0 {
		return ""
	}
	return fmt.Sprintf("## Another turn of yours is working in this project\n\n"+
		"You are answering %d other thread(s) of this room at the same time (%s), in the same project folder. "+
		"Do not switch the branch of a shared checkout, reset it or stash in it under that work: make your "+
		"changes in a worktree of your own (`git worktree add ../wt-<name> -b <branch> origin/main`).\n\n",
		len(others), strings.Join(others, ", "))
}

// threadArtifacts lists what this conversation has already produced.
//
// Without it an agent asked to "review the report" has a filename at best and
// a guess at worst, and a second agent brought in later has neither. With it,
// the work product of the thread is addressable by id: the same id the
// producer wrote it under, readable with one command, and stable even after
// somebody moves the file.
// blockedTask is the line that lets a person answer from a phone.
//
// A goal that stops waits for `bomclaw task unblock`, which is a terminal
// command. The notification reaches the owner wherever they are; the answer
// could only be given at a keyboard. But the owner's natural move is to reply
// in the thread — the round trip through Telegram already carries that back —
// and the agent woken by that reply had no idea a task was sitting there
// waiting for exactly those words.
//
// So when the thread has a blocked task behind it, the prompt says so, and
// says what to do with the answer it just received.
func (w *MentionWatcher) blockedTask(m coord.ChannelMessage) string {
	root := m.ThreadRoot
	if root == "" {
		root = m.ID
	}
	rootMsg, err := w.deps.Coord.GetMessage(root)
	if err != nil || rootMsg.TaskID == "" {
		return ""
	}
	task, err := w.deps.Coord.GetTask(rootMsg.TaskID)
	if err != nil || task.State != coord.TaskBlocked || task.BlockedOn != coord.BlockedOnHuman {
		return ""
	}
	return fmt.Sprintf("\n## The task behind this thread is waiting on a person\n\n"+
		"`%s` (%s) stopped and is waiting for a decision. What it said it needed:\n\n%s\n\n"+
		"If the message you are answering gives that decision — even loosely — pass it on and "+
		"let the work continue:\n\n"+
		"    bomclaw task unblock --id %s --note \"<their answer, in their words>\"\n\n"+
		"The note becomes the next run's starting point, so carry what they actually said rather "+
		"than your reading of it. If it does not answer the question, say what is still needed "+
		"and leave the task alone.\n",
		task.Title, task.ID, coord.AttentionQuestion(task), task.ID)
}

func (w *MentionWatcher) threadArtifacts(m coord.ChannelMessage) string {
	root := m.ThreadRoot
	if root == "" {
		root = m.ID
	}
	rootMsg, err := w.deps.Coord.GetMessage(root)
	if err != nil || rootMsg.TaskID == "" {
		return "" // a thread with no task behind it has produced nothing yet
	}
	task, err := w.deps.Coord.GetTask(rootMsg.TaskID)
	if err != nil {
		return ""
	}
	arts, err := w.deps.Coord.ContextArtifacts(task.ContextID)
	if err != nil || len(arts) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## What this conversation has produced\n\n")
	for _, a := range arts {
		fmt.Fprintf(&b, "- `%s` — %s, %s", a.ID, a.Kind, a.Title)
		if a.Bytes > 0 {
			fmt.Fprintf(&b, " (%d bytes)", a.Bytes)
		}
		b.WriteString("\n")
	}
	b.WriteString("\nRead one with `bomclaw artifact get <id>` — by id, not by path, so it still " +
		"resolves after the file moves. If you are asked to review one, read it first and say what " +
		"is wrong with it; agreeing with a file you have not opened is worse than not answering.\n\n")
	return b.String()
}

// schedules tells the agent it can put work on a clock, and whether anything
// on this machine would actually run it.
//
// Asked to "check the price every five minutes", an agent that has not been
// told about schedules will either refuse or promise to remember — and then
// not, because it does not run between turns. The command has existed since
// P1a; nothing ever said so in a prompt.
//
// The second half matters as much: a schedule row is inert unless some gateway
// has schedules.enabled. Letting an agent create one into a machine where
// nothing fires it is worse than refusing, because it looks like it worked.
func (w *MentionWatcher) schedulesFor(channelID string) string {
	// The project the clock should belong to. A local: several turns build
	// their prompts at once now, and a field shared between them was one
	// room's id in another room's prompt.
	channelOf := ""
	if c, err := w.deps.Coord.GetChannel(channelID); err == nil && c.Workspace != "" {
		channelOf = c.ID
	}
	var b strings.Builder
	b.WriteString("## Work on a clock\n\n")
	if !w.deps.SchedulesRun {
		// Accurate rather than sweeping: this gateway knows its own config and
		// not its peers'. A row created here is not wrong, it is waiting — and
		// saying which of those it is beats guessing for the whole machine.
		b.WriteString("This gateway does not fire schedules (`schedules.enabled` is off here). " +
			"You can still create one — `bomclaw schedule add` writes to the shared database — but it " +
			"waits for a gateway that does run them. Say that when you create one, so nobody is left " +
			"expecting it to go off.\n\n")
		return b.String()
	}
	b.WriteString("`bomclaw schedule add --name <short-name> --every 5m --agent-task \"<what to do>\" " +
		"[--body \"<detail>\"] [--to <agent>]` puts work on a clock. `--cron \"0 8 * * 1-5\"` for a " +
		"time of day, `--at <RFC3339>` for once.\n")
	if channelOf != "" {
		fmt.Fprintf(&b, "Add `--channel %s` so the clock belongs to this project — otherwise it "+
			"lands on the machine-wide list and nobody looking at the project will find it.\n", channelOf)
	}
	b.WriteString("A schedule does not run a model by itself: at each tick it creates an ordinary " +
		"task, and whichever agent claims it does the work. So write the task title as an " +
		"instruction someone else could follow — the agent that claims it will not have this " +
		"conversation.\n")
	b.WriteString("`bomclaw schedule list|show|disable|remove` for the rest. Tell the person the " +
		"name you gave it, so they can turn it off without asking you.\n\n")
	return b.String()
}

// roster is who else is here, generated from the agents table.
//
// It used to be a paragraph in each agent's config, hand-written and copied.
// That shape guarantees drift and duly delivered it: agent 1 and agent 2 were
// still describing a two-agent machine months after the third arrived, and
// agent 1 said so out loud in a thread — "bomclaw3 là agent nào thì em vẫn
// chưa biết". A roster that has to be edited in three files when a fourth
// agent appears is a roster that will be wrong.
//
// Generated, it cannot drift: the same table `bomclaw agents` reads, which
// every gateway writes to at startup with its own provider and model.
//
// live includes who is online and what they are busy with.
func (w *MentionWatcher) roster(channelID string, live bool) string {
	agents, err := w.deps.Coord.ListAgents()
	if err != nil {
		return ""
	}
	// A customer workspace's room knows its own agents and no others: the
	// machine's gateways and other workspaces' agents are not its business.
	ws, _ := w.deps.Coord.ChannelWorkspace(channelID)
	customer := ws != "" && ws != coord.DefaultWorkspaceID
	var peers []skills.Peer
	for _, a := range agents {
		if a.ID == w.deps.AgentID {
			continue
		}
		if customer {
			if role, err := w.deps.Coord.WorkspaceRole(ws, coord.MemberAgent, a.ID); err != nil || role == "" {
				continue
			}
		}
		peers = append(peers, skills.Peer{
			ID: a.ID, Provider: a.Provider, Model: a.Model,
			Workspace: a.Workspace, Online: a.Online,
			Busy: truncateLine(w.deps.Coord.WorkingOn(a.ID), 60),
		})
	}
	if customer {
		hosted, _ := w.deps.Coord.HostedAgents(ws, false)
		for _, a := range hosted {
			if a.ID == w.deps.AgentID || a.Paused != "" {
				continue
			}
			peers = append(peers, skills.Peer{
				ID: a.ID, Provider: a.Core, Model: a.Model,
				Online: time.Since(a.LastSeen) < coord.StaleAfter,
				Busy:   truncateLine(w.deps.Coord.WorkingOn(a.ID), 60),
			})
		}
	}
	if len(peers) == 0 {
		return ""
	}
	if !live {
		for i := range peers {
			peers[i].Online, peers[i].Busy = true, ""
		}
	}
	list := skills.Roster(peers)
	if list == "" {
		return ""
	}
	return list + "\nThe lines under each name are its skills — that is what it is actually set up " +
		"to do, read from its own toolkit rather than described here, so it cannot go stale. " +
		"Name one with @ to bring it into this thread; it arrives having read the conversation. " +
		"Hand work over with `bomclaw task new --to <agent>`; `bomclaw agents` is the same list, live.\n\n"
}

// threadContext is what the agent needs to read before answering, and it is a
// different thing depending on whether it has been here before.
//
// An agent named into a thread for the first time has no CLI session for it, so
// this prompt is the ONLY thing it will ever know about the conversation. It
// gets the whole thread, generously: being handed "@you what do you think" with
// four hundred characters of somebody else's analysis is how you get an agent
// confidently answering a question nobody asked.
//
// An agent that has spoken here resumes its own session and remembers its own
// turns. Re-pasting the whole thread at it every time is not free and not
// clarifying — it needs what happened WHILE IT WAS AWAY, which is everything
// after its own last message.
func (w *MentionWatcher) threadContext(m coord.ChannelMessage, mem *coord.ThreadSession) string {
	if m.ThreadRoot == "" {
		return "" // a line that starts a thread has nothing behind it
	}
	thread, err := w.deps.Coord.ThreadMessages(m.ThreadRoot)
	if err != nil || len(thread) <= 1 {
		return ""
	}

	newHere := mem.Turns == 0
	from := 0
	if !newHere {
		for i := len(thread) - 1; i >= 0; i-- {
			if thread[i].AuthorKind == coord.MemberAgent && thread[i].AuthorID == w.deps.AgentID {
				from = i + 1
				break
			}
		}
	}

	var lines []string
	for _, t := range thread[from:] {
		if t.ID == m.ID {
			continue // it is quoted on its own below
		}
		who := w.speaker(t)
		// A progress line's data is for the dashboard; the agent reads its text.
		lines = append(lines, fmt.Sprintf("**%s:** %s", who, truncateRunes(strings.TrimSpace(coord.ProgressText(t.Body)), MaxThreadMessageRunes)))
	}
	if len(lines) == 0 {
		return ""
	}

	// A long thread is trimmed from the FRONT: the oldest messages are the
	// ones a reader can most afford to lose, and dropping the newest would
	// hide the turn this one is answering.
	dropped := 0
	for total(lines) > MaxThreadContextRunes && len(lines) > 1 {
		lines = lines[1:]
		dropped++
	}

	var b strings.Builder
	if newHere {
		b.WriteString("## The conversation you have just been brought into\n\n" +
			"You have not spoken here before, so this is all of it. Read it before answering: " +
			"the question below assumes it.\n\n")
	} else {
		b.WriteString("## What was said while you were away\n\n" +
			"You remember your own side of this thread. These are the messages since your last one.\n\n")
	}
	if dropped > 0 {
		fmt.Fprintf(&b, "_(%d earlier message(s) omitted for length)_\n\n", dropped)
	}
	for _, l := range lines {
		b.WriteString(l)
		b.WriteString("\n\n")
	}
	return b.String()
}

func total(lines []string) int {
	n := 0
	for _, l := range lines {
		n += len([]rune(l))
	}
	return n
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// replySink collects a turn's text and, if the caller asked for one, reports
// progress as it goes.
//
// Throttled on purpose. The interesting thing about a long turn is WHICH tools
// it is reaching for, and that changes on the order of seconds; writing the
// room a new line per token would cost a database write per token to tell the
// reader something they cannot read that fast anyway.
type replySink struct {
	mu       sync.Mutex
	b        strings.Builder
	tools    []string
	thinking strings.Builder
	todos    []chat.Todo
	started  time.Time
	last     time.Time
	lastSeen int // len(thinking) at the last report

	// onProgress is called with the turn as it stands. Nil when nobody is
	// watching.
	onProgress func(progressView)

	preview *chat.StreamPreview
	done    bool

	// onWork is called on the first tool call: the turn is doing work, not
	// just answering. Nil to ignore.
	onWork   func()
	workSeen bool

	// tap, when set, gets the turn as it streams, for the task's session
	// log. Nil to ignore.
	tap *coord.TaskLogWriter

	// onToolInput gets each tool call in full (chat.ToolInputSink). Nil to
	// ignore.
	onToolInput func(name, input string)

	// toolPending is a label NoteTool has shown but not yet logged: the
	// input that follows it (NoteToolInput) goes into the log with it, so
	// the session shows the whole command rather than the status line's
	// 25-character label. A label no input follows — the queue notice — is
	// logged bare when the next thing streams.
	toolPending string

	// lastEvent is when the turn last streamed anything; stalled is the last
	// sign of progress of a turn the stall watch found quiet (stall.go),
	// zero while it moves.
	lastEvent time.Time
	stalled   time.Time
	notice    string
}

// touch notes that the turn streamed something. Under r.mu.
func (r *replySink) touch() { r.lastEvent = time.Now() }

// quietSince is when the turn last streamed anything, or since when it has
// existed if it never has.
func (r *replySink) quietSince(opened time.Time) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastEvent.After(opened) {
		return r.lastEvent
	}
	return opened
}

// setStalled shows (since non-zero) or clears the stall notice on the card,
// and reports whether the turn went from moving to stalled or back.
func (r *replySink) setStalled(since time.Time, notice string) bool {
	r.mu.Lock()
	changed := r.stalled.IsZero() != since.IsZero()
	redraw := changed || r.notice != notice
	r.stalled, r.notice = since, notice
	r.mu.Unlock()
	if redraw {
		r.report(true)
	}
	return changed
}

// NoteToolInput logs a tool call in full — the label NoteTool showed and the
// input behind it — and passes it to whoever asked for it. A plan edit comes
// here without a NoteTool before it (the handler keeps it off the status
// line), and is logged under its own label.
func (r *replySink) NoteToolInput(name, input string) {
	label := chat.ToolLabel(name, input)
	r.mu.Lock()
	r.touch()
	pending := r.toolPending
	r.toolPending = ""
	fn, done := r.onToolInput, r.done
	r.mu.Unlock()
	if pending != "" && pending != label {
		r.tap.Tool(pending, "")
	}
	r.tap.Tool(label, input)
	if fn != nil && !done {
		fn(name, input)
	}
}

// NoteToolResult logs what a tool call returned, under the call.
func (r *replySink) NoteToolResult(name, output string, isErr bool) {
	r.flushTool()
	r.tap.ToolResult(name, output, isErr)
	r.mu.Lock()
	r.touch()
	r.mu.Unlock()
}

// flushTool logs a label NoteTool showed that no input followed.
func (r *replySink) flushTool() {
	r.mu.Lock()
	pending := r.toolPending
	r.toolPending = ""
	r.mu.Unlock()
	if pending != "" {
		r.tap.Tool(pending, "")
	}
}

// progressView is one redraw of the progress line: what the turn has done,
// what it is thinking, what its plan says is left, and the answer so far.
type progressView struct {
	tools    []string
	thinking string
	todos    []chat.Todo
	partial  string
	since    time.Time
	label    string    // "" = "đang làm"
	notice   string    // a line apart from the work (stall.go, dispatch.go)
	stalled  time.Time // the last sign of progress of a quiet turn
	waiting  bool      // a line waiting for a slot, not a turn (dispatch.go)
}

// stop ends progress reporting. A turn whose caller has given up keeps running
// in its lane, and anything it writes after that belongs to nobody.
func (r *replySink) stop() {
	r.mu.Lock()
	r.done = true
	r.mu.Unlock()
}

const progressEvery = 2 * time.Second

// mentionTaskAfter is how long a mention turn runs before it counts as work
// even without a tool call: long enough that a plain answer never crosses it.
const mentionTaskAfter = 45 * time.Second

// thinkingRedraw is how much new thinking justifies a redraw before the
// interval is up: about a sentence. Thinking arrives as a stream of small
// deltas, and a database write per delta tells nobody anything faster.
const thinkingRedraw = 160

// Write redraws when the answer has grown by enough to be worth reading again
// — a character threshold rather than a timer, because a timer fires mid-word
// as often as not and a reader learns more from a paragraph landing whole.
func (r *replySink) Write(chunk string) {
	r.flushTool()
	r.tap.Text(chunk)
	r.mu.Lock()
	r.touch()
	r.b.WriteString(chunk)
	grown := r.preview.Ready(r.b.String())
	r.mu.Unlock()
	r.report(grown)
}

// NoteSteer records, in the turn's session log, a line handed to the turn
// while it ran (chat.SteerSink). The room itself already has the line, or is
// given it by whoever steered.
func (r *replySink) NoteSteer(text string) {
	r.flushTool()
	r.tap.User(coord.OwnerUserID, text)
	r.mu.Lock()
	r.touch()
	r.mu.Unlock()
}

// NoteTool is the part worth watching: "reading the log" says more about what
// a turn is doing than the half-sentence it has written so far, so a new tool
// always reports immediately rather than waiting out the interval.
func (r *replySink) NoteTool(label string) {
	if label == "" {
		return
	}
	// Logged by NoteToolInput, with the input, when it follows.
	r.flushTool()
	r.mu.Lock()
	r.toolPending = label
	r.touch()
	if len(r.tools) == 0 || r.tools[len(r.tools)-1] != label {
		r.tools = append(r.tools, label)
	}
	work := r.onWork
	first := !r.workSeen
	r.workSeen = true
	r.mu.Unlock()
	if first && work != nil {
		work()
	}
	r.report(true)
}

// NoteThinking keeps the thinking as it streams. An empty chunk ends a block.
func (r *replySink) NoteThinking(chunk string) {
	r.flushTool()
	r.tap.Thinking(chunk)
	r.mu.Lock()
	r.touch()
	if chunk == "" {
		if r.thinking.Len() > 0 && !strings.HasSuffix(r.thinking.String(), "\n\n") {
			r.thinking.WriteString("\n\n")
		}
		r.mu.Unlock()
		return
	}
	r.thinking.WriteString(chunk)
	grown := r.thinking.Len()-r.lastSeen >= thinkingRedraw
	r.mu.Unlock()
	r.report(grown)
}

// NoteTodos takes the model's plan. A new plan is news: report at once.
func (r *replySink) NoteTodos(todos []chat.Todo) {
	r.mu.Lock()
	r.touch()
	r.todos = append([]chat.Todo(nil), todos...)
	r.mu.Unlock()
	r.report(true)
}

func (r *replySink) report(now bool) {
	r.mu.Lock()
	if r.onProgress == nil || r.done {
		r.mu.Unlock()
		return
	}
	if r.started.IsZero() {
		r.started = time.Now()
	}
	if !now && time.Since(r.last) < progressEvery {
		r.mu.Unlock()
		return
	}
	r.last = time.Now()
	r.lastSeen = r.thinking.Len()
	v := progressView{
		tools:    append([]string(nil), r.tools...),
		thinking: r.thinking.String(),
		todos:    append([]chat.Todo(nil), r.todos...),
		partial:  r.b.String(),
		since:    r.started,
		notice:   r.notice,
		stalled:  r.stalled,
	}
	fn := r.onProgress
	r.mu.Unlock()

	fn(v)
}

func (r *replySink) Text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.b.String()
}

func (r *replySink) Flush()                   {}
func (r *replySink) SendPhoto(string, string) {}
func (r *replySink) Finalize()                {}

// workingLine is what the room sees while the agent is still working, laid out
// the way Claude Code shows a turn: what it is thinking, the steps it took with
// the current one last, its plan with what is done and what is left, then the
// answer as it is being written. Markdown, rendered by the dashboard.
//
// The same state rides along as data (coord.WithProgress), which is what the
// dashboard draws: a live card with its own ticking clock.
func workingLine(p progressView) string {
	return coord.WithProgress(workingMarkdown(p), progressData(p))
}

func (p progressView) labelOr() string {
	if p.label != "" {
		return p.label
	}
	return "đang làm"
}

// progressData is p as the dashboard reads it.
func progressData(p progressView) coord.Progress {
	out := coord.Progress{
		Waiting:   p.waiting,
		Label:     p.labelOr(),
		Since:     p.since,
		Steps:     p.tools,
		StepCount: len(p.tools),
		Thinking:  latestThought(p.thinking),
		Notice:    p.notice,
		Stalled:   p.stalled,
	}
	for _, t := range p.todos {
		out.Todos = append(out.Todos, coord.ProgressTodo{Content: t.Content, Status: t.Status, Active: t.ActiveForm})
	}
	if s := strings.TrimSpace(p.partial); s != "" {
		out.Partial = chat.DefaultPreview().Cut(s)
	}
	return out
}

func workingMarkdown(p progressView) string {
	var b strings.Builder
	b.WriteString(coord.ProgressPrefix + "_" + p.labelOr() + "_")
	if !p.since.IsZero() {
		fmt.Fprintf(&b, " · %s", time.Since(p.since).Round(time.Second))
	}
	if n := len(p.tools); n > 0 {
		fmt.Fprintf(&b, " · %d bước", n)
	}
	if p.notice != "" {
		b.WriteString("\n\n" + p.notice)
	}
	if t := latestThought(p.thinking); t != "" {
		// A quote block, italic: it reads as the agent's aside, apart from
		// the steps and the answer, the way Claude Code dims its thinking.
		b.WriteString("\n\n")
		for i, line := range strings.Split(t, "\n") {
			line = strings.TrimSpace(line)
			if i == 0 {
				line = "💭 " + line
			}
			if line != "" {
				line = "_" + line + "_"
			}
			b.WriteString("> " + line + "\n")
		}
	}
	if n := len(p.tools); n > 0 {
		b.WriteString("\n")
		// The last few, newest last: what it is doing now matters more than
		// what it did first, and the whole list gets long on a real task.
		from := 0
		if n > 6 {
			from = n - 6
			fmt.Fprintf(&b, "- _… %d bước trước_\n", from)
		}
		for i, t := range p.tools[from:] {
			mark := "✓"
			if from+i == n-1 {
				mark = "▸" // the newest call is the one still running
			}
			fmt.Fprintf(&b, "- %s `%s`\n", mark, oneLine(t, 90))
		}
	}
	if len(p.todos) > 0 {
		done := 0
		for _, t := range p.todos {
			if t.Status == "completed" {
				done++
			}
		}
		fmt.Fprintf(&b, "\n**Kế hoạch** · %d/%d xong\n", done, len(p.todos))
		for _, t := range p.todos {
			switch t.Status {
			case "completed":
				fmt.Fprintf(&b, "- ☑ ~~%s~~\n", oneLine(t.Content, 100))
			case "in_progress":
				label := t.ActiveForm
				if label == "" {
					label = t.Content
				}
				fmt.Fprintf(&b, "- ◐ **%s**\n", oneLine(label, 100))
			default:
				fmt.Fprintf(&b, "- ☐ %s\n", oneLine(t.Content, 100))
			}
		}
	}
	if s := strings.TrimSpace(p.partial); s != "" {
		b.WriteString("\n---\n\n")
		b.WriteString(chat.DefaultPreview().Cut(s))
	}
	return strings.TrimRight(b.String(), "\n")
}

// latestThought is the newest paragraph of thinking, capped: the room needs
// to see what the agent is weighing now, not everything it weighed before.
func latestThought(t string) string {
	t = strings.TrimSpace(t)
	if t == "" {
		return ""
	}
	paras := strings.Split(t, "\n\n")
	last := strings.TrimSpace(paras[len(paras)-1])
	const max = 480
	if r := []rune(last); len(r) > max {
		last = "…" + string(r[len(r)-max:])
	}
	return last
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		s = string(r[:max-1]) + "…"
	}
	return s
}

// finishProgress replaces the progress line with its final form, or removes it
// when there is nothing to replace it with. A thread must never be left with
// an agent that is permanently about to say something.
func (w *MentionWatcher) finishProgress(progress *coord.ChannelMessage, body string) {
	if progress == nil {
		return
	}
	if strings.TrimSpace(body) == "" {
		if err := w.deps.Coord.DeleteMessage(progress.ID); err != nil {
			log.Printf("mentions: could not remove the progress line: %v", err)
		}
		return
	}
	if err := w.deps.Coord.UpdateMessageBody(progress.ID, body); err != nil {
		log.Printf("mentions: could not close the progress line: %v", err)
	}
}

// mentionedAgents finds the peers named in a finished reply. The progress line
// was posted before the agent knew what it would write, so its @ names were
// not there to be resolved at post time.
func (w *MentionWatcher) mentionedAgents(body string) []string {
	agents, err := w.deps.Coord.ListAgents()
	if err != nil {
		return nil
	}
	var out []string
	for _, a := range agents {
		if a.ID == w.deps.AgentID {
			continue
		}
		if strings.Contains(body, "@"+a.ID) {
			out = append(out, a.ID)
		}
	}
	return out
}

func truncateLine(s string, n int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// requesterOf is the account a line came from, "" when an agent wrote it.
func requesterOf(m coord.ChannelMessage) string {
	if m.AuthorKind == coord.MemberUser {
		return m.AuthorID
	}
	return ""
}
