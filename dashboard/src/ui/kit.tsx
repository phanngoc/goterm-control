import { useEffect, useRef, useState, type ReactNode } from 'react'

// The dashboard's shared controls (design: ~/Documents/artifacts/ui-ux-plan-ket-noi.html).
// Colors come from the gray scale (which the light theme flips) plus the
// brand indigo, which stays the same in both themes. Heights: 32px for
// buttons, 36px for inputs; corners from the theme's radius scale.

export const cx = (...a: (string | false | null | undefined)[]) => a.filter(Boolean).join(' ')

const base = 'inline-flex items-center justify-center gap-1.5 h-8 px-3 rounded-md text-[13px] font-medium whitespace-nowrap transition-colors duration-150 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed'
export const btn = {
  primary: `${base} bg-brand text-white hover:bg-brand-hover`,
  secondary: `${base} bg-gray-900 text-gray-100 ring-1 ring-gray-700 hover:bg-gray-800`,
  ghost: `${base} text-gray-300 hover:bg-gray-800 hover:text-gray-100`,
  danger: `${base} text-red-300 hover:bg-red-500/10`,
  icon: 'w-8 !px-0',
}
export const input = 'h-9 w-full min-w-0 rounded-md bg-gray-950 px-3 text-[13px] text-gray-100 ring-1 ring-gray-700 placeholder:text-gray-500 outline-none transition-shadow focus:ring-2 focus:ring-indigo-500/60'
export const panel = 'rounded-2xl bg-gray-900/40 ring-1 ring-gray-800'
export const card = 'rounded-xl bg-gray-900/60 ring-1 ring-gray-800'
export const sectionTitle = 'text-[12px] font-semibold uppercase tracking-wide text-gray-500'

type Tone = 'neutral' | 'brand' | 'ok' | 'warn' | 'danger'
const chipTone: Record<Tone, string> = {
  neutral: 'bg-gray-800/70 text-gray-300 ring-1 ring-gray-700/60',
  brand: 'bg-indigo-500/15 text-indigo-300',
  ok: 'bg-emerald-500/15 text-emerald-300',
  warn: 'bg-amber-500/15 text-amber-300',
  danger: 'bg-red-500/15 text-red-300',
}
export function Chip({ tone = 'neutral', title, children }: { tone?: Tone; title?: string; children: ReactNode }) {
  return <span title={title} className={cx('inline-flex items-center h-5 px-2 rounded-full text-[12px] font-medium whitespace-nowrap', chipTone[tone])}>{children}</span>
}

const dotTone: Record<Tone, string> = { neutral: 'bg-gray-500', brand: 'bg-indigo-400', ok: 'bg-emerald-400', warn: 'bg-amber-400', danger: 'bg-red-400' }
export function StatusDot({ tone, children }: { tone: Tone; children: ReactNode }) {
  return <span className="inline-flex items-center gap-1.5"><span className={cx('h-1.5 w-1.5 rounded-full', dotTone[tone])} />{children}</span>
}

export function Banner({ tone, children, onClose }: { tone: 'ok' | 'danger'; children: ReactNode; onClose?: () => void }) {
  return (
    <div role={tone === 'danger' ? 'alert' : 'status'} className={cx('flex items-start gap-2 rounded-lg px-3 py-2 text-[13px]',
      tone === 'danger' ? 'bg-red-500/10 text-red-300 ring-1 ring-red-500/20' : 'bg-emerald-500/10 text-emerald-300 ring-1 ring-emerald-500/20')}>
      <span className="flex-1">{children}</span>
      {onClose && <button onClick={onClose} aria-label="Đóng" className="opacity-70 hover:opacity-100">✕</button>}
    </div>
  )
}

/** useDismiss closes something on a click outside ref or on Escape. */
export function useDismiss(open: boolean, close: () => void) {
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (!open) return
    const down = (e: MouseEvent) => { if (ref.current && !ref.current.contains(e.target as Node)) close() }
    const key = (e: KeyboardEvent) => { if (e.key === 'Escape') close() }
    document.addEventListener('mousedown', down)
    document.addEventListener('keydown', key)
    return () => { document.removeEventListener('mousedown', down); document.removeEventListener('keydown', key) }
  }, [open, close])
  return ref
}

/** Popover: a trigger and a floating panel below it, right-aligned. */
export function Popover({ trigger, children, width = 'w-72' }: {
  trigger: (open: boolean, toggle: () => void) => ReactNode
  children: (close: () => void) => ReactNode
  width?: string
}) {
  const [open, setOpen] = useState(false)
  const close = () => setOpen(false)
  const ref = useDismiss(open, close)
  return (
    <div ref={ref} className="relative">
      {trigger(open, () => setOpen(o => !o))}
      {open && (
        <div className={cx('absolute right-0 top-full mt-1.5 z-30 rounded-xl bg-gray-900 ring-1 ring-gray-700 shadow-xl shadow-black/30 p-1.5', width)}>
          {children(close)}
        </div>
      )}
    </div>
  )
}

export type MenuItem = { label: string; hint?: string; onClick: () => void; danger?: boolean } | 'sep' | null | false
/** Menu: the ⋯ button that holds a row's less frequent actions. */
export function Menu({ items, label = 'Thêm thao tác', disabled }: { items: MenuItem[]; label?: string; disabled?: boolean }) {
  const shown = items.filter(Boolean) as Exclude<MenuItem, null | false>[]
  if (!shown.some(i => i !== 'sep')) return null
  return (
    <Popover width="w-56" trigger={(open, toggle) => (
      <button type="button" aria-label={label} aria-haspopup="menu" aria-expanded={open} disabled={disabled} onClick={toggle}
        className={cx(btn.ghost, btn.icon, 'text-base leading-none')}>⋯</button>
    )}>
      {close => (
        <div role="menu" className="grid">
          {shown.map((it, i) => it === 'sep'
            ? <hr key={i} className="my-1 border-gray-800" />
            : <button key={i} role="menuitem" onClick={() => { close(); it.onClick() }}
                className={cx('flex items-center justify-between gap-3 rounded-md px-2.5 py-1.5 text-left text-[13px] hover:bg-gray-800',
                  it.danger ? 'text-red-300' : 'text-gray-200')}>
                <span>{it.label}</span>{it.hint && <span className="text-[12px] text-gray-500">{it.hint}</span>}
              </button>)}
        </div>
      )}
    </Popover>
  )
}

export function Field({ label, hint, children }: { label: ReactNode; hint?: ReactNode; children: ReactNode }) {
  return (
    <label className="grid gap-1.5">
      <span className="text-[13px] font-medium text-gray-200">{label}</span>
      {children}
      {hint && <span className="text-[12px] text-gray-500">{hint}</span>}
    </label>
  )
}

/** Drawer: a panel sliding in from the right over a dimmed page. */
export function Drawer({ open, onClose, title, children, footer }: {
  open: boolean; onClose: () => void; title: ReactNode; children: ReactNode; footer?: ReactNode
}) {
  useEffect(() => {
    if (!open) return
    const key = (e: KeyboardEvent) => { if (e.key === 'Escape') onClose() }
    document.addEventListener('keydown', key)
    return () => document.removeEventListener('keydown', key)
  }, [open, onClose])
  if (!open) return null
  return (
    <div className="fixed inset-0 z-50 flex justify-end">
      <div className="absolute inset-0 bg-black/40" onClick={onClose} />
      <div role="dialog" aria-modal="true" className="relative h-full w-full max-w-md bg-gray-900 ring-1 ring-gray-800 shadow-2xl flex flex-col">
        <div className="flex items-center gap-3 px-5 py-4 border-b border-gray-800">
          <div className="flex-1 min-w-0 text-base font-semibold text-gray-100">{title}</div>
          <button onClick={onClose} aria-label="Đóng" className={cx(btn.ghost, btn.icon)}>✕</button>
        </div>
        <div className="flex-1 overflow-y-auto px-5 py-4 space-y-4">{children}</div>
        {footer && <div className="flex justify-end gap-2 px-5 py-3 border-t border-gray-800">{footer}</div>}
      </div>
    </div>
  )
}

/** Logo: a service's mark from simpleicons on white, or its initial in its color. */
export function Logo({ icon, color, title, size = 'h-10 w-10' }: { icon?: string; color?: string; title: string; size?: string }) {
  const [broken, setBroken] = useState(!icon)
  const c = color || '6b7280'
  return (
    <span className={cx(size, 'shrink-0 grid place-items-center rounded-lg bg-white ring-1 ring-black/10 overflow-hidden')}>
      {broken
        ? <span className="text-[15px] font-bold" style={{ color: `#${c}` }}>{title[0]}</span>
        : <img src={`https://cdn.simpleicons.org/${icon}/${c}`} alt="" loading="lazy" className="h-[55%] w-[55%]" onError={() => setBroken(true)} />}
    </span>
  )
}

/** ago is "2 giờ trước" for a time in the past. */
export function ago(t?: string) {
  if (!t) return ''
  const s = (Date.now() - new Date(t).getTime()) / 1000
  if (s < 60) return 'vừa xong'
  if (s < 3600) return `${Math.floor(s / 60)} phút trước`
  if (s < 86400) return `${Math.floor(s / 3600)} giờ trước`
  if (s < 30 * 86400) return `${Math.floor(s / 86400)} ngày trước`
  return new Date(t).toLocaleDateString('vi-VN')
}
