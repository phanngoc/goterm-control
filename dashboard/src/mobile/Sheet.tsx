import { useEffect, useRef, type ReactNode } from 'react'

// A bottom sheet: what a phone shows where a desktop shows a hover toolbar or
// a dropdown. It closes on the backdrop, on Escape, and by dragging its
// handle down.

export const SHEET_ROW = 'flex w-full min-h-12 items-center gap-3 rounded-lg px-3 text-left text-[15px] text-fg active:bg-surface-hover disabled:opacity-50'

export default function Sheet({ title, label, onClose, children }: {
  title?: ReactNode
  /** What a screen reader calls it. */
  label: string
  onClose: () => void; children: ReactNode
}) {
  const panel = useRef<HTMLDivElement>(null)
  const from = useRef<number | null>(null)
  const close = useRef(onClose)
  close.current = onClose

  useEffect(() => {
    const before = document.activeElement as HTMLElement | null
    panel.current?.focus({ preventScroll: true })
    const key = (e: KeyboardEvent) => { if (e.key === 'Escape') close.current() }
    document.addEventListener('keydown', key)
    return () => {
      document.removeEventListener('keydown', key)
      if (before?.isConnected) before.focus({ preventScroll: true })
    }
  }, [])

  const drag = (y: number) => {
    if (from.current === null || !panel.current) return
    const dy = Math.max(0, y - from.current)
    panel.current.style.transform = dy ? `translateY(${dy}px)` : ''
  }
  const drop = (y: number) => {
    const dy = from.current === null ? 0 : y - from.current
    from.current = null
    if (panel.current) panel.current.style.transform = ''
    if (dy > 80) onClose()
  }

  return (
    <div className="fixed inset-0 z-50 flex flex-col justify-end">
      <div className="sheet-fade absolute inset-0 bg-black/50" onClick={onClose} aria-hidden />
      <div ref={panel} role="dialog" aria-modal="true" aria-label={label} tabIndex={-1}
        className="sheet-up relative flex max-h-[85%] flex-col rounded-t-2xl bg-surface-raised text-fg shadow-2xl outline-none pb-[max(env(safe-area-inset-bottom),0.5rem)]">
        <div
          className="shrink-0 touch-none px-4 pb-2 pt-2.5"
          onTouchStart={e => { from.current = e.touches[0].clientY }}
          onTouchMove={e => drag(e.touches[0].clientY)}
          onTouchEnd={e => drop(e.changedTouches[0].clientY)}
          onTouchCancel={() => drop(from.current ?? 0)}
        >
          <div className="mx-auto h-1 w-10 rounded-full bg-line-strong" aria-hidden />
          {title && <div className="mt-3 min-w-0 text-base font-bold text-fg">{title}</div>}
        </div>
        <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-2 pb-2">{children}</div>
      </div>
    </div>
  )
}
