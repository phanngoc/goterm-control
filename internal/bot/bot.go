package bot

import (
	"context"

	"fmt"
	"github.com/ngocp/goterm-control/internal/approvals"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/plugins"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/ngocp/goterm-control/internal/agent"
	anthropicClient "github.com/ngocp/goterm-control/internal/anthropic"
	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/config"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/credentials"
	"github.com/ngocp/goterm-control/internal/execution"
	"github.com/ngocp/goterm-control/internal/fsguard"
	"github.com/ngocp/goterm-control/internal/memory"
	"github.com/ngocp/goterm-control/internal/models"
	"github.com/ngocp/goterm-control/internal/msgqueue"
	"github.com/ngocp/goterm-control/internal/redact"
	"github.com/ngocp/goterm-control/internal/session"
	"github.com/ngocp/goterm-control/internal/storage"
	"github.com/ngocp/goterm-control/internal/titler"
	"github.com/ngocp/goterm-control/internal/tools"
	"github.com/ngocp/goterm-control/internal/trace"
	"github.com/ngocp/goterm-control/internal/transcript"
)

// Bot is the top-level Telegram bot.
type Bot struct {
	api       *tgbotapi.BotAPI
	handler   *Handler
	cfg       *config.Config
	sessions  *session.Manager
	engine    *execution.Engine
	queue     *msgqueue.Queue
	indicator *NameIndicator
	typing    *TypingIndicator
	// stopSweeper ends the session housekeeping loop (rotation.go).
	stopSweeper context.CancelFunc
}

// Handler exposes the turn engine so the gateway can run dashboard messages
// through the same path as Telegram messages (see Handler.RunTurn).
func (b *Bot) Handler() *Handler { return b.handler }

// Username is the @name of the bot this agent answers on, without the @.
//
// Each agent here has its own bot, so "message this one privately" is a
// different chat per agent. The dashboard needs the name to link to it, and the
// only place it is reliably known is here — config holds a token.
func (b *Bot) Username() string {
	if b == nil || b.api == nil {
		return ""
	}
	return b.api.Self.UserName
}

// Memory is this agent's own MEMORY.md and daily notes.
//
// Exposed because the task runner needs the same one. A second Manager built
// from the same config would read the same files, but Bootstrap would run
// twice and a later change to how one is configured would silently apply to
// only one lane.
func (b *Bot) Memory() *memory.Manager {
	if b == nil || b.handler == nil {
		return nil
	}
	return b.handler.memory
}

// Notify sends a message the gateway composed on its own initiative — a
// schedule's result, a failure alert — to the people the config trusts. There
// is no conversation to answer into, so the recipients are
// security.allowed_user_ids (a private Telegram chat id equals the user id),
// not whoever wrote last. With no allow-list there is nobody to tell; the line
// goes to the log instead of to every stranger who ever messaged the bot.
// Notify pushes an unsolicited line to the owner, and reports whether it got
// there.
//
// The error matters to exactly one caller: the reporter claims a delivery
// before sending it, so a send that fails silently becomes a result nobody ever
// sees. Everything else may ignore it.
func (b *Bot) Notify(text string) error {
	if b == nil || b.handler == nil {
		log.Printf("notify (no bot): %s", text)
		return fmt.Errorf("bot: no telegram bot to deliver through")
	}
	ids := b.cfg.Security.AllowedUserIDs
	if len(ids) == 0 {
		log.Printf("notify (no allowed_user_ids to deliver to): %s", text)
		return fmt.Errorf("bot: no allowed_user_ids to deliver to")
	}
	var firstErr error
	for _, id := range ids {
		if _, err := b.handler.sendTextErr(id, text); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// New creates and initialises the bot. db and sessions are shared with the
// gateway so label renames and turn counters are visible to the dashboard
// immediately (two managers on one SQLite file would clobber each other).
// NewChatClient builds the CLI chat backend named by cfg.Provider. Both keep
// their own conversation state (claude session / codex thread); the session row
// records which one owns the stored id.
//
// Exported because the task runner needs its own client: it executes queued
// work in isolated sessions, alongside whatever the bot is chatting about.
func NewChatClient(cfg *config.Config, executor *tools.Executor) chat.Client {
	return NewChatClientWithPool(cfg, executor, nil)
}

// TitleBackend picks the one-shot backend that names sessions, and the model
// it should use.
//
// Two call sites had grown the same switch, and both ended in "anything else
// is claude" — which after opencode meant an agent deliberately moved off
// claude still spent claude's quota naming its sessions, on a machine where
// claude happens to be installed, and would simply fail on one where it is not.
//
// A direct Anthropic key still wins when there is one: it is cheaper and
// faster than a CLI subprocess for eight words. Otherwise the answer comes
// from the registry, and a backend with no titler registered returns nil —
// which titler.Title already treats as "skip", the honest outcome for a
// nicety that cannot be produced.
func TitleBackend(cfg *config.Config, resolver *models.Resolver) (agent.ModelProvider, string) {
	titleModel := resolver.Default()
	if strings.HasPrefix(cfg.Claude.APIKey, "sk-ant-api") && modelAPI(cfg) == models.APIClaudeCLI {
		if m := resolver.Lookup("haiku"); m != nil {
			titleModel = m.ID
		}
		return anthropicClient.New(cfg.Claude.APIKey), titleModel
	}
	p, m := CLIOneShot(cfg, resolver)
	if p == nil {
		log.Printf("titler: no one-shot backend for %s — sessions keep their default names", modelAPI(cfg))
		return nil, titleModel
	}
	return p, m
}

// CLIOneShot is a one-shot text backend through the agent's own CLI (claude
// or codex), never a direct API key: it is served by the same login and pool
// as the agent's turns. The model is haiku on the claude CLI, the agent's
// default elsewhere. nil when the agent's CLI has no one-shot backend.
func CLIOneShot(cfg *config.Config, resolver *models.Resolver) (agent.ModelProvider, string) {
	model := resolver.Default()
	api := modelAPI(cfg)
	p := chat.ResolveTitler(api, chat.Deps{Workspace: cfg.Claude.Workspace, SettingSources: cfg.Claude.SettingSources})
	if p == nil {
		return nil, model
	}
	if api == models.APIClaudeCLI {
		if m := resolver.Lookup("haiku"); m != nil {
			model = m.ID
		}
	}
	return p, model
}

// modelAPI is the protocol this agent's default model speaks, which is what
// decides the backend. config.Validate has already checked that it agrees with
// cfg.Provider, so by the time anything calls this the two cannot disagree.
func modelAPI(cfg *config.Config) models.ModelAPI {
	want := cfg.Models.Default
	if want == "" {
		want = cfg.Claude.Model
	}
	if m := models.NewResolver(want, cfg.Models.Custom).Lookup(want); m != nil {
		return m.API
	}
	return models.APIClaudeCLI
}

// NewChatClientWithPool is NewChatClient with a credential pool attached. A
// nil or empty pool leaves the client running on the ambient credentials,
// which is what every install without an `accounts:` section does.
func NewChatClientWithPool(cfg *config.Config, executor *tools.Executor, pool *credentials.Pool) chat.Client {
	api := modelAPI(cfg)
	// Skills are read on every turn rather than baked in here. Attaching one
	// to an agent has to take effect on its next turn: a toolkit you can only
	// change by restarting the gateway is not a toolkit anybody edits.
	//
	// Two roots, because there are two kinds. The agent's own skills follow it
	// between projects; a project's or a repo's skills belong to the work and
	// apply only while the turn is inside it.
	workspace := cfg.Claude.Workspace
	c, err := chat.Resolve(api, chat.Deps{
		SystemPrompt: cfg.Claude.SystemPrompt,
		SystemExtra:  func(turn string) string { return SkillIndex(workspace, turn) + fsguard.PromptNote() },
		// The approval gate rides in the same kit: with rules configured,
		// every turn's shell commands pass it first (internal/approvals).
		Plugins: func(turn string) *plugins.Kit {
			return approvals.Guard(plugins.Load(workspace, turn), approvals.Policy{
				Rules: cfg.Security.Approvals.Rules, TTL: cfg.Security.Approvals.TTLMinutes,
				DB: cfg.Coord.Path,
			})
		},
		Workspace:      workspace,
		Executor:       executor,
		Pool:           pool,
		SettingSources: cfg.Claude.SettingSources,
		Effort:         cfg.Claude.Effort,

		DisallowedTools:    cfg.Claude.DisallowedTools,
		BashOutputMaxChars: cfg.Claude.BashOutputMaxChars,
		ExploreModel:       cfg.Claude.ExploreModel,
	})
	if err != nil {
		// Unreachable through config, which validates against the same
		// registry. Reachable by a caller passing a hand-built Config, and
		// then loud is the only safe answer: the old code fell back to claude
		// here, so an agent could report one backend and run another.
		panic(err)
	}
	return c
}

// botPool is the pool the bot's turns run on: the one it was given, or, with
// none, its own from config. Split out of NewWithPool, which needs a live
// Telegram token, so the sharing can be tested.
func botPool(cfg *config.Config, given *credentials.Pool) (*credentials.Pool, error) {
	if given != nil {
		return given, nil
	}
	pool, err := PoolFromConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("accounts: %w", err)
	}
	if !pool.Empty() {
		log.Printf("bot: credential pool for %s: %s", cfg.Provider, strings.Join(pool.Names(), ", "))
	}
	return pool, nil
}

// PoolFromConfig builds this agent's credential pool from config. Accounts for
// the other backend are ignored: an agent runs one CLI, and a codex login is
// unreadable by claude.
func PoolFromConfig(cfg *config.Config) (*credentials.Pool, error) {
	pools, err := PoolsFromConfig(cfg)
	if err != nil {
		return nil, err
	}
	// The other providers' pools are not handed to anyone: release what
	// they opened (the shared credential state) rather than leak it.
	for provider, p := range pools {
		if provider != cfg.Provider {
			p.Close()
		}
	}
	return pools[cfg.Provider], nil
}

// PoolsFromConfig builds one pool per provider named in accounts.pool, plus an
// empty one for this agent's own provider so callers never get a nil.
//
// The single-pool version silently dropped every account belonging to another
// backend — fine while an agent could only ever be one of two things, a trap
// once a machine runs three agents on three CLIs and someone lists all their
// logins in one file and wonders why half are ignored.
func PoolsFromConfig(cfg *config.Config) (map[string]*credentials.Pool, error) {
	byProvider := map[string][]credentials.Account{cfg.Provider: nil}
	for _, a := range cfg.Accounts.Pool {
		provider := a.Provider
		if provider == "" {
			provider = cfg.Provider
		}
		byProvider[provider] = append(byProvider[provider], credentials.Account{
			Name:          a.Name,
			Provider:      provider,
			ConfigDir:     a.ConfigDir,
			APIKey:        a.APIKey,
			APIKeyEnv:     a.APIKeyEnv,
			OAuthToken:    a.OAuthToken,
			OAuthTokenEnv: a.OAuthTokenEnv,
			NoRotate:      a.Rotate != nil && !*a.Rotate,
		})
	}
	cooldown := time.Duration(cfg.Accounts.CooldownMinutes) * time.Minute
	coordPath := cfg.Coord.Path
	if coordPath == "" {
		coordPath = coord.DefaultPath()
	}
	store := credentials.OpenTokenStore(coordPath)
	out := make(map[string]*credentials.Pool, len(byProvider))
	for provider, accts := range byProvider {
		// One store. config.yaml's accounts move into it (once; kept for
		// this agent only, as before) and come back through it below. What
		// it cannot hold — a secret read from an env var — stays here.
		if rest, moved, dropped, err := store.AdoptReport(provider, cfg.Agent.ID, accts); err != nil {
			log.Printf("credentials: could not move %s accounts from config.yaml into the credential store: %v", provider, err)
			accts = withoutLogins(accts)
		} else {
			if len(moved) > 0 {
				log.Printf("credentials: moved %v from config.yaml into the credential store — accounts.pool in config.yaml can be deleted", moved)
			}
			if len(dropped) > 0 {
				log.Printf("credentials: %v in config.yaml are CLI logins, which are no longer part of a pool — add a setup-token (claude setup-token) or an API key instead", dropped)
			}
			accts = rest
		}
		p, err := credentials.NewPool(provider, accts, cooldown)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", provider, err)
		}
		p.SetRotateEvery(cfg.Accounts.RotateEvery)
		p.SetAgent(cfg.Agent.ID)
		// Tokens added from the dashboard (Admin → Accounts) join the pool
		// and are re-read whenever that file changes.
		p.AttachStore(store)
		// Cooldowns and load are shared with the other agents on this
		// machine: a cap one of them hits benches the token for all, and a
		// new run starts on the token they have used least. Without the
		// file the pool still works, on what this agent alone has seen.
		if sh, err := credentials.OpenShared(credentials.SharedStatePath(coordPath), cfg.Agent.ID); err != nil {
			log.Printf("credentials: shared state unavailable, running on local state only: %v", err)
		} else {
			p.AttachShared(sh)
		}
		out[provider] = p
	}
	return out, nil
}

// withoutLogins drops config accounts that are only a CLI login (a config
// dir and no secret): logins are not part of a pool any more.
func withoutLogins(accts []credentials.Account) []credentials.Account {
	out := accts[:0:0]
	for _, a := range accts {
		if a.OAuthToken == "" && a.OAuthTokenEnv == "" && a.APIKey == "" && a.APIKeyEnv == "" {
			continue
		}
		out = append(out, a)
	}
	return out
}

func New(cfg *config.Config, db *storage.DB, coordDB *coord.DB, sessions *session.Manager) (*Bot, error) {
	return NewWithPool(cfg, db, coordDB, sessions, nil)
}

// NewWithPool is New with the agent's credential pool handed in.
//
// The gateway builds one pool and must give this one to the bot. A second
// pool built here is a second rotation: chat and @mention turns counted on
// one, task-runner turns on the other, so rotate_every was never what it
// said, a token capped on one side kept being picked by the other, and
// `bomclaw accounts` (which reads the gateway's) never saw a chat turn.
// That is what ran from #243 until this fix. A nil pool builds one from
// config, for callers with nobody to share with (cmd/goterm).
func NewWithPool(cfg *config.Config, db *storage.DB, coordDB *coord.DB, sessions *session.Manager, pool *credentials.Pool) (*Bot, error) {
	// The library logs a failed poll with its URL, and the URL holds the
	// bot's token.
	_ = tgbotapi.SetLogger(log.New(redact.Writer(os.Stderr), "", log.LstdFlags))
	endpoint := tgbotapi.APIEndpoint
	if cfg.Telegram.APIEndpoint != "" {
		endpoint = cfg.Telegram.APIEndpoint
	}
	api, err := tgbotapi.NewBotAPIWithAPIEndpoint(cfg.Telegram.Token, endpoint)
	if err != nil {
		return nil, err
	}
	api.Debug = false
	log.Printf("bot: logged in as @%s", api.Self.UserName)

	// Register commands with Telegram menu
	commands := tgbotapi.NewSetMyCommands(
		tgbotapi.BotCommand{Command: "start", Description: "Show welcome message and help"},
		tgbotapi.BotCommand{Command: "sessions", Description: "List and switch sessions"},
		tgbotapi.BotCommand{Command: "new", Description: "Start a new conversation"},
		tgbotapi.BotCommand{Command: "reset", Description: "Clear current session"},
		tgbotapi.BotCommand{Command: "status", Description: "Show session info"},
		tgbotapi.BotCommand{Command: "goal", Description: "Work until a condition holds (/goal <condition>, /goal, /goal clear)"},
		tgbotapi.BotCommand{Command: "models", Description: "List available models"},
		tgbotapi.BotCommand{Command: "model", Description: "Switch model (e.g. /model sonnet)"},
		tgbotapi.BotCommand{Command: "memory", Description: "Show persistent memory"},
		tgbotapi.BotCommand{Command: "remember", Description: "Save a note to memory"},
		tgbotapi.BotCommand{Command: "waiting", Description: "What the agents are waiting on you for"},
		tgbotapi.BotCommand{Command: "cancel", Description: "Cancel current request"},
	)
	if _, err := api.Request(commands); err != nil {
		log.Printf("bot: warning: failed to set commands menu: %v", err)
	}

	// Name indicator (loading animation via setMyName)
	indicator := NewNameIndicator(api, cfg.Telegram.Indicator)

	// Typing indicator (sendChatAction keepalive loop per chat)
	execTTL := time.Duration(cfg.Claude.ExecutionTimeout) * time.Minute
	if execTTL <= 0 {
		execTTL = 6 * time.Hour // no turn limit: keep "typing…" up for long turns; Stop ends it anyway
	}
	typing := NewTypingIndicator(api, cfg.Telegram.Indicator, execTTL)

	executor := tools.New(tools.ExecutorConfig{
		ShellTimeout:   cfg.Tools.ShellTimeout,
		MaxOutputBytes: cfg.Tools.MaxOutputBytes,
		AllowedPaths:   cfg.Tools.AllowedPaths,
	})

	// Transcript writer (JSONL audit trail — kept alongside SQLite)
	transcriptWriter := transcript.NewWriter(filepath.Join(cfg.Session.DataDir, "transcripts"))

	// Model resolver — builtin Claude models + custom models from config
	resolver := models.NewResolver(cfg.Models.Default, cfg.Models.Custom)
	defaultModel := resolver.Resolve(0)
	if defaultModel != nil {
		log.Printf("bot: default model=%s (%s)", defaultModel.ID, defaultModel.Name)
	}

	// Trace recorder — writes the run tree to the shared coordination database.
	// Nil coordDB (coord disabled) yields a nil recorder, which is a no-op.
	rec := trace.New(coordDB, cfg.Agent.ID)

	pool, err = botPool(cfg, pool)
	if err != nil {
		return nil, err
	}
	llm := NewChatClientWithPool(cfg, executor, pool)

	// Message store (SQLite — conversation history)
	messageStore := storage.NewMessageStore(db)

	// Execution engine
	// And the machine's limit, shared with every other gateway through
	// coord.db: three gateways at 3 turns each, plus their task lanes, had
	// no cap together. With that limit in place it is what keeps the machine
	// out of swap, so this gateway's own cap follows it: a fixed 3 held 16
	// people to five rounds on an 8 GB VPS with 19 slots free.
	machine := 0
	if coordDB != nil {
		machine = coord.MachineTurnSlots(cfg.Turns.MachineMax)
	}
	local := cfg.Turns.PerAgentMax(machine)
	engine := execution.NewEngine(execution.Hooks{}, local)
	if machine > 0 {
		engine.SetGate(&coord.TurnGate{DB: coordDB, Agent: cfg.Agent.ID, Max: machine})
		log.Printf("bot: machine-wide turn slots: %d, this agent up to %d", machine, local)
	}

	// Persistent memory (openclaw pattern) — markdown files in the workspace
	// that the Claude CLI reads/writes with its own tools.
	memManager := memory.NewManager(memory.Config{
		Enabled:             cfg.Memory.Enabled,
		Dir:                 cfg.Memory.Dir,
		Inject:              cfg.Memory.Inject,
		MaxFileChars:        cfg.Memory.MaxFileChars,
		MaxTotalChars:       cfg.Memory.MaxTotalChars,
		FlushPrompt:         cfg.Memory.Flush.Prompt,
		SoftThresholdTokens: cfg.Memory.Flush.SoftThresholdTokens,
		FlushTimeout:        time.Duration(cfg.Memory.Flush.TimeoutSeconds) * time.Second,
	})
	if memManager.Enabled() {
		if err := memManager.Bootstrap(); err != nil {
			log.Printf("bot: warning: memory bootstrap failed: %v", err)
		} else {
			log.Printf("bot: memory enabled (dir=%s)", cfg.Memory.Dir)
		}
	}

	titleProvider, titleModel := TitleBackend(cfg, resolver)
	sessionTitler := titler.New(titleProvider, titleModel)

	// Build handler first (queue needs handler.executeMessage as callback)
	handler := &Handler{
		bot:              api,
		sessions:         sessions,
		llm:              llm,
		cfg:              cfg,
		engine:           engine,
		transcript:       transcriptWriter,
		messages:         messageStore,
		resolver:         resolver,
		memory:           memManager,
		titler:           sessionTitler,
		trace:            rec,
		agentID:          cfg.Agent.ID,
		coord:            coordDB,
		approvalRequests: make(map[string]chan bool),
		indicator:        indicator,
		typing:           typing,
	}

	// Message queue: debounce 800ms + collect while busy
	queue := msgqueue.New(800*time.Millisecond, handler.executeMessage)
	// A message that arrives mid-turn goes into the turn when the backend can
	// take it, and says so; otherwise it waits, and says that.
	queue.OnBusy(handler.steerFromTelegram, handler.queuedFromTelegram)
	handler.queue = queue

	// Goals outlive the process that ran them (goal.go): load what the last
	// one left, and tell the owner which goals a restart cut off.
	interrupted := handler.SetGoalStore(storage.NewGoalStore(db))
	handler.SetGate(func(command string) (string, bool) {
		r, gated := approvals.Matching(cfg.Security.Approvals.Rules, command)
		return r.Name, gated
	})
	if len(interrupted) > 0 {
		go handler.announceInterruptedGoals(interrupted, cfg.Security.AllowedUserIDs)
	}

	// Session housekeeping in the quiet moments (rotation.go). The owner's
	// private chats are known up front — a private chat's id is the user's —
	// so the first message after a restart need not be the one that pays for
	// yesterday's flush.
	sweepCtx, stopSweeper := context.WithCancel(context.Background())
	handler.StartSweeper(sweepCtx, cfg.Security.AllowedUserIDs)

	return &Bot{
		api:         api,
		handler:     handler,
		cfg:         cfg,
		sessions:    sessions,
		engine:      engine,
		queue:       queue,
		indicator:   indicator,
		typing:      typing,
		stopSweeper: stopSweeper,
	}, nil
}

// Sessions exposes the bot's live session manager (read-only use: the
// gateway status RPC reports in-flight run info from it).
func (b *Bot) Sessions() *session.Manager {
	return b.sessions
}

// Run starts the long-polling loop. Blocks until ctx is done.
func (b *Bot) Run() {
	u := tgbotapi.NewUpdate(0)
	u.Timeout = b.cfg.Telegram.Timeout

	updates := b.api.GetUpdatesChan(u)

	log.Printf("bot: listening for updates (timeout=%ds)...", b.cfg.Telegram.Timeout)

	for update := range updates {
		go b.handler.Handle(update)
	}
}

// Shutdown performs graceful cleanup.
//
// The CLI children go first, and before engine.Close: a turn still running is
// blocked on reading its child's stdout, so killing the child is what lets the
// engine drain instead of waiting out a process that has no reason left to
// finish. Leaving them alive is what produced the Telegram conflict this
// repo's CLAUDE.md documents — an orphaned `claude -p --resume` keeps the long
// poll, and the next gateway to start is refused by a bot it cannot see.
func (b *Bot) Shutdown() {
	if b.stopSweeper != nil {
		b.stopSweeper() // no housekeeping turn may start on the way down
	}
	if n := execution.KillSpawned(); n > 0 {
		log.Printf("bot: killed %d CLI process group(s) still running", n)
	}
	b.typing.Close()
	b.indicator.Close()
	b.queue.Close()
	b.engine.Close()
	b.sessions.SaveNow()
	log.Println("bot: shutdown complete")
}

// SkillIndex is the toolkit in front of THIS turn: the agent's own skills, plus
// whatever the directory it is working in carries.
//
// Two roots rather than one because the two are different kinds of knowledge.
// An agent's skills are about this machine and follow the agent everywhere. A
// project's — or a source repo's — are about that work: how it is deployed,
// what its migrations trip over. Carrying the second set into a turn on a
// different project would be handing the agent a deploy procedure for something
// it is not touching.
//
// The turn's directory wins a name collision: the project's way of doing a
// thing beats the general one, which is the only reason to have both.
//
// Errors are logged and swallowed. A broken skills folder must not take the
// agent's turn down with it — it can still do everything it could before skills
// existed.
func SkillIndex(agentWorkspace, turnWorkspace string) string {
	// Every skill is a plugin now (a bare skill folder is one with a single
	// contribution), so this is the plugin kit's prompt: the same skill index
	// as before, plus what code-carrying plugins bring and which are waiting.
	return plugins.Load(agentWorkspace, turnWorkspace).Prompt()
}
