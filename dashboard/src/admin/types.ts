// Mirrors internal/coord — keep field names in sync with the Go json tags.

export type RunType = 'chain' | 'llm' | 'tool' | 'memory' | 'task' | 'command' | 'phase'
export type RunStatus = 'pending' | 'success' | 'error'

export interface Run {
  id: string
  trace_id: string
  parent_run_id?: string
  dotted_order: string
  agent_id: string
  session_id?: string
  chat_id?: number
  name: string
  run_type: RunType
  status: RunStatus
  started_at: string
  ended_at?: string
  duration_ms: number
  inputs?: string
  outputs?: string
  error?: string
  input_tokens: number
  output_tokens: number
  model?: string
  provider?: string
  tags?: string
  // The conversation's size at a model call's last request; absent when the
  // backend did not report it.
  context_tokens?: number
  depth: number
}

export interface TraceSummary extends Run {
  span_count: number
  error_count: number
  tool_count: number
  total_tokens: number
}

export interface Agent {
  /** telegram_bot: the @name of this agent's own bot, without the @. Absent
   *  when the agent has no Telegram bot of its own. */
  telegram_bot?: string
  id: string
  display_name: string
  provider: string
  model: string
  ws_addr: string
  workspace: string
  started_at: string
  last_seen_at: string
  online: boolean
}

export interface Stats {
  task_counts: Record<string, number>
  open_tasks: number
  /** Tasks that cannot go on until a person answers. */
  waiting_on_person?: number
  unread_messages: number
  traces_24h: number
  errors_24h: number
  tokens_24h: number
  tool_calls_24h: number
  avg_duration_ms: number
}

export interface Overview {
  agent_id: string
  agents: Agent[]
  stats: Stats
  db_path: string
}

export type TaskState =
  | 'backlog' | 'submitted' | 'working' | 'completed'
  | 'failed' | 'canceled' | 'rejected' | 'input-required' | 'blocked'

// How ONE run of a task ended — a different vocabulary from TaskState on
// purpose. A task is where the work stands; a run is one bounded attempt at it.
export type RunLiveness =
  | 'running' | 'completed' | 'advanced' | 'plan_only' | 'empty'
  | 'blocked' | 'failed' | 'timed_out' | 'canceled'

export interface TaskRun {
  id: string
  task_id: string
  agent_id: string
  attempt: number
  liveness: RunLiveness
  trace_id?: string
  started_at: string
  ended_at?: string
  note?: string
}

export interface Task {
  id: string
  context_id: string
  created_by: string
  assigned_to?: string
  claimed_by?: string
  state: TaskState
  priority: number
  title: string
  body?: string
  result?: string
  trace_id?: string
  lease_until: string
  attempts: number
  max_attempts: number
  depth: number
  created_at: string
  updated_at: string
  // A task is many runs; these survive between them.
  parent_id?: string
  kind: 'manual' | 'scheduled' | 'heartbeat' | 'sub' | 'mention'
  schedule_id?: string
  checkpoint?: string
  session_ref?: string
  continuations: number
  max_continuations: number
  blocked_on?: 'children' | 'human' | 'ci' | ''
  // What a task blocked on a person asks them, as written (`task block --ask`).
  question?: string
  fail_reason?: 'exhausted' | 'continuations-exhausted' | 'empty-exhausted' | ''
  channel_id?: string
  // The ticket's size in the workflow (coord/ticket.go); absent for work that
  // is not a ticket.
  level?: 'epic' | 'story' | 'task'
  // Where the ticket stands beside its state (coord/review.go): 'review' while
  // its PR waits for a review — set by tasks.review, cleared when the task
  // ends (done, fail, close). pr_url stays after that, as the PR that
  // delivered it; it is always https://github.com/<owner>/<repo>/pull/<n>.
  stage?: 'review'
  pr_url?: string
  // Set when a person cancelled it (coord v43): who, and — on a task taken
  // down with its parent — the task whose cancel did it. tasks.restart takes
  // a task with canceled_by and no canceled_with, and brings the rest back.
  canceled_by?: string
  canceled_with?: string
  canceled_from?: string
}

// The queue's pause switch (tasks.paused / tasks.pause).
export interface TasksPause {
  paused: boolean
  by?: string
  at?: string
}

export interface TaskEvent {
  id: number
  task_id: string
  agent_id: string
  from_state?: string
  to_state: string
  note?: string
  created_at: string
}

export interface TaskDetail {
  task: Task
  events: TaskEvent[]
  runs: TaskRun[]
  children: Task[]
  context_count?: number
  context_cap?: number
  /** The whole goal, not this task: how much is still moving, what it has cost,
   *  and the ceiling it stops at. One level of children said "2/2 finished"
   *  while half a three-wave goal was still running. */
  context_open?: number
  context_runs?: number
  context_budget?: number
  thread_root?: string // the conversation this work came out of, when it came from one

  // The project this work belongs to, and so the folder its next run happens
  // in. Absent when it was filed under none.
  project?: Channel

  // The CLI conversation the task has been running in, across all its runs.
  session_id?: string

  // What this piece of work produced — this task's outputs and its children's.
  artifacts?: Artifact[]

  // What the agents filed against this task with `bomclaw msg --task`.
  mail?: AgentMessage[]

  // What they said to each other while it ran, without filing it here. Kept
  // apart from mail because it is inferred from who is on the task and when it
  // ran, not recorded — and the screen says so.
  side_talk?: AgentMessage[]

  // What the run is doing right now, when one is running on this gateway. A
  // board that says "running" for four minutes tells you less than the log.
  live?: {
    agent: string
    last_tool?: string
    tool_count: number
    started_at?: string
  }
}

/** One line of a task's session — see internal/coord/tasklog.go. */
export type TaskLogKind = 'prompt' | 'text' | 'thinking' | 'tool' | 'tool_result' | 'user' | 'status'

export interface TaskLogEntry {
  id: number // negative when rebuilt from traces (runs from before the log)
  task_id: string
  run_id?: string
  agent_id?: string
  kind: TaskLogKind
  label?: string
  content?: string
  created_at: string
}

export type FollowUpState = 'queued' | 'delivered' | 'running' | 'answered' | 'failed'

export interface FollowUp {
  id: string
  task_id: string
  author: string
  body: string
  state: FollowUpState
  agent_id?: string
  /** queue: steered into the run in flight · later: waits for the run to end ·
   *  interrupt: cut the run · stop: end it, nothing said */
  mode?: 'queue' | 'interrupt' | 'stop' | 'later'
  created_at: string
  updated_at: string
}

export interface TaskSession {
  entries: TaskLogEntry[]
  followups: FollowUp[]
  running: boolean
  legacy?: boolean
}

export interface Message {
  id: string
  from_agent: string
  to_agent: string
  task_id?: string
  body: string
  read_at?: string
  created_at: string
}

export interface Note {
  id: string
  author: string
  scope: string
  kind: string
  title: string
  body?: string
  tags?: string
  superseded_by?: string
  created_at: string
}

// --- schedules (design §5.5/§5.6) -------------------------------------------
// A schedule decides WHEN; a schedule run records WHAT happened. `agent`
// payloads materialise a task; `command` payloads run a shell command inside
// the gateway; `heartbeat` is the gateway's own row for one agent.

export type ScheduleKind = 'at' | 'every' | 'cron'
export type PayloadKind = 'agent' | 'command' | 'heartbeat'
export type ScheduleRunStatus = 'pending' | 'ok' | 'failed' | 'skipped'

export interface AgentPayload { title: string; body?: string; to?: string; quiet?: boolean }
export interface CommandPayload { cmd: string; cwd?: string; timeout_s?: number }
export interface HeartbeatPayload { active_hours?: string }

export interface Schedule {
  id: string
  name: string
  created_by: string
  owner_agent?: string
  kind: ScheduleKind
  spec: string
  tz: string
  payload_kind: PayloadKind
  payload: AgentPayload | CommandPayload | HeartbeatPayload
  enabled: boolean
  system: boolean
  skip_missed: boolean
  next_run_at: string
  last_run_at?: string
  last_status?: ScheduleRunStatus | ''
  consecutive_failures: number
  created_at: string
  updated_at: string
  when: string // "every 10m", "cron 0 8 * * 1-5 (Asia/Ho_Chi_Minh)" — rendered by the gateway
}

export interface ScheduleRun {
  id: string
  schedule_id: string
  task_id?: string
  started_at: string
  ended_at?: string
  status: ScheduleRunStatus
  exit_code: number
  output?: string
}

export interface ScheduleView {
  schedule: Schedule
  runs: ScheduleRun[]
  when: string
}

// schedules.query: one filtered page of the list.
export type ScheduleState = '' | 'enabled' | 'disabled' | 'failing'
export interface SchedulePage {
  schedules: Schedule[]
  total: number
  limit: number
  offset: number
}

// schedules.runs: one page of a schedule's history, with counts per status.
export interface ScheduleRunPage {
  runs: ScheduleRun[]
  total: number
  counts: Partial<Record<ScheduleRunStatus, number>>
  limit: number
  offset: number
}

// --- channels ---------------------------------------------------------------
// A channel is a place: many agents and the human in one room, with threads
// for the deep dives. Only a mention wakes an agent, so `unread` and
// `mentions` are separate counts and the UI shows them differently.

export type MemberKind = 'agent' | 'user'
export type ChannelKind = 'channel' | 'dm'

export interface Member {
  kind: MemberKind
  id: string
  joined_at: string
  last_read_at?: string
  /** 'manager' for the people who run the room. */
  role?: string
}

export interface Channel {
  id: string
  name: string
  kind: ChannelKind
  purpose?: string
  created_by: string
  created_at: string
  archived_at?: string
  members?: Member[]
  unread: number
  mentions: number
  last_message_at?: string
  workspace?: string
  /** The company this room belongs to; not `workspace`, the project folder. */
  workspace_id?: string
  /** false for a public room in the workspace that you have not joined. */
  joined?: boolean
  /** Only its managers, the workspace's admins and bots post in it. */
  read_only?: boolean
  /** The room's default router mode: "" (automatic), "nhanh" or "ky". */
  ai_mode?: string
  /** You may add members, archive it, make it read-only, name managers. */
  can_manage?: boolean
}

export interface ChannelMessage {
  id: string
  channel_id: string
  thread_root?: string
  author_kind: MemberKind
  author_id: string
  body: string
  task_id?: string
  created_at: string
  mentions?: string[]
  replies?: number
  last_reply_at?: string
  last_reply_by?: string
  last_reply_text?: string
  /** the thread's live progress, while an agent is mid-turn in it */
  working?: import('./ProgressCard').Progress
  /** 'queue': waits for the turn in flight to end (cleared once answered) */
  deliver?: 'queue'
}

// --- channel gateways -------------------------------------------------------
// Where a room speaks outside the dashboard. A room may have several: the same
// sentence can reach a phone and a Slack channel at once.
//
// agent_id is the carrier — which gateway process does the sending. It is not
// bookkeeping: it is what stops three gateways from all sending the same line.
// `since` is the cut-off, so adding a destination to a busy room does not empty
// the week onto it.

export type GatewayKind = 'telegram' | 'webhook'
export type ForwardMode = 'all' | 'mentions' | 'off'

export interface ChannelGateway {
  id: string
  channel_id: string
  kind: GatewayKind
  agent_id: string
  target: string
  /** There is a secret; the secret itself never leaves the server. */
  has_secret: boolean
  mode: ForwardMode
  label?: string
  since: string
  created_at: string
  updated_at: string
}

export interface GatewayList {
  gateways: ChannelGateway[]
  kinds: GatewayKind[]
  modes: ForwardMode[]
  /** The owner's own Telegram chat, so nobody has to remember a chat id. */
  default_target: string
  default_agent: string
}

// --- artifacts --------------------------------------------------------------

export type ArtifactKind = 'document' | 'patch' | 'file' | 'link' | 'result'

export interface AgentMessage {
  id: string
  from_agent: string
  to_agent?: string
  task_id?: string
  body: string
  channel_id?: string
  created_at: string
}

export interface Artifact {
  id: string
  context_id: string
  task_id: string
  kind: ArtifactKind
  title: string
  content_type?: string
  path?: string
  url?: string
  preview?: string
  bytes: number
  created_by: string
  created_at: string
  role?: 'input' | 'output'
}

// --- skills -----------------------------------------------------------------

export interface HubSkill {
  name: string
  description: string
  path: string
  dir: string
  /** category: the folder a nested skill sits under, or absent for a top-level
   *  one. A backend with its own self-improvement loop files skills this way. */
  category?: string
  /** bundled: one of the defaults every agent is seeded with, so it can be
   *  offered back after a removal. */
  bundled: boolean
  /** edited: this agent's copy no longer matches what it was seeded with — the
   *  mark of a lesson this agent has and its peers do not. */
  edited: boolean
}

export interface AgentSkills {
  agent_id: string
  workspace: string
  skills: HubSkill[]
  missing?: string[]
  error?: string
  online: boolean
  provider?: string
}

// The plugins hub (internal/gateway/plugins.go). A secret setting arrives with
// set=true and no value: its value never leaves the server.
export interface HubSetting {
  key: string
  description?: string
  required?: boolean
  secret?: boolean
  enum?: string[]
  default?: string
  env?: string
  var: string
  value?: string
  set: boolean
  configured: boolean
}

export interface PluginSource {
  url: string
  ref?: string
  path?: string
  commit?: string
  installed_at: string
}

// available: on this machine but not turned on for the project (plugins.project_scoped).
export type PluginStatus = 'active' | 'pending' | 'disabled' | 'broken' | 'elsewhere' | 'available'

export interface HubPlugin {
  name: string
  kind: 'plugin' | 'skill'
  scope: 'agent' | 'project' | 'installed'
  status: PluginStatus
  reasons?: string[]
  description?: string
  version?: string
  dir: string
  trusted: boolean
  untrusted: boolean
  needs_trust: boolean
  // "project": trusted by the project, for every agent; "agent": this
  // agent's own list. trust_stale: the project trusted code it no longer has.
  trusted_by?: 'project' | 'agent'
  trust_stale?: boolean
  untrusted_reason?: string
  skills?: PluginSkill[]
  commands?: string[]
  mcp?: string[]
  hooks?: string[]
  prompt?: string
  provides?: string[]
  injects?: string[]
  source?: PluginSource
  settings?: HubSetting[]
  // Pinned to these projects; absent = global (every turn has it).
  only?: ProjectRef[]
  // Lives in this project's repo; loads only for turns in it.
  project?: ProjectRef
}

// A project's plugins (projects.plugins.*, internal/gateway/projectplugins.go):
// what a turn inside the project loads, computed by the same plugins.Load a
// turn calls, once per agent. For anyone who is not the operator, every path
// is retold without the machine's folders (relative to the project, ~,
// <agent id>): nothing here is an absolute path to open.
export interface ProjectPluginsView {
  channel_id: string
  project: string
  dir?: string // the project's folder, for the operator only
  // plugins.project_scoped of the dashboard: false = bomclaw.json "plugins"
  // is written, but turns still load every plugin of the agent.
  project_scoped: boolean
  declared: string[] // bomclaw.json "plugins", in its order
  can_manage: boolean // set: turn a plugin on or off here
  can_trust: boolean  // trust and config: owner/admin of the workspace
  plugins: ProjectPlugin[]
  agents: ProjectAgentLoad[]
  hints?: string[]
  errors?: string[]
  change?: ProjectPluginChange // what a set did
}

// source: why it is on the list — core (every turn), repo (the project's
// repo brings it), project (bomclaw.json declares it), library (an agent has
// it; the project could turn it on).
export type ProjectPluginSource = 'core' | 'repo' | 'project' | 'library'
// origin: where its code comes from.
export type ProjectPluginOrigin = 'bundled' | 'agent' | 'installed' | 'repo' | 'missing'
// absent: the agent has no plugin of that name at all.
export type ProjectAgentStatus = PluginStatus | 'absent'

export interface ProjectPlugin {
  name: string
  kind: 'plugin' | 'skill'
  description?: string
  version?: string
  source: ProjectPluginSource
  enabled: boolean
  declared: boolean
  origin: ProjectPluginOrigin
  install?: PluginSource   // installed: the git source, without credentials
  declared_source?: string // what bomclaw.json names, "url@ref"
  path?: string            // repo: its folder, relative to the project
  skills?: string[]
  commands?: string[]
  mcp?: string[]
  hooks?: string[]
  env?: string[] // names the manifest's env: sets in every turn (values not sent)
  // needs_trust: its commands, env, MCP servers or hooks run only once the
  // project trusts it. trusted: the project does, at the code it has now.
  needs_trust: boolean
  trusted: boolean
  trusted_by?: string // the account that trusted it (also when the code moved on)
  trusted_at?: string
  fingerprint?: string // the code as it is now: what a trust is tied to
  trust_stale?: boolean
  untrusted_reason?: string
  settings?: ProjectSetting[]
  agents: ProjectPluginAgent[]
}

export interface ProjectPluginAgent {
  agent_id: string
  status: ProjectAgentStatus
  reasons?: string[]
  untrusted?: boolean
}

// A secret's value never leaves the server: only whether it is set.
export interface ProjectSetting {
  key: string
  description?: string
  required?: boolean
  secret?: boolean
  enum?: string[]
  default?: string
  var: string
  value?: string
  set: boolean
  set_by?: string
  set_at?: string
}

export interface ProjectAgentLoad {
  agent_id: string
  online: boolean
  here: TurnLoad // a turn in this project
  dm: TurnLoad   // the same agent outside any project, to compare
}

export interface TurnLoad {
  plugins: number
  prompt_chars: number
  mcp_servers: number
  // Tools of the MCP servers whose tools are known (bomclaw's own);
  // tools_unknown: servers left out of that count.
  tools: number
  tools_unknown: number
}

export interface ProjectPluginChange {
  changed: boolean
  message: string
  notes?: string[]
}

export interface ProjectRef {
  channel_id?: string
  name: string
  dir: string
}

// The plugin library (plugins.library): every plugin on the machine, one row
// per name, with every copy of it and the projects that use it.
export interface PluginLibrary {
  // plugins.project_scoped; false = an agent's plugins still load everywhere,
  // and "used in" says what turns will load once it is on.
  scoped: boolean
  core: string[]
  agents: LibraryAgent[]
  plugins: LibraryPlugin[]
  warnings?: string[]
}

export interface LibraryAgent {
  agent_id: string
  online: boolean
  provider?: string
  error?: string
}

// core: every turn; library: on the machine, loads where a project turns it
// on; project: lives in a project's repo, loads only there.
export type LibraryTier = 'core' | 'library' | 'project'

export interface LibraryPlugin {
  name: string
  kind: 'plugin' | 'skill'
  description?: string
  tier: LibraryTier
  bundled?: boolean     // a default of this name ships with bomclaw
  copies: LibraryCopy[] // one per agent that holds it, one per repo that carries it
  used_in: LibraryUse[]
  global?: string[]     // agents that load it everywhere (flag on)
  variants: number      // distinct contents among the copies; > 1 = drift
}

export interface LibraryCopy extends HubPlugin {
  agent_id?: string    // empty: a project repo's copy (see project)
  variant?: number     // 1.. by content; 0/absent: unknown
  original?: boolean   // bundled, and still what ships
  changes?: string[]   // how it differs from what ships: "SKILL.md", "+2 file"
}

export interface LibraryUse {
  project: ProjectRef
  how: 'repo' | 'declared' | 'pinned'
  by?: string     // pinned: whose pin
  source?: string // declared with a source
  ref?: string
  file?: string   // declared: the bomclaw.json that says so (the nearest at or above the room)
  agents?: LibraryAgentStatus[] // what a turn of each agent there makes of it
}

export interface LibraryAgentStatus {
  agent_id: string
  status?: PluginStatus // absent: that turn has no plugin of this name
  reasons?: string[]
  untrusted?: boolean
  trusted_by?: 'project' | 'agent'
  untrusted_reason?: string
}

export interface PluginSkill {
  name: string
  description?: string
  path: string
  bundled?: boolean
  edited?: boolean
}

export interface AgentPlugins {
  agent_id: string
  workspace: string
  online: boolean
  provider?: string
  plugins: HubPlugin[]
  missing?: string[]
  warnings?: string[]
  error?: string
}

// One task that is waiting on a person (coord.Waiting).
export interface Waiting {
  task: Task
  question: string
  agent: string
  channel_name?: string
  thread_root?: string
  since: string
}

// A command an agent may not run until a person says yes (coord.Approval).
export interface Approval {
  id: string
  agent_id: string
  rule: string
  command: string
  task_id?: string
  state: 'pending' | 'approved' | 'denied' | 'used'
  created_at: string
}
