import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useVirtualizer } from '@tanstack/react-virtual'
import { dur } from './lib/fmt'
import { FOCUS, typeStyle } from './lib/style'
import { clampWindow, niceTicks, runDuration, runStart, zoomWindow, type Bounds, type Row } from './lib/tree'

const ROW_H = 26

interface Props {
  rows: Row[]
  selectedId: string
  matches: Set<string> | null
  bounds: Bounds
  now: number
  onSelect: (id: string) => void
}

const BTN = `px-2 py-0.5 text-xs rounded ring-1 ring-gray-700 text-gray-300 hover:bg-gray-800 ${FOCUS}`

export default function TraceTimeline({ rows, selectedId, matches, bounds, now, onSelect }: Props) {
  const { t0, total } = bounds
  const [win, setWin] = useState({ start: 0, span: total })
  const [fit, setFit] = useState(true)
  const [width, setWidth] = useState(300)
  const box = useRef<HTMLDivElement>(null)
  const scroller = useRef<HTMLDivElement>(null)
  const moved = useRef(false)

  // While fitted, follow the trace as it grows (a pending run keeps extending it).
  const view = fit ? { start: 0, span: total } : win

  useLayoutEffect(() => {
    const el = box.current
    if (!el) return
    const ro = new ResizeObserver(() => setWidth(el.clientWidth))
    ro.observe(el); setWidth(el.clientWidth)
    return () => ro.disconnect()
  }, [])

  const apply = useCallback((w: { start: number; span: number }) => {
    setWin(w); setFit(false)
  }, [])

  const zoom = useCallback((factor: number, anchor = 0.5) => {
    const cur = fit ? { start: 0, span: total } : win
    apply(zoomWindow(cur.start, cur.span, total, factor, anchor))
  }, [fit, win, total, apply])

  // ctrl/cmd + wheel zooms around the cursor, shift + wheel pans. Registered
  // by hand because React's onWheel is passive and cannot stop the page zooming.
  const live = useRef({ view, total, width })
  live.current = { view, total, width }
  useEffect(() => {
    const el = scroller.current
    if (!el) return
    const onWheel = (e: WheelEvent) => {
      const { view: v, total: tot, width: w } = live.current
      if (e.ctrlKey || e.metaKey) {
        e.preventDefault()
        const rect = el.getBoundingClientRect()
        const anchor = Math.min(1, Math.max(0, (e.clientX - rect.left) / Math.max(rect.width, 1)))
        apply(zoomWindow(v.start, v.span, tot, Math.exp(e.deltaY * 0.0015), anchor))
      } else if (e.shiftKey) {
        e.preventDefault()
        const d = (e.deltaY || e.deltaX) / Math.max(w, 1) * v.span
        apply(clampWindow(v.start + d, v.span, tot))
      }
    }
    el.addEventListener('wheel', onWheel, { passive: false })
    return () => el.removeEventListener('wheel', onWheel)
  }, [apply])

  const onPointerDown = (e: React.PointerEvent) => {
    if (e.button !== 0) return
    const x0 = e.clientX
    const base = live.current.view
    moved.current = false
    const mv = (ev: PointerEvent) => {
      const dx = ev.clientX - x0
      if (!moved.current && Math.abs(dx) < 4) return
      moved.current = true
      apply(clampWindow(base.start - (dx / Math.max(live.current.width, 1)) * base.span, base.span, live.current.total))
    }
    const up = () => {
      window.removeEventListener('pointermove', mv)
      window.removeEventListener('pointerup', up)
      setTimeout(() => { moved.current = false }, 0) // after the click that follows
    }
    window.addEventListener('pointermove', mv)
    window.addEventListener('pointerup', up)
  }

  const virt = useVirtualizer({ count: rows.length, getScrollElement: () => scroller.current, estimateSize: () => ROW_H, overscan: 12 })
  const selIdx = rows.findIndex(r => r.node.run.id === selectedId)
  useEffect(() => { if (selIdx >= 0) virt.scrollToIndex(selIdx, { align: 'auto' }) }, [selectedId]) // eslint-disable-line react-hooks/exhaustive-deps

  const pct = (ms: number) => ((ms - view.start) / view.span) * 100
  const ticks = niceTicks(view.start, view.span, width)

  return (
    <div className="h-full flex flex-col min-h-0">
      <div className="flex items-center gap-1.5 px-2 py-1 border-b border-gray-800 shrink-0">
        <button type="button" className={BTN} onClick={() => zoom(0.5)} aria-label="Phóng to" title="Phóng to (ctrl/cmd + cuộn)">+</button>
        <button type="button" className={BTN} onClick={() => zoom(2)} aria-label="Thu nhỏ" title="Thu nhỏ">−</button>
        <button type="button" className={BTN} onClick={() => setFit(true)} disabled={fit}>Fit</button>
        <span className="ml-auto text-[12px] font-mono text-gray-500">{dur(view.start)} – {dur(view.start + view.span)} / {dur(total)}</span>
      </div>
      <div ref={box} className="relative h-6 shrink-0 border-b border-gray-800 overflow-hidden select-none">
        {ticks.map(t => (
          <span key={t} className="absolute top-0 h-full text-[11px] font-mono text-gray-500 pl-1 border-l border-gray-700" style={{ left: `${pct(t)}%` }}>{dur(t)}</span>
        ))}
      </div>
      <div
        ref={scroller}
        onPointerDown={onPointerDown}
        className="flex-1 min-h-0 overflow-y-auto overflow-x-hidden cursor-grab active:cursor-grabbing"
      >
        <div style={{ height: virt.getTotalSize(), position: 'relative' }}>
          {ticks.map(t => (
            <span key={t} className="absolute top-0 bottom-0 w-px bg-gray-800/70 pointer-events-none" style={{ left: `${pct(t)}%` }} />
          ))}
          {virt.getVirtualItems().map(v => {
            const r = rows[v.index].node.run
            const ts = typeStyle(r.run_type)
            const s = runStart(r) - t0
            const d = runDuration(r, now)
            const left = pct(s)
            const wPct = Math.max((d / view.span) * 100, 0.15)
            const wPx = (wPct / 100) * width
            const sel = r.id === selectedId
            const dim = !!matches && matches.size > 0 && !matches.has(r.id)
            const ttftPct = r.run_type === 'generation' && (r.ttft_ms ?? 0) > 0 && d > 0 ? Math.min(100, ((r.ttft_ms ?? 0) / d) * 100) : 0
            const labelLeftPx = Math.max((left / 100) * width, 0) + 4
            return (
              <div
                key={r.id}
                role="button"
                tabIndex={0}
                aria-label={`${r.name} ${dur(d)}`}
                data-id={r.id}
                onClick={() => { if (!moved.current) onSelect(r.id) }}
                onKeyDown={e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); onSelect(r.id) } }}
                className={`absolute left-0 right-0 ${FOCUS} ${sel ? 'bg-indigo-500/15' : 'hover:bg-gray-900/70'} ${dim ? 'opacity-30' : ''}`}
                style={{ top: 0, height: v.size, transform: `translateY(${v.start}px)` }}
              >
                {r.run_type === 'event' || (d === 0 && r.status !== 'pending') ? (
                  <div className={`absolute top-[7px] h-3 w-3 -ml-1.5 rotate-45 ${r.status === 'error' ? 'bg-red-500' : ts.bar} ${sel ? 'ring-1 ring-white/70' : ''}`}
                    style={{ left: `${left}%` }} title={`${r.name} (tức thời)`} />
                ) : (
                <div
                  className={`absolute top-1 bottom-1 rounded-sm ${r.status === 'error' ? 'bg-red-500' : ts.bar} ${r.status === 'pending' ? 'animate-pulse' : ''} ${sel ? 'ring-1 ring-white/70' : ''}`}
                  style={{ left: `${left}%`, width: `${wPct}%` }}
                >
                  {ttftPct > 0 && <span className="absolute top-0 bottom-0 w-px bg-white/80" style={{ left: `${ttftPct}%` }} title={`TTFT ${dur(r.ttft_ms ?? 0)}`} />}
                </div>
                )}
                <span
                  className="absolute top-0 leading-[26px] text-[12px] text-gray-100 whitespace-nowrap pointer-events-none"
                  style={{ left: wPx > 90 ? labelLeftPx : Math.max((left / 100) * width + (d === 0 ? 8 : wPx), 0) + 4, textShadow: '0 0 3px #030712, 0 0 3px #030712' }}
                >
                  {r.name} <span className="text-gray-400 font-mono">{dur(d)}</span>
                </span>
              </div>
            )
          })}
        </div>
      </div>
    </div>
  )
}
