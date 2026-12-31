package bot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/ngocp/goterm-control/internal/agent"
	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/config"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/execution"
	"github.com/ngocp/goterm-control/internal/memory"
	"github.com/ngocp/goterm-control/internal/models"
	"github.com/ngocp/goterm-control/internal/msgqueue"
	"github.com/ngocp/goterm-control/internal/session"
	"github.com/ngocp/goterm-control/internal/titler"
	"github.com/ngocp/goterm-control/internal/tools"
	"github.com/ngocp/goterm-control/internal/trace"
	"github.com/ngocp/goterm-control/internal/transcript"
)

// MessageStore is an optional interface for persisting conversation messages to SQLite.
type MessageStore interface {
	Append(sessionID string, msg agent.Message) error
	LoadHistory(sessionID string, limit int) ([]agent.Message, error)
}

// Handler processes Telegram updates.
type Handler struct {
	// roomTurns tees an owner turn into their Direct room (directmirror.go).
	roomTurns  RoomTurns
	bot        *tgbotapi.BotAPI
	sessions   *session.Manager
	llm        chat.Client // claude or codex CLI, chosen by cfg.Provider
	cfg        *config.Config
	engine     *execution.Engine
	transcript *transcript.Writer
	messages   MessageStore // optional SQLite message store
	resolver   *models.Resolver
	queue      *msgqueue.Queue // debounce + collect layer
	indicator  *NameIndicator
	typing     *TypingIndicator
	memory     *memory.Manager // markdown persistent memory (nil-safe)
	titler     *titler.Titler  // async session auto-naming (nil-safe)
	trace      *trace.Recorder // run/trace recorder (nil-safe)
	agentID    string          // identity in the shared coordination database

	// coord is the shared coordination database, for the one thing this
	// handler does that is not a turn: a reply to a line forwarded out of a
	// channel goes back into that channel. Nil when coordination is off, and
	// the reply is then an ordinary message like any other.
	coord *coord.DB

	// onChannelReply, when set, is told which agents a routed reply named, so
	// the gateway can ring them. Declared as a callback for the same reason
	// onTurn is: bot must not import gateway.
	onChannelReply func(channelID string, wake []string)

	// onTaskAnswer, when set, is told that a reply to a task's notice put the
	// task back in the queue (taskreply.go).
	onTaskAnswer func(task *coord.Task)

	// onTurn, when set, is told when any turn on any channel starts and ends.
	// The gateway uses it to push a refresh to open dashboards; without it a
	// browser showing the shared session never learns Telegram moved it.
	onTurn func(TurnEvent)

	// approvalRequests maps callbackData → channel to signal approval/cancel
	approvalMu       sync.Mutex
	approvalRequests map[string]chan bool

	// turns maps a session id to its turn in flight, for SteerTurn.
	turns sync.Map

	// Goals (goal.go): each session's /goal as the gateway knows it.
	goalsMu   sync.Mutex
	goals     map[string]*goalRecord
	goalStore GoalStore
	// gated names the approval rule a goal's check command falls under.
	gated func(command string) (rule string, gated bool)

	// Session housekeeping; see rotation.go.
	sweeping atomic.Bool
	chatsMu  sync.Mutex
	chats    map[int64]*chatState
	swept    map[int64]bool
}

func NewHandler(
	bot *tgbotapi.BotAPI,
	sessions *session.Manager,
	llm chat.Client,
	cfg *config.Config,
	engine *execution.Engine,
	transcriptWriter *transcript.Writer,
	messages MessageStore,
	resolver *models.Resolver,
	queue *msgqueue.Queue,
	mem *memory.Manager,
	rec *trace.Recorder,
	agentID string,
) *Handler {
	return &Handler{
		bot:              bot,
		sessions:         sessions,
		llm:              llm,
		cfg:              cfg,
		engine:           engine,
		transcript:       transcriptWriter,
		messages:         messages,
		resolver:         resolver,
		queue:            queue,
		memory:           mem,
		trace:            rec,
		agentID:          agentID,
		approvalRequests: make(map[string]chan bool),
	}
}

// Handle routes a Telegram update.
func (h *Handler) Handle(update tgbotapi.Update) {
	if update.CallbackQuery != nil {
		h.handleCallback(update.CallbackQuery)
		return
	}
	if update.Message == nil {
		return
	}

	msg := update.Message

	// Auth check
	if !h.cfg.Security.IsAllowed(msg.From.ID) {
		h.sendText(msg.Chat.ID, "⛔ Access denied.")
		return
	}

	// Command routing
	if msg.IsCommand() {
		h.handleCommand(msg)
		return
	}

	// Allow "status" / "cancel" as plain text (no "/" prefix) so they
	// work even when the agent is busy and the queue would block them.
	switch strings.ToLower(strings.TrimSpace(msg.Text)) {
	case "status":
		h.showStatus(msg.Chat.ID)
		return
	case "cancel":
		sess := h.sessions.Get(msg.Chat.ID)
		sess.Cancel()
		h.sendText(msg.Chat.ID, "🛑 Request cancelled.")
		return
	}

	// A reply to a line this bot carried out of a channel belongs back in that
	// channel, not to the model. It sits here — after the commands, before
	// everything that runs a turn — because a reply that quotes nothing of
	// ours must still mean what it has always meant: talk to the agent.
	if h.channelReply(msg) {
		return
	}
	// A reply to an approval notice is the yes or the no.
	if handled, say := h.approvalAnswer(msg); handled {
		h.sendText(msg.Chat.ID, say)
		return
	}
	// A reply to a "needs you" notice is the answer the task is waiting for.
	if handled, say := h.taskAnswer(msg); handled {
		h.sendText(msg.Chat.ID, say)
		return
	}

	// Media (photos, documents, audio, voice, video) → download into the
	// workspace and hand the saved file path(s) to Claude, which reads them
	// via its Read tool. Any caption travels along as the prompt.
	if hasMedia(msg) {
		h.handleMedia(msg)
		return
	}

	// Regular message → Claude (via execution queue)
	if msg.Text != "" {
		h.handleMessage(msg)
	}
}

func (h *Handler) handleCommand(msg *tgbotapi.Message) {
	chatID := msg.Chat.ID

	switch msg.Command() {
	case "start":
		h.sendText(chatID,
			"👋 *GoTerm Control*\n\n"+
				"I'm your Mac AI assistant powered by Claude.\n\n"+
				"Commands:\n"+
				"• /sessions — list & switch sessions\n"+
				"• /new — start a new session\n"+
				"• /reset — clear current session\n"+
				"• /status — show session info\n"+
				"• /goal `<điều kiện>` — làm tới khi điều kiện đạt; /goal xem, /goal clear dừng\n"+
				"• /waiting — what the agents are waiting on you for\n"+
				"• /models — list available models\n"+
				"• /model `<name>` — switch model\n"+
				"• /memory — show persistent memory\n"+
				"• /remember `<fact>` — save a note to memory\n"+
				"• /cancel — cancel current request\n\n"+
				"📎 Send me a photo or file (with an optional caption) and I'll read and process it.\n\n"+
				"Just send me any message and I'll help you control your Mac!",
		)

	case "reset":
		if h.willFlush(chatID) {
			h.sendText(chatID, "💾 Saving memory...")
		}
		h.flushMemory(chatID, "reset")
		h.sessions.Reset(chatID)
		h.resolver.ClearOverride(chatID)
		h.sendText(chatID, "🔄 Conversation history cleared.")

	case "sessions", "session":
		h.showSessionList(chatID)

	case "new":
		h.handleNewSession(chatID)

	case "status":
		h.showStatus(chatID)

	case "waiting":
		h.showWaiting(chatID)

	case "models":
		h.handleModelsCommand(chatID)

	case "model":
		h.handleModelCommand(chatID, msg.CommandArguments())

	case "memory":
		h.showMemory(chatID)

	case "remember":
		h.handleRemember(chatID, msg.CommandArguments())

	case "cancel":
		sess := h.sessions.Get(chatID)
		sess.Cancel()
		h.sendText(chatID, "🛑 Request cancelled.")

	case "goal":
		// Asking where a goal stands, or stopping it, must not wait behind
		// the goal's own turn — which may run for an hour. Setting one does
		// queue: it is a turn.
		gc, _ := chat.ParseGoal(msg.Text)
		sess := h.sessions.Get(chatID)
		switch {
		case gc.Kind == chat.GoalStatus:
			h.sendText(chatID, h.goalStatusText(sess))
		case gc.Kind == chat.GoalClear && sess.IsRunning() && h.goalRunningOn(sess.ID):
			sess.Cancel() // the turn clears the goal on its way out
			h.sendText(chatID, "🛑 Đang dừng goal…")
		default:
			h.handleMessage(msg)
		}

	default:
		// Unknown slash commands are forwarded to Claude as-is.
		// This lets users invoke custom Claude Code skills like /retro,
		// /vops:plan, etc. defined in .claude/commands/.
		h.handleMessage(msg)
	}
}

func (h *Handler) showStatus(chatID int64) {
	sess := h.sessions.Get(chatID)
	sessionID := sess.GetSessionID()
	if sessionID == "" {
		sessionID = "none"
	} else if len(sessionID) > 8 {
		sessionID = sessionID[:8] + "..."
	}
	m := h.resolver.Resolve(chatID)
	modelName := "unknown"
	if m != nil {
		modelName = m.ID
	}
	label := sess.GetLabel()
	if label == "" {
		label = sess.ID
	}
	sessionCount := len(h.sessions.ListForChat(chatID))

	var sb strings.Builder
	sb.WriteString("📊 *Session Status*\n\n")

	// Live run line — shows what the agent is doing right now so a long task
	// doesn't look like a frozen bot. Mirrors openclaw's taskLine pattern.
	info := sess.RunInfo()
	collected := 0
	if h.queue != nil {
		collected = h.queue.PendingCount(chatID)
	}
	queueDepth := h.engine.QueueDepth(sess.LaneKey())

	switch {
	case info.Running:
		elapsed := time.Since(info.StartedAt).Truncate(time.Second)
		sb.WriteString(fmt.Sprintf("🔄 *Running* · %s · tools: %d", elapsed, info.ToolCount))
		if info.LastTool != "" {
			sb.WriteString(fmt.Sprintf("\nLast tool: `%s`", info.LastTool))
			if !info.LastToolAt.IsZero() {
				sb.WriteString(fmt.Sprintf(" (%s ago)", time.Since(info.LastToolAt).Truncate(time.Second)))
			}
		}
		if info.CurrentTask != "" {
			sb.WriteString(fmt.Sprintf("\nTask: _%s_", info.CurrentTask))
		}
		if collected > 0 || queueDepth > 0 {
			sb.WriteString(fmt.Sprintf("\nWaiting: %d collected · %d queued", collected, queueDepth))
		}
		sb.WriteString("\n\n")
	case collected > 0 || queueDepth > 0:
		sb.WriteString(fmt.Sprintf("⏳ *Pending* · %d collected · %d queued\n\n", collected, queueDepth))
	default:
		sb.WriteString("✅ *Idle*\n\n")
	}

	if label := h.GoalLabel(sess.ID); label != "" {
		sb.WriteString(label + "\n\n")
	}

	sb.WriteString(fmt.Sprintf(
		"Chat ID: `%d`\n"+
			"Active: %s\n"+
			"Sessions: %d total\n"+
			"Turns: %d\n"+
			"Claude: `%s`\n"+
			"Model: `%s`\n"+
			"Tokens: %d in / %d out",
		chatID, label, sessionCount,
		sess.GetMessageCount(), sessionID, modelName,
		sess.InputTokens, sess.OutputTokens,
	))

	h.sendText(chatID, sb.String())
}

func (h *Handler) handleModelsCommand(chatID int64) {
	active := h.resolver.Resolve(chatID)
	all := h.resolver.List()

	var sb strings.Builder
	sb.WriteString("🤖 *Available Models*\n\n")

	for i := range all {
		m := &all[i]
		isActive := active != nil && m.ID == active.ID
		sb.WriteString(models.FormatModelInfo(m, isActive))
		sb.WriteString("\n\n")
	}

	sb.WriteString("Switch: `/model <name or alias>`\n")
	sb.WriteString("Reset to default: `/model default`")

	h.sendText(chatID, sb.String())
}

func (h *Handler) handleModelCommand(chatID int64, arg string) {
	arg = strings.TrimSpace(arg)

	if arg == "" {
		// Show current model
		m := h.resolver.Resolve(chatID)
		if m != nil {
			h.sendText(chatID, fmt.Sprintf("Current model: `%s` (%s)\n\nUse `/model <name>` to switch.", m.ID, m.Name))
		}
		return
	}

	if arg == "default" || arg == "reset" {
		// Flush with the outgoing model — the old session is model-bound.
		oldModel := h.currentModelID(chatID)
		if h.willFlush(chatID) {
			h.sendText(chatID, "💾 Saving memory...")
		}
		h.flushMemoryWithModel(chatID, "model-switch", oldModel)
		h.resolver.ClearOverride(chatID)
		// Reset session so new model takes effect cleanly
		h.sessions.Reset(chatID)
		m := h.resolver.Resolve(chatID)
		name := "default"
		if m != nil {
			name = m.ID
		}
		h.sendText(chatID, fmt.Sprintf("🔄 Reset to default model: `%s`\nSession cleared for clean start.", name))
		return
	}

	// Capture the outgoing model before the override changes — the flush must
	// resume the old session with the model it was created with.
	oldModel := h.currentModelID(chatID)

	m, err := h.resolver.SetOverride(chatID, arg)
	if err != nil {
		h.sendText(chatID, fmt.Sprintf("❌ %v", err))
		return
	}

	if h.willFlush(chatID) {
		h.sendText(chatID, "💾 Saving memory...")
	}
	h.flushMemoryWithModel(chatID, "model-switch", oldModel)

	// Reset session so the new model starts fresh (Claude CLI sessions are model-bound)
	h.sessions.Reset(chatID)
	h.sendText(chatID, fmt.Sprintf(
		"✅ Switched to `%s` (%s)\n"+
			"Context: %dk tokens · Cost: $%.1f/$%.1f per 1M\n"+
			"Session cleared for clean start.",
		m.ID, m.Name, m.ContextWindow/1000, m.Cost.Input, m.Cost.Output,
	))
}

// showMemory renders persistent-memory stats and a MEMORY.md preview.
func (h *Handler) showMemory(chatID int64) {
	if !h.memory.Enabled() {
		h.sendText(chatID, "💾 Memory is disabled (set `memory.enabled: true` in config).")
		return
	}
	st, err := h.memory.Stats(time.Now())
	if err != nil {
		h.sendText(chatID, fmt.Sprintf("❌ %v", err))
		return
	}

	var sb strings.Builder
	sb.WriteString("💾 *Persistent Memory*\n\n")
	sb.WriteString(fmt.Sprintf(
		"Dir: `%s`\n"+
			"MEMORY.md: %d bytes\n"+
			"Daily notes: %d files (today: %d bytes)\n",
		st.Dir, st.MemoryMDBytes, st.DailyNoteCount, st.TodayBytes,
	))
	if st.MemoryMDPreview != "" {
		sb.WriteString("\n*MEMORY.md preview:*\n")
		sb.WriteString(st.MemoryMDPreview)
	}
	h.sendText(chatID, sb.String())
}

// handleRemember appends a fact to today's daily note directly — no Claude
// turn needed, so it is instant and free.
func (h *Handler) handleRemember(chatID int64, arg string) {
	if !h.memory.Enabled() {
		h.sendText(chatID, "💾 Memory is disabled (set `memory.enabled: true` in config).")
		return
	}
	fact := strings.TrimSpace(arg)
	if fact == "" {
		h.sendText(chatID, "Usage: `/remember <fact>` — e.g. `/remember deploy freeze until Friday`")
		return
	}
	now := time.Now()
	if err := h.memory.AppendNote(now, fact); err != nil {
		h.sendText(chatID, fmt.Sprintf("❌ %v", err))
		return
	}
	h.sendText(chatID, fmt.Sprintf("📝 Noted in `memory/%s.md`", now.Format("2006-01-02")))
}

// --- Memory flush (openclaw pre-compaction pattern) ---

// willFlush reports whether a memory flush would actually run for this chat,
// so callers can show a "saving..." notice before a blocking flush.
func (h *Handler) willFlush(chatID int64) bool {
	return h.shouldFlush(h.sessions.Get(chatID))
}

// shouldFlush reports whether sess has anything worth writing to memory.
// A session the CLI never saw, or one with no turns, has nothing to say.
func (h *Handler) shouldFlush(sess *session.Session) bool {
	if !h.memory.Enabled() || sess == nil {
		return false
	}
	return sess.GetSessionID() != "" && sess.GetMessageCount() > 0
}

// currentModelID resolves the active model for a chat ("" if unknown).
func (h *Handler) currentModelID(chatID int64) string {
	if m := h.resolver.Resolve(chatID); m != nil {
		return m.ID
	}
	return ""
}

// flushMemory runs a silent turn on the active session prompting the agent to
// write durable notes to memory files before the session context is lost.
// It blocks until the flush finishes; errors are logged and swallowed —
// losing a flush must never block the user's reset.
func (h *Handler) flushMemory(chatID int64, reason string) {
	h.flushMemoryWithModel(chatID, reason, h.currentModelID(chatID))
}

// flushMemoryWithModel is flushMemory with an explicit model — used by
// /model, where the flush must resume the old session with its old model.
func (h *Handler) flushMemoryWithModel(chatID int64, reason, modelID string) {
	h.flushSession(chatID, h.sessions.Get(chatID), reason, modelID)
}

// flushSession is flushMemoryWithModel against an explicit session rather than
// whichever one is active. /new needs that: it switches the chat to a fresh
// session first and flushes the one it retired afterwards, so the flush has to
// name its subject instead of asking the manager for it.
func (h *Handler) flushSession(chatID int64, sess *session.Session, reason, modelID string) flushOutcome {
	if !h.shouldFlush(sess) {
		return flushNothing
	}

	ctx, cancel := context.WithTimeout(context.Background(), h.memory.FlushTimeout())
	defer cancel()

	log.Printf("memory: flush start (chat=%d reason=%s)", chatID, reason)
	start := time.Now()
	ran := false
	// The flushed session's own lane: a retired session of a chat is still
	// that chat's conversation, and a flush must not run beside its turns.
	_, err := h.engine.Enqueue(ctx, sess.LaneKey(), func(ctx context.Context) (*execution.RunResult, error) {
		ran = true
		// A goal the conversation still holds would take the flush over:
		// the CLI's Stop hook does not know a flush from a turn.
		if _, err := h.quiesceGoal(sess, modelID); err != nil {
			// Flushing into a conversation that may hold a goal hands
			// the flush to the goal. Skip it; nothing was written.
			return &execution.RunResult{SessionID: sess.ID, Status: execution.RunFailed, Error: err}, err
		}
		return h.runFlush(ctx, sess, chatID, modelID, reason)
	})
	if err != nil {
		log.Printf("memory: flush failed (chat=%d reason=%s): %v", chatID, reason, err)
		if !ran {
			return flushNeverRan
		}
		return flushFailed
	}
	log.Printf("memory: flush done (chat=%d reason=%s took=%s)",
		chatID, reason, time.Since(start).Truncate(time.Millisecond))
	return flushDone
}

// flushOutcome is how a flush went, for the one caller that has to tell a
// flush that failed from one that never got its turn.
type flushOutcome int

const (
	flushNothing  flushOutcome = iota // nothing worth flushing
	flushDone                         // the notes are written
	flushFailed                       // the flush turn ran and failed
	flushNeverRan                     // the lane was busy until the flush gave up waiting
)

// runFlush executes the silent flush turn. Nothing is streamed to Telegram;
// the agent's reply (normally the NO_REPLY sentinel) is only logged.
//
// It is a model turn like any other — on a large session one of the dearest of
// the day — so it is traced like one. Untraced, a flush was time and tokens
// that showed up nowhere but the log.
func (h *Handler) runFlush(ctx context.Context, sess *session.Session, chatID int64, modelID, reason string) (*execution.RunResult, error) {
	sess.MarkRunning("memory flush")
	defer sess.MarkIdle()

	span := h.trace.StartTrace("memory-flush", coord.RunTypeMemory, trace.Meta{
		SessionID: sess.ID, ChatID: chatID, Model: modelID, Provider: h.llm.Name(),
		Tags: trace.Tags("flush:" + reason),
	})
	span.SetInputs(reason)
	inBefore, outBefore := sess.Tokens()
	crBefore, cwBefore, costBefore := sess.Usage()

	var reply strings.Builder
	cb := chat.StreamCallbacks{
		OnText: func(chunk string) { reply.WriteString(chunk) },
		OnToolCall: func(name, inputJSON string) {
			sess.NoteTool(name)
			log.Printf("memory: flush tool %s", chat.ToolLabel(name, inputJSON))
		},
	}

	result := &execution.RunResult{
		SessionID: sess.ID,
		StartedAt: time.Now(),
		Status:    execution.RunSuccess,
	}
	err := h.llm.SendMessage(ctx, sess, modelID, h.memory.FlushPrompt(time.Now()), "", cb)
	result.EndedAt = time.Now()
	inAfter, outAfter := sess.Tokens()
	crAfter, cwAfter, costAfter := sess.Usage()
	span.SetUsage(coord.Usage{CacheRead: crAfter - crBefore, CacheWrite: cwAfter - cwBefore,
		CostUSD: costAfter - costBefore, Context: sess.LastContextTokens()})
	span.EndWithTokens(reply.String(), err, inAfter-inBefore, outAfter-outBefore)
	if err != nil {
		result.Status = execution.RunFailed
		result.Error = err
		return result, err
	}
	if h.memory.IsNoReply(reply.String()) {
		log.Printf("memory: flush ok (NO_REPLY)")
	} else {
		log.Printf("memory: flush replied with text (len=%d)", len(reply.String()))
	}
	return result, nil
}

func (h *Handler) handleMessage(msg *tgbotapi.Message) {
	h.queue.Submit(msg.Chat.ID, msg.Text)
}

// executeMessage is the Queue callback that runs the full Claude pipeline.
// Called by the queue after debouncing and collection.
func (h *Handler) executeMessage(chatID int64, text string) {
	received := time.Now()
	h.indicator.Start()
	h.typing.Start(chatID)
	defer h.indicator.Done()
	defer h.typing.Stop(chatID)
	h.noteChat(chatID)
	// Waits out a sweep's flush on this chat, then keeps the sweeper off it
	// until the turn is over.
	defer h.beginTurn(chatID)()

	sess := h.sessions.Get(chatID)

	// Daily/idle session rotation (openclaw pattern): flush memory, then
	// reset so this message starts a fresh CLI session with re-injected
	// context. Recent-history injection keeps the rotation invisible.
	//
	// Normally there is nothing to do here: the sweeper (rotation.go) rotated
	// the session while nobody was waiting. This is what is left for the
	// message that arrives before a sweep has — the first after a restart —
	// and it is the one place a person still waits for a flush.
	h.rotateIfDue(chatID, time.Now())

	// Track live run state so /status can report what the agent is doing.
	sess.MarkRunning(truncateLabel(text, 60))
	defer sess.MarkIdle()

	// No time limit by default (claude.execution_timeout: 0): a long job —
	// a deploy, a migration, a whole feature — used to be cut at 20 minutes
	// mid-work. A stuck turn is stopped with /cancel. A positive
	// execution_timeout still caps a turn.
	execTimeout := time.Duration(h.cfg.Claude.ExecutionTimeout) * time.Minute
	var ctx context.Context
	var cancel context.CancelFunc
	if execTimeout > 0 {
		ctx, cancel = context.WithTimeout(context.Background(), execTimeout)
	} else {
		ctx, cancel = context.WithCancel(context.Background())
	}
	sess.SetCancel(cancel)

	resolvedModel := h.resolver.Resolve(chatID)
	modelID := ""
	if resolvedModel != nil {
		modelID = resolvedModel.ID
	}

	placeholder := h.sendText(chatID, "⏳ _Thinking..._")
	if placeholder == 0 {
		cancel()
		sess.SetCancel(nil)
		return
	}

	// Inject persistent memory (MEMORY.md + recent daily notes) and recent
	// conversation history when starting a brand-new session (first message
	// or after a reset) so Claude has durable facts plus short-term context.
	newSessionContext := h.NewSessionContext(sess)

	streamer := NewStreamer(h.bot, chatID, placeholder)
	ctx = withQueueNotice(ctx, streamer)
	_, err := h.engine.Enqueue(ctx, sess.LaneKey(), func(ctx context.Context) (*execution.RunResult, error) {
		return h.runClaude(ctx, sess, chatID, modelID, text, newSessionContext, streamer, received)
	})

	if err != nil {
		log.Printf("handler: enqueue error: %v", err)
		return
	}

	// Token-threshold memory flush: once the session context grows past the
	// soft threshold, persist durable notes early. Fires at most once per
	// session (flag cleared on reset); does not reset the session itself.
	//
	// The sweeper does this once the chat has gone quiet, so the next message
	// of a conversation in full flow does not queue behind a flush. Inline is
	// only for a handler nothing is sweeping.
	if !h.sweeping.Load() && h.thresholdFlushDue(sess) {
		sess.MarkMemoryFlushed()
		h.flushMemory(chatID, "token-threshold")
	}
}

// TurnSink is where a turn's output goes as it happens. It is the only part of
// a turn that knows which channel it is talking to: Telegram edits a message in
// place, the dashboard pushes WebSocket events. *Streamer satisfies it for
// Telegram; the gateway supplies its own. Everything else about a turn — trace,
// transcript, message store, memory, auto-continue — is identical for both, and
// lives once, in runClaude.
//
// Aliased from the neutral chat package on purpose: Go compares method
// parameter types by identity, not structure, so a locally declared interface
// here and another in gateway would make RunTurn satisfy neither.
type TurnSink = chat.TurnSink

// RunTurn runs one user message through the same engine the Telegram bot uses,
// delivering output to sink. Callers outside this package (the gateway) use it
// so a message typed on the dashboard is executed, traced and persisted exactly
// like one typed on Telegram — the same CLI-owned tool loop, the same memory
// injection, the same messages table. Before this, the dashboard ran through a
// separate agent loop and the two channels drifted apart feature by feature.
//
// The turn is queued on its conversation's lane (session.LaneKey), so a web
// message and a Telegram message for the same chat can never run concurrently,
// while two threads of a room — two conversations — run side by side.
func (h *Handler) RunTurn(ctx context.Context, sess *session.Session, chatID int64, modelID, userText string, sink TurnSink) (*execution.RunResult, error) {
	received := time.Now()
	// After beginTurn, not before: a sweep may be resetting this very session,
	// and what the turn carries depends on whether it is still a resumed one.
	defer h.beginTurn(chatID)()
	memoryContext := h.NewSessionContext(sess)
	ctx = withQueueNotice(ctx, sink)
	return h.engine.Enqueue(ctx, sess.LaneKey(), func(ctx context.Context) (*execution.RunResult, error) {
		return h.runClaude(ctx, sess, chatID, modelID, userText, memoryContext, sink, received)
	})
}

// NewSessionContext returns the memory and recent-history block injected into
// a session's FIRST turn, or "" for a session the CLI already knows. A resumed
// session carries its history itself; injecting again pollutes the context.
//
// One exception: a backend that renders its system prompt again later in a
// conversation (chat.SystemPromptRefresher) is handed memory — never history —
// on every turn, so that render has it.
func (h *Handler) NewSessionContext(sess *session.Session) string {
	// A customer workspace's turn: its own history, never the agent's memory,
	// which is the operator's.
	if sess.SandboxWorkspace() != "" {
		if sess.GetSessionID() != "" {
			return ""
		}
		return h.buildHistoryContext(sess.ID, 8)
	}
	if sess.GetSessionID() != "" {
		if h.refreshesSystemPrompt() {
			return h.memory.BuildContext(time.Now())
		}
		return ""
	}
	return h.memory.BuildContext(time.Now()) + h.buildHistoryContext(sess.ID, 8)
}

func (h *Handler) refreshesSystemPrompt() bool {
	r, ok := h.llm.(chat.SystemPromptRefresher)
	return ok && r.RefreshesSystemPrompt()
}

// turnHandle is a turn in flight, as SteerTurn needs it.
type turnHandle struct {
	// ctx is the turn's own context. Once it is done the turn is being torn
	// down — cancelled, interrupted, timed out — and must take nothing more:
	// its process may still be alive for a moment, and a line written to it
	// then is a line nobody reads.
	ctx context.Context
	// note records a message handed to the turn: in its transcript, and
	// wherever the turn is being watched.
	note func(text string)
	// directThread is the thread this turn has in the owner's Direct room,
	// when the engine mirrored it there; "" otherwise.
	directThread string
}

// SteerTurn hands text to the turn running on sess — to be read at the model's
// next step and answered together with what it is already doing — and reports
// whether there was such a turn. False means the message still needs a turn of
// its own: nothing is running on sess, the backend cannot be steered, or the
// turn has given its last answer.
//
// Only a conversation's own turns are steered. A memory flush runs on the
// same session, and a line typed while it runs is not a note for memory.
func (h *Handler) SteerTurn(sess *session.Session, text string) bool {
	st, ok := h.llm.(chat.Steerer)
	if !ok || sess == nil || strings.TrimSpace(text) == "" {
		return false
	}
	// A /goal line is a command, not something to tell the running turn.
	if _, isGoal := chat.ParseGoal(text); isGoal {
		return false
	}
	v, live := h.turns.Load(sess.ID)
	if !live {
		return false
	}
	handle := v.(*turnHandle)
	if handle.ctx.Err() != nil || !st.Steer(sess, text) {
		return false
	}
	handle.note(text)
	if h.messages != nil {
		if err := h.messages.Append(sess.ID, agent.Message{Role: "user", Content: text}); err != nil {
			log.Printf("handler: message store steer error: %v", err)
		}
	}
	log.Printf("%s: steered the turn on %s (%d chars)", h.llm.Name(), sess.ID, len(text))
	return true
}

// steerFromTelegram is the queue's offer of a message that arrived for a chat:
// if the chat's conversation has a turn in flight, the message goes into it.
func (h *Handler) steerFromTelegram(chatID int64, text string) bool {
	if h.sessions.ActiveSessionID(chatID) == "" {
		return false
	}
	sess := h.sessions.Get(chatID)
	if !h.SteerTurn(sess, text) {
		return false
	}
	// What was said on the phone mid-turn belongs in the Direct room too,
	// under the request it was said about.
	if v, ok := h.turns.Load(sess.ID); ok {
		if thread := v.(*turnHandle).directThread; thread != "" {
			h.mirrorToDirect(context.Background(), chatID, true, text, thread)
		}
	}
	h.sendText(chatID, "↪️ _Đã chuyển cho agent — nó đọc ngay sau bước đang chạy._")
	return true
}

// queuedFromTelegram says a message is waiting for the turn in flight to end.
// It used to wait in silence, which reads as a message that got lost.
func (h *Handler) queuedFromTelegram(chatID int64, text string) {
	h.sendText(chatID, "⏳ _Agent đang bận — tin này chạy ngay sau lượt hiện tại. Gõ `cancel` để dừng lượt đó._")
}

// TurnEvent announces that a session's conversation moved. "started" fires once
// the user's message is persisted, so a reader can already show it; "finished"
// fires once the reply, transcript and counters are written — on every exit
// path, including cancellation and timeout.
type TurnEvent struct {
	SessionID string
	ChatID    int64
	Phase     string // "started" | "finished"
}

// SetTurnListener registers the single listener for turn events. Delivery is
// asynchronous: the listener does network writes and must never slow a turn.
func (h *Handler) SetTurnListener(fn func(TurnEvent)) { h.onTurn = fn }

func (h *Handler) notifyTurn(sess *session.Session, chatID int64, phase string) {
	if h.onTurn == nil {
		return
	}
	ev := TurnEvent{SessionID: sess.ID, ChatID: chatID, Phase: phase}
	go h.onTurn(ev)
}

// runClaude executes a single Claude CLI call with streaming, transcript recording, and memory extraction.
//
// received is when the message reached the turn engine; the gap to now is the
// turn's wait for its lane and for one of the engine's slots.
func (h *Handler) runClaude(ctx context.Context, sess *session.Session, chatID int64, modelID, userText, memoryContext string, streamer TurnSink, received time.Time) (*execution.RunResult, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Whatever asked for this turn, the session can now stop it: /cancel on
	// Telegram and the dashboard's stop both go through sess.Cancel. Before
	// this only a Telegram turn registered itself, so the dashboard's stop
	// did nothing to a turn the dashboard had started.
	sess.SetCancel(cancel)

	result := &execution.RunResult{
		SessionID: sess.ID,
		StartedAt: time.Now(),
		Status:    execution.RunSuccess,
	}

	// /goal (goal.go): a status or clear is answered here, a set becomes the
	// line the CLI needs, and a goal the conversation was left holding is
	// cleared before anything else runs in it.
	userText, _, goalDone := h.goalPrelude(sess, modelID, userText, streamer)
	if goalDone {
		streamer.Finalize()
		result.EndedAt = time.Now()
		return result, nil
	}

	// Open the trace for this turn. Every model call and every tool the model
	// runs hangs off this root, so the admin page can replay the turn as a
	// waterfall. Recording is nil-safe and never fails the turn.
	turnSpan := h.trace.StartTrace("turn", coord.RunTypeChain, trace.Meta{
		// A workspace's own agent's turn is that agent's, whoever carries it.
		AgentID:   sess.Persona().AgentID,
		SessionID: sess.ID,
		ChatID:    chatID,
		Model:     modelID,
		Provider:  h.llm.Name(),
		// What this conversation is, when it is not just a chat: a channel turn
		// carries its room and the line that summoned it, so a message in the
		// room can be opened as the trace it produced.
		Tags:      trace.Tags(sess.GetTraceTags()...),
		ChannelID: trace.ChannelOf(sess.GetTraceTags()),
	})
	turnSpan.SetInputs(userText)
	sess.SetCurrentTrace(turnSpan.TraceID())
	if !received.IsZero() {
		turnSpan.Mark(phaseQueue, received, result.StartedAt, "")
	}

	// Collect transcript events
	var events []transcript.Event
	var eventsMu sync.Mutex
	addEvent := func(ev transcript.Event) {
		ev.Timestamp = time.Now()
		ev.SessionID = sess.ID
		ev.ChatID = chatID
		eventsMu.Lock()
		events = append(events, ev)
		eventsMu.Unlock()
	}

	// Persist the user message immediately (transcript + SQLite) so it
	// survives a crash mid-run instead of waiting for the reply to finish.
	tw := h.transcriptFor(sess)
	if tw != nil {
		err := tw.Append(sess.ID, transcript.Event{
			Type: transcript.EventUserMessage, Timestamp: time.Now(),
			SessionID: sess.ID, ChatID: chatID, Content: userText,
		})
		if err != nil {
			log.Printf("handler: transcript write error: %v", err)
		}
	}
	if h.messages != nil {
		if err := h.messages.Append(sess.ID, agent.Message{Role: "user", Content: userText}); err != nil {
			log.Printf("handler: message store user error: %v", err)
		}
	}
	h.notifyTurn(sess, chatID, "started")
	// The owner's line, into their Direct room; the turn tees into a room
	// turn there, so the room shows its progress, its task and its answer in
	// the line's thread — the same as a line typed on the dashboard.
	ownerLine := h.mirrorToDirect(ctx, chatID, true, userText, "")
	var finishRoom func(string, error)
	if ownerLine != nil && h.roomTurns != nil {
		roomSink, finish := h.roomTurns(*ownerLine, sess.CurrentTrace)
		streamer = chat.Tee(streamer, roomSink)
		finishRoom = finish
	}

	// assistantText accumulates ALL turns (for storage); turnText resets per
	// iteration so the auto-continue heuristic only inspects the latest turn.
	var assistantText strings.Builder
	var turnText strings.Builder
	var textMu sync.Mutex

	// Close the turn's trace on every exit path, including the early returns
	// for cancellation and timeout.
	defer func() {
		var turnErr error
		switch result.Status {
		case execution.RunFailed:
			turnErr = result.Error
			if turnErr == nil {
				turnErr = fmt.Errorf("run failed")
			}
		case execution.RunCanceled:
			turnErr = fmt.Errorf("canceled or timed out")
		}
		textMu.Lock()
		out := assistantText.String()
		textMu.Unlock()
		turnSpan.End(out, turnErr)
		// Last, so a listener that reloads on "finished" sees the transcript
		// flush and label refresh already done on the normal path.
		h.notifyTurn(sess, chatID, "finished")
	}()

	// Snapshot the in-progress reply every 10s so a dashboard reload mid-run
	// shows how far the bot has gotten (and a crash keeps the last prefix).
	stopPartial := h.startPartialSaver(tw, sess.ID, chatID, func() string {
		textMu.Lock()
		defer textMu.Unlock()
		return assistantText.String()
	})
	defer stopPartial()

	// llmSpan is the span for the model call currently in flight, and
	// callTrace records its requests and tools under it from the provider's
	// trace events, paired by id. Both are replaced on each auto-continue
	// iteration, so they live behind one mutex.
	var spanMu sync.Mutex
	var llmSpan *trace.Span
	var callTrace *trace.Turn

	// latestTodos holds the most recent TodoWrite snapshot from the model.
	// Updated under textMu since OnToolCall and the loop body that reads it
	// are technically separate happens-before edges (the CLI scanner goroutine
	// has fully exited by the time we read between SendMessage calls, but we
	// still take the lock for consistency with the other shared state).
	var latestTodos []todoItem
	var plan planTracker

	cb := chat.StreamCallbacks{
		OnText: func(chunk string) {
			textMu.Lock()
			assistantText.WriteString(chunk)
			turnText.WriteString(chunk)
			textMu.Unlock()
			streamer.Write(chunk)
		},
		OnToolCall: func(name string, inputJSON string) {
			addEvent(transcript.Event{Type: transcript.EventToolCall, ToolName: name, ToolInput: inputJSON})
			label := chat.ToolLabel(name, inputJSON)
			// Compact tool progress with short snippet: Bash(cd stock_d) → Read(main.go).
			// A plan edit is shown as the plan, not as a step of the work.
			if !isPlanTool(name) {
				streamer.NoteTool(label)
			}
			if ts, ok := streamer.(chat.ToolInputSink); ok {
				ts.NoteToolInput(name, inputJSON)
			}
			// Mirror to session so /status can show what's running right now.
			sess.NoteTool(label)
			// Snapshot the plan for the auto-continue check, and show it: the
			// plan is what tells a person how far along the turn is.
			textMu.Lock()
			changed := plan.call(name, inputJSON)
			todos := plan.todos()
			if changed {
				latestTodos = todos
			}
			textMu.Unlock()
			if changed {
				if ts, ok := streamer.(chat.TodoSink); ok {
					ts.NoteTodos(toChatTodos(todos))
				}
			}
		},
		OnThinking: func(chunk string) {
			if ts, ok := streamer.(chat.ThinkingSink); ok {
				ts.NoteThinking(chunk)
			}
		},
		OnPhase: func(name string, start, end time.Time, note string) {
			spanMu.Lock()
			defer spanMu.Unlock()
			llmSpan.Mark(name, start, end, note)
		},
		OnTrace: func(ev chat.TraceEvent) {
			spanMu.Lock()
			ct := callTrace
			spanMu.Unlock()
			ct.Handle(ev)
		},
		OnGoalVerdict: func(reason string) {
			now := time.Now()
			spanMu.Lock()
			llmSpan.Event("goal-verdict", now, reason)
			spanMu.Unlock()
			addEvent(transcript.Event{Type: transcript.EventUserMessage, Content: "[goal judge] not met yet: " + reason})
			if h.noteVerdict(sess, reason, streamer) {
				// Out of turns. Stopping the process is the only brake
				// there is; endGoalTurn clears the goal and says why.
				cancel()
			}
		},
		OnGoalUsage: func(in, out int) {
			if !h.goalRunningOn(sess.ID) {
				return
			}
			now := time.Now()
			spanMu.Lock()
			llmSpan.Event("goal-judge", now, fmt.Sprintf("judge tokens: in=%d out=%d", in, out))
			spanMu.Unlock()
			h.updateGoal(sess.ID, func(g *goalRecord) { g.JudgeIn += in; g.JudgeOut += out })
		},
		OnToolResult: func(name string, toolResult tools.ToolResult) {
			// Not shown in the chat; the transcript and the session log keep it.
			addEvent(transcript.Event{Type: transcript.EventToolResult, ToolName: name, Content: toolResult.Output, IsError: toolResult.IsError})
			if ts, ok := streamer.(chat.ToolResultSink); ok {
				ts.NoteToolResult(name, toolResult.Output, toolResult.IsError)
			}
			textMu.Lock()
			plan.result(name, toolResult.Output)
			textMu.Unlock()

			// Exception: screenshots still sent as photos
			if toolResult.IsImage {
				streamer.Flush()
				path := toolResult.ImagePath
				for i := 0; i < 6; i++ {
					if _, err := os.Stat(path); err == nil {
						break
					}
					time.Sleep(500 * time.Millisecond)
				}
				if _, err := os.Stat(path); err == nil {
					streamer.SendPhoto(path, "📸 Screenshot")
				}
			}
		},
	}

	// From here the turn can be told something (SteerTurn). What it is told
	// goes into the transcript where it happened, between the tool calls,
	// rather than tacked on after the reply.
	handle := &turnHandle{ctx: ctx, note: func(text string) {
		addEvent(transcript.Event{Type: transcript.EventUserMessage, Content: text})
		if ss, ok := streamer.(chat.SteerSink); ok {
			ss.NoteSteer(text)
		}
	}}
	if ownerLine != nil {
		handle.directThread = ownerLine.ID
	}
	h.turns.Store(sess.ID, handle)
	defer h.turns.Delete(sess.ID)

	currentText := userText
	currentMemory := memoryContext
	attempts := 0
	freshStart := false
	var prevCall *coord.LastCall
	if sess.GetSessionID() != "" {
		prevCall = h.trace.LastCall(sess.Persona().AgentID, sess.ID)
	}
	for {
		textMu.Lock()
		turnText.Reset()
		textMu.Unlock()

		spanMu.Lock()
		llmSpan = turnSpan.Child(h.llm.Name(), coord.RunTypeLLM)
		call := llmSpan
		callTrace = trace.NewTurn(call)
		callTrace.Follows(prevCall)
		prevCall = nil // only the turn's first call follows an idle stretch
		thisCall := callTrace
		spanMu.Unlock()
		call.SetInputs(currentText)
		// The CLI clients report usage by adding to the session counters, so
		// this call's own usage is the delta across SendMessage.
		inBefore, outBefore := sess.Tokens()
		crBefore, cwBefore, costBefore := sess.Usage()

		sendErr := h.llm.SendMessage(ctx, sess, modelID, currentText, currentMemory, cb)

		textMu.Lock()
		reply := turnText.String()
		textMu.Unlock()
		inAfter, outAfter := sess.Tokens()
		crAfter, cwAfter, costAfter := sess.Usage()
		call.SetUsage(coord.Usage{CacheRead: crAfter - crBefore, CacheWrite: cwAfter - cwBefore,
			CostUSD: costAfter - costBefore, Context: sess.LastContextTokens()})
		thisCall.CheckCost(costAfter - costBefore)
		call.EndWithTokens(reply, sendErr, inAfter-inBefore, outAfter-outBefore)

		// The provider no longer has the conversation this session points at
		// (its store was cleaned, or the account that held it is gone). Every
		// turn would fail the same way until someone typed /reset; start a
		// new conversation instead, once, and say so. What can be carried
		// over is: memory and the recent history, as on any new session.
		if errors.Is(sendErr, chat.ErrSessionNotFound) && !freshStart && ctx.Err() == nil {
			freshStart = true
			log.Printf("%s: session %s lost its conversation — starting a new one", h.llm.Name(), sess.ID)
			sess.Reset()
			h.sessions.MarkDirty()
			currentMemory = h.NewSessionContext(sess)
			if p := sess.FreshPrompt(); p != "" && attempts == 0 {
				currentText = p
			}
			note := "_↻ phiên trước không còn ở phía model — mở phiên mới, mang theo memory và các tin gần nhất_\n\n"
			streamer.Write(note)
			textMu.Lock()
			assistantText.WriteString(note)
			textMu.Unlock()
			continue
		}

		if err := sendErr; err != nil {
			if ctx.Err() != nil {
				var why error
				if ctx.Err() == context.DeadlineExceeded {
					streamer.Write("\n\n⏰ Task timed out.")
					why = ctx.Err()
				}
				h.endGoalTurn(sess, modelID, streamer, why)
				result.Status = execution.RunCanceled
				streamer.Finalize()
				return result, nil
			}
			log.Printf("%s error: %v", h.llm.Name(), err)
			streamer.Write(fmt.Sprintf("\n\n❌ Error: %v", err))
			h.endGoalTurn(sess, modelID, streamer, err)
			result.Status = execution.RunFailed
			result.Error = err
			break
		}

		// A goal's turn ended on its own: met, given up on, or stalled.
		// Failing checks give it one more round; nothing else does — the
		// goal is the continuation, auto-continue is not.
		if h.goalRunningOn(sess.ID) {
			if next := h.settleGoal(ctx, sess, modelID, streamer); next != "" {
				currentText = next
				if !h.refreshesSystemPrompt() {
					currentMemory = ""
				}
				continue
			}
			break
		}

		if attempts >= maxAutoContinue {
			break
		}

		textMu.Lock()
		pending := pendingTodos(latestTodos)
		lastTurn := turnText.String()
		textMu.Unlock()

		if !shouldAutoContinue(lastTurn, pending) {
			break
		}

		// Visible marker so the user sees a continuation rather than a
		// silent extra round of tool calls.
		marker := fmt.Sprintf("\n\n_…auto-continue (%d todo còn lại)…_\n\n", len(pending))
		streamer.Write(marker)
		textMu.Lock()
		assistantText.WriteString(marker)
		textMu.Unlock()
		addEvent(transcript.Event{
			Type:    transcript.EventUserMessage,
			Content: fmt.Sprintf("[auto-continue %d/%d, %d pending] %s", attempts+1, maxAutoContinue, len(pending), strings.Join(pending, " | ")),
		})

		currentText = autoContinuePrompt
		if !h.refreshesSystemPrompt() {
			currentMemory = "" // memory injection is first-call only
		}
		attempts++
	}

	streamer.Finalize()

	// Stop the partial saver before writing the final assistant_text so no
	// partial snapshot lands after the event that supersedes it.
	stopPartial()

	// Record assistant response
	respText := assistantText.String()
	if respText != "" {
		addEvent(transcript.Event{Type: transcript.EventAssistantText, Content: respText})
	}

	// Flush transcript to disk (JSONL audit trail)
	if tw != nil {
		if err := tw.AppendAll(sess.ID, events); err != nil {
			log.Printf("handler: transcript write error: %v", err)
		}
	}

	// Persist assistant response to SQLite (the user message was already
	// stored at the start of the run).
	if h.messages != nil && respText != "" {
		if err := h.messages.Append(sess.ID, agent.Message{Role: "assistant", Content: respText}); err != nil {
			log.Printf("handler: message store assistant error: %v", err)
		}
	}

	switch {
	case finishRoom != nil:
		finishRoom(respText, result.Error)
	case ownerLine != nil:
		h.mirrorToDirect(ctx, chatID, false, respText, ownerLine.ID)
	}

	// Label the session: instant fallback from the first user message, then
	// an async rename to a summary of the whole conversation.
	if sess.GetLabel() == "" && userText != "" {
		sess.SetLabel(truncateLabel(userText, 40))
	}
	h.refreshSessionLabel(sess)

	// Mark session dirty for persistence
	h.sessions.MarkDirty()

	result.EndedAt = time.Now()
	return result, nil
}

// partialSaveInterval is how often an in-progress reply is snapshotted to
// the transcript so reloads mid-run show current progress.
const partialSaveInterval = 10 * time.Second

// transcriptFor is where sess's transcript goes: a workspace's own agent keeps
// its turns in its own folder of the workspace's tree, deleted with it; every
// other turn in this gateway's data dir.
func (h *Handler) transcriptFor(sess *session.Session) *transcript.Writer {
	if dir := sess.Persona().Transcripts; dir != "" {
		return transcript.NewWriter(dir)
	}
	return h.transcript
}

// startPartialSaver periodically appends an assistant_partial snapshot of
// the streaming reply to the transcript. snapshot must be safe to call from
// another goroutine. The returned stop function is idempotent and must be
// called before the final assistant_text is written.
func (h *Handler) startPartialSaver(tw *transcript.Writer, sessionID string, chatID int64, snapshot func() string) func() {
	if tw == nil {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(partialSaveInterval)
		defer ticker.Stop()
		lastLen := 0
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				snap := snapshot()
				if snap == "" || len(snap) == lastLen {
					continue
				}
				lastLen = len(snap)
				err := tw.Append(sessionID, transcript.Event{
					Type: transcript.EventAssistantPartial, Timestamp: time.Now(),
					SessionID: sessionID, ChatID: chatID, Content: snap,
				})
				if err != nil {
					log.Printf("handler: partial save error: %v", err)
				}
			}
		}
	}()
	return sync.OnceFunc(func() { close(done) })
}

// refreshSessionLabel regenerates the session label as a short summary of
// recent conversation content. Runs async; keeps the old label on failure.
func (h *Handler) refreshSessionLabel(sess *session.Session) {
	if h.titler == nil || h.messages == nil {
		return
	}
	msgs, err := h.messages.LoadHistory(sess.ID, 8)
	if err != nil || len(msgs) == 0 {
		return
	}
	h.titler.Refresh(sess.ID, msgs, func(title string) {
		sess.SetLabel(title)
		h.sessions.MarkDirty()
		log.Printf("titler: session %s renamed to %q", sess.ID, title)
	})
}

func (h *Handler) handleCallback(cb *tgbotapi.CallbackQuery) {
	data := cb.Data
	chatID := cb.Message.Chat.ID

	answer := tgbotapi.NewCallback(cb.ID, "")
	_, _ = h.bot.Request(answer)

	// Session selection callback
	if strings.HasPrefix(data, "sess:") {
		sessionID := strings.TrimPrefix(data, "sess:")
		h.handleSessionSwitch(chatID, sessionID, cb.Message.MessageID)
		return
	}

	// Approval callback
	h.approvalMu.Lock()
	ch, ok := h.approvalRequests[data]
	if ok {
		delete(h.approvalRequests, data)
	}
	h.approvalMu.Unlock()

	if !ok {
		edit := tgbotapi.NewEditMessageText(chatID, cb.Message.MessageID, "<i>(expired)</i>")
		edit.ParseMode = "HTML"
		_, _ = h.bot.Send(edit)
		return
	}

	approved := strings.HasSuffix(data, ":approve")
	ch <- approved

	label := "✅ Approved"
	if !approved {
		label = "❌ Cancelled"
	}
	edit := tgbotapi.NewEditMessageText(chatID, cb.Message.MessageID, label)
	_, _ = h.bot.Send(edit)
}

// --- Session management ---

func (h *Handler) showSessionList(chatID int64) {
	sessions := h.sessions.ListForChat(chatID)
	if len(sessions) == 0 {
		h.sendText(chatID, "No sessions yet. Send a message to start.")
		return
	}

	activeID := h.sessions.ActiveSessionID(chatID)

	var rows [][]tgbotapi.InlineKeyboardButton
	for _, s := range sessions {
		label := s.GetLabel()
		if label == "" {
			label = fmt.Sprintf("Session %d", s.Seq)
		}

		btnText := fmt.Sprintf("%s (%d msgs)", label, s.GetMessageCount())
		if s.ID == activeID {
			btnText = "✅ " + btnText
		}

		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(btnText, "sess:"+s.ID),
		))
	}

	keyboard := tgbotapi.NewInlineKeyboardMarkup(rows...)
	msg := tgbotapi.NewMessage(chatID, "📋 *Sessions* — tap to switch:")
	msg.ParseMode = "Markdown"
	msg.ReplyMarkup = keyboard
	h.bot.Send(msg)
}

func (h *Handler) handleNewSession(chatID int64) {
	// Switch first, flush second. The flush replays the outgoing session
	// through the CLI and routinely takes half a minute; while it ran, the
	// chat's active session was still the old one, so a message sent in that
	// window was filed against the session the user had just retired — and
	// the fresh session stayed empty, on Telegram and in the dashboard alike.
	// Naming the outgoing session here lets the flush still run against it.
	outgoing := h.sessions.Get(chatID)
	modelID := h.currentModelID(chatID)
	flushing := h.shouldFlush(outgoing)
	if flushing {
		h.sendText(chatID, "💾 Saving memory...")
	}

	sess, err := h.sessions.NewSession(chatID)
	if err != nil {
		h.sendText(chatID, fmt.Sprintf("❌ %v", err))
		return
	}

	if flushing {
		h.flushSession(chatID, outgoing, "new-session", modelID)
	}
	h.sendText(chatID, fmt.Sprintf("✨ New session created (Session %d). Send a message to start.", sess.Seq))
}

func (h *Handler) handleSessionSwitch(chatID int64, sessionID string, msgID int) {
	if err := h.sessions.SwitchActive(chatID, sessionID); err != nil {
		h.sendText(chatID, fmt.Sprintf("❌ %v", err))
		return
	}
	sess := h.sessions.Get(chatID)
	label := sess.GetLabel()
	if label == "" {
		label = fmt.Sprintf("Session %d", sess.Seq)
	}

	text := fmt.Sprintf("Switched to: *%s* (%d messages)", label, sess.GetMessageCount())
	edit := tgbotapi.NewEditMessageText(chatID, msgID, text)
	edit.ParseMode = "Markdown"
	h.bot.Send(edit)
}

// truncateLabel returns first line of text, truncated to maxRunes.
func truncateLabel(text string, maxRunes int) string {
	if idx := strings.IndexByte(text, '\n'); idx >= 0 {
		text = text[:idx]
	}
	text = strings.TrimSpace(text)
	r := []rune(text)
	if len(r) > maxRunes {
		return string(r[:maxRunes]) + "..."
	}
	return text
}

// SetChannelReplyListener registers who to tell when a Telegram reply was
// routed into a channel.
func (h *Handler) SetChannelReplyListener(fn func(channelID string, wake []string)) {
	h.onChannelReply = fn
}

// SendChannelLine delivers one line out of a channel and returns the Telegram
// message id it became. The gateway's forward watcher holds onto that id: a
// reply quoting it is how an answer typed on a phone finds its thread.
//
// Unlike sendText this returns the error. A line that failed to send must stay
// unsent in the database — swallowing the failure would mark it delivered and
// the owner would never see it.
func (h *Handler) SendChannelLine(chatID int64, text string) (int64, error) {
	html := markdownToTelegramHTML(text)
	msg := tgbotapi.NewMessage(chatID, html)
	msg.ParseMode = "HTML"
	sent, err := h.bot.Send(msg)
	if err != nil {
		plain := tgbotapi.NewMessage(chatID, stripHTML(html))
		sent, err = h.bot.Send(plain)
		if err != nil {
			return 0, err
		}
	}
	return int64(sent.MessageID), nil
}

// channelReply routes a reply to a forwarded line back into its channel, and
// reports whether it did.
//
// False is the ordinary answer and must stay cheap: every message the owner
// sends passes through here, and all but a handful are conversations with the
// agent that this must not disturb.
//
// The reply is written as the owner, in the thread the quoted line belongs to.
// That authorship is also the echo stop: the forward watcher only ever carries
// an agent's lines outward, so a message written as a person can never be sent
// back to that person — the loop is closed by who wrote it, not by a flag
// somebody has to remember to set.
func (h *Handler) channelReply(msg *tgbotapi.Message) bool {
	if h.coord == nil || h.agentID == "" || msg.ReplyToMessage == nil || strings.TrimSpace(msg.Text) == "" {
		return false
	}
	src, err := h.coord.ForwardedMessage(h.agentID, int64(msg.ReplyToMessage.MessageID))
	if err != nil {
		log.Printf("channel reply: look up %d: %v", msg.ReplyToMessage.MessageID, err)
		return false
	}
	if src == nil {
		return false // not one of ours; an ordinary message
	}

	// A reply to a reply belongs to the same thread, and a reply to a
	// top-level line starts that line's thread.
	root := src.ThreadRoot
	if root == "" {
		root = src.ID
	}
	posted, wake, err := h.coord.PostMessage(coord.NewChannelMessage{
		ChannelID:  src.ChannelID,
		ThreadRoot: root,
		AuthorKind: coord.MemberUser,
		AuthorID:   coord.OwnerUserID,
		Body:       msg.Text,
	})
	if err != nil {
		log.Printf("channel reply: post to %s: %v", src.ChannelID, err)
		h.sendText(msg.Chat.ID, "⚠️ Không gửi được vào "+src.ChannelID+": "+err.Error())
		return true // handled: reporting the failure beats running it as a prompt
	}
	// Nobody was named, so nothing has been woken: PostMessage's own rule
	// gives an unaddressed reply to the agents already in the thread, and the
	// line was forwarded from one of them, so there is always someone.
	if h.onChannelReply != nil {
		h.onChannelReply(src.ChannelID, wake)
	}
	if len(wake) == 0 {
		// Said out loud rather than logged: silence here is indistinguishable
		// from a bot that lost the message.
		h.sendText(msg.Chat.ID, "📝 Đã ghi vào "+src.ChannelID+", nhưng không có agent nào trong thread để trả lời.")
	}
	log.Printf("channel reply: %s → %s thread %s (woke %s)",
		posted.ID, src.ChannelID, root, strings.Join(wake, ", "))
	return true
}

func (h *Handler) sendText(chatID int64, text string) int {
	id, err := h.sendTextErr(chatID, text)
	if err != nil {
		log.Printf("sendText: %v", err)
		return 0
	}
	return id
}

// sendTextErr is sendText for the callers that have to know it failed. Most do
// not: a line that could not be delivered is a line in a log. The reporter is
// the exception — it claims a delivery before making it, so a silent failure
// there is a result the owner never sees and nothing ever retries.
func (h *Handler) sendTextErr(chatID int64, text string) (int, error) {
	html := markdownToTelegramHTML(text)
	msg := tgbotapi.NewMessage(chatID, html)
	msg.ParseMode = "HTML"
	sent, err := h.bot.Send(msg)
	if err != nil {
		msg2 := tgbotapi.NewMessage(chatID, stripHTML(html))
		sent, err = h.bot.Send(msg2)
		if err != nil {
			return 0, err
		}
	}
	return sent.MessageID, nil
}

// buildHistoryContext loads recent messages from the store and formats them
// as a conversation summary for context injection into brand-new sessions
// (first message or after explicit /reset).
func (h *Handler) buildHistoryContext(sessionID string, limit int) string {
	if h.messages == nil {
		return ""
	}
	msgs, err := h.messages.LoadHistory(sessionID, limit)
	if err != nil || len(msgs) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("\n\n## Recent Conversation History\n")
	sb.WriteString("(Context from previous messages in this chat — use to understand follow-up references)\n\n")

	for _, m := range msgs {
		role := "User"
		if m.Role == "assistant" {
			role = "Assistant"
		}
		content := m.Content
		r := []rune(content)
		if len(r) > 200 {
			content = string(r[:200]) + "..."
		}
		sb.WriteString(fmt.Sprintf("**%s**: %s\n", role, content))
	}

	return sb.String()
}

// withQueueNotice tells the person, in the turn's own reply, that their turn
// is waiting for the machine: every slot is busy with other people's turns
// (coord turn slots). Without it a queued turn looks like a hung agent.
func withQueueNotice(ctx context.Context, sink TurnSink) context.Context {
	return coord.WithTurnWait(ctx, func(held int) {
		sink.NoteTool(fmt.Sprintf("đang xếp hàng — máy đang chạy %d lượt khác", held))
	})
}
