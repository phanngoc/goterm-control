import { useEffect, useRef, type KeyboardEvent } from 'react'
import { useVirtualizer } from '@tanstack/react-virtual'
import { tokens } from '../format'
import type { TraceIO } from './hooks/useTraceIO'
import { dur, usd } from './lib/fmt'
import { summarise } from './lib/payload'
import { FOCUS, LEVEL_CHIP, STATUS_DOT, typeStyle } from './lib/style'
import { isEmphasised, runDuration, type Row, type Totals } from './lib/tree'

export interface ViewSettings {
  duration: boolean
  cost: boolean
  tokens: boolean
  minLevel: 'DEBUG' | 'DEFAULT' | 'WARNING' | 'ERROR'
}

const ROW_H = 46
const INDENT = 14

interface Props {
  rows: Row[]
  selectedId: string
  matches: Set<string> | null
  totals: Totals
  settings: ViewSettings
  io: TraceIO
  now: number
  onSelect: (id: string) => void
  onToggle: (id: string) => void
}

export default function TraceTree({ rows, selectedId, matches, totals, settings, io, now, onSelect, onToggle }: Props) {
  const parentRef = useRef<HTMLDivElement>(null)
  const virt = useVirtualizer({ count: rows.length, getScrollElement: () => parentRef.current, estimateSize: () => ROW_H, overscan: 12 })

  const selIdx = rows.findIndex(r => r.node.run.id === selectedId)
  useEffect(() => { if (selIdx >= 0) virt.scrollToIndex(selIdx, { align: 'auto' }) }, [selectedId]) // eslint-disable-line react-hooks/exhaustive-deps

  const onKey = (e: KeyboardEvent) => {
    if (rows.length === 0) return
    const i = selIdx < 0 ? 0 : selIdx
    const row = rows[i]
    let handled = true
    if (e.key === 'ArrowDown') onSelect(rows[Math.min(rows.length - 1, i + 1)].node.run.id)
    else if (e.key === 'ArrowUp') onSelect(rows[Math.max(0, i - 1)].node.run.id)
    else if (e.key === 'ArrowRight') {
      if (row.hasChildren && !row.expanded) onToggle(row.node.run.id)
      else if (row.hasChildren && rows[i + 1]) onSelect(rows[i + 1].node.run.id)
    } else if (e.key === 'ArrowLeft') {
      if (row.hasChildren && row.expanded) onToggle(row.node.run.id)
      else if (row.node.parent) onSelect(row.node.parent.run.id)
    } else if (e.key === 'Home') onSelect(rows[0].node.run.id)
    else if (e.key === 'End') onSelect(rows[rows.length - 1].node.run.id)
    else handled = false
    if (handled) e.preventDefault()
  }

  if (rows.length === 0) return <div className="p-4 text-sm text-gray-500">Không có node nào ở mức này.</div>

  return (
    <div
      ref={parentRef}
      role="tree"
      tabIndex={0}
      aria-label="Cây trace"
      onKeyDown={onKey}
      className={`h-full overflow-auto outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-indigo-500/60`}
    >
      <div style={{ height: virt.getTotalSize(), position: 'relative' }}>
        {virt.getVirtualItems().map(v => {
          const row = rows[v.index]
          const r = row.node.run
          const sel = r.id === selectedId
          const matched = !!matches?.has(r.id)
          const dimmed = !!matches && matches.size > 0 && !matched
          const ts = typeStyle(r.run_type)
          const d = runDuration(r, now)
          const heat = totals.ms > 0 ? Math.min(1, d / totals.ms) : 0
          const emph = isEmphasised(row.node, totals, now)
          const body = io.get(r.id)?.inputs
          const sum = r.run_type === 'tool' ? summarise(r, body) : null
          const tok = r.input_tokens + r.output_tokens
          const cost = r.subtree_cost_usd ?? r.cost_usd
          return (
            <div
              key={r.id}
              role="treeitem"
              aria-selected={sel}
              aria-expanded={row.hasChildren ? row.expanded : undefined}
              data-index={v.index}
              onClick={() => onSelect(r.id)}
              onMouseEnter={() => io.request([r.id])}
              className={`absolute left-0 right-0 cursor-pointer border-b border-gray-800/40 ${
                sel ? 'bg-indigo-500/15' : matched ? 'bg-yellow-500/10' : 'hover:bg-gray-900'
              } ${dimmed ? 'opacity-40' : ''}`}
              style={{ top: 0, height: v.size, transform: `translateY(${v.start}px)` }}
            >
              {/* indent guides */}
              {Array.from({ length: row.depth }).map((_, g) => (
                <span key={g} className="absolute top-0 bottom-0 w-px bg-gray-800" style={{ left: 10 + g * INDENT + 5 }} />
              ))}
              <div className="flex items-start gap-1 pr-2 pt-1" style={{ paddingLeft: 6 + row.depth * INDENT }}>
                {row.hasChildren ? (
                  <button
                    type="button"
                    tabIndex={-1}
                    aria-label={row.expanded ? 'Thu gọn' : 'Mở rộng'}
                    onClick={e => { e.stopPropagation(); onToggle(r.id) }}
                    className={`w-4 h-5 shrink-0 text-gray-500 hover:text-gray-200 text-[11px] ${FOCUS}`}
                  >{row.expanded ? '▾' : '▸'}</button>
                ) : <span className="w-4 shrink-0" />}
                <span className={`mt-1.5 h-2 w-2 rounded-full shrink-0 ${ts.dot} ${r.status === 'pending' ? 'animate-pulse' : ''}`} title={r.run_type} />
                <div className="min-w-0 flex-1">
                  <div className="flex items-center gap-1.5 min-w-0">
                    <span className={`text-[13px] truncate ${emph ? 'text-white font-medium' : 'text-gray-300'} ${r.status === 'error' ? 'text-red-300' : ''}`} title={r.name}>
                      {r.name}
                    </span>
                    {row.node.level !== 'DEFAULT' && (
                      <span className={`text-[9px] px-1 rounded ring-1 shrink-0 ${LEVEL_CHIP[row.node.level]}`}>{row.node.level}</span>
                    )}
                    {r.run_type === 'generation' && (r.ttft_ms ?? 0) > 0 && (
                      <span className="text-[11px] px-1 rounded ring-1 ring-cyan-500/30 text-cyan-300 shrink-0">ttft {dur(r.ttft_ms!)}</span>
                    )}
                    {r.status !== 'success' && <span className={`h-1.5 w-1.5 rounded-full shrink-0 ${STATUS_DOT[r.status] ?? ''}`} />}
                  </div>
                  <div className={`flex items-center gap-2 text-[12px] font-mono truncate ${emph ? 'text-gray-200' : 'text-gray-500'}`}>
                    {settings.duration && <span className="shrink-0">{dur(d)}</span>}
                    {settings.cost && cost > 0 && <span className="shrink-0" title={cost !== r.cost_usd ? 'this span and everything under it' : undefined}>{usd(cost)}</span>}
                    {settings.tokens && !(settings.cost && cost > 0) && tok > 0 && <span className="shrink-0">{tokens(tok)} tok</span>}
                    {(r.run_type === 'llm' || r.run_type === 'generation') && r.context_tokens > 0 && <span className="shrink-0">ctx {tokens(r.context_tokens)}</span>}
                    {sum && <span className="truncate text-gray-500" title={sum}>{sum}</span>}
                  </div>
                </div>
              </div>
              <div className="absolute left-0 bottom-0 h-[2px] bg-gray-800/60 right-0">
                <div className={`h-full ${ts.bar}`} style={{ width: `${heat * 100}%`, opacity: emph ? 1 : 0.5 }} />
              </div>
            </div>
          )
        })}
      </div>
    </div>
  )
}
