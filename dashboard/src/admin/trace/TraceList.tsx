import { useCallback, useEffect, useRef, useState, type KeyboardEvent } from 'react'
import { ago, clock, tokens, truncate } from '../format'
import { dur, usd } from './lib/fmt'
import { FOCUS, LEVEL_CHIP, STATUS_DOT, effLevel } from './lib/style'
import { usePhone } from '../../lib/phone'
import type { Level, Status, TraceKind, TraceSummary, TracesListParams, TracesListResult } from './types'

type Call = (method: string, params?: any) => Promise<any>

export interface ListFilters {
  search: string
  agent: string
  kind: TraceKind | ''
  status: Status | ''
  errorsOnly: boolean
  sort: 'recent' | 'slowest' | 'costliest'
  bookmarked: boolean
  live: boolean
}

export const DEFAULT_FILTERS: ListFilters = {
  search: '', agent: '', kind: '', status: '', errorsOnly: false, sort: 'recent', bookmarked: false, live: true,
}

const PAGE = 50
const COLS = 'grid grid-cols-[104px_88px_64px_minmax(260px,1fr)_68px_60px_68px_64px_44px_72px_120px] gap-x-3 items-center'

const KIND_CHIP: Record<string, string> = {
  turn: 'bg-indigo-500/15 text-indigo-300 ring-indigo-500/30',
  task: 'bg-fuchsia-500/15 text-fuchsia-300 ring-fuchsia-500/30',
  schedule: 'bg-slate-500/20 text-slate-300 ring-slate-500/40',
  memory: 'bg-amber-500/15 text-amber-300 ring-amber-500/30',
  other: 'bg-gray-500/15 text-gray-300 ring-gray-500/30',
}

function worst(t: TraceSummary): Level {
  const l = effLevel({ level: t.worst_level, status: t.status })
  return t.errors > 0 && l === 'DEFAULT' ? 'ERROR' : l
}

interface Props {
  call: Call
  agents: string[]
  filters: ListFilters
  onFilters: (f: ListFilters) => void
  /** hidden while a trace is open: no polling, but state and scroll survive */
  active: boolean
  selectedId: string
  onOpen: (id: string) => void
}

export default function TraceList({ call, agents, filters, onFilters, active, selectedId, onOpen }: Props) {
  const [traces, setTraces] = useState<TraceSummary[]>([])
  const [cursor, setCursor] = useState<string | undefined>()
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [cur, setCur] = useState(-1)
  const [searchText, setSearchText] = useState(filters.search)
  const reqId = useRef(0)
  const pages = useRef(1)
  const listRef = useRef<HTMLDivElement>(null)
  // Eleven columns do not fit a phone: a row there is two lines.
  const phone = usePhone()

  // Typing is debounced into the filter so each keystroke is not a query.
  useEffect(() => { setSearchText(filters.search) }, [filters.search])
  useEffect(() => {
    if (searchText === filters.search) return
    const t = setTimeout(() => onFilters({ ...filters, search: searchText }), 300)
    return () => clearTimeout(t)
  }, [searchText]) // eslint-disable-line react-hooks/exhaustive-deps

  const params = useCallback((cursorArg?: string): TracesListParams => ({
    agent_id: filters.agent || undefined,
    kind: filters.kind,
    status: filters.status || undefined,
    level: filters.errorsOnly ? 'WARNING' : undefined,
    search: filters.search || undefined,
    bookmarked: filters.bookmarked || undefined,
    sort: filters.sort,
    cursor: cursorArg,
    limit: PAGE,
  }), [filters.agent, filters.kind, filters.status, filters.errorsOnly, filters.search, filters.bookmarked, filters.sort])

  // First page: replaces the list. Quiet refreshes (live poll, coming back
  // from a trace) merge into what is already loaded so "Tải thêm" pages stay.
  const loadFirst = useCallback(async (quiet: boolean) => {
    const id = ++reqId.current
    if (!quiet) { setLoading(true); setTraces([]); setCursor(undefined); pages.current = 1; setCur(-1) }
    try {
      const res: TracesListResult = await call('traces.list', params())
      if (id !== reqId.current) return
      const fresh = res?.traces ?? []
      if (!quiet || pages.current === 1) {
        setTraces(fresh); setCursor(res?.next_cursor)
      } else {
        setTraces(old => {
          const byId = new Map(fresh.map(t => [t.trace_id, t]))
          const seen = new Set(old.map(t => t.trace_id))
          const merged = old.map(t => byId.get(t.trace_id) ?? t)
          return filters.sort === 'recent' ? [...fresh.filter(t => !seen.has(t.trace_id)), ...merged] : merged
        })
      }
      setError('')
    } catch (e: any) {
      if (id === reqId.current) setError(String(e?.message ?? e))
    } finally {
      if (id === reqId.current) setLoading(false)
    }
  }, [call, params, filters.sort])

  useEffect(() => { void loadFirst(false) }, [params]) // eslint-disable-line react-hooks/exhaustive-deps

  // Coming back from a trace refreshes once; the filter effect above already
  // covers first mount and filter changes.
  const wasActive = useRef(active)
  useEffect(() => {
    if (active && !wasActive.current) void loadFirst(true)
    wasActive.current = active
  }, [active]) // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    if (!active || !filters.live) return
    const t = setInterval(() => void loadFirst(true), 5000)
    return () => clearInterval(t)
  }, [active, filters.live, loadFirst])

  const more = async () => {
    if (!cursor) return
    setLoading(true)
    try {
      const res: TracesListResult = await call('traces.list', params(cursor))
      pages.current++
      setTraces(old => {
        const seen = new Set(old.map(t => t.trace_id))
        return [...old, ...(res?.traces ?? []).filter(t => !seen.has(t.trace_id))]
      })
      setCursor(res?.next_cursor)
    } catch (e: any) { setError(String(e?.message ?? e)) } finally { setLoading(false) }
  }

  const onKey = (e: KeyboardEvent) => {
    if ((e.target as HTMLElement).tagName === 'INPUT' || (e.target as HTMLElement).tagName === 'SELECT') return
    const k = e.key.toLowerCase()
    if (k === 'j' || k === 'arrowdown') { e.preventDefault(); setCur(c => Math.min(traces.length - 1, c + 1)) }
    else if (k === 'k' || k === 'arrowup') { e.preventDefault(); setCur(c => Math.max(0, c - 1)) }
    else if (k === 'enter' && cur >= 0 && traces[cur]) { e.preventDefault(); onOpen(traces[cur].trace_id) }
  }
  useEffect(() => {
    if (cur >= 0) listRef.current?.querySelector(`[data-row="${cur}"]`)?.scrollIntoView({ block: 'nearest' })
  }, [cur])

  const set = (p: Partial<ListFilters>) => onFilters({ ...filters, ...p })
  const chip = (on: boolean) => `px-2 py-1 text-xs rounded ring-1 ${FOCUS} ${on ? 'ring-indigo-500/50 bg-indigo-500/10 text-indigo-200' : 'ring-gray-800 text-gray-500 hover:text-gray-300'}`
  const sel = `px-2 py-1 text-xs bg-gray-950 rounded ring-1 ring-gray-800 text-gray-300 ${FOCUS}`

  return (
    <div className={`h-full flex flex-col min-h-0 ${active ? '' : 'hidden'}`}>
      <div className="p-3 space-y-2 border-b border-gray-800 bg-gray-900/40 shrink-0">
        <div className="flex flex-wrap items-center gap-2 max-md:flex-nowrap max-md:overflow-x-auto max-md:[&>*]:shrink-0 max-md:pb-1 max-md:[&_button]:min-h-9">
          <input value={searchText} onChange={e => setSearchText(e.target.value)} placeholder="Tìm trace…" aria-label="Tìm trace"
            className={`w-64 max-md:w-44 px-2.5 py-1 max-md:py-2 text-sm bg-gray-950 rounded ring-1 ring-gray-800 text-gray-200 placeholder:text-gray-600 ${FOCUS}`} />
          <select value={filters.agent} onChange={e => set({ agent: e.target.value })} className={sel} aria-label="Agent">
            <option value="">mọi agent</option>
            {agents.map(a => <option key={a} value={a}>{a}</option>)}
          </select>
          <select value={filters.status} onChange={e => set({ status: e.target.value as Status | '' })} className={sel} aria-label="Trạng thái">
            <option value="">mọi trạng thái</option>
            <option value="success">success</option>
            <option value="error">error</option>
            <option value="pending">đang chạy</option>
          </select>
          <select value={filters.sort} onChange={e => set({ sort: e.target.value as ListFilters['sort'] })} className={sel} aria-label="Sắp xếp">
            <option value="recent">mới nhất</option>
            <option value="slowest">chậm nhất</option>
            <option value="costliest">đắt nhất</option>
          </select>
          <span className="flex items-center gap-1" role="group" aria-label="Loại">
            {(['turn', 'task', 'memory', 'schedule'] as TraceKind[]).map(k => (
              <button key={k} type="button" aria-pressed={filters.kind === k} onClick={() => set({ kind: filters.kind === k ? '' : k })} className={chip(filters.kind === k)}
                title={k === 'schedule' ? 'Schedule bị ẩn mặc định' : undefined}>{k}</button>
            ))}
          </span>
          <button type="button" aria-pressed={filters.errorsOnly} onClick={() => set({ errorsOnly: !filters.errorsOnly })} className={chip(filters.errorsOnly)}>chỉ lỗi</button>
          <button type="button" aria-pressed={filters.bookmarked} onClick={() => set({ bookmarked: !filters.bookmarked })} className={chip(filters.bookmarked)}>★ bookmark</button>
          <button type="button" aria-pressed={filters.live} onClick={() => set({ live: !filters.live })} title="Tự làm mới mỗi 5s"
            className={`ml-auto px-2 py-1 text-xs rounded ring-1 ${FOCUS} ${filters.live ? 'ring-emerald-500/40 bg-emerald-500/10 text-emerald-300' : 'ring-gray-800 text-gray-500'}`}>
            {filters.live ? '● live' : 'tạm dừng'}
          </button>
        </div>
      </div>

      <div ref={listRef} tabIndex={0} onKeyDown={onKey} aria-label="Danh sách trace (J/K để di chuyển, Enter để mở)"
        className="flex-1 min-h-0 overflow-auto outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-indigo-500/50">
        <div className={phone ? '' : 'min-w-[1100px]'}>
          {!phone && <div className={`${COLS} px-3 py-1.5 sticky top-0 z-10 bg-gray-950 border-b border-gray-800 text-[11px] uppercase tracking-wide text-gray-600`}>
            <span>Thời điểm</span><span>Agent</span><span>Loại</span><span>Tên / input</span>
            <span className="text-right">Thời lượng</span><span className="text-right">TTFT</span><span className="text-right">Cost</span>
            <span className="text-right">Tokens</span><span className="text-right">Tools</span><span>Lỗi</span><span>Room</span>
          </div>}
          {error && <div className="p-4 text-xs text-red-300">{error}</div>}
          {!error && !loading && traces.length === 0 && (
            <div className="p-6 text-sm text-gray-500">Chưa có trace nào khớp bộ lọc. Gửi tin cho agent là turn sẽ hiện ở đây.</div>
          )}
          {traces.map((t, i) => {
            const lv = worst(t)
            if (phone) return (
              <button key={t.trace_id} data-row={i} type="button" onClick={() => { setCur(i); onOpen(t.trace_id) }}
                className="block w-full border-b border-gray-800/60 px-4 py-2.5 text-left active:bg-gray-900">
                <span className="flex items-center gap-2 text-xs text-gray-500">
                  <span className={`h-2 w-2 shrink-0 rounded-full ${STATUS_DOT[t.status] ?? ''}`} />
                  <span className="truncate text-gray-300">{t.agent_id}</span>
                  <span className={`text-[11px] px-1.5 rounded ring-1 ${KIND_CHIP[t.kind] ?? KIND_CHIP.other}`}>{t.kind}</span>
                  {t.errors > 0 && <span className={`text-[11px] px-1.5 rounded ring-1 ${LEVEL_CHIP[lv]}`}>{t.errors} lỗi</span>}
                  <span className="ml-auto shrink-0">{ago(t.started_at)}</span>
                </span>
                <span className="mt-1 line-clamp-2 break-words text-sm text-gray-200">
                  {t.bookmarked && <span className="text-amber-300">★ </span>}{t.input_preview ? truncate(t.input_preview, 160) : t.name}
                </span>
                <span className="mt-1 block font-mono text-xs text-gray-500">
                  {t.status === 'pending' ? 'đang chạy…' : dur(t.duration_ms)}{t.cost_usd > 0 && ` · ${usd(t.cost_usd)}`}{t.tokens > 0 && ` · ${tokens(t.tokens)} tok`}{t.tools > 0 && ` · ${t.tools} tool`}
                </span>
              </button>
            )
            return (
              <div key={t.trace_id} data-row={i} role="button" tabIndex={-1} onClick={() => { setCur(i); onOpen(t.trace_id) }}
                className={`${COLS} px-3 py-2 border-b border-gray-800/60 cursor-pointer ${
                  t.trace_id === selectedId ? 'bg-indigo-500/10' : i === cur ? 'bg-gray-800' : 'hover:bg-gray-900'}`}>
                <span className="text-xs font-mono text-gray-400 flex items-center gap-1.5" title={t.started_at}>
                  <span className={`h-2 w-2 rounded-full shrink-0 ${STATUS_DOT[t.status] ?? ''}`} title={t.status} />
                  <span>{clock(t.started_at)}<span className="block text-[11px] text-gray-600">{ago(t.started_at)}</span></span>
                </span>
                <span className="text-[12px] text-gray-400 truncate">{t.agent_id}</span>
                <span><span className={`text-[11px] px-1.5 py-0.5 rounded ring-1 ${KIND_CHIP[t.kind] ?? KIND_CHIP.other}`}>{t.kind}</span></span>
                <span className="min-w-0">
                  <span className="flex items-center gap-1 text-sm text-gray-200 truncate">
                    {t.bookmarked && <span className="text-amber-300" title={t.note}>★</span>}
                    <span className="truncate shrink-0 max-w-[55%]">{t.name}</span>
                    {t.input_preview && <span className="text-gray-500 text-xs truncate">— {truncate(t.input_preview, 120)}</span>}
                  </span>
                </span>
                <span className="text-xs font-mono text-gray-300 text-right">{t.status === 'pending' ? '…' : dur(t.duration_ms)}</span>
                <span className="text-xs font-mono text-gray-500 text-right">{t.ttft_ms > 0 ? dur(t.ttft_ms) : '—'}</span>
                <span className="text-xs font-mono text-gray-300 text-right">{t.cost_usd > 0 ? usd(t.cost_usd) : '—'}</span>
                <span className="text-xs font-mono text-gray-500 text-right">{t.tokens > 0 ? tokens(t.tokens) : '—'}</span>
                <span className="text-xs font-mono text-gray-500 text-right">{t.tools}</span>
                <span>{(t.errors > 0 || lv !== 'DEFAULT') && lv !== 'DEBUG' && (
                  <span className={`text-[11px] px-1.5 py-0.5 rounded ring-1 ${LEVEL_CHIP[lv]}`}>{lv}{t.errors > 0 ? ` · ${t.errors}` : ''}</span>
                )}</span>
                <span className="text-[12px] font-mono text-gray-600 truncate" title={t.channel_id}>{t.channel_id ?? ''}</span>
              </div>
            )
          })}
          <div className="p-3 flex justify-center">
            {cursor && <button type="button" onClick={() => void more()} disabled={loading}
              className={`px-3 py-1.5 text-xs rounded ring-1 ring-gray-700 text-gray-300 hover:bg-gray-800 disabled:opacity-50 ${FOCUS}`}>{loading ? 'Đang tải…' : 'Tải thêm'}</button>}
            {!cursor && loading && <span className="text-xs text-gray-500">Đang tải…</span>}
          </div>
        </div>
      </div>
    </div>
  )
}
