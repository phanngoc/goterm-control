package config

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/approvals"
	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/models"

	// Imported for their init(): each registers itself as a chat backend.
	// Validate asks the registry which backends exist, so a package that used
	// config without importing a provider would find it empty and reject every
	// valid config. Registration belongs next to the code that depends on it,
	// not left to whoever happens to import a provider for another reason.
	_ "github.com/ngocp/goterm-control/internal/claude"
	_ "github.com/ngocp/goterm-control/internal/codex"
	_ "github.com/ngocp/goterm-control/internal/opencode"
	"gopkg.in/yaml.v3"
)

type Config struct {
	// Provider selects the CLI backend that answers messages:
	// "claude" (Claude Code CLI, default) or "codex" (OpenAI Codex CLI).
	// Each has its own auth; see docs/design/shared-agent-memory.md §13 Q1.
	Provider string `yaml:"provider"`

	// Agent identifies this gateway process in the shared coordination
	// database — traces, tasks and inter-agent messages are all keyed by it.
	Agent AgentConfig `yaml:"agent"`

	// Coord configures the database shared by every agent on this machine.
	Coord CoordConfig `yaml:"coord"`

	// Tasks controls whether this agent picks up work its peers queued.
	Tasks TasksConfig `yaml:"tasks"`
	Turns TurnsConfig `yaml:"turns"`

	// Schedules controls the scheduler loop that fires timed work from the
	// shared database. Off until enabled, like everything that spends tokens
	// or runs commands without a person typing.
	Schedules SchedulesConfig `yaml:"schedules"`

	// Heartbeat is this agent's periodic look at its own scratchpad. Off until
	// enabled; needs schedules.enabled and tasks.auto_claim on this gateway.
	Heartbeat HeartbeatConfig `yaml:"heartbeat"`

	Telegram TelegramConfig `yaml:"telegram"`
	Claude   ClaudeConfig   `yaml:"claude"`
	Models   ModelsConfig   `yaml:"models"`
	Security SecurityConfig `yaml:"security"`
	Tools    ToolsConfig    `yaml:"tools"`
	Session  SessionConfig  `yaml:"session"`
	Memory   MemoryConfig   `yaml:"memory"`
	Gateway  GatewayConfig  `yaml:"gateway"`
	Browser  BrowserConfig  `yaml:"browser"`
	Accounts AccountsConfig `yaml:"accounts"`

	// Router picks the model per turn so customers only see credit
	// (internal/router). Sandbox isolates a workspace's turns (internal/egress,
	// internal/fsguard).
	Router  RouterConfig  `yaml:"router"`
	Sandbox SandboxConfig `yaml:"sandbox"`

	// Plugins: how a turn picks its plugins (internal/plugins).
	Plugins PluginsConfig `yaml:"plugins"`
}

// PluginsConfig configures internal/plugins.
type PluginsConfig struct {
	// ProjectScoped: a turn loads the core plugins, what its project's repo
	// brings, what its bomclaw.json "plugins" declares and what the agent
	// marked global — the rest is listed as available, not loaded
	// (plans/plugin-theo-du-an.md §3). Off by default: every plugin of the
	// agent loads in every turn, as before. Turning it off again is the way
	// back.
	ProjectScoped bool `yaml:"project_scoped"`
}

// RouterConfig configures internal/router.
type RouterConfig struct {
	// Mode for customer workspaces: on (default) | shadow | off.
	Mode string `yaml:"mode"`
	// InternalMode for the operator's own workspace and chats: shadow
	// (default) | on | off.
	InternalMode string `yaml:"internal_mode"`
	// Models per tier; empty keeps the router's defaults (Haiku 5.5, Sonnet
	// 5.5, Opus 5.6).
	T0 string `yaml:"t0"`
	T1 string `yaml:"t1"`
	T2 string `yaml:"t2"`
	// Classifier asks the T0 model to sort a message the rules are unsure
	// about. Off by default: a CLI one-shot adds seconds to the turn.
	Classifier bool `yaml:"classifier"`
}

// SandboxConfig configures the isolation of customer workspaces' turns.
type SandboxConfig struct {
	// Enabled turns the sandbox on for every workspace that is not the
	// operator's own. Off until the host is set up for it (docs/sandbox.md).
	Enabled bool `yaml:"enabled"`
	// Root holds one directory per workspace: <root>/<workspace>/projects
	// and <root>/<workspace>/home. Default /srv/bomclaw/ws.
	Root string `yaml:"root"`
	// AllowDomains is every workspace's egress allowlist on top of the model
	// API. Wildcards: "*.github.com".
	AllowDomains []string `yaml:"allow_domains"`
	// MemoryMB and CPUPercent are one turn's cgroup limits (Linux).
	MemoryMB   int `yaml:"memory_mb"`
	CPUPercent int `yaml:"cpu_percent"`
	// UIDBase: workspace N's turns run as uid UIDBase+N on Linux (0 = run as
	// the gateway's own user; namespaces still apply).
	UIDBase int `yaml:"uid_base"`
}

// AgentConfig names this agent. Two agents on one machine MUST NOT share an
// id: it is the primary key in the shared agents table and the addressee for
// task assignment and inter-agent messages.
type AgentConfig struct {
	ID     string `yaml:"id"`      // default "bomclaw"
	Name   string `yaml:"name"`    // display name for the admin page
	WSAddr string `yaml:"ws_addr"` // how a peer agent reaches this one
}

// CoordConfig configures the shared coordination database (traces, tasks,
// inter-agent messages). Separate from session.data_dir on purpose: session
// tables carry the write volume of a live conversation, coordination data is
// low volume and worthless unless every agent sees the same rows.
type CoordConfig struct {
	// Enabled is a pointer so an absent key means "on" while an explicit
	// `enabled: false` still turns it off — a plain bool cannot tell those apart.
	Enabled      *bool  `yaml:"enabled"`
	Path         string `yaml:"path"`          // default ~/.goterm-shared/data/coord.db
	NotesFile    string `yaml:"notes_file"`    // default ~/goterm-shared/NOTES.md
	ArtifactsDir string `yaml:"artifacts_dir"` // default ~/goterm-shared/artifacts
	// ProjectsDir is where a channel's project folder is created; default
	// ~/goterm-projects. Outside any agent's own workspace on purpose: a
	// project belongs to everyone working on it.
	ProjectsDir string `yaml:"projects_dir"`
	// RunsDir is where a task tree with no project does its work; default
	// ~/goterm-shared/runs. One folder per context, shared by every agent
	// carrying a piece of that tree — see coord/runspace.go.
	RunsDir            string `yaml:"runs_dir"`
	TraceRetentionDays int    `yaml:"trace_retention_days"` // default 7; 0 disables the purge

	// ArtifactRetentionDays is how long the work product of a FINISHED task
	// tree is kept (default 30; 0 disables). Deliberately not the same number
	// as traces: a trace answers "how did that run go", which stops mattering
	// within the week, while an artifact is the thing the run produced. Tying
	// them together means one of the two is always wrong. kind=document is
	// never purged.
	ArtifactRetentionDays int `yaml:"artifact_retention_days"`

	// ReplyToMentions is whether being named in a channel makes this agent run
	// a turn and answer. Pointer for the same reason as Enabled: absent means
	// on. Turning it off leaves the room readable and the mention recorded —
	// only the answering stops, which is what an agent kept for scheduled work
	// alone wants.
	ReplyToMentions *bool `yaml:"reply_to_mentions"`
}

// AnswersMentions reports whether a mention of this agent becomes a chat turn.
func (c CoordConfig) AnswersMentions() bool { return c.ReplyToMentions == nil || *c.ReplyToMentions }

// IsEnabled reports whether the shared coordination database should be opened.
func (c CoordConfig) IsEnabled() bool { return c.Enabled == nil || *c.Enabled }

// TasksConfig controls the shared task queue from this agent's side.
//
// AutoClaim defaults to OFF and should stay off unless the agent is meant to
// act unattended: a claimed task is executed with the same machine access the
// chat backend has, and nobody is watching when it runs.
// TurnsConfig limits agent turns across the whole machine (coord turn slots).
type TurnsConfig struct {
	// MachineMax is how many turns every gateway on this machine runs at
	// once, together. 0 (default) = derived from the machine's memory
	// (coord.AutoTurnSlots); negative = no machine-wide limit.
	MachineMax int `yaml:"machine_max"`
	// PerAgent is how many chat turns this gateway runs at once. 0 (default)
	// = as many as the machine-wide limit allows, or 3 when there is none.
	PerAgent int `yaml:"per_agent"`
	// RoomParallel is how many room threads one agent answers at once. A
	// turn has no time limit, so a long one would otherwise hold up every
	// other thread that names the agent; with this, threads run side by side
	// and only this many at a time, so an agent named in twenty threads does
	// not take every slot on the machine. The owner's Direct room is not
	// counted. 0 (default) = 4.
	RoomParallel int `yaml:"room_parallel"`
	// StallNoticeMinutes is how long a turn may stream nothing and use next
	// to no CPU before its card says "⚠️ N phút không có tiến độ — bấm ■
	// Dừng nếu treo" and the Infra page raises a turn_stalled alert. Nothing
	// is killed (owner, 2026-12-25): a person decides with ■ Dừng. 0
	// (default) = 30; negative = never.
	StallNoticeMinutes int `yaml:"stall_notice_minutes"`
}

// DefaultStallNotice is turns.stall_notice_minutes when the config says
// nothing.
const DefaultStallNotice = 30 * time.Minute

// StallNotice resolves StallNoticeMinutes; 0 means never.
func (t TurnsConfig) StallNotice() time.Duration {
	switch {
	case t.StallNoticeMinutes < 0:
		return 0
	case t.StallNoticeMinutes == 0:
		return DefaultStallNotice
	}
	return time.Duration(t.StallNoticeMinutes) * time.Minute
}

// DefaultRoomParallel is turns.room_parallel when the config says nothing
// (owner, 2026-12-25).
const DefaultRoomParallel = 4

// RoomParallelMax resolves RoomParallel.
func (t TurnsConfig) RoomParallelMax() int {
	if t.RoomParallel > 0 {
		return t.RoomParallel
	}
	return DefaultRoomParallel
}

// PerAgentMax resolves PerAgent against the machine's slot count (0 = no
// machine-wide limit).
func (t TurnsConfig) PerAgentMax(machine int) int {
	switch {
	case t.PerAgent > 0:
		return t.PerAgent
	case machine > 0:
		return machine
	default:
		return 3
	}
}

type TasksConfig struct {
	AutoClaim           bool `yaml:"auto_claim"`
	PollIntervalSeconds int  `yaml:"poll_interval_seconds"` // default 60
	TimeoutMinutes      int  `yaml:"timeout_minutes"`       // cap on one task run; 0 (default) = no cap
	Concurrency         int  `yaml:"concurrency"`           // default 1: tasks run at once (chat has its own lane)

	// MaxPerContext caps how many tasks one tree may hold, finished ones
	// included (default 50). MaxOpenChildren and MaxDepth are local caps and
	// cannot see the size of the tree they are building between them.
	MaxPerContext int `yaml:"max_per_context"`

	// RunsPerGoal caps how many runs one task tree may cost before it stops to
	// ask a person. Absent means 40; a negative number removes the ceiling.
	// (Not "0 disables": absent and explicitly-zero are the same value in YAML
	// for an int, and a config that reads as "no budget" when someone simply
	// did not write the key is the wrong way round for a spend limit.)
	//
	// Every other ceiling is per task
	// (attempts, continuations) or on the shape of the tree (open children,
	// depth, task count), and none of them can see a goal that keeps splitting
	// with every split legal.
	//
	// Forty is measured, not guessed: the heaviest tree this machine has ever
	// run took 11 runs and the average is 2.2, so it is roughly four times the
	// worst case observed. It also matters more than it looks — three agents
	// here share one quota, so fanning out divides capacity rather than
	// multiplying it.
	RunsPerGoal int `yaml:"runs_per_goal"`

	// VerifyGoals asks a peer that did not do the work to read a finished goal
	// against its criteria, and opens follow-up work when it falls short.
	// Default false: it costs one model turn per goal.
	//
	// It only ever applies to goals that HAVE criteria, so on a machine where
	// nobody writes any it costs nothing and does nothing.
	VerifyGoals bool `yaml:"verify_goals"`

	// RemindAfterHours asks once more about a task that has waited on a person
	// this long without an answer. 0 uses the default of 6; a negative value
	// turns reminders off. One reminder per wait, never a series: a question
	// worth asking is worth asking twice, and nagging is how a person learns
	// to stop reading.
	RemindAfterHours int `yaml:"remind_after_hours"`

	// GoalExtensions is how many further budgets a goal may grant itself while
	// its last round still produced something (default 3; set it to -1 to turn
	// extending off and make the base budget the whole budget).
	//
	// The budget exists because three agents share one quota. What is worth
	// stopping is a goal going in circles, not a goal that is working and
	// happens to be long — stopping a healthy tree overnight costs a night for
	// nothing, and running while nobody is watching is the point.
	GoalExtensions int `yaml:"goal_extensions"`
}

// SchedulesConfig tunes the scheduler (docs/design/scheduling-and-long-tasks.md
// §5.5). Every gateway on the machine may run it: firing is a compare-and-set
// on the shared row, so two loops never fire one schedule twice.
type SchedulesConfig struct {
	Enabled               bool `yaml:"enabled"`
	TickSeconds           int  `yaml:"tick_seconds"`            // default 30
	CommandTimeoutSeconds int  `yaml:"command_timeout_seconds"` // default 60; a payload's timeout_s overrides
	RunRetentionDays      int  `yaml:"run_retention_days"`      // default 30; finished schedule_runs older than this are purged
}

// HeartbeatConfig (docs/design/scheduling-and-long-tasks.md §5.6). The
// heartbeat is a system-owned schedule: it fires only when the scratchpad is
// non-empty, the agent is idle and the clock is inside active_hours, and a
// look that finds nothing (NO_REPLY) is delivered to nobody.
type HeartbeatConfig struct {
	Enabled     bool   `yaml:"enabled"`
	Every       string `yaml:"every"`        // default "30m"
	ActiveHours string `yaml:"active_hours"` // "08:00-23:00"; "" = always; overnight ranges wrap
	TZ          string `yaml:"tz"`           // IANA zone; default: the machine's
}

// GatewayConfig holds gateway HTTP server settings.
// AccountsConfig is the pool of credentials this agent rotates sessions
// across. Leave `pool` empty and the agent runs on the ambient credentials,
// exactly as it did before this existed.
//
// Rotation is per SESSION, never per turn: both CLIs keep their session store
// inside the same directory as their credentials, so an account switch mid
// conversation would lose the conversation. See internal/credentials.
type AccountsConfig struct {
	CooldownMinutes int `yaml:"cooldown_minutes"` // skip an account this long after it reports a rate limit (default 15)
	// RotateEvery makes claude setup-token accounts take turns: each serves
	// this many turns (across every session), then the next one does. 0 keeps
	// them pinned per session like any other account. Tokens can rotate per
	// turn where logins cannot because a token is auth alone — the session
	// store stays the same, so a conversation continues on the next token.
	RotateEvery int             `yaml:"rotate_every"`
	Pool        []AccountConfig `yaml:"pool"`
}

// AccountConfig is one credential in the pool.
type AccountConfig struct {
	Name     string `yaml:"name"`     // required; sessions pin to it, so renaming one strands its sessions
	Provider string `yaml:"provider"` // "claude" | "codex"; defaults to the agent's provider

	// ConfigDir is the CLI's own config+session directory — CLAUDE_CONFIG_DIR
	// for claude, CODEX_HOME for codex. Each account needs a separate one,
	// logged in separately, or they are all the same identity.
	ConfigDir string `yaml:"config_dir"`

	// APIKey runs a claude account on a plain API key instead of the OAuth
	// subscription. APIKeyEnv names an environment variable to read it from,
	// so the secret need not sit in config.yaml.
	APIKey    string `yaml:"api_key"`
	APIKeyEnv string `yaml:"api_key_env"`

	// OAuthToken is a claude long-lived token from `claude setup-token`;
	// OAuthTokenEnv names the environment variable holding it, which keeps
	// the token out of config.yaml. Accounts with a token and the same
	// config_dir (usually none — the default store) rotate per turn when
	// rotate_every is set.
	OAuthToken    string `yaml:"oauth_token"`
	OAuthTokenEnv string `yaml:"oauth_token_env"`

	// Rotate is whether new sessions may land here on their own. Pointer so an
	// absent key means yes — every pool that exists today is a rotation and
	// must keep behaving like one. Set false for a login that should be used
	// only when named: a colleague's account belongs in the pool so it can be
	// chosen, and out of the rotation so it is never chosen for you.
	Rotate *bool `yaml:"rotate"`
}

// BrowserConfig groups browser control. Extension is the Browser Bridge: a
// Chrome extension in the user's own browser that the agent drives through the
// gateway (`bomclaw browser …`).
type BrowserConfig struct {
	Extension ExtensionConfig `yaml:"extension"`
}

// ExtensionConfig configures the /ext endpoint the Browser Bridge connects to.
type ExtensionConfig struct {
	Enabled            *bool    `yaml:"enabled"`              // default true
	Token              string   `yaml:"token"`                // pairing secret; empty = generated into <data_dir>/browser-bridge.token
	AllowEval          *bool    `yaml:"allow_eval"`           // default true; false removes `bomclaw browser eval`
	CallTimeoutSeconds int      `yaml:"call_timeout_seconds"` // default 30
	BlockedHosts       []string `yaml:"blocked_hosts"`        // sites the agent may never open; "*.example.com" allowed
	// RequireToken makes even a loopback extension present the pairing token.
	// Default false: a direct loopback connection is the user's own browser.
	// A tunnelled or proxied connection must present the token regardless.
	RequireToken bool `yaml:"require_token"`
	// Master is the gateway that holds the extension, e.g.
	// "http://127.0.0.1:18789" (agent 1). Set on every other agent: their
	// browser calls run through it, each in a tab group of its own, so one
	// extension serves all of them. Empty = this gateway holds the browser.
	Master string `yaml:"master"`
}

// IsEnabled treats an absent flag as on: the endpoint only ever talks to an
// extension holding the pairing token, so leaving it up costs nothing.
func (e ExtensionConfig) IsEnabled() bool { return e.Enabled == nil || *e.Enabled }

// EvalAllowed treats an absent flag as on, matching the managed Chrome tools.
func (e ExtensionConfig) EvalAllowed() bool { return e.AllowEval == nil || *e.AllowEval }

type GatewayConfig struct {
	Auth AuthConfig `yaml:"auth"`
}

// AuthConfig controls dashboard username/password authentication.
// MUST be enabled before exposing the gateway via a public tunnel — the
// dashboard RPC drives a bypassPermissions agent with full machine control.
type AuthConfig struct {
	Enabled         bool   `yaml:"enabled"`
	PublicHost      string `yaml:"public_host"`       // e.g. "bot.bomclaw.org" (WS Origin allowlist)
	SessionTTLHours int    `yaml:"session_ttl_hours"` // default 168 (7 days)
	// Signup is who may create an account: "invite" (default — only with an
	// invite link from a workspace owner/admin), "open" (anyone, each with a
	// workspace of their own) or "closed" (the operator makes accounts with
	// `bomclaw user create`). The first account of an install is always
	// allowed: it becomes the operator. See docs/workspaces.md.
	Signup string `yaml:"signup"`
	// EmailSignup lets anyone create an account with just an email and a
	// password, in every signup mode but "closed". Such an account belongs
	// to no workspace — it reaches no room and no bot — until the superadmin
	// approves it into one (Hệ thống → Phân quyền). Default on; false turns
	// it off.
	EmailSignup *bool `yaml:"email_signup"`
	// SelfServeWorkspaces lets a signed-in person start a workspace of their
	// own — the step after signing up — within what their plan allows
	// (coord/plans.go). It starts with the bots in WorkspaceBots; the operator
	// adds or removes others (bomclaw workspace add-agent / remove-agent).
	// one in. Default on; false keeps workspace creation the operator's, and
	// an email signup then waits for approval instead.
	SelfServeWorkspaces *bool `yaml:"self_serve_workspaces"`
	// WorkspaceBots are the machine's agents (gateways) a workspace someone
	// creates for themselves is also given. Unset means none: since coord
	// v36 every new workspace is made with an agent of its own (hosted,
	// coord/hostedagents.go), and the machine's agents stay in the
	// operator's workspace (owner decision 2026-12-10). Name some here only
	// to go back to the 2026-12-09 behaviour.
	WorkspaceBots *[]string `yaml:"workspace_bots"`
	// PublicURL is the address links in emails point at, e.g.
	// "https://bot.bomclaw.org". Default: https://<public_host>. Never taken
	// from a request's Host header — that would let anyone aim a reset email
	// at their own server.
	PublicURL string `yaml:"public_url"`
	// SMTP sends invite and password-reset emails. Without a host, invite
	// links are copied by hand and resets go through `bomclaw user reset-link`.
	SMTP SMTPConfig `yaml:"smtp"`
	// Google turns on "Sign in with Google" (OpenID Connect). The OAuth
	// client's redirect URI must be <public_url>/api/auth/google/callback.
	Google GoogleLoginConfig `yaml:"google"`
}

// GoogleLoginConfig is the OAuth client used for Google sign-in.
type GoogleLoginConfig struct {
	ClientID        string `yaml:"client_id"`
	ClientSecretEnv string `yaml:"client_secret_env"` // env var holding the secret
}

// SMTPConfig is the outgoing mail server for account emails.
type SMTPConfig struct {
	Host        string `yaml:"host"`
	Port        int    `yaml:"port"` // 587 STARTTLS (default) or 465 TLS
	Username    string `yaml:"username"`
	PasswordEnv string `yaml:"password_env"` // env var holding the password
	From        string `yaml:"from"`         // "BomClaw <bot@example.org>"
}

// BaseURL is where emailed links point, or "" when there is no public address.
func (a AuthConfig) BaseURL() string {
	if u := strings.TrimRight(strings.TrimSpace(a.PublicURL), "/"); u != "" {
		return u
	}
	if a.PublicHost != "" {
		return "https://" + a.PublicHost
	}
	return ""
}

// ClaudeConfig is kept for backward compatibility — the claude CLI subprocess config.
type ClaudeConfig struct {
	APIKey           string `yaml:"api_key"`
	Model            string `yaml:"model"` // default model ID
	MaxTokens        int    `yaml:"max_tokens"`
	SystemPrompt     string `yaml:"system_prompt"`
	Workspace        string `yaml:"workspace"`         // working directory for claude CLI subprocess
	ExecutionTimeout int    `yaml:"execution_timeout"` // minutes; max time for a single chat request. 0 (default) = no limit
	// GoalMaxTurns caps a /goal: after this many "not met yet" verdicts the
	// gateway stops the turn, clears the goal and hands it to a person.
	// The CLI has no cap of its own, and its judge cannot count turns, so a
	// cap written into the condition does nothing. Default 20.
	GoalMaxTurns int `yaml:"goal_max_turns"`
	// GoalTimeout bounds one /goal in a room thread, in minutes. 0 (default
	// since 2026-12-25) = no limit, like every other turn: a goal stops at
	// goal_max_turns, at the credit cap, or when a person stops it.
	GoalTimeout int `yaml:"goal_timeout"`
	// SettingSources is the CLI's --setting-sources: which Claude Code
	// settings files (and the CLAUDE.md beside them) an agent turn loads.
	// Default "project,local" — the workspace's and the project's own, and
	// not the user-level ones, which belong to whoever runs the gateway:
	// their personal CLAUDE.md, hooks and plugins have no business in front
	// of every agent turn (36k of 59k prompt tokens, when this was measured).
	// "user,project,local" restores the CLI's own default.
	SettingSources string `yaml:"setting_sources"`
	// Effort is the CLI's --effort (low | medium | high | xhigh | max) for
	// chat and task turns. Empty leaves the CLI's default. It used to arrive
	// through the user settings, silently; with those out of the turn it has
	// to be said here.
	Effort string `yaml:"effort"`
	// DisallowedTools are the CLI's own tools a turn is not offered. Default
	// DefaultDisallowedTools; an empty list ([]) offers them all.
	DisallowedTools []string `yaml:"disallowed_tools"`
	// BashOutputMaxChars is how much of a command's output goes into the
	// conversation; the CLI writes the whole of a longer one to a file and
	// names it. Default 10000, negative = the CLI's own limit.
	BashOutputMaxChars int `yaml:"bash_output_max_chars"`
	// IdleCompactMinutes and IdleCompactTokens: a conversation idle that long
	// and at least that big is compacted, once, before the provider's prompt
	// cache expires at 60 minutes (gateway/idlecompact.go). Default 50 and
	// 200000; negative minutes = never.
	IdleCompactMinutes int `yaml:"idle_compact_minutes"`
	IdleCompactTokens  int `yaml:"idle_compact_tokens"`
	// ExploreModel is the model the read-only Explore subagent runs on, in the
	// operator's own turns. Default DefaultExploreModel; "inherit" = the
	// conversation's. Never used where it would cost more than that one.
	ExploreModel string `yaml:"explore_model"`
}

// DefaultExploreModel: see internal/claude/explore.go for what was measured.
const DefaultExploreModel = "claude-haiku-5-5"

// DefaultDisallowedTools are the CLI tools an agent here has no use for: the
// gateway has its own ways to schedule, hand over and report. Their
// descriptions were 5k of the 19k tokens every conversation begins with.
var DefaultDisallowedTools = []string{"Workflow", "ScheduleWakeup", "ReportFindings", "ListAgents", "ShareOnboardingGuide"}

// ModelsConfig defines available models and custom providers.
type ModelsConfig struct {
	Default string         `yaml:"default"` // default model ID (overrides claude.model)
	Custom  []models.Model `yaml:"custom"`  // additional model definitions
}

type TelegramConfig struct {
	Token   string `yaml:"token"`
	Timeout int    `yaml:"timeout"`
	// Poll is whether this gateway consumes the bot's updates. Default true.
	//
	// Telegram allows exactly one getUpdates consumer per token, so on a
	// machine running several agents only one may poll — the rest set this
	// false. They still construct the bot, because the bot object IS the
	// shared turn engine the dashboard and `bomclaw send` run through; with
	// no bot at all those fall back to the older non-streaming path.
	Poll      *bool           `yaml:"poll"`
	Indicator IndicatorConfig `yaml:"indicator"`
	// APIEndpoint is the Bot API's address as a format with the token and
	// the method, like "http://127.0.0.1:8081/bot%s/%s". Empty is
	// api.telegram.org. For a self-hosted telegram-bot-api server, or a
	// stand-in one when a gateway is tested on a machine with no bot. File
	// downloads still go to api.telegram.org.
	APIEndpoint string `yaml:"api_endpoint"`
}

// Polling reports whether this gateway should consume Telegram updates.
func (t TelegramConfig) Polling() bool { return t.Poll == nil || *t.Poll }

type IndicatorConfig struct {
	Enabled            bool     `yaml:"enabled"`
	BotName            string   `yaml:"bot_name"`
	Frames             []string `yaml:"frames"`
	Interval           int      `yaml:"interval"`
	UseChatAction      bool     `yaml:"use_chat_action"`
	ChatActionInterval int      `yaml:"chat_action_interval"` // seconds between sendChatAction calls
	ChatActionTTL      int      `yaml:"chat_action_ttl"`      // max seconds before auto-stop
}

type SecurityConfig struct {
	AllowedUserIDs []int64         `yaml:"allowed_user_ids"`
	FSGuard        FSGuardConfig   `yaml:"fs_guard"`
	Approvals      ApprovalsConfig `yaml:"approvals"`
}

// ApprovalsConfig puts chosen shell commands behind a person's yes. Empty —
// the default — gates nothing and installs nothing; see internal/approvals.
type ApprovalsConfig struct {
	// Rules name the commands: a regular expression searched for in each
	// shell command an agent is about to run.
	Rules []approvals.Rule `yaml:"rules"`
	// TTLMinutes is how long a yes is good for (default 30). It covers one
	// run of the exact command that was asked about.
	TTLMinutes int `yaml:"ttl_minutes"`
}

// FSGuardConfig fences the agents' CLIs off the folders macOS guards with TCC,
// so a stray `find ~` never stops on a permission dialog. See internal/fsguard.
type FSGuardConfig struct {
	// Enabled defaults to on: unset means on, so every existing config gets
	// the guard without an edit. macOS only; elsewhere it does nothing.
	Enabled *bool `yaml:"enabled"`
	// Allow takes paths off the default list, e.g. ["~/Downloads"].
	Allow []string `yaml:"allow"`
	// Deny adds paths to it, e.g. ["/Volumes"].
	Deny []string `yaml:"deny"`
}

// On reports whether the guard should run; unset counts as on.
func (g FSGuardConfig) On() bool { return g.Enabled == nil || *g.Enabled }

type ToolsConfig struct {
	ShellTimeout   int      `yaml:"shell_timeout"`
	MaxOutputBytes int      `yaml:"max_output_bytes"`
	AllowedPaths   []string `yaml:"allowed_paths"`
	// NOTE: The Claude CLI runs with --permission-mode bypassPermissions.
	// All tool calls (shell, file write, process kill) execute without approval.
	// This is intentional for a personal single-user bot. For shared deployments,
	// restrict access via security.allowed_user_ids instead.
}

type SessionConfig struct {
	DataDir string      `yaml:"data_dir"`
	Reset   ResetConfig `yaml:"reset"`
}

// ResetConfig controls automatic session rotation. All of it is off by
// default (owner, 2026-12-26): how long a conversation gets, and when it is
// compacted, is the agent CLI's own business.
// Memory is flushed to disk before any automatic reset.
type ResetConfig struct {
	DailyAt     string `yaml:"daily_at"`     // "HH:MM" local time; "off" disables (default)
	IdleMinutes int    `yaml:"idle_minutes"` // rotate after this much inactivity; 0 disables
	// MaxContextTokens rotates a session whose conversation has grown past
	// this many tokens, once the chat has been quiet for a while — never
	// mid-conversation. 0 (default) disables. A session that only rotates
	// daily can grow all day: one here reached 474k tokens, and after an hour
	// idle a twelve-second reply re-cached all of it.
	MaxContextTokens int `yaml:"max_context_tokens"`
}

// MemoryConfig controls the markdown-based persistent memory system.
type MemoryConfig struct {
	Enabled bool   `yaml:"enabled"`
	Dir     string `yaml:"dir"` // memory root; default: claude.workspace
	// Inject is what a new session is given: "index" (default), a table of
	// contents the agent looks things up from with `bomclaw memory search`, or
	// "full", MEMORY.md and two days of notes whole.
	Inject        string      `yaml:"inject"`
	MaxFileChars  int         `yaml:"max_file_chars"`  // inject full: per injected file cap (default 20000)
	MaxTotalChars int         `yaml:"max_total_chars"` // inject full: whole memory block cap (default 60000)
	Flush         FlushConfig `yaml:"flush"`
}

// FlushConfig controls the silent memory-flush turn that runs before a
// session is reset or when its context grows past the soft threshold.
type FlushConfig struct {
	SoftThresholdTokens int    `yaml:"soft_threshold_tokens"` // 0 (default) = never
	TimeoutSeconds      int    `yaml:"timeout_seconds"`       // default 120
	Prompt              string `yaml:"prompt"`                // override default flush prompt; {today} expands to today's note path
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	// Override with env vars
	if tok := os.Getenv("TELEGRAM_TOKEN"); tok != "" {
		cfg.Telegram.Token = tok
	}
	if key := os.Getenv("ANTHROPIC_API_KEY"); key != "" {
		cfg.Claude.APIKey = key
	}
	if tok := os.Getenv("BOMCLAW_BROWSER_TOKEN"); tok != "" {
		cfg.Browser.Extension.Token = tok
	}

	// Defaults
	if cfg.Provider == "" {
		cfg.Provider = ProviderClaude
	}
	if cfg.Agent.ID == "" {
		cfg.Agent.ID = "bomclaw"
	}
	if cfg.Agent.Name == "" {
		cfg.Agent.Name = cfg.Agent.ID
	}
	if strings.HasPrefix(cfg.Coord.Path, "~/") {
		home, _ := os.UserHomeDir()
		cfg.Coord.Path = home + cfg.Coord.Path[1:]
	}
	if strings.HasPrefix(cfg.Coord.NotesFile, "~/") {
		home, _ := os.UserHomeDir()
		cfg.Coord.NotesFile = home + cfg.Coord.NotesFile[1:]
	}
	if strings.HasPrefix(cfg.Coord.ArtifactsDir, "~/") {
		home, _ := os.UserHomeDir()
		cfg.Coord.ArtifactsDir = home + cfg.Coord.ArtifactsDir[1:]
	}
	if strings.HasPrefix(cfg.Coord.RunsDir, "~/") {
		home, _ := os.UserHomeDir()
		cfg.Coord.RunsDir = home + cfg.Coord.RunsDir[1:]
	}
	if cfg.Coord.TraceRetentionDays == 0 {
		cfg.Coord.TraceRetentionDays = 7
	}
	if cfg.Coord.ArtifactRetentionDays == 0 {
		cfg.Coord.ArtifactRetentionDays = 30
	}
	if cfg.Tasks.RemindAfterHours == 0 {
		cfg.Tasks.RemindAfterHours = 6
	}
	if cfg.Tasks.RunsPerGoal == 0 {
		cfg.Tasks.RunsPerGoal = 40
	}
	if cfg.Tasks.GoalExtensions == 0 {
		cfg.Tasks.GoalExtensions = 3
	}
	if cfg.Tasks.PollIntervalSeconds == 0 {
		cfg.Tasks.PollIntervalSeconds = 60
	}
	if cfg.Tasks.Concurrency == 0 {
		cfg.Tasks.Concurrency = 1
	}
	if cfg.Schedules.TickSeconds == 0 {
		cfg.Schedules.TickSeconds = 30
	}
	if cfg.Schedules.CommandTimeoutSeconds == 0 {
		cfg.Schedules.CommandTimeoutSeconds = 60
	}
	if cfg.Schedules.RunRetentionDays == 0 {
		cfg.Schedules.RunRetentionDays = 30
	}
	if cfg.Heartbeat.Every == "" {
		cfg.Heartbeat.Every = "30m"
	}
	if cfg.Telegram.Timeout == 0 {
		cfg.Telegram.Timeout = 60
	}
	if cfg.Sandbox.Root == "" {
		cfg.Sandbox.Root = "/srv/bomclaw/ws"
	} else if strings.HasPrefix(cfg.Sandbox.Root, "~/") {
		// "~/bomclaw-ws" keeps one config shape across machines.
		home, _ := os.UserHomeDir()
		cfg.Sandbox.Root = home + cfg.Sandbox.Root[1:]
	}
	if cfg.Sandbox.MemoryMB == 0 {
		cfg.Sandbox.MemoryMB = 1024
	}
	if cfg.Sandbox.CPUPercent == 0 {
		cfg.Sandbox.CPUPercent = 100
	}
	if cfg.Claude.Model == "" {
		cfg.Claude.Model = "claude-opus-5-6"
	}
	if cfg.Claude.MaxTokens == 0 {
		cfg.Claude.MaxTokens = 8192
	}
	if cfg.Claude.Workspace == "" {
		home, _ := os.UserHomeDir()
		cfg.Claude.Workspace = home + "/goterm-workspace"
	} else if strings.HasPrefix(cfg.Claude.Workspace, "~/") {
		home, _ := os.UserHomeDir()
		cfg.Claude.Workspace = home + cfg.Claude.Workspace[1:]
	}
	if cfg.Claude.ExecutionTimeout < 0 {
		cfg.Claude.ExecutionTimeout = 0
	}
	if cfg.Claude.GoalMaxTurns <= 0 {
		cfg.Claude.GoalMaxTurns = 20
	}
	if cfg.Claude.GoalTimeout < 0 {
		cfg.Claude.GoalTimeout = 0
	}
	if strings.TrimSpace(cfg.Claude.SettingSources) == "" {
		cfg.Claude.SettingSources = "project,local"
	}
	if cfg.Claude.DisallowedTools == nil {
		cfg.Claude.DisallowedTools = DefaultDisallowedTools
	}
	if cfg.Claude.BashOutputMaxChars == 0 {
		cfg.Claude.BashOutputMaxChars = 10000
	}
	if cfg.Claude.IdleCompactMinutes == 0 {
		cfg.Claude.IdleCompactMinutes = 50
	}
	if cfg.Claude.IdleCompactTokens <= 0 {
		cfg.Claude.IdleCompactTokens = 200000
	}
	if strings.TrimSpace(cfg.Claude.ExploreModel) == "" {
		cfg.Claude.ExploreModel = DefaultExploreModel
	}
	if cfg.Tools.ShellTimeout == 0 {
		cfg.Tools.ShellTimeout = 60
	}
	if cfg.Tools.MaxOutputBytes == 0 {
		cfg.Tools.MaxOutputBytes = 8192
	}
	if cfg.Session.DataDir == "" {
		home, _ := os.UserHomeDir()
		cfg.Session.DataDir = home + "/.goterm/data"
	} else if strings.HasPrefix(cfg.Session.DataDir, "~/") {
		home, _ := os.UserHomeDir()
		cfg.Session.DataDir = home + cfg.Session.DataDir[1:]
	}
	if cfg.Session.Reset.DailyAt == "" {
		cfg.Session.Reset.DailyAt = "off"
	}
	if cfg.Memory.Dir == "" {
		cfg.Memory.Dir = cfg.Claude.Workspace
	} else if strings.HasPrefix(cfg.Memory.Dir, "~/") {
		home, _ := os.UserHomeDir()
		cfg.Memory.Dir = home + cfg.Memory.Dir[1:]
	}
	if cfg.Memory.MaxFileChars == 0 {
		cfg.Memory.MaxFileChars = 20000
	}
	if cfg.Memory.MaxTotalChars == 0 {
		cfg.Memory.MaxTotalChars = 60000
	}
	if cfg.Memory.Flush.TimeoutSeconds == 0 {
		cfg.Memory.Flush.TimeoutSeconds = 120
	}
	if cfg.Gateway.Auth.SessionTTLHours == 0 {
		cfg.Gateway.Auth.SessionTTLHours = 168
	}
	if cfg.Browser.Extension.CallTimeoutSeconds == 0 {
		cfg.Browser.Extension.CallTimeoutSeconds = 30
	}
	if cfg.Accounts.CooldownMinutes == 0 {
		cfg.Accounts.CooldownMinutes = 15
	}
	if cfg.Telegram.Indicator.Enabled {
		if len(cfg.Telegram.Indicator.Frames) == 0 {
			cfg.Telegram.Indicator.Frames = []string{"⏳", "⌛"}
		}
		if cfg.Telegram.Indicator.Interval == 0 {
			cfg.Telegram.Indicator.Interval = 3
		}
	}
	if cfg.Telegram.Indicator.UseChatAction {
		if cfg.Telegram.Indicator.ChatActionInterval == 0 {
			cfg.Telegram.Indicator.ChatActionInterval = 4
		}
		if cfg.Telegram.Indicator.ChatActionTTL == 0 {
			cfg.Telegram.Indicator.ChatActionTTL = 120
		}
	}

	// Resolve default model: models.default takes priority over claude.model
	if cfg.Models.Default == "" {
		cfg.Models.Default = cfg.Claude.Model
	}

	return &cfg, nil
}

// Supported provider keys.
const (
	ProviderClaude   = "claude"
	ProviderCodex    = "codex"
	ProviderOpenCode = "opencode"
)

func (c *Config) Validate() error {
	if c.Telegram.Token == "" {
		return fmt.Errorf("telegram.token is required (set TELEGRAM_TOKEN env var or config)")
	}
	if e := c.Telegram.APIEndpoint; e != "" && strings.Count(e, "%s") != 2 {
		return fmt.Errorf("telegram.api_endpoint %q: want a format with two %%s, the token then the method, like http://127.0.0.1:8081/bot%%s/%%s", e)
	}
	// A rule that cannot match is a gate that never closes; better to refuse
	// to start than to run with a gate the operator believes is there.
	if err := approvals.Validate(c.Security.Approvals.Rules); err != nil {
		return err
	}
	// The provider and the model have to agree, because the model's API is what
	// actually selects the backend (chat.Resolve). NewResolver falls back to the
	// first builtin — a claude model — when the configured id is unknown, so a
	// typo in models.default would otherwise turn a codex agent into a claude
	// one at startup and reject every turn with a 400 much later.
	want := c.Models.Default
	if want == "" {
		want = c.Claude.Model
	}
	m := models.NewResolver(want, c.Models.Custom).Lookup(want)
	if m == nil {
		return fmt.Errorf("models.default/claude.model %q is not a known model", want)
	}
	if !chat.Supports(m.API) {
		return fmt.Errorf("no backend for model %q (api %q); registered: %v", want, m.API, chat.Registered())
	}
	if want := providerFor(m.API); want != "" && c.Provider != want {
		return fmt.Errorf("provider is %q but model %q speaks %q — use provider: %s, "+
			"or a model whose api matches", c.Provider, m.ID, m.API, want)
	}
	if c.Provider == ProviderClaude && c.Claude.APIKey == "" {
		return fmt.Errorf("claude.api_key is required (set ANTHROPIC_API_KEY env var or config)")
	}
	return nil
}

// providerFor maps a model API back to the provider key that config uses, for
// the two that predate the registry. A backend added later needs no entry: the
// check above simply does not apply to it, which is better than a list that
// silently rejects anything not in it.
func providerFor(api models.ModelAPI) string {
	switch api {
	case models.APIClaudeCLI:
		return ProviderClaude
	case models.APICodexCLI:
		return ProviderCodex
	case models.APIOpenCodeCLI:
		return ProviderOpenCode
	}
	return ""
}

func (c *SecurityConfig) IsAllowed(userID int64) bool {
	if len(c.AllowedUserIDs) == 0 {
		return true
	}
	for _, id := range c.AllowedUserIDs {
		if id == userID {
			return true
		}
	}
	return false
}

// EmailSignupOn reports whether signing up with an email is offered.
func (a AuthConfig) EmailSignupOn() bool {
	return (a.EmailSignup == nil || *a.EmailSignup) && a.Signup != "closed"
}

// WorkspaceBotList is the bots a self-made workspace starts with.
func (a AuthConfig) WorkspaceBotList() []string {
	if a.WorkspaceBots == nil {
		return nil
	}
	return *a.WorkspaceBots
}

// SelfServeOn reports whether people may create their own workspaces.
func (a AuthConfig) SelfServeOn() bool {
	return (a.SelfServeWorkspaces == nil || *a.SelfServeWorkspaces) && a.Signup != "closed"
}
