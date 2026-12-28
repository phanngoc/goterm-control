import { useLayoutEffect, useRef, useState, type KeyboardEvent, type ReactNode } from 'react'
import { usePersisted } from '../lib/persisted'
import { dragWidth } from '../lib/dragWidth'
import { usePhone } from '../lib/phone'

// The narrowest the thread goes, and what the room beside it always keeps.
const MIN = 320, ROOM_MIN = 320

/** The thread's column, with a handle on its left edge. Until it is dragged it
 *  has the default width (wider when it carries an agent's session); after
 *  that, the width this browser was left at. Double-click goes back to the
 *  default. The width lives here rather than in ChannelView so that a drag
 *  re-renders this box and not every message in the room. */
export default function ThreadColumn({ wide, railFolded, children }: {
  wide: boolean; railFolded: boolean; children: ReactNode
}) {
  const phone = usePhone()
  const box = useRef<HTMLElement>(null)
  const [width, setWidth] = usePersisted<number | null>('threadWidth', null)
  // Shown width and its ceiling, for the handle's aria values.
  const [shown, setShown] = useState({ w: 0, max: 0 })

  // The room is the column just before this one; what it has over its minimum
  // is what the thread may still take.
  const measure = () => {
    const el = box.current
    if (!el) return { w: 0, max: 0 }
    const room = el.previousElementSibling as HTMLElement | null
    const w = el.offsetWidth
    return { w, max: Math.max(w, w + (room?.offsetWidth ?? 0) - ROOM_MIN) }
  }
  useLayoutEffect(() => {
    if (phone || !box.current) return
    const ro = new ResizeObserver(() => setShown(measure()))
    ro.observe(box.current)
    return () => ro.disconnect()
  }, [phone])

  const onKey = (e: KeyboardEvent) => {
    const step = e.key === 'ArrowLeft' ? 24 : e.key === 'ArrowRight' ? -24 : 0
    if (!step) return
    e.preventDefault()
    const { w, max } = measure()
    setWidth(Math.max(Math.min(MIN, max), Math.min(max, w + step)))
  }

  return (
    <aside ref={box} style={!phone && width ? { width } : undefined}
      className={`${wide ? 'w-[min(600px,46vw)]' : 'w-96'} shrink-0 min-w-0 ${railFolded ? 'max-w-[calc(100%-21.25rem)]' : 'max-w-[calc(100%-35rem)]'} overflow-x-hidden border-l border-line bg-surface flex flex-col min-h-0 md:relative max-md:absolute max-md:inset-0 max-md:z-20 max-md:w-full max-md:max-w-none max-md:border-l-0 screen-in`}>
      {!phone && (
        <div
          role="separator" aria-orientation="vertical" aria-label="Độ rộng thread"
          aria-valuenow={shown.w} aria-valuemin={MIN} aria-valuemax={shown.max}
          tabIndex={0} title="Kéo để đổi cỡ, bấm đúp để về mặc định"
          onPointerDown={e => { if (e.button === 0) { const { w, max } = measure(); dragWidth(e, w, setWidth, -1, Math.min(MIN, max), max) } }}
          onDoubleClick={() => setWidth(null)} onKeyDown={onKey}
          className="absolute inset-y-0 left-0 z-10 w-1.5 cursor-col-resize touch-none hover:bg-indigo-500/50 active:bg-indigo-500/70 focus-visible:bg-indigo-500/70 outline-none"
        />
      )}
      {children}
    </aside>
  )
}
