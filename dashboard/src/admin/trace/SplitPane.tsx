import { useEffect, useLayoutEffect, useRef, useState, type KeyboardEvent, type ReactNode } from 'react'
import { usePhone } from '../../lib/phone'
import { FOCUS } from './lib/style'

const KEY = 'bomclaw.trace.split'
const LEFT_MIN = 260, RIGHT_MIN = 360, DEF_MIN = 340, DEF_MAX = 460

function load(): number | null {
  try { const v = parseFloat(localStorage.getItem(KEY) ?? ''); return v > 0 && v < 1 ? v : null } catch { return null }
}

/** Two panes with a draggable divider. The left width is stored as a fraction
 *  of the container; until the user drags it sits at 32% clamped to 340-460px.
 *  Dragging may go down to 260px on the left but never leaves the right under
 *  360px. */
export default function SplitPane({ left, right, picked }: {
  left: ReactNode; right: ReactNode
  /** What the left has selected. On a phone, where one pane shows at a time,
   *  picking something turns to the right. */
  picked?: string
}) {
  const phone = usePhone()
  const [side, setSide] = useState<'left' | 'right'>('left')
  const was = useRef(picked)
  useEffect(() => {
    if (was.current !== picked) setSide('right')
    was.current = picked
  }, [picked])
  const box = useRef<HTMLDivElement>(null)
  const [w, setW] = useState(1000)
  const [frac, setFrac] = useState<number | null>(load)

  useLayoutEffect(() => {
    const el = box.current
    if (!el) return
    const ro = new ResizeObserver(() => setW(el.clientWidth))
    ro.observe(el); setW(el.clientWidth)
    return () => ro.disconnect()
  }, [])

  const maxLeft = Math.max(LEFT_MIN, w - RIGHT_MIN)
  const leftW = Math.round(frac == null
    ? Math.min(DEF_MAX, Math.max(DEF_MIN, w * 0.32), maxLeft)
    : Math.min(maxLeft, Math.max(LEFT_MIN, frac * w)))

  useEffect(() => { try { if (frac != null) localStorage.setItem(KEY, String(frac)) } catch { /* private mode */ } }, [frac])

  const set = (px: number) => setFrac(Math.min(maxLeft, Math.max(LEFT_MIN, px)) / Math.max(w, 1))

  const onDown = (e: React.PointerEvent) => {
    e.preventDefault()
    const el = e.currentTarget as HTMLElement
    el.setPointerCapture(e.pointerId)
    const left0 = box.current!.getBoundingClientRect().left
    const mv = (ev: PointerEvent) => set(ev.clientX - left0)
    const up = () => { el.removeEventListener('pointermove', mv); el.removeEventListener('pointerup', up) }
    el.addEventListener('pointermove', mv)
    el.addEventListener('pointerup', up)
  }
  const onKey = (e: KeyboardEvent) => {
    if (e.key === 'ArrowLeft') { e.preventDefault(); set(leftW - 16) }
    if (e.key === 'ArrowRight') { e.preventDefault(); set(leftW + 16) }
  }

  if (phone) {
    return (
      <div className="flex-1 min-h-0 flex flex-col">
        <div role="tablist" className="flex shrink-0 border-b border-gray-800 text-[13px]">
          {([['left', 'Các bước'], ['right', 'Chi tiết']] as const).map(([k, l]) => (
            <button key={k} type="button" role="tab" aria-selected={side === k} onClick={() => setSide(k)}
              className={`flex-1 border-b-2 py-2.5 ${side === k ? 'border-indigo-400 text-gray-100' : 'border-transparent text-gray-500'}`}>{l}</button>
          ))}
        </div>
        <div className={`flex-1 min-h-0 min-w-0 flex-col ${side === 'left' ? 'flex' : 'hidden'}`}>{left}</div>
        <div className={`flex-1 min-h-0 min-w-0 overflow-x-hidden ${side === 'right' ? '' : 'hidden'}`}>{right}</div>
      </div>
    )
  }
  return (
    <div ref={box} className="flex-1 min-h-0 flex">
      <div style={{ width: leftW }} className="shrink-0 min-w-0 flex flex-col">{left}</div>
      <div
        role="separator" aria-orientation="vertical" aria-valuenow={leftW} aria-valuemin={LEFT_MIN} aria-valuemax={maxLeft}
        tabIndex={0} onPointerDown={onDown} onKeyDown={onKey}
        className={`w-1.5 shrink-0 cursor-col-resize bg-gray-800 hover:bg-indigo-500/50 active:bg-indigo-500/70 ${FOCUS}`}
        title="Kéo để đổi cỡ"
      />
      <div className="flex-1 min-w-0" style={{ minWidth: RIGHT_MIN }}>{right}</div>
    </div>
  )
}
