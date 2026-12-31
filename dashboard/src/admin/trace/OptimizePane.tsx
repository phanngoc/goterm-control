import { useEffect, useMemo, useState } from 'react'
import { ago } from '../format'
import { dur, pct, usd } from './lib/fmt'
import { FOCUS } from './lib/style'
import type { Percentiles, TracesStats } from './types'

type Call = (method: string, params?: any) => Promise<any>

const WINDOWS = [{ k: '24h', ms: 86_400_000 }, { k: '7d', ms: 7 * 86_400_000 }, { k: '30d', ms: 30 * 86_400_000 }]
/** coord.CacheMiss causes, as the owner reads them. */
const MISS_CAUSE: Record<string, string> = { 'idle over 1h': 'thread nghỉ quá 1 giờ', 'model changed': 'đổi model', unknown: 'chưa rõ' }


const PALETTE = ['bg-brand', 'bg-violet-500', 'bg-emerald-500', 'bg-amber-500', 'bg-rose-500', 'bg-cyan-500', 'bg-fuchsia-500', 'bg-lime-500']

function Kpi({ label, p }: { label: string; p?: Percentiles }) {
  return (
    <div className="rounded-lg bg-gray-900 ring-1 ring-gray-800 p-3">
      <div className="text-[12px] uppercase tracking-wide text-gray-500">{label}</div>
      <div className="mt-1 flex items-baseline gap-4">
        <div><span className="text-lg font-mono text-gray-100">{p && p.n ? dur(p.p50) : '—'}</span><span className="ml-1 text-[11px] text-gray-500">p50</span></div>
        <div><span className="text-lg font-mono text-gray-300">{p && p.n ? dur(p.p95) : '—'}</span><span className="ml-1 text-[11px] text-gray-500">p95</span></div>
      </div>
      <div className="text-[11px] text-gray-600 mt-0.5">n = {p?.n ?? 0}</div>
    </div>
  )
}

export default function OptimizePane({ call, agents, onOpenTrace }: { call: Call; agents: string[]; onOpenTrace: (id: string) => void }) {
  const [win, setWin] = useState(WINDOWS[0])
  const [agent, setAgent] = useState('')
  const [stats, setStats] = useState<TracesStats | null>(null)
  const [err, setErr] = useState('')
  const [loading, setLoading] = useState(false)

  useEffect(() => {
    let off = false
    setLoading(true); setErr('')
    const since = new Date(Date.now() - win.ms).toISOString()
    call('traces.stats', { since, agent_id: agent || undefined })
      .then((r: TracesStats) => { if (!off) setStats(r) })
      .catch((e: any) => { if (!off) setErr(String(e?.message ?? e)) })
      .finally(() => { if (!off) setLoading(false) })
    return () => { off = true }
  }, [call, win, agent])

  // Days × models for the stacked chart.
  const chart = useMemo(() => {
    const days = new Map<string, Map<string, number>>()
    const models = new Map<string, number>()
    for (const c of stats?.cost_by_day ?? []) {
      const d = days.get(c.day) ?? new Map<string, number>()
      d.set(c.model, (d.get(c.model) ?? 0) + c.cost_usd)
      days.set(c.day, d)
      models.set(c.model, (models.get(c.model) ?? 0) + c.cost_usd)
    }
    const order = [...models.entries()].sort((a, b) => b[1] - a[1]).map(e => e[0])
    const list = [...days.entries()].sort((a, b) => a[0].localeCompare(b[0]))
    const max = Math.max(0.0001, ...list.map(([, m]) => [...m.values()].reduce((a, b) => a + b, 0)))
    return { list, order, max }
  }, [stats])

  const sel = `px-2 py-1 text-xs bg-gray-950 rounded ring-1 ring-gray-800 text-gray-300 ${FOCUS}`
  const tools = [...(stats?.top_tools ?? [])].sort((a, b) => b.total_ms - a.total_ms)
  const cache = [...(stats?.cache ?? [])].sort((a, b) => a.hit_rate - b.hit_rate)

  return (
    <div className="h-full overflow-y-auto">
      <div className="p-4 space-y-5 max-w-6xl">
        <div className="flex items-center gap-2">
          <div role="group" aria-label="Khoảng thời gian" className="flex rounded ring-1 ring-gray-700 overflow-hidden">
            {WINDOWS.map(w => (
              <button key={w.k} type="button" aria-pressed={win.k === w.k} onClick={() => setWin(w)}
                className={`px-3 py-1 text-xs ${FOCUS} ${win.k === w.k ? 'bg-indigo-500/20 text-indigo-200' : 'text-gray-400 hover:bg-gray-800'}`}>{w.k}</button>
            ))}
          </div>
          <select value={agent} onChange={e => setAgent(e.target.value)} className={sel} aria-label="Agent">
            <option value="">mọi agent</option>
            {agents.map(a => <option key={a} value={a}>{a}</option>)}
          </select>
          {stats && <span className="text-xs text-gray-500">{stats.turns} turn</span>}
          {loading && <span className="text-xs text-gray-600">Đang tải…</span>}
        </div>
        {err && <div className="text-xs text-red-300">{err}</div>}

        {stats && (
          <>
            <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
              <Kpi label="Latency" p={stats.latency_ms} />
              <Kpi label="TTFT" p={stats.ttft_ms} />
              <Kpi label="CLI start" p={stats.cli_start_ms} />
              <Kpi label="Queue" p={stats.queue_ms} />
            </div>

            <section>
              <h3 className="text-xs uppercase tracking-wide text-gray-500 mb-2">Tool chậm nhất (theo tổng thời gian)</h3>
              {tools.length === 0 ? <div className="text-xs text-gray-600">Không có dữ liệu.</div> : (
                <table className="w-full text-xs">
                  <thead><tr className="text-left text-gray-600 border-b border-gray-800">
                    <th className="py-1 font-normal">Tool</th><th className="font-normal text-right">Lượt</th><th className="font-normal text-right">Tổng</th>
                    <th className="font-normal text-right">TB</th><th className="font-normal text-right">p95</th><th className="font-normal text-right">Lỗi</th>
                  </tr></thead>
                  <tbody>
                    {tools.slice(0, 15).map(t => (
                      <tr key={t.name} className="border-b border-gray-800/50 font-mono">
                        <td className="py-1 text-gray-200 font-sans">{t.name}</td>
                        <td className="text-right text-gray-400">{t.calls}</td><td className="text-right text-gray-300">{dur(t.total_ms)}</td>
                        <td className="text-right text-gray-400">{dur(t.avg_ms)}</td><td className="text-right text-gray-400">{dur(t.p95_ms)}</td>
                        <td className={`text-right ${t.errors > 0 ? 'text-red-400' : 'text-gray-600'}`}>{t.errors}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
            </section>

            <div className="grid lg:grid-cols-2 gap-5">
              <section>
                <h3 className="text-xs uppercase tracking-wide text-gray-500 mb-2">Cache hit theo agent</h3>
                {cache.length === 0 ? <div className="text-xs text-gray-600">Không có dữ liệu.</div> : (
                  <ul className="space-y-1.5">
                    {cache.map(c => (
                      <li key={c.agent_id} className="flex items-center gap-2 text-xs">
                        <span className="w-24 truncate text-gray-300">{c.agent_id}</span>
                        <span className="flex-1 h-3 rounded bg-gray-900 ring-1 ring-gray-800 overflow-hidden" role="img" aria-label={`cache hit ${pct(c.hit_rate)}`}>
                          <span className={`block h-full ${c.hit_rate < 0.5 ? 'bg-amber-500' : 'bg-emerald-500'}`} style={{ width: `${Math.min(100, c.hit_rate * 100)}%` }} />
                        </span>
                        <span className="w-10 text-right font-mono text-gray-300">{pct(c.hit_rate)}</span>
                      </li>
                    ))}
                  </ul>
                )}
                {(stats.cache_misses ?? []).length > 0 && (
                  <>
                    <h4 className="text-xs text-gray-500 mt-4 mb-1">Phải ghi lại cache vì</h4>
                    <ul className="space-y-1">
                      {(stats.cache_misses ?? []).map(m => (
                        <li key={m.cause} className="flex items-center gap-3 text-xs">
                          <span className="flex-1 min-w-0 truncate text-gray-300">{MISS_CAUSE[m.cause] ?? m.cause}</span>
                          <span className="font-mono text-gray-400">{m.count} lần</span>
                          <span className="font-mono text-gray-400">{Math.round(m.cache_write / 1000)}k token</span>
                          <span className="font-mono text-gray-300 w-14 text-right">{usd(m.cost_usd)}</span>
                        </li>
                      ))}
                    </ul>
                  </>
                )}
              </section>

              <section>
                <h3 className="text-xs uppercase tracking-wide text-gray-500 mb-2">Cost mỗi ngày theo model</h3>
                {chart.list.length === 0 ? <div className="text-xs text-gray-600">Không có dữ liệu.</div> : (
                  <>
                    <div className="flex items-end gap-1 h-40 border-b border-gray-800">
                      {chart.list.map(([day, m]) => {
                        const sum = [...m.values()].reduce((a, b) => a + b, 0)
                        return (
                          <div key={day} className="flex-1 min-w-0 h-full flex flex-col justify-end group relative" title={`${day}: ${usd(sum)}`}>
                            <div className="flex flex-col-reverse" style={{ height: `${(sum / chart.max) * 100}%` }}>
                              {chart.order.map((model, i) => m.has(model) && (
                                <div key={model} className={`${PALETTE[i % PALETTE.length]}`} style={{ height: `${(m.get(model)! / sum) * 100}%` }} title={`${model}: ${usd(m.get(model)!)}`} />
                              ))}
                            </div>
                          </div>
                        )
                      })}
                    </div>
                    <div className="flex justify-between text-[11px] text-gray-600 mt-1 font-mono"><span>{chart.list[0][0]}</span><span>max {usd(chart.max)}</span><span>{chart.list[chart.list.length - 1][0]}</span></div>
                    <ul className="mt-2 flex flex-wrap gap-x-3 gap-y-1 text-[12px] text-gray-400">
                      {chart.order.map((m, i) => <li key={m} className="inline-flex items-center gap-1"><span className={`h-2 w-2 rounded-sm ${PALETTE[i % PALETTE.length]}`} />{m || '(không rõ)'}</li>)}
                    </ul>
                  </>
                )}
              </section>
            </div>

            <section>
              <h3 className="text-xs uppercase tracking-wide text-gray-500 mb-2">Trace bị gắn cờ</h3>
              {stats.flagged.length === 0 ? <div className="text-xs text-gray-600">Không có trace nào.</div> : (
                <ul>
                  {stats.flagged.map(f => (
                    <li key={f.trace_id}>
                      <button type="button" onClick={() => onOpenTrace(f.trace_id)}
                        className={`w-full text-left flex items-center gap-3 px-2 py-1.5 border-b border-gray-800/50 hover:bg-gray-900 ${FOCUS}`}>
                        <span className="text-sm text-gray-200 truncate flex-1">{f.name}</span>
                        <span className="text-[12px] text-gray-500">{f.agent_id}</span>
                        <span className="text-[12px] text-amber-300 truncate max-w-[40ch]">{f.top}</span>
                        <span className="text-[12px] font-mono text-gray-500">{f.findings} phát hiện</span>
                        <span className="text-[12px] text-gray-600 w-16 text-right">{ago(f.started_at)}</span>
                      </button>
                    </li>
                  ))}
                </ul>
              )}
            </section>
          </>
        )}
      </div>
    </div>
  )
}
