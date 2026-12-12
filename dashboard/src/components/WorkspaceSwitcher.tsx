import { useEffect, useRef, useState } from 'react'
import { isOperator, postJSON, switchWorkspace, type Me } from '../lib/session'
import { slugify } from './AuthView'

// The workspace name at the top of the sidebar, and the menu under it: the
// other workspaces you belong to, and — where this installation allows it —
// a new one.
export default function WorkspaceSwitcher({ me, onHome }: { me: Me; onHome: () => void }) {
  const [open, setOpen] = useState(false)
  const [creating, setCreating] = useState(false)
  const [name, setName] = useState('')
  const [err, setErr] = useState('')
  const box = useRef<HTMLDivElement>(null)
  const name0 = me.workspace?.name ?? 'BomClaw'
  const canCreate = me.enabled && (isOperator(me) || me.signup === 'open')
  const others = me.workspaces.filter(w => w.id !== me.workspace?.id)

  useEffect(() => {
    if (!open) return
    const close = (e: MouseEvent) => { if (!box.current?.contains(e.target as Node)) setOpen(false) }
    document.addEventListener('mousedown', close)
    return () => document.removeEventListener('mousedown', close)
  }, [open])

  if (!me.enabled) {
    return (
      <button onClick={onHome} className="text-base font-semibold tracking-tight text-gray-100 hover:text-white truncate">
        {name0}
      </button>
    )
  }

  const create = async (e: React.FormEvent) => {
    e.preventDefault()
    setErr('')
    try {
      await postJSON('/api/workspaces', { name, slug: slugify(name) })
      location.href = '/app/'
    } catch (x: any) { setErr(String(x?.message ?? x)) }
  }

  return (
    <div ref={box} className="relative min-w-0 flex-1">
      <button onClick={() => setOpen(!open)} aria-expanded={open} aria-haspopup="menu"
        className="flex items-center gap-1 max-w-full text-base font-semibold tracking-tight text-gray-100 hover:text-white">
        <span className="truncate">{name0}</span>
        <span className="text-xs text-gray-500">▾</span>
      </button>
      {open && (
        <div role="menu" className="absolute left-0 top-8 z-40 w-64 rounded-lg bg-gray-900 ring-1 ring-gray-700 shadow-xl py-1">
          <div className="px-3 py-1.5 text-[12px] text-gray-500">
            @{me.account?.username} · {me.workspace?.role ?? me.account?.role}{isOperator(me) ? ' · operator' : ''}
          </div>
          {others.length > 0 && <div className="px-3 pt-1 text-[11px] uppercase tracking-wide text-gray-600">Chuyển workspace</div>}
          {others.map(w => (
            <button key={w.id} role="menuitem" onClick={() => switchWorkspace(w.id)}
              className="w-full text-left px-3 py-1.5 text-sm text-gray-300 hover:bg-gray-800">
              {w.name} <span className="text-[12px] text-gray-500">· {w.role}</span>
            </button>
          ))}
          {canCreate && !creating && (
            <button role="menuitem" onClick={() => setCreating(true)}
              className="w-full text-left px-3 py-1.5 text-sm text-indigo-300 hover:bg-gray-800">
              + Tạo workspace mới
            </button>
          )}
          {creating && (
            <form onSubmit={create} className="px-3 py-2 space-y-2">
              <input autoFocus value={name} onChange={e => setName(e.target.value)} placeholder="Tên công ty"
                className="w-full px-2 py-1.5 bg-gray-800 rounded-md border border-gray-700 text-sm focus:outline-none" />
              {err && <div className="text-[12px] text-red-400">{err}</div>}
              <button type="submit" disabled={!name.trim()}
                className="w-full py-1.5 rounded-md bg-brand hover:bg-brand-hover text-sm disabled:opacity-50">Tạo</button>
            </form>
          )}
        </div>
      )}
    </div>
  )
}
