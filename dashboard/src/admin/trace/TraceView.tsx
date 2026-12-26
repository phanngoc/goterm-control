import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { tokens } from '../format'
import DetailPanel from './DetailPanel'
import { isPluginsRun } from './PluginsView'
import { CopyButton } from './IOView'
import SessionView from './SessionView'
import SplitPane from './SplitPane'
import TraceLog from './TraceLog'
import TraceTimeline from './TraceTimeline'
import TraceTree, { type ViewSettings } from './TraceTree'
import { useTraceIO } from './hooks/useTraceIO'
import { writeParams } from './hooks/useUrlParams'
import { dur, usd } from './lib/fmt'
import { FOCUS, LEVELS, STATUS_DOT } from './lib/style'
import {
  ancestorsOf, buildTree, collapsibleIds, flatten, matchRuns, totalsOf, traceBounds,
} from './lib/tree'
import type { Level, TraceGetResult, TraceInsights } from './types'

type Call = (method: string, params?: any) => Promise<any>
export type ViewKind = 'tree' | 'timeline' | 'log'

const SETTINGS_KEY = 'bomclaw.trace.settings'
const DEFAULT_SETTINGS: ViewSettings = { duration: true, cost: true, tokens: true, minLevel: 'DEFAULT' }

function loadSettings(): ViewSettings {
  try { return { ...DEFAULT_SETTINGS, ...JSON.parse(localStorage.getItem(SETTINGS_KEY) ?? '{}') } } catch { return DEFAULT_SETTINGS }
}

const BTN = `px-2 py-1 text-xs rounded ring-1 ring-gray-700 text-gray-300 hover:bg-gray-800 ${FOCUS}`

interface Props {
  call: Call
  traceId: string
  initialObs: string
  initialView: ViewKind
  onBack: () => void
  onOpenTrace: (id: string) => void
  onTagSearch: (q: string) => void
}

export default function TraceView({ call, traceId, initialObs, initialView, onBack, onOpenTrace, onTagSearch }: Props) {
  const [data, setData] = useState<TraceGetResult | null>(null)
  const [error, setError] = useState('')
  const [insights, setInsights] = useState<TraceInsights | null>(null)
  const [view, setView] = useState<ViewKind>(initialView)
  const [obs, setObs] = useState(initialObs)
  const [collapsed, setCollapsed] = useState<Set<string>>(new Set())
  const [search, setSearch] = useState('')
  const [settings, setSettings] = useState<ViewSettings>(loadSettings)
  const [menu, setMenu] = useState(false)
  const [session, setSession] = useState(false)
  const [now, setNow] = useState(() => Date.now())
  const [note, setNote] = useState('')
  const io = useTraceIO(call)
  const searchRef = useRef<HTMLInputElement>(null)

  const load = useCallback(async () => {
    try {
      const r: TraceGetResult = await call('traces.get', { trace_id: traceId })
      setData(r); setError('')
    } catch (e: any) { setError(String(e?.message ?? e)) }
  }, [call, traceId])

  useEffect(() => { setData(null); setInsights(null); setSession(false); void load() }, [load])

  const pending = data?.root.status === 'pending'
  // A running turn: refetch every 2s, and tick `now` so pending bars grow.
  useEffect(() => {
    if (!pending) return
    const a = setInterval(() => void load(), 2000)
    const b = setInterval(() => setNow(Date.now()), 1000)
    return () => { clearInterval(a); clearInterval(b) }
  }, [pending, load])

  const status = data?.root.status
  useEffect(() => {
    if (!status) return
    let off = false
    call('traces.insights', { trace_id: traceId }).then((r: TraceInsights) => { if (!off) setInsights(r) }).catch(() => { /* old traces: no insights */ })
    return () => { off = true }
  }, [call, traceId, status])

  useEffect(() => { setNote(data?.root.note ?? '') }, [data?.root.note, traceId])
  useEffect(() => { writeParams({ obs: obs || null, view: view === 'tree' ? null : view }) }, [obs, view])
  useEffect(() => { try { localStorage.setItem(SETTINGS_KEY, JSON.stringify(settings)) } catch { /* ignore */ } }, [settings])

  const runs = data?.runs
  const tree = useMemo(() => buildTree(runs ?? [], settings.minLevel), [runs, settings.minLevel])
  const matches = useMemo(() => (search.trim() && runs ? matchRuns(runs, search) : null), [runs, search])
  const forceOpen = useMemo(() => (matches ? ancestorsOf(tree, matches) : undefined), [tree, matches])
  const rows = useMemo(() => flatten(tree.roots, collapsed, forceOpen), [tree, collapsed, forceOpen])
  const bounds = useMemo(() => traceBounds(runs ?? [], now), [runs, now])

  const rootRun = runs?.find(r => !r.parent_run_id) ?? runs?.[0]
  const selected = (obs && runs?.find(r => r.id === obs)) || rootRun
  // What each CLI call loaded: an event under its llm run. The root shows
  // the latest call's; an llm run its own — the last, when a retry inside
  // the call loaded another kit (the MCP report goes to that one).
  const pluginRuns = useMemo(() => (runs ?? []).filter(isPluginsRun), [runs])
  const pluginsRun = !selected ? undefined
    : selected.id === rootRun?.id ? pluginRuns[pluginRuns.length - 1]
    : selected.run_type === 'llm' ? pluginRuns.filter(p => p.parent_run_id === selected.id).pop()
    : undefined
  const rootMs = data ? (data.root.duration_ms > 0 && data.root.status !== 'pending' ? data.root.duration_ms : bounds.total) : 1
  const totals = useMemo(() => totalsOf(tree, rootMs, data?.root.cost_usd ?? 0), [tree, rootMs, data?.root.cost_usd])

  const select = useCallback((id: string) => { setObs(id); setSession(false) }, [])
  const toggle = useCallback((id: string) => setCollapsed(s => { const n = new Set(s); n.has(id) ? n.delete(id) : n.add(id); return n }), [])

  const bookmark = async (bookmarked: boolean, n: string) => {
    if (!data) return
    setData({ ...data, root: { ...data.root, bookmarked, note: n } })
    try { await call('traces.bookmark', { trace_id: traceId, bookmarked, note: n }) } catch { void load() }
  }

  if (error && !data) return <div className="p-6 text-sm text-red-300">{error} <button className={`underline ${FOCUS}`} onClick={() => void load()}>Thử lại</button></div>
  if (!data || !rootRun || !selected) return <div className="p-6 text-sm text-gray-500">Đang tải trace…</div>

  const r = data.root
  const sessionKey = r.session_id || r.channel_id

  const left = (
    <>
      <div className="p-2 space-y-2 border-b border-gray-800 shrink-0">
        <div className="flex items-center gap-1.5">
          <div role="tablist" className="flex rounded ring-1 ring-gray-700 overflow-hidden">
            {([['tree', 'Cây'], ['timeline', 'Timeline'], ['log', 'Log']] as const).map(([k, l]) => (
              <button key={k} role="tab" type="button" aria-selected={view === k} onClick={() => setView(k)}
                className={`px-2.5 py-1 text-xs ${FOCUS} ${view === k ? 'bg-indigo-500/20 text-indigo-200' : 'text-gray-400 hover:bg-gray-800'}`}>{l}</button>
            ))}
          </div>
          {view === 'tree' && (
            <>
              <button type="button" className={BTN} onClick={() => setCollapsed(new Set())} title="Mở hết" aria-label="Mở hết">⊞</button>
              <button type="button" className={BTN} onClick={() => setCollapsed(new Set(collapsibleIds(tree)))} title="Gập hết" aria-label="Gập hết">⊟</button>
            </>
          )}
          <div className="relative ml-auto">
            <button type="button" className={BTN} onClick={() => setMenu(m => !m)} aria-haspopup="true" aria-expanded={menu} aria-label="Cài đặt hiển thị">⚙</button>
            {menu && (
              <>
                <div className="fixed inset-0 z-10" onClick={() => setMenu(false)} />
                <div role="menu" className="absolute right-0 top-full mt-1 z-20 w-56 rounded bg-gray-950 ring-1 ring-gray-700 p-3 space-y-2 text-xs shadow-xl">
                  {([['duration', 'Hiện thời lượng'], ['cost', 'Hiện cost'], ['tokens', 'Hiện tokens']] as const).map(([k, l]) => (
                    <label key={k} className="flex items-center gap-2 text-gray-300">
                      <input type="checkbox" checked={settings[k]} onChange={e => setSettings(s => ({ ...s, [k]: e.target.checked }))} className={FOCUS} />{l}
                    </label>
                  ))}
                  <label className="flex items-center justify-between gap-2 text-gray-300">Mức tối thiểu
                    <select value={settings.minLevel} onChange={e => setSettings(s => ({ ...s, minLevel: e.target.value as Level }))}
                      className={`bg-gray-900 rounded ring-1 ring-gray-700 px-1 py-0.5 ${FOCUS}`}>
                      {LEVELS.map(l => <option key={l} value={l}>{l}</option>)}
                    </select>
                  </label>
                  <p className="text-[12px] text-gray-600">Node bị ẩn: con của nó được đưa lên cha, không mất nhánh.</p>
                </div>
              </>
            )}
          </div>
        </div>
        <div className="flex items-center gap-2">
          <input ref={searchRef} value={search} onChange={e => setSearch(e.target.value)} placeholder="Tìm trong trace…" aria-label="Tìm trong trace"
            className={`flex-1 min-w-0 px-2 py-1 text-xs bg-gray-950 rounded ring-1 ring-gray-800 text-gray-200 placeholder:text-gray-600 ${FOCUS}`} />
          {matches && <span className="text-[12px] text-gray-500 shrink-0">{matches.size} kết quả</span>}
        </div>
      </div>
      <div className="flex-1 min-h-0">
        {view === 'tree' && <TraceTree rows={rows} selectedId={selected.id} matches={matches} totals={totals} settings={settings} io={io} now={now} onSelect={select} onToggle={toggle} />}
        {view === 'timeline' && <TraceTimeline rows={rows} selectedId={selected.id} matches={matches} bounds={bounds} now={now} onSelect={select} />}
        {view === 'log' && <TraceLog tree={tree} selectedId={selected.id} matches={matches} bounds={bounds} io={io} now={now} onSelect={select} />}
      </div>
      {data.linked?.length > 0 && (
        <div className="border-t border-gray-800 max-h-32 overflow-y-auto shrink-0">
          {data.linked.map(l => (
            <button key={l.trace_id} type="button" onClick={() => onOpenTrace(l.trace_id)}
              className={`w-full text-left px-3 py-1.5 text-xs flex items-center gap-2 hover:bg-gray-900 ${FOCUS}`}>
              <span className="text-fuchsia-300">⇢ task:</span>
              <span className="text-gray-200 truncate">{l.title}</span>
              <span className="text-gray-500 shrink-0">({l.agent_id})</span>
              <span className="ml-auto font-mono text-gray-500 shrink-0">{dur(l.duration_ms)}</span>
            </button>
          ))}
        </div>
      )}
    </>
  )

  const right = session
    ? <SessionView call={call} root={r} onOpen={onOpenTrace} onClose={() => setSession(false)} />
    : <DetailPanel key={selected.id} run={selected} root={r} isRoot={selected.id === rootRun.id} pluginsRunId={pluginsRun?.id} pluginsOutputLen={pluginsRun?.output_len} pluginCalls={pluginRuns.length}
        insights={insights} io={io} onSelectRun={select} onTagSearch={onTagSearch} />

  return (
    <div className="h-full flex flex-col min-h-0">
      <div className="px-3 py-2 border-b border-gray-800 bg-gray-900/60 shrink-0">
        <div className="flex items-center gap-2 flex-wrap">
          <button type="button" onClick={onBack} className={BTN} aria-label="Về danh sách">← Traces</button>
          <span className={`h-2 w-2 rounded-full ${STATUS_DOT[r.status] ?? ''}`} title={r.status} />
          <span className="text-sm font-medium text-gray-100 truncate max-w-[40ch]" title={r.name}>{r.name}</span>
          <span className="text-[12px] px-1.5 py-0.5 rounded ring-1 ring-gray-700 text-gray-400">{r.agent_id}</span>
          <span className="text-xs font-mono text-gray-400">{r.status === 'pending' ? 'đang chạy…' : dur(r.duration_ms)}</span>
          {r.ttft_ms > 0 && <span className="text-xs font-mono text-gray-500">ttft {dur(r.ttft_ms)}</span>}
          <span className="text-xs font-mono text-gray-400">{usd(r.cost_usd)}</span>
          <span className="text-xs font-mono text-gray-500">{tokens(r.tokens)} tok</span>
          <button type="button" onClick={() => void bookmark(!r.bookmarked, note)} aria-pressed={r.bookmarked}
            aria-label={r.bookmarked ? 'Bỏ bookmark' : 'Bookmark'} title={r.bookmarked ? 'Bỏ bookmark' : 'Bookmark: giữ mãi'}
            className={`text-base leading-none px-1 rounded ${FOCUS} ${r.bookmarked ? 'text-amber-300' : 'text-gray-600 hover:text-gray-300'}`}>{r.bookmarked ? '★' : '☆'}</button>
          {r.bookmarked && (
            <input value={note} onChange={e => setNote(e.target.value)} placeholder="ghi chú…" aria-label="Ghi chú"
              onBlur={() => { if (note !== (r.note ?? '')) void bookmark(true, note) }}
              onKeyDown={e => { if (e.key === 'Enter') (e.target as HTMLInputElement).blur() }}
              className={`w-48 px-2 py-0.5 text-xs bg-gray-950 rounded ring-1 ring-gray-800 text-gray-200 ${FOCUS}`} />
          )}
          <span className="ml-auto flex items-center gap-2">
            {sessionKey && <button type="button" className={BTN} onClick={() => setSession(s => !s)} aria-pressed={session}>Session</button>}
            <span className="font-mono text-[12px] text-gray-600">{r.trace_id.slice(0, 8)}</span>
            <CopyButton text={r.trace_id} label="copy id" />
          </span>
        </div>
      </div>
      <SplitPane left={left} right={right} picked={session ? 'session' : selected.id} />
    </div>
  )
}
