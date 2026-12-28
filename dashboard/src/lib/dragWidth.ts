import type React from 'react'

// dragWidth resizes a column from its handle: a column on the right grows as
// the handle moves left (dir -1, the default), one on the left as it moves
// right (dir 1). width is the width the column is SHOWN at, not the stored
// wish: the layout shrinks columns that ask for more than the window has, and
// starting from the larger stored number made the handle look stuck until the
// drag had used up the difference. The pointer is captured on the handle and
// iframes (the preview) stop taking the pointer meanwhile, or the drag froze
// the moment the cursor crossed into the preview.
export function dragWidth(e: React.PointerEvent, width: number, set: (w: number) => void, dir: 1 | -1 = -1, min = 280, max = window.innerWidth - 320) {
  e.preventDefault()
  const el = e.currentTarget as HTMLElement
  try { el.setPointerCapture(e.pointerId) } catch { /* the window listeners still work */ }
  document.body.classList.add('col-resizing')
  const startX = e.clientX
  const hi = Math.max(min, max)
  const move = (ev: PointerEvent) => set(Math.round(Math.max(min, Math.min(hi, width + dir * (ev.clientX - startX)))))
  const up = () => {
    window.removeEventListener('pointermove', move)
    window.removeEventListener('pointerup', up)
    window.removeEventListener('pointercancel', up)
    document.body.classList.remove('col-resizing')
  }
  window.addEventListener('pointermove', move)
  window.addEventListener('pointerup', up)
  window.addEventListener('pointercancel', up)
}
