import { useEffect, useRef, useState, type ReactNode } from 'react'
import { tokens } from '../format'
import { CopyButton } from './IOView'
import PluginsView, { PluginsOrIO, parseLoadout } from './PluginsView'
import type { TraceIO } from './hooks/useTraceIO'
import { clockMs, dur, pct, usd } from './lib/fmt'
import { tryParse } from './lib/payload'
import { FOCUS, LEVEL_CHIP, effLevel, typeStyle } from './lib/style'
import type { Finding, RunNode, TraceInsights, TraceSummary } from './types'

type Tab = 'io' | 'meta' | 'raw'

function Chip({ label, children, title }: { label: string; children: ReactNode; title?: string }) {
  return (
    <span title={title} className="inline-flex items-baseline gap-1.5 px-2 py-1 rounded bg-gray-900 ring-1 ring-gray-800 text-xs">
      <span className="text-[11px] uppercase tracking-wide text-gray-500">{label}</span>
      <span className="font-mono text-gray-200">{children}</span>
    </span>
  )
}

function CostChip({ run, total }: { run: RunNode; total: number }) {
  const c = run.cost
  const cr = run.cache_read_tokens, inp = run.input_tokens
  const hit = inp + cr > 0 ? cr / (inp + cr) : null
  const rows: [string, number | undefined][] = [
    ['input', c?.input], ['output', c?.output], ['cache read', c?.cache_read], ['cache write', c?.cache_write],
  ]
  return (
    <span className="relative group inline-block">
      <button type="button" className={`inline-flex items-baseline gap-1.5 px-2 py-1 rounded bg-gray-900 ring-1 ring-gray-800 text-xs ${FOCUS}`} aria-describedby={`cost-${run.id}`}>
        <span className="text-[11px] uppercase tracking-wide text-gray-500">cost ⓘ</span>
        <span className="font-mono text-gray-200">{usd(total)}</span>
      </button>
      <span id={`cost-${run.id}`} role="tooltip"
        className="hidden group-hover:block group-focus-within:block absolute z-20 left-0 top-full mt-1 w-56 rounded bg-gray-950 ring-1 ring-gray-700 p-2 text-[12px] shadow-xl">
        {c ? rows.map(([k, v]) => (
          <span key={k} className="flex justify-between text-gray-400"><span>{k}</span><span className="font-mono text-gray-200">{usd(v ?? 0)}</span></span>
        )) : <span className="text-gray-500">Không có breakdown</span>}
        {c?.provided ? <span className="flex justify-between text-gray-400 mt-1"><span>CLI báo</span><span className="font-mono text-gray-200">{usd(c.provided)}</span></span> : null}
        {hit !== null && <span className="flex justify-between text-gray-400 mt-1 pt-1 border-t border-gray-800"><span>cache hit</span><span className="font-mono text-emerald-300">{pct(hit)}</span></span>}
      </span>
    </span>
  )
}

const SEG: { key: keyof TraceInsights['breakdown']; label: string; cls: string }[] = [
  { key: 'queue_ms', label: 'queue', cls: 'bg-orange-400' },
  { key: 'cli_start_ms', label: 'cli-start', cls: 'bg-amber-300' },
  { key: 'model_ms', label: 'model', cls: 'bg-cyan-500' },
  { key: 'tool_ms', label: 'tools', cls: 'bg-emerald-500' },
  { key: 'other_ms', label: 'khác', cls: 'bg-gray-500' },
]

const SEV: Record<Finding['severity'], string> = {
  info: 'bg-indigo-500/15 text-indigo-300 ring-indigo-500/30',
  warn: 'bg-amber-500/15 text-amber-300 ring-amber-500/30',
  high: 'bg-red-500/15 text-red-300 ring-red-500/30',
}

function Insights({ ins, onSelectRun }: { ins: TraceInsights; onSelectRun: (id: string) => void }) {
  const b = ins.breakdown
  const total = b.total_ms || SEG.reduce((a, s) => a + (b[s.key] || 0), 0)
  return (
    <div className="space-y-2">
      {total > 0 && (
        <div>
          <div className="flex h-3 rounded overflow-hidden ring-1 ring-gray-800" role="img"
            aria-label={SEG.map(s => `${s.label} ${dur(b[s.key])}`).join(', ')}>
            {SEG.map(s => b[s.key] > 0 && <div key={s.key} className={s.cls} style={{ width: `${(b[s.key] / total) * 100}%` }} title={`${s.label} ${dur(b[s.key])}`} />)}
          </div>
          <div className="mt-1 flex flex-wrap gap-x-3 gap-y-0.5 text-[12px] text-gray-400">
            {SEG.map(s => (
              <span key={s.key} className="inline-flex items-center gap-1">
                <span className={`h-2 w-2 rounded-sm ${s.cls}`} />{s.label} <span className="font-mono text-gray-300">{dur(b[s.key])}</span>
                <span className="text-gray-600">{pct(b[s.key] / total)}</span>
              </span>
            ))}
          </div>
        </div>
      )}
      {ins.findings.length > 0 && (
        <ul className="space-y-1">
          {ins.findings.map((f, i) => (
            <li key={i}>
              <button type="button" disabled={!f.run_ids?.length} onClick={() => f.run_ids?.[0] && onSelectRun(f.run_ids[0])}
                className={`w-full text-left rounded ring-1 ring-gray-800 bg-gray-900/60 hover:bg-gray-900 px-2 py-1.5 ${FOCUS}`}>
                <span className="flex items-center gap-2">
                  <span className={`text-[11px] px-1 rounded ring-1 ${SEV[f.severity] ?? SEV.info}`}>{f.severity}</span>
                  <span className="text-xs text-gray-200">{f.title}</span>
                  {f.run_ids?.length > 1 && <span className="text-[11px] text-gray-600 ml-auto">{f.run_ids.length} node</span>}
                </span>
                {f.detail && <span className="block text-[12px] text-gray-500 mt-0.5">{f.detail}</span>}
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

function scalars(run: RunNode): [string, string][] {
  return Object.entries(run)
    .filter(([k, v]) => k !== 'tags' && (v === null || typeof v !== 'object') && v !== '' && v !== undefined)
    .map(([k, v]) => [k, String(v)])
}

interface Props {
  run: RunNode
  root: TraceSummary
  isRoot: boolean
  /** the plugins event that goes with this run — the trace's last for the
   *  root, its own call's last for an llm run — its output length as the
   *  tree last read it, and how many calls the trace has */
  pluginsRunId?: string
  pluginsOutputLen?: number
  pluginCalls?: number
  insights?: TraceInsights | null
  io: TraceIO
  onSelectRun: (id: string) => void
  onTagSearch: (q: string) => void
}

export default function DetailPanel({ run, root, isRoot, pluginsRunId, pluginsOutputLen, pluginCalls = 0, insights, io, onSelectRun, onTagSearch }: Props) {
  const [tab, setTab] = useState<Tab>('io')

  // Pending runs change under us, so ask again whenever they move — and so
  // does a finished event whose output was rewritten since it was cached
  // (the plugins event, once the CLI reports its MCP servers).
  const stale = (id: string, len?: number) => { const c = io.get(id); return !!c && len !== undefined && c.output_len !== len }
  useEffect(() => { io.request([run.id], run.status === 'pending' || stale(run.id, run.output_len)) }, [run.id, run.status, run.ended_at, run.output_len]) // eslint-disable-line react-hooks/exhaustive-deps
  // The plugins row can move on while its first fetch is still in flight
  // (MCP report lands mid-request): look again when the cache fills
  // (io.version), but refetch at most once per length seen, so a row whose
  // length never matches (pruned meanwhile) cannot spin.
  const refetched = useRef('')
  useEffect(() => {
    if (!pluginsRunId) return
    const key = `${pluginsRunId}:${pluginsOutputLen}`
    const fresh = stale(pluginsRunId, pluginsOutputLen) && refetched.current !== key
    if (fresh) refetched.current = key
    io.request([pluginsRunId], fresh)
  }, [pluginsRunId, pluginsOutputLen, io.version]) // eslint-disable-line react-hooks/exhaustive-deps
  const showPlugins = !!pluginsRunId && pluginsRunId !== run.id
  const loadout = showPlugins ? parseLoadout(io.get(pluginsRunId!)?.outputs) : null

  const ts = typeStyle(run.run_type)
  const level = effLevel(run)
  const cost = isRoot ? root.cost_usd || run.cost_usd : run.cost_usd
  const tok = isRoot && root.tokens ? root.tokens : run.input_tokens + run.output_tokens
  const ttft = run.ttft_ms ?? (isRoot ? root.ttft_ms : 0)
  const ioData = io.get(run.id)

  return (
    <div className="h-full overflow-y-auto">
      <div className="p-4 space-y-3">
        <div>
          <div className="flex items-center gap-2 flex-wrap">
            <span className={`text-[11px] px-1.5 py-0.5 rounded ring-1 ${ts.chip}`}>{run.run_type}</span>
            <h2 className="text-sm font-medium text-gray-100 break-all">{run.name}</h2>
            {level !== 'DEFAULT' && <span className={`text-[11px] px-1.5 py-0.5 rounded ring-1 ${LEVEL_CHIP[level]}`}>{level}</span>}
            <span className={`text-[11px] px-1.5 py-0.5 rounded ring-1 ${run.status === 'error' ? LEVEL_CHIP.ERROR : run.status === 'pending' ? LEVEL_CHIP.WARNING : 'bg-emerald-500/15 text-emerald-300 ring-emerald-500/30'}`}>{run.status}</span>
            <span className="ml-auto flex items-center gap-1 text-[12px] text-gray-600 font-mono">{run.id.slice(0, 8)}<CopyButton text={run.id} /></span>
          </div>
        </div>

        <div className="flex flex-wrap gap-1.5">
          <Chip label="bắt đầu">{clockMs(run.started_at)}</Chip>
          <Chip label="latency">{run.duration_ms > 0 ? dur(run.duration_ms) : run.status === 'pending' ? 'đang chạy' : '—'}</Chip>
          {ttft > 0 && <Chip label="ttft">{dur(ttft)}</Chip>}
          {(cost > 0 || run.cost) && <CostChip run={run} total={cost} />}
          {(tok > 0 || run.cache_read_tokens > 0) && (
            <Chip label="tokens" title="in / out / cache read / cache write">
              {tokens(run.input_tokens)} in · {tokens(run.output_tokens)} out
              {run.cache_read_tokens > 0 && ` · ${tokens(run.cache_read_tokens)} cache`}
              {isRoot && root.tokens > 0 && run.input_tokens + run.output_tokens === 0 && `${tokens(root.tokens)}`}
            </Chip>
          )}
          {run.context_tokens > 0 && <Chip label="ctx">{tokens(run.context_tokens)}</Chip>}
          {(run.model || (isRoot && root.model)) && <Chip label="model">{run.model || root.model}</Chip>}
        </div>

        {(run.error || run.status_message || level === 'ERROR' || level === 'WARNING') && (run.error || run.status_message) && (
          <div className={`text-xs rounded p-2 whitespace-pre-wrap ring-1 ${level === 'WARNING' ? 'text-amber-200 bg-amber-500/10 ring-amber-500/30' : 'text-red-300 bg-red-500/10 ring-red-500/30'}`}>
            {run.status_message && <div className="font-medium">{run.status_message}</div>}
            {run.error && run.error !== run.status_message && <div>{run.error}</div>}
          </div>
        )}

        {isRoot && insights && <Insights ins={insights} onSelectRun={onSelectRun} />}

        {showPlugins && (
          <section aria-label="Plugin đã nạp" className="space-y-1.5">
            <div className="flex items-center gap-2">
              <h3 className="text-[11px] uppercase tracking-wide text-gray-500">Plugin đã nạp</h3>
              {isRoot && pluginCalls > 1 && <span className="text-[11px] text-gray-600" title="Trace có nhiều lần gọi CLI; mỗi lần có danh sách riêng dưới node llm của nó">lần gọi cuối, trong {pluginCalls}</span>}
              <button type="button" onClick={() => onSelectRun(pluginsRunId!)} className={`ml-auto text-[11px] text-indigo-300 hover:underline ${FOCUS}`}>mở node</button>
            </div>
            {loadout
              ? <PluginsView loadout={loadout} />
              : io.error(pluginsRunId!)
                ? <div className="text-xs text-red-300">Không tải được danh sách plugin: {io.error(pluginsRunId!)} <button type="button" onClick={() => io.retry(pluginsRunId!)} className={`underline ${FOCUS}`}>Thử lại</button></div>
                : <div className="text-xs text-gray-500">Đang tải…</div>}
          </section>
        )}

        <div role="tablist" className="flex gap-1 border-b border-gray-800">
          {([['io', 'IO'], ['meta', 'Metadata'], ['raw', 'Raw']] as const).map(([k, l]) => (
            <button key={k} role="tab" type="button" aria-selected={tab === k} onClick={() => setTab(k)}
              className={`px-3 py-1.5 text-xs -mb-px border-b-2 ${FOCUS} ${tab === k ? 'border-indigo-400 text-indigo-200' : 'border-transparent text-gray-500 hover:text-gray-300'}`}>{l}</button>
          ))}
        </div>

        {tab === 'io' && <PluginsOrIO run={run} io={ioData} error={io.error(run.id)} onRetry={() => io.retry(run.id)} />}

        {tab === 'meta' && (
          <div className="space-y-3">
            {(run.tags?.length ?? 0) > 0 && (
              <div className="flex flex-wrap gap-1">
                {run.tags!.map(t => (
                  <button key={t} type="button" title="Tìm mọi trace mang tag này"
                    onClick={() => onTagSearch(t.includes(':') ? t.slice(t.indexOf(':') + 1) : t)}
                    className={`px-1.5 py-0.5 text-[11px] font-mono rounded ring-1 ring-gray-800 text-gray-500 hover:text-indigo-300 hover:ring-indigo-500/40 ${FOCUS}`}>{t}</button>
                ))}
              </div>
            )}
            <dl className="text-xs grid grid-cols-[max-content_1fr] gap-x-4 gap-y-1">
              {scalars(run).map(([k, v]) => (
                <div key={k} className="contents">
                  <dt className="font-mono text-gray-500">{k}</dt>
                  <dd className="text-gray-300 break-all">{v}</dd>
                </div>
              ))}
            </dl>
          </div>
        )}

        {tab === 'raw' && (() => {
          const raw = JSON.stringify({
            node: run,
            io: ioData ? { inputs: tryParse(ioData.inputs) ?? ioData.inputs, outputs: tryParse(ioData.outputs) ?? ioData.outputs, truncated: ioData.truncated } : undefined,
          }, null, 2)
          return (
            <div>
              <div className="mb-1"><CopyButton text={raw} /></div>
              <pre className="text-xs font-mono text-gray-300 bg-gray-950 rounded p-2 ring-1 ring-gray-800 overflow-auto max-h-[70vh]">{raw.length > 200_000 ? raw.slice(0, 20_000) + '\n…' : raw}</pre>
            </div>
          )
        })()}
      </div>
    </div>
  )
}
