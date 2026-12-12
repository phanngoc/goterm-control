import { useEffect, useState } from 'react'
import { personName, usePeople } from '../../lib/session'
import type { Attribute, Call, Option } from './types'

export const btn = 'px-2.5 py-1 rounded-md text-xs ring-1 ring-gray-700 hover:bg-gray-800 disabled:opacity-50'
export const btnPrimary = 'px-2.5 py-1 rounded-md text-xs bg-brand text-white hover:bg-brand-hover disabled:opacity-50'
export const field = 'w-full px-2 py-1 bg-gray-800 rounded-md border border-gray-700 focus:border-gray-500 focus:outline-none text-sm'

// Option colors are names admins write in metadata; anything else is grey.
const tones: Record<string, string> = {
  green: 'bg-emerald-500/15 text-emerald-300 ring-emerald-500/30',
  red: 'bg-red-500/15 text-red-300 ring-red-500/30',
  orange: 'bg-orange-500/15 text-orange-300 ring-orange-500/30',
  blue: 'bg-indigo-500/15 text-indigo-300 ring-indigo-500/30',
  yellow: 'bg-amber-500/15 text-amber-300 ring-amber-500/30',
  purple: 'bg-violet-500/15 text-violet-300 ring-violet-500/30',
}
const categoryTone: Record<string, string> = {
  todo: 'bg-gray-500/15 text-gray-300 ring-gray-500/30',
  in_progress: 'bg-indigo-500/15 text-indigo-300 ring-indigo-500/30',
  done: 'bg-emerald-500/15 text-emerald-300 ring-emerald-500/30',
}

export function Chip({ text, color, category }: { text: string; color?: string; category?: string }) {
  const tone = (color && tones[color]) || (category && categoryTone[category]) || 'bg-gray-500/15 text-gray-300 ring-gray-500/30'
  return <span className={`inline-block max-w-full truncate px-1.5 py-0.5 rounded text-[12px] ring-1 ${tone}`}>{text}</span>
}

function optionOf(at: Attribute, v: string): Option | undefined {
  return at.config.options?.find(o => o.value === v)
}

/** Titles of records other records point at, filled lazily by the pane. */
export type Titles = Record<string, string>

/** Value renders one stored value for reading. */
export function Value({ at, v, titles, onOpen, categories }: {
  at: Attribute; v: any; titles?: Titles; onOpen?: (id: string) => void
  /** status attribute: state → category, for colouring by Jira's categories */
  categories?: Record<string, string>
}) {
  const people = usePeople(s => s.people)
  const meID = usePeople(s => s.meID)
  if (v === undefined || v === null || v === '' || (Array.isArray(v) && v.length === 0)) {
    return <span className="text-gray-600">—</span>
  }
  const list: any[] = Array.isArray(v) ? v : [v]
  switch (at.type) {
    case 'select': case 'multi_select': case 'status':
      return <span className="inline-flex flex-wrap gap-1">{list.map(x => {
        const o = optionOf(at, x)
        return <Chip key={x} text={o?.label || x} color={o?.color} category={categories?.[x]} />
      })}</span>
    case 'record':
      return <span className="inline-flex flex-wrap gap-1">{list.map(id => (
        <button key={id} type="button" onClick={e => { e.stopPropagation(); onOpen?.(id) }}
          className="text-indigo-300 hover:underline truncate max-w-[16rem] text-left">{titles?.[id] ?? id.slice(0, 10) + '…'}</button>
      ))}</span>
    case 'user':
      return <span>{list.map(id => personName(id, people, meID)).join(', ')}</span>
    case 'checkbox':
      return <span>{v ? '✓' : '✗'}</span>
    case 'currency':
      return <span className="tabular-nums">{Number(v).toLocaleString(undefined, { maximumFractionDigits: 2 })} {at.config.currency ?? ''}</span>
    case 'number':
      return <span className="tabular-nums">{Number(v).toLocaleString()}</span>
    case 'rating':
      return <span className="text-amber-300">{'★'.repeat(Number(v))}<span className="text-gray-700">{'★'.repeat((at.config.max ?? 5) - Number(v))}</span></span>
    case 'url':
      return <a href={String(v)} target="_blank" rel="noreferrer" className="text-indigo-300 hover:underline truncate">{String(v).replace(/^https?:\/\//, '')}</a>
    case 'email':
      return <span>{list.join(', ')}</span>
    case 'datetime':
      return <span className="tabular-nums">{new Date(v).toLocaleString()}</span>
    case 'long_text':
      return <span className="whitespace-pre-wrap">{String(v)}</span>
    default:
      return <span>{list.join(', ')}</span>
  }
}

/** Editor is one attribute's input. It keeps text as typed and hands the raw
 *  value to the server, which normalizes and says what is wrong. */
export function Editor({ at, value, onChange, call, autoFocus }: {
  at: Attribute; value: any; onChange: (v: any) => void; call: Call; autoFocus?: boolean
}) {
  const people = usePeople(s => s.people)
  const id = `bop-${at.slug}`
  switch (at.type) {
    case 'select': case 'status':
      return (
        <select id={id} className={field} value={value ?? ''} onChange={e => onChange(e.target.value || null)} autoFocus={autoFocus}>
          <option value="">—</option>
          {at.config.options?.map(o => <option key={o.value} value={o.value}>{o.label || o.value}</option>)}
        </select>
      )
    case 'multi_select': {
      const cur: string[] = Array.isArray(value) ? value : []
      return (
        <div className="flex flex-wrap gap-1">
          {at.config.options?.map(o => {
            const on = cur.includes(o.value)
            return <button key={o.value} type="button" onClick={() => onChange(on ? cur.filter(x => x !== o.value) : [...cur, o.value])}
              className={`px-2 py-0.5 rounded text-xs ring-1 ${on ? 'bg-indigo-600/30 ring-indigo-500 text-indigo-200' : 'ring-gray-700 text-gray-400'}`}>{o.label || o.value}</button>
          })}
        </div>
      )
    }
    case 'checkbox':
      return <input id={id} type="checkbox" checked={!!value} onChange={e => onChange(e.target.checked)} />
    case 'long_text':
      return <textarea id={id} className={field + ' min-h-20'} value={value ?? ''} onChange={e => onChange(e.target.value)} autoFocus={autoFocus} />
    case 'date':
      return <input id={id} type="date" className={field} value={value ?? ''} onChange={e => onChange(e.target.value || null)} />
    case 'datetime':
      return <input id={id} type="datetime-local" className={field} value={value ? String(value).slice(0, 16) : ''}
        onChange={e => onChange(e.target.value ? new Date(e.target.value).toISOString() : null)} />
    case 'number': case 'currency': case 'rating':
      return <input id={id} type="number" className={field} value={value ?? ''} min={at.type === 'rating' ? 1 : undefined}
        max={at.type === 'rating' ? at.config.max ?? 5 : undefined}
        onChange={e => onChange(e.target.value === '' ? null : Number(e.target.value))} autoFocus={autoFocus} />
    case 'user':
      return (
        <select id={id} className={field} value={value ?? ''} onChange={e => onChange(e.target.value || null)}>
          <option value="">—</option>
          {Object.values(people).map(p => <option key={p.id} value={p.id}>{p.display_name}</option>)}
        </select>
      )
    case 'record':
      return <RecordPicker at={at} value={value} onChange={onChange} call={call} />
    default:
      return <input id={id} className={field} value={Array.isArray(value) ? value.join(', ') : value ?? ''}
        onChange={e => onChange(at.multi ? e.target.value.split(',').map(s => s.trim()).filter(Boolean) : e.target.value)} autoFocus={autoFocus} />
  }
}

/** RecordPicker finds records of the attribute's target by search. */
function RecordPicker({ at, value, onChange, call }: { at: Attribute; value: any; onChange: (v: any) => void; call: Call }) {
  const [q, setQ] = useState('')
  const [opts, setOpts] = useState<{ id: string; title: string }[]>([])
  const [titles, setTitles] = useState<Titles>({})
  const cur: string[] = value ? (Array.isArray(value) ? value : [value]) : []
  useEffect(() => {
    let off = false
    const t = setTimeout(async () => {
      try {
        // The current values' titles, then what the search finds.
        if (cur.length) {
          const res = await call('bop.records.query', { query: { object: at.config.target, limit: 100, filter: { attr: 'id', op: 'in', value: cur } } })
          if (!off) setTitles(t => ({ ...t, ...Object.fromEntries((res.records ?? []).map((r: any) => [r.id, r.title])) }))
        }
        if (!q.trim()) { if (!off) setOpts([]); return }
        const hits = await call('bop.search', { q, kind: 'record', limit: 50 })
        const rows = (hits ?? []).filter((h: any) => h.object === at.config.target).slice(0, 20)
          .map((h: any) => ({ id: h.id, title: h.title || h.id }))
        if (!off) {
          setOpts(rows)
          setTitles(t => ({ ...t, ...Object.fromEntries(rows.map((r: any) => [r.id, r.title])) }))
        }
      } catch { /* the save will say what is wrong */ }
    }, 200)
    return () => { off = true; clearTimeout(t) }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [q, at.config.target, call, cur.join(',')])
  const set = (ids: string[]) => onChange(at.multi ? ids : ids[0] ?? null)
  return (
    <div className="space-y-1">
      <div className="flex flex-wrap gap-1">
        {cur.map(id => (
          <span key={id} className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-gray-800 text-xs">
            {titles[id] ?? id.slice(0, 10)}
            <button type="button" aria-label="Bỏ" onClick={() => set(cur.filter(x => x !== id))} className="text-gray-500 hover:text-gray-200">×</button>
          </span>
        ))}
      </div>
      <input className={field} placeholder={`Tìm ${at.config.target}…`} value={q} onChange={e => setQ(e.target.value)} />
      {q && (
        <ul className="max-h-40 overflow-y-auto rounded-md ring-1 ring-gray-800 divide-y divide-gray-800">
          {opts.map(o => (
            <li key={o.id}><button type="button" className="w-full text-left px-2 py-1 text-sm hover:bg-gray-800"
              onClick={() => { set(at.multi ? Array.from(new Set([...cur, o.id])) : [o.id]); setQ('') }}>{o.title}</button></li>
          ))}
          {opts.length === 0 && <li className="px-2 py-1 text-xs text-gray-500">Không thấy</li>}
        </ul>
      )}
    </div>
  )
}

/** useTitles resolves the record ids a page shows to their titles, one
 *  query per target object. */
export function useTitles(call: Call, refs: { target: string; ids: string[] }[]): Titles {
  const [titles, setTitles] = useState<Titles>({})
  const key = JSON.stringify(refs)
  useEffect(() => {
    let off = false
    ;(async () => {
      const out: Titles = {}
      for (const r of refs) {
        const ids = Array.from(new Set(r.ids)).filter(Boolean)
        if (!ids.length) continue
        try {
          const res = await call('bop.records.query', { query: { object: r.target, limit: 1000, filter: { attr: 'id', op: 'in', value: ids } } })
          for (const rec of res.records ?? []) out[rec.id] = rec.title
        } catch { /* hidden or gone: shown as an id */ }
      }
      if (!off) setTitles(out)
    })()
    return () => { off = true }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, call])
  return titles
}

/** refsOf lists, per target object, the record ids rows point at. */
export function refsOf(attrs: Attribute[], rows: Record<string, any>[]): { target: string; ids: string[] }[] {
  const by: Record<string, string[]> = {}
  for (const at of attrs) {
    if (at.type !== 'record' || !at.config.target) continue
    for (const d of rows) {
      const v = d[at.slug]
      if (!v) continue
      ;(by[at.config.target] ??= []).push(...(Array.isArray(v) ? v : [v]))
    }
  }
  return Object.entries(by).map(([target, ids]) => ({ target, ids }))
}

export function ago(iso: string): string {
  const s = (Date.now() - new Date(iso).getTime()) / 1000
  if (s < 60) return 'vừa xong'
  if (s < 3600) return `${Math.floor(s / 60)} phút trước`
  if (s < 86400) return `${Math.floor(s / 3600)} giờ trước`
  return new Date(iso).toLocaleDateString()
}
