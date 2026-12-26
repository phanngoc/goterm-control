import { useState, type ReactNode } from 'react'
import type { Channel } from '../admin/types'
import type { SidebarTool } from '../admin/ChannelView'
import { AgentAvatar } from '../admin/AgentAvatar'
import { ago } from '../admin/format'
import { PAGE_ICON } from './icons'

// The phone's frame, after Slack's app: a tab bar for the five places a
// person goes all day, and a title bar on every page under them.

/** The pages with a tab of their own. Anything else is under "Thêm". */
export const ROOT_TABS = ['', 'dms', 'inbox', 'tasks', 'more']

export function TabBar({ tab, badges, onTab }: {
  /** '' = Home. */
  tab: string
  badges: Record<string, number | undefined>
  onTab: (key: string) => void
}) {
  const at = ROOT_TABS.includes(tab) ? tab : 'more'
  const items = [
    { key: '', label: 'Trang chủ', icon: 'home' },
    { key: 'dms', label: 'Tin riêng', icon: 'dms' },
    { key: 'inbox', label: 'Chờ bạn', icon: 'inbox' },
    { key: 'tasks', label: 'Tasks', icon: 'tasks' },
    { key: 'more', label: 'Thêm', icon: 'more' },
  ]
  return (
    <nav aria-label="Điều hướng chính"
      className="tab-bar flex shrink-0 border-t border-line bg-surface-raised pb-[env(safe-area-inset-bottom)] md:hidden">
      {items.map(i => {
        const on = i.key === at
        const n = badges[i.key || 'home']
        return (
          <button key={i.icon} onClick={() => onTab(i.key)} aria-current={on ? 'page' : undefined}
            aria-label={n ? `${i.label}, ${n} mới` : i.label}
            className={`relative flex h-14 min-w-0 flex-1 flex-col items-center justify-center gap-0.5 text-[11px] ${on ? 'font-semibold text-fg' : 'text-fg-subtle'}`}>
            <span className={`relative grid h-7 w-12 place-items-center rounded-full ${on ? 'bg-accent-soft text-accent-fg' : ''}`}>
              {PAGE_ICON[i.icon]}
              {!!n && (
                <span className="absolute -top-1 left-7 min-w-4 rounded-full bg-mention-bar px-1 text-center text-[10px] font-bold leading-4 text-[#1a1300]">{n > 99 ? '99+' : n}</span>
              )}
            </span>
            <span className="max-w-full truncate">{i.label}</span>
          </button>
        )
      })}
    </nav>
  )
}

export function BackButton({ onClick, label = 'Quay lại' }: { onClick: () => void; label?: string }) {
  return (
    <button onClick={onClick} aria-label={label}
      className="-ml-1 grid h-11 w-10 shrink-0 place-items-center rounded-lg text-fg active:bg-surface-hover">
      <svg viewBox="0 0 24 24" className="h-6 w-6" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden><path d="M15 5l-7 7 7 7" /></svg>
    </button>
  )
}

/** The bar over a page that is not a room: its name, and ‹ unless it is one
 *  of the tabs. */
export function AppBar({ title, onBack }: { title: string; onBack?: () => void }) {
  return (
    <header className="flex h-12 shrink-0 items-center gap-1 border-b border-line bg-surface-raised px-3 md:hidden">
      {onBack && <BackButton onClick={onBack} />}
      <h1 className="min-w-0 truncate text-[17px] font-bold text-fg">{title}</h1>
    </header>
  )
}

/** Direct rooms, newest first: who, when, and whether they wrote. */
export function DMList({ rooms, onPick, startDM }: { rooms: Channel[]; onPick: (id: string) => void; startDM: ReactNode }) {
  const sorted = [...rooms].sort((a, b) => (b.last_message_at ?? '').localeCompare(a.last_message_at ?? ''))
  return (
    <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain py-1">
      {sorted.map(c => {
        const news = c.unread > 0 || c.mentions > 0
        const agent = c.members?.find(m => m.kind === 'agent')?.id ?? c.name
        return (
          <button key={c.id} onClick={() => onPick(c.id)} className="flex min-h-16 w-full items-center gap-3 px-4 text-left active:bg-surface-hover">
            <AgentAvatar id={agent} size="lg" />
            <span className={`min-w-0 flex-1 truncate text-[16px] ${news ? 'font-bold text-fg' : 'text-fg-muted'}`}>{c.name}</span>
            {c.last_message_at && <span className="shrink-0 text-xs text-fg-subtle">{ago(c.last_message_at)}</span>}
            {news && <span className="shrink-0 rounded-full bg-mention-bar px-1.5 text-[11px] font-bold text-[#1a1300]">{c.mentions || c.unread}</span>}
          </button>
        )
      })}
      {rooms.length === 0 && <p className="px-4 py-6 text-sm text-fg-subtle">Chưa có cuộc trò chuyện riêng nào.</p>}
      <div className="px-1 py-2">{startDM}</div>
    </div>
  )
}

/** "Thêm": every page without a tab, then the account. */
export function MoreScreen({ tools, onTool, footer }: { tools: SidebarTool[]; onTool: (key: string) => void; footer?: ReactNode }) {
  const [q, setQ] = useState('')
  const want = q.trim().toLowerCase()
  const rows = tools.filter(t => !ROOT_TABS.includes(t.key) && (!want || t.label.toLowerCase().includes(want)))
  return (
    <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain pb-4">
      <div className="px-3 py-3"><SearchBox value={q} onChange={setQ} placeholder="Tìm trang" /></div>
      <ul>
        {rows.map(t => (
          <li key={t.key}>
            <button onClick={() => onTool(t.key)} className="flex min-h-13 w-full items-center gap-4 px-4 text-left text-[16px] text-fg active:bg-surface-hover">
              <span className="text-fg-muted">{PAGE_ICON[t.key]}</span>
              <span className="min-w-0 flex-1 truncate">{t.label}</span>
              {!!t.badge && <span className="rounded-full bg-warn/15 px-2 text-xs font-semibold text-warn">{t.badge}</span>}
              <span className="text-fg-subtle" aria-hidden>›</span>
            </button>
          </li>
        ))}
      </ul>
      {footer && <div className="more-footer mt-3">{footer}</div>}
    </div>
  )
}

export function SearchBox({ value, onChange, placeholder }: { value: string; onChange: (v: string) => void; placeholder: string }) {
  return (
    <div className="flex h-10 items-center gap-2 rounded-xl border border-line bg-surface px-3 text-fg-subtle focus-within:border-accent-fg">
      <svg viewBox="0 0 20 20" className="h-4 w-4 shrink-0" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" aria-hidden><circle cx="9" cy="9" r="5.500" /><path d="M13.200 13.200L17 17" /></svg>
      <input type="search" value={value} onChange={e => onChange(e.target.value)} placeholder={placeholder} aria-label={placeholder}
        className="min-w-0 flex-1 bg-transparent text-fg outline-none placeholder:text-fg-subtle" />
    </div>
  )
}
