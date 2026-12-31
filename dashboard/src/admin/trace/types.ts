// Wire types of the trace v2 RPCs (internal/gateway/traces.go). Kept in one
// file so the Go structs and these stay easy to compare side by side.

export type RunType =
  | 'chain' | 'task' | 'command' | 'memory' // roots
  | 'llm'        // one run of an agent CLI (billing reads these)
  | 'generation' // one API request inside that run
  | 'tool' | 'phase' | 'event'

export type Level = 'DEBUG' | 'DEFAULT' | 'WARNING' | 'ERROR'
export type Status = 'pending' | 'success' | 'error'
export type TraceKind = 'turn' | 'task' | 'schedule' | 'memory' | 'other'

/** One node of a trace, without its payloads (see traces.io). */
export interface RunNode {
  id: string
  trace_id: string
  parent_run_id?: string
  agent_id: string
  session_id?: string
  name: string
  run_type: RunType | string
  status: Status
  level: Level
  status_message?: string
  error?: string
  started_at: string
  ended_at?: string
  duration_ms: number
  /** generation only: when the first token arrived */
  first_token_at?: string
  ttft_ms?: number
  input_tokens: number
  output_tokens: number
  cache_read_tokens: number
  cache_write_tokens: number
  context_tokens: number
  cost_usd: number
  /** usage breakdown: input, output, cache_read, cache_write, total */
  usage?: Record<string, number>
  /** cost breakdown: input, output, cache_read, cache_write, total, provided */
  cost?: Record<string, number>
  model?: string
  provider?: string
  tags?: string[]
  channel_id?: string
  workspace_id?: string
  /** tool_use_id / message id from the provider */
  external_id?: string
  input_preview?: string
  output_preview?: string
  input_len: number
  output_len: number
  depth: number
  // computed by the server over the node and everything under it
  subtree_cost_usd: number
  subtree_wall_ms: number
  subtree_errors: number
  child_count: number
}

/** A root run with its trace's rolled-up numbers. */
export interface TraceSummary {
  trace_id: string
  name: string
  run_type: string
  kind: TraceKind
  agent_id: string
  status: Status
  worst_level: Level
  started_at: string
  ended_at?: string
  duration_ms: number
  ttft_ms: number
  cost_usd: number
  tokens: number
  spans: number
  tools: number
  errors: number
  input_preview?: string
  output_preview?: string
  channel_id?: string
  session_id?: string
  tags: string[]
  bookmarked: boolean
  note?: string
  model?: string
  provider?: string
}

/** Another trace this one led to: a task handed to an agent. */
export interface LinkedTrace {
  trace_id: string
  task_id: string
  title: string
  agent_id: string
  status: Status
  started_at: string
  duration_ms: number
}

export interface TracesListParams {
  agent_id?: string
  /** '' = every kind except schedule */
  kind?: TraceKind | ''
  status?: Status | ''
  /** worst level at least this */
  level?: Level | ''
  channel_id?: string
  session_id?: string
  tag?: string
  search?: string
  since?: string
  until?: string
  min_duration_ms?: number
  min_cost_usd?: number
  bookmarked?: boolean
  /** 'recent' (default) | 'slowest' | 'costliest' */
  sort?: 'recent' | 'slowest' | 'costliest'
  cursor?: string
  limit?: number
}
export interface TracesListResult { traces: TraceSummary[]; next_cursor?: string }

export interface TraceGetResult { root: TraceSummary; runs: RunNode[]; linked: LinkedTrace[] }

export interface RunIO {
  inputs: string
  outputs: string
  input_len: number
  output_len: number
  truncated: boolean
}
/** traces.io {run_ids} → keyed by run id */
export type TracesIOResult = Record<string, RunIO>

/** traces.session {session_id | channel_id, limit} — oldest first */
export interface TracesSessionResult { turns: TraceSummary[] }

export interface Percentiles { p50: number; p95: number; n: number }
export interface ToolStat { name: string; calls: number; total_ms: number; avg_ms: number; p95_ms: number; errors: number }
export interface CacheStat { agent_id: string; hit_rate: number; cache_read: number; input: number }
export interface CacheMissStat { cause: string; count: number; cache_write: number; cost_usd: number }
export interface CostDay { day: string; model: string; cost_usd: number }
export interface FlaggedTrace { trace_id: string; name: string; agent_id: string; started_at: string; findings: number; top: string }
/** traces.stats {since, agent_id} */
export interface TracesStats {
  since: string
  until: string
  turns: number
  latency_ms: Percentiles
  ttft_ms: Percentiles
  cli_start_ms: Percentiles
  queue_ms: Percentiles
  cost_by_day: CostDay[]
  top_tools: ToolStat[]
  cache: CacheStat[]
  /** absent from a gateway older than coord v48 */
  cache_misses?: CacheMissStat[]
  flagged: FlaggedTrace[]
}

export interface Breakdown { queue_ms: number; cli_start_ms: number; model_ms: number; tool_ms: number; other_ms: number; total_ms: number }
export interface Finding {
  rule: string
  severity: 'info' | 'warn' | 'high'
  title: string
  detail: string
  run_ids: string[]
}
/** traces.insights {trace_id} */
export interface TraceInsights { breakdown: Breakdown; findings: Finding[] }

/** traces.bookmark {trace_id, bookmarked, note} → {ok: true} */

/** One plugin of a call's loadout (Go: plugins.LoadedPlugin). */
export interface LoadedPlugin {
  name: string
  kind: 'plugin' | 'skill' | string
  /** core: ships with bomclaw, every turn · library: bundled for projects that want it, or from git · repo: came with the project · agent: the agent's own */
  source: 'core' | 'library' | 'repo' | 'agent' | string
  status: 'active' | 'pending' | 'disabled' | 'broken' | 'elsewhere' | 'available' | string
  reasons?: string[]
  version?: string
  /** code fingerprint, "sha256:<hex>": the one a project's trust is tied to */
  fingerprint?: string
  fingerprint_error?: string
  needs_trust?: boolean
  trusted?: boolean
  trusted_by?: 'project' | 'agent' | string
  trust_project?: string
  untrusted_reason?: string
  /** the agent's copy of a bundled plugin differs from the bundled SKILL.md */
  edited?: boolean
  skills?: number
  commands?: number
  hooks?: number
  mcp_servers?: string[]
  /** per server, what the CLI said when it came up: connected, failed, … */
  mcp_status?: Record<string, string>
  /** tools its MCP servers offered; absent when the backend did not say */
  mcp_tools?: number
  dir?: string
}

/** Output of the `plugins` event under an llm run (Go: plugins.Loadout). */
export interface PluginLoadout {
  plugins: LoadedPlugin[]
  errors?: string[]
}
