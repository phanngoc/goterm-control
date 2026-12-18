import { CopyButton, RunIOView } from './IOView'
import { tryParse } from './lib/payload'
import type { LoadedPlugin, PluginLoadout, RunIO, RunNode } from './types'

/** The event under an llm run that lists the plugins that call loaded
 *  (internal/trace: PluginsEvent). Its output is a PluginLoadout. */
export const PLUGINS_EVENT = 'plugins'

export function isPluginsRun(r: Pick<RunNode, 'run_type' | 'name'>): boolean {
  return r.run_type === 'event' && r.name === PLUGINS_EVENT
}

/** The loadout in a plugins event's output, or null when it is not one. */
export function parseLoadout(outputs?: string): PluginLoadout | null {
  const v = tryParse(outputs ?? '') as PluginLoadout | undefined
  return v && Array.isArray(v.plugins) ? v : null
}

const SOURCE: Record<string, { label: string; cls: string; title: string }> = {
  core: { label: 'core', cls: 'bg-indigo-500/15 text-indigo-300 ring-indigo-500/30', title: 'Đi kèm bomclaw, nạp ở mọi lượt' },
  library: { label: 'thư viện', cls: 'bg-sky-500/15 text-sky-300 ring-sky-500/30', title: 'Thư viện: đi kèm bomclaw cho dự án nào bật, hoặc cài từ git' },
  repo: { label: 'repo', cls: 'bg-fuchsia-500/15 text-fuchsia-300 ring-fuchsia-500/30', title: 'Đi theo repo của dự án (.agents/plugins)' },
  agent: { label: 'agent', cls: 'bg-gray-500/15 text-gray-300 ring-gray-500/30', title: 'Agent tự viết trong workspace của nó' },
}

const MCP_DOT: Record<string, string> = { connected: 'bg-emerald-400', failed: 'bg-red-400', pending: 'bg-amber-400' }

const STATUS_VI: Record<string, string> = {
  pending: 'đang chờ', disabled: 'đã tắt', broken: 'hỏng', elsewhere: 'ghim nơi khác', available: 'chưa bật',
}

function shortFp(fp: string) {
  const hex = fp.startsWith('sha256:') ? fp.slice(7) : fp
  return hex.slice(0, 12)
}

function Trust({ p }: { p: LoadedPlugin }) {
  if (!p.needs_trust) return <span className="text-gray-600" title="Không mang code cần trust (hoặc là của chính agent)">—</span>
  if (p.trusted) {
    const by = p.trusted_by === 'project' ? `dự án${p.trust_project ? ` ${p.trust_project}` : ''}` : p.trusted_by === 'agent' ? 'agent' : ''
    return <span className="text-emerald-300" title={by ? `Trust bởi ${by}` : undefined}>trusted{by && <span className="text-gray-500"> · {p.trusted_by}</span>}</span>
  }
  return <span className="text-amber-300" title={p.untrusted_reason || 'Lệnh, env và MCP server của plugin bị tắt cho tới khi được trust'}>untrusted</span>
}

function mcpTitle(p: LoadedPlugin, s: string, st?: string) {
  if (p.needs_trust && !p.trusted) return `${s}: tắt vì plugin chưa được trust`
  if (st === 'pending') return `${s}: chưa lên lúc CLI khởi động — số tool chưa tính`
  if (st) return `${s}: ${st}`
  return `${s}: CLI không báo (backend không nói, hoặc lượt dừng trước khi CLI lên)`
}

function Mcp({ p }: { p: LoadedPlugin }) {
  const servers = p.mcp_servers ?? []
  if (servers.length === 0) return <span className="text-gray-600">—</span>
  const late = servers.some(s => p.mcp_status?.[s] === 'pending')
  return (
    <span className="inline-flex flex-wrap items-center gap-x-2 gap-y-0.5">
      {servers.map(s => {
        const st = p.mcp_status?.[s]
        return (
          <span key={s} className="inline-flex items-center gap-1 font-mono" title={mcpTitle(p, s, st)}>
            <span className={`h-1.5 w-1.5 rounded-full ${st ? MCP_DOT[st] ?? 'bg-gray-400' : 'bg-gray-700'}`} />{s}
          </span>
        )
      })}
      {p.mcp_tools !== undefined && <span className="text-gray-500">{p.mcp_tools}{late ? '+' : ''} tool</span>}
      {p.mcp_tools === undefined && late && <span className="text-amber-300/80">chưa lên lúc init</span>}
    </span>
  )
}

function brings(p: LoadedPlugin) {
  const parts: string[] = []
  if (p.skills) parts.push(`${p.skills} skill`)
  if (p.commands) parts.push(`${p.commands} lệnh`)
  if (p.hooks) parts.push(`${p.hooks} hook`)
  return parts.join(' · ')
}

function Row({ p }: { p: LoadedPlugin }) {
  const src = SOURCE[p.source] ?? { label: p.source, cls: SOURCE.agent.cls, title: '' }
  return (
    <tr className="border-t border-gray-800 align-top">
      <td className="py-1.5 pr-3">
        <span className="text-gray-100" title={p.dir}>{p.name}</span>
        {p.version && <span className="ml-1 text-gray-600 font-mono">v{p.version}</span>}
        {p.kind === 'skill' && <span className="ml-1 text-[11px] text-gray-500">skill</span>}
        {p.edited && <span className="ml-1 text-[11px] px-1 rounded ring-1 ring-amber-500/30 text-amber-300" title="SKILL.md của agent khác bản đi kèm bomclaw hiện tại: agent đã sửa, hoặc được cài từ một bản cũ hơn">khác bản gốc</span>}
      </td>
      <td className="py-1.5 pr-3"><span className={`text-[11px] px-1.5 py-0.5 rounded ring-1 ${src.cls}`} title={src.title}>{src.label}</span></td>
      <td className="py-1.5 pr-3 whitespace-nowrap"><Trust p={p} /></td>
      <td className="py-1.5 pr-3 whitespace-nowrap">
        {p.fingerprint
          ? <span className="inline-flex items-center gap-1 font-mono text-gray-300" title={p.fingerprint}>{shortFp(p.fingerprint)}<CopyButton text={p.fingerprint} /></span>
          : p.fingerprint_error
            ? <span className="text-red-300" title={p.fingerprint_error}>lỗi</span>
            : <span className="text-gray-600">—</span>}
      </td>
      <td className="py-1.5 pr-3"><Mcp p={p} /></td>
      <td className="py-1.5 text-gray-500">{brings(p)}</td>
    </tr>
  )
}

/** The plugins one call loaded, as its trace recorded them: what was active,
 *  where each came from, whether its code was trusted and at which
 *  fingerprint, what its MCP servers did — and, folded, what did not load and
 *  why, which is how "why did that turn not have tool X" gets answered. */
export default function PluginsView({ loadout }: { loadout: PluginLoadout }) {
  const active = loadout.plugins.filter(p => p.status === 'active')
  const off = loadout.plugins.filter(p => p.status !== 'active')
  const untrusted = active.filter(p => p.needs_trust && !p.trusted).length
  const tools = active.reduce((n, p) => n + (p.mcp_tools ?? 0), 0)
  const known = active.some(p => p.mcp_tools !== undefined)
  const failed = active.flatMap(p => Object.entries(p.mcp_status ?? {}).filter(([, s]) => s === 'failed').map(([s]) => s))

  return (
    <div className="space-y-2 text-xs">
      <div className="flex flex-wrap gap-x-3 gap-y-0.5 text-gray-400">
        <span><span className="font-mono text-gray-200">{active.length}</span> plugin đã nạp</span>
        {untrusted > 0 && <span className="text-amber-300">{untrusted} untrusted (code tắt)</span>}
        {known && <span><span className="font-mono text-gray-200">{tools}</span> tool MCP</span>}
        {failed.length > 0 && <span className="text-red-300">MCP lỗi: {failed.join(', ')}</span>}
        {off.length > 0 && <span>{off.length} không nạp</span>}
      </div>
      <div className="overflow-x-auto">
        <table className="w-full text-left">
          <thead className="text-[11px] uppercase tracking-wide text-gray-500">
            <tr><th className="pb-1 pr-3 font-normal">Plugin</th><th className="pb-1 pr-3 font-normal">Nguồn</th><th className="pb-1 pr-3 font-normal">Trust</th>
              <th className="pb-1 pr-3 font-normal">Vân tay</th><th className="pb-1 pr-3 font-normal">MCP</th><th className="pb-1 font-normal">Mang theo</th></tr>
          </thead>
          <tbody>{active.map(p => <Row key={p.name} p={p} />)}</tbody>
        </table>
      </div>
      {off.length > 0 && (
        <details className="rounded ring-1 ring-gray-800 bg-gray-900/40">
          <summary className="cursor-pointer px-2 py-1 text-gray-400">Không nạp ở lượt này ({off.length})</summary>
          <ul className="px-2 pb-2 space-y-1">
            {off.map(p => (
              <li key={p.name}>
                <span className="text-gray-200">{p.name}</span>
                <span className="ml-1.5 text-[11px] px-1 rounded ring-1 ring-gray-700 text-gray-400" title={p.status}>{STATUS_VI[p.status] ?? p.status}</span>
                <span className="ml-1.5 text-[11px] text-gray-600">{SOURCE[p.source]?.label ?? p.source}</span>
                {(p.reasons?.length ?? 0) > 0 && <span className="block text-gray-500 pl-2">{p.reasons!.join('; ')}</span>}
              </li>
            ))}
          </ul>
        </details>
      )}
      {(loadout.errors?.length ?? 0) > 0 && (
        <ul className="text-amber-300 space-y-0.5">{loadout.errors!.map((e, i) => <li key={i}>{e}</li>)}</ul>
      )}
    </div>
  )
}

/** A run's IO, except a plugins event, which reads better as its table
 *  (the Raw tab still has the JSON). */
export function PluginsOrIO({ run, io, error, onRetry }: { run: RunNode; io?: RunIO; error?: string; onRetry: () => void }) {
  const loadout = isPluginsRun(run) && !error ? parseLoadout(io?.outputs) : null
  if (loadout) return <PluginsView loadout={loadout} />
  return <RunIOView run={run} io={io} error={error} onRetry={onRetry} />
}
