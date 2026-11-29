import { useCallback, useEffect, useMemo, useState, type ReactNode } from 'react'
import ViewRender from './ViewRender'
import RecordDrawer, { EditValues } from './RecordDrawer'
import AutomationPane from './AutomationPane'
import { btn, btnPrimary, field } from './fields'
import { errText, type AppT, type BObject, type Call, type Hit, type Installed, type Schema, type View, type ViewResult } from './types'

// The Business Object Platform's screen: the workspace's apps as views over
// shared objects. Left, what there is to look at (saved views, objects,
// processes); middle, the chosen one laid out; right, a record in full.
// Everything comes from bop.* and respects the caller's permissions there —
// nothing here decides who may see what.

type Sel = { kind: 'view' | 'object' | 'list'; slug: string; layout?: View['layout'] }

const LAYOUT_LABEL: Record<View['layout'], string> = { table: 'Bảng', board: 'Board', timeline: 'Timeline', dashboard: 'Dashboard' }

export default function BusinessPane({ call, canManage, openID, onOpenID, onOpenRoom, onOpenTask }: {
  call: Call; canManage: boolean
  /** the open record, owned by the address bar: /admin/business/<id> */
  openID: string; onOpenID: (id: string) => void
  onOpenRoom?: (id: string) => void; onOpenTask?: (id: string) => void
}) {
  const [schema, setSchema] = useState<Schema | null>(null)
  const [sel, setSel] = useState<Sel | null>(null)
  const [res, setRes] = useState<ViewResult | null>(null)
  const setOpenID = onOpenID
  const [creating, setCreating] = useState(false)
  const [err, setErr] = useState('')
  const [tick, setTick] = useState(0)
  const refresh = useCallback(() => setTick(t => t + 1), [])

  const loadSchema = useCallback(async () => {
    try {
      const s: Schema = await call('bop.schema')
      setSchema(s)
      setSel(cur => cur ?? (s.views?.[0] ? { kind: 'view', slug: s.views[0].slug } : s.objects[0] ? { kind: 'object', slug: s.objects[0].slug } : null))
    } catch (e) { setErr(errText(e)) }
  }, [call])
  useEffect(() => { loadSchema() }, [loadSchema])

  // The view to render: a saved one, or an ad-hoc one for an object or list.
  const view: View | null = useMemo(() => {
    if (!schema || !sel) return null
    if (sel.kind === 'view') return schema.views?.find(v => v.slug === sel.slug) ?? null
    if (sel.kind === 'list') return { slug: 'list_view', name: sel.slug, layout: 'table', query: { list: sel.slug, limit: 200 }, config: {} }
    const wf = schema.workflows?.find(w => w.object === sel.slug)
    const layout = sel.layout ?? 'table'
    return {
      slug: 'object_view', name: sel.slug, layout,
      query: { object: sel.slug, limit: 200 },
      config: layout === 'board' && wf ? { group_by: wf.attribute } : {},
    }
  }, [schema, sel])

  useEffect(() => {
    if (!view) { setRes(null); return }
    let off = false
    ;(async () => {
      try {
        const r: ViewResult = sel?.kind === 'view'
          ? await call('bop.views.run', { slug: view.slug, limit: 200 })
          : await call('bop.views.render', { view, limit: 200 })
        if (!off) { setRes(r); setErr('') }
      } catch (e) { if (!off) setErr(errText(e)) }
    })()
    return () => { off = true }
  }, [call, view, sel?.kind, tick])

  if (!schema) return <div className="p-6 text-sm text-gray-500">{err || 'Đang tải…'}</div>

  const objOf = (v: View | null): BObject | undefined => {
    if (!v) return undefined
    const slug = v.query.object ?? schema.lists?.find(l => l.slug === v.query.list)?.object
    return schema.objects.find(o => o.slug === slug)
  }
  const obj = objOf(view)
  const list = view?.query.list ? schema.lists?.find(l => l.slug === view.query.list) : undefined
  const hasWorkflow = !!(sel?.kind === 'object' && schema.workflows?.some(w => w.object === sel.slug))
  const special = sel?.slug === '__apps' ? 'Ứng dụng' : sel?.slug === '__rules' ? 'Automation' : ''

  if (!schema.objects.length) return <Apps call={call} canManage={canManage} onInstalled={loadSchema} empty />

  return (
    <div className="h-full min-h-0 flex">
      <nav className="w-56 shrink-0 border-r border-gray-800 overflow-y-auto py-3 text-sm hidden md:block" aria-label="Business">
        <Group title="Views">
          {schema.views?.map(v => <Item key={v.slug} on={sel?.kind === 'view' && sel.slug === v.slug} onClick={() => setSel({ kind: 'view', slug: v.slug })}
            label={v.name} hint={LAYOUT_LABEL[v.layout]} />)}
        </Group>
        <Group title="Objects">
          {schema.objects.map(o => <Item key={o.slug} on={sel?.kind === 'object' && sel.slug === o.slug} onClick={() => setSel({ kind: 'object', slug: o.slug })} label={o.plural} />)}
        </Group>
        {!!schema.lists?.length && <Group title="Quy trình">
          {schema.lists.map(l => <Item key={l.slug} on={sel?.kind === 'list' && sel.slug === l.slug} onClick={() => setSel({ kind: 'list', slug: l.slug })} label={l.name} />)}
        </Group>}
        {canManage && <Group title="Quản trị">
          <Item on={sel?.slug === '__rules'} onClick={() => setSel({ kind: 'view', slug: '__rules' })} label="Automation" hint={schema.rules?.length ? String(schema.rules.length) : undefined} />
          <Item on={sel?.slug === '__apps'} onClick={() => setSel({ kind: 'view', slug: '__apps' })} label="Cài thêm app" />
        </Group>}
      </nav>

      <main className="flex-1 min-w-0 overflow-y-auto">
        <div className="p-4 md:p-6 space-y-4">
          <div className="flex flex-wrap items-center gap-2">
            {/* phones: the sidebar becomes a picker */}
            <select id="bop-pick" className={field + ' w-auto md:hidden'} value={sel ? `${sel.kind}:${sel.slug}` : ''}
              onChange={e => { const [kind, slug] = e.target.value.split(':'); setSel({ kind: kind as Sel['kind'], slug }) }}>
              {schema.views?.map(v => <option key={v.slug} value={`view:${v.slug}`}>{v.name}</option>)}
              {schema.objects.map(o => <option key={o.slug} value={`object:${o.slug}`}>{o.plural}</option>)}
              {schema.lists?.map(l => <option key={l.slug} value={`list:${l.slug}`}>{l.name}</option>)}
              {canManage && <option value="view:__rules">Automation</option>}
              {canManage && <option value="view:__apps">Cài thêm app</option>}
            </select>
            <h2 className="text-lg font-semibold text-gray-100 mr-auto">
              {special ? special : view?.name === sel?.slug && obj ? (list?.name ?? obj.plural) : view?.name}
              {res && !special && <span className="ml-2 text-sm font-normal text-gray-500 tabular-nums">{res.total}</span>}
            </h2>
            {hasWorkflow && (['table', 'board'] as const).map(l => (
              <button key={l} type="button" className={btn + ((sel?.layout ?? 'table') === l ? ' bg-gray-800' : '')}
                onClick={() => setSel(s => s && { ...s, layout: l })}>{LAYOUT_LABEL[l]}</button>
            ))}
            <Search call={call} onOpen={setOpenID} />
            {obj && !special && <button type="button" className={btnPrimary} onClick={() => setCreating(true)}>+ {obj.singular}</button>}
          </div>

          {err && <div role="alert" className="rounded-md bg-red-500/10 ring-1 ring-red-500/30 px-3 py-2 text-sm text-red-300">{err}</div>}

          {sel?.slug === '__apps'
            ? <Apps call={call} canManage={canManage} onInstalled={loadSchema} />
            : sel?.slug === '__rules'
            ? <AutomationPane call={call} schema={schema} onChanged={loadSchema} onOpenRecord={setOpenID} />
            : res && obj && <ViewRender call={call} obj={obj} list={list} workflows={schema.workflows ?? []} result={res}
                onOpen={setOpenID} onChanged={refresh} />}
        </div>
      </main>

      {creating && obj && (
        <Modal title={`${obj.singular} mới`} onClose={() => setCreating(false)}>
          <EditValues call={call} attrs={obj.attributes} data={{}} saveLabel="Tạo" onCancel={() => setCreating(false)}
            onSave={async values => {
              try {
                const clean = Object.fromEntries(Object.entries(values).filter(([, v]) => v !== null && v !== ''))
                const r = await call('bop.records.create', { object: obj.slug, values: clean })
                if (list) await call('bop.lists.add', { list: list.slug, record: r.id, values: {} })
                setCreating(false); refresh(); setOpenID(r.id)
              } catch (e) { setErr(errText(e)) }
            }} />
        </Modal>
      )}

      {openID && <RecordDrawer call={call} schema={schema} id={openID} onOpen={setOpenID}
        onClose={() => setOpenID('')} onChanged={refresh} onOpenRoom={onOpenRoom} onOpenTask={onOpenTask} />}
    </div>
  )
}

function Group({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="mb-4">
      <div className="px-4 pb-1 text-[11px] uppercase tracking-wide text-gray-500">{title}</div>
      <ul>{children}</ul>
    </div>
  )
}

function Item({ label, hint, on, onClick }: { label: string; hint?: string; on: boolean; onClick: () => void }) {
  return (
    <li>
      <button type="button" onClick={onClick} aria-current={on ? 'page' : undefined}
        className={`w-full flex items-center gap-2 px-4 py-1.5 text-left ${on ? 'bg-gray-800 text-gray-100' : 'text-gray-400 hover:bg-gray-800/50 hover:text-gray-200'}`}>
        <span className="truncate flex-1">{label}</span>
        {hint && <span className="text-[10px] text-gray-500">{hint}</span>}
      </button>
    </li>
  )
}

function Search({ call, onOpen }: { call: Call; onOpen: (id: string) => void }) {
  const [q, setQ] = useState('')
  const [hits, setHits] = useState<Hit[]>([])
  useEffect(() => {
    if (!q.trim()) { setHits([]); return }
    let off = false
    const t = setTimeout(async () => {
      try { const h = await call('bop.search', { q, limit: 12 }); if (!off) setHits(h ?? []) } catch { /* typing */ }
    }, 200)
    return () => { off = true; clearTimeout(t) }
  }, [q, call])
  return (
    <div className="relative">
      <input id="bop-search" type="search" className={field + ' w-40 sm:w-56'} placeholder="Tìm (không cần dấu)…" value={q} onChange={e => setQ(e.target.value)} />
      {hits.length > 0 && (
        <ul className="absolute right-0 z-30 mt-1 w-80 max-h-80 overflow-y-auto rounded-lg bg-gray-900 ring-1 ring-gray-700 shadow-xl divide-y divide-gray-800">
          {hits.map(h => (
            <li key={h.kind + h.id}>
              <button type="button" disabled={h.kind !== 'record'} onClick={() => { onOpen(h.id); setQ('') }}
                className="w-full text-left px-3 py-2 hover:bg-gray-800 disabled:cursor-default">
                <div className="text-sm text-gray-100 truncate">{h.title || h.id} <span className="text-[11px] text-gray-500">{h.object || 'ghi chú'}</span></div>
                {h.snippet && <div className="text-xs text-gray-500 truncate">{h.snippet}</div>}
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

function Apps({ call, canManage, onInstalled, empty }: { call: Call; canManage: boolean; onInstalled: () => void; empty?: boolean }) {
  const [apps, setApps] = useState<AppT[]>([])
  const [installed, setInstalled] = useState<Installed[]>([])
  const [busy, setBusy] = useState('')
  const [err, setErr] = useState('')
  const load = useCallback(async () => {
    try {
      setApps((await call('bop.apps.templates')) ?? [])
      setInstalled((await call('bop.apps.installed')) ?? [])
    } catch (e) { setErr(errText(e)) }
  }, [call])
  useEffect(() => { load() }, [load])
  const install = async (slug: string) => {
    setBusy(slug); setErr('')
    try { await call('bop.apps.install', { slug }); await load(); onInstalled() } catch (e) { setErr(errText(e)) } finally { setBusy('') }
  }
  return (
    <div className={empty ? 'h-full overflow-y-auto p-6' : ''}>
      <div className="max-w-3xl space-y-4">
        {empty && <>
          <h2 className="text-lg font-semibold text-gray-100">Business</h2>
          <p className="text-sm text-gray-400">Workspace này chưa có object nào. Một app là một bộ object, workflow, quy trình và view dựng sẵn. Các app dùng chung dữ liệu: CRM và Support cùng thấy một Company.</p>
          {!canManage && <p className="text-sm text-gray-500">Chỉ owner hoặc admin của workspace cài được app.</p>}
        </>}
        {err && <div role="alert" className="rounded-md bg-red-500/10 ring-1 ring-red-500/30 px-3 py-2 text-sm text-red-300">{err}</div>}
        <div className="grid gap-3 sm:grid-cols-2">
          {apps.map(a => {
            const inst = installed.find(i => i.slug === a.slug)
            return (
              <div key={a.slug} className="rounded-lg ring-1 ring-gray-800 p-4 space-y-2 flex flex-col">
                <div className="flex items-baseline justify-between gap-2">
                  <span className="font-medium text-gray-100">{a.name}</span>
                  {inst && <span className="text-[11px] text-emerald-300">đã cài v{inst.version}</span>}
                </div>
                <p className="text-xs text-gray-400 flex-1">{a.description}</p>
                {canManage && <button type="button" className={inst ? btn : btnPrimary} disabled={!!busy} onClick={() => install(a.slug)}>
                  {busy === a.slug ? 'Đang cài…' : inst ? 'Cài lại' : 'Cài'}</button>}
              </div>
            )
          })}
        </div>
      </div>
    </div>
  )
}

function Modal({ title, children, onClose }: { title: string; children: ReactNode; onClose: () => void }) {
  return (
    <div className="fixed inset-0 z-50 bg-black/60 flex items-start justify-center overflow-y-auto p-4" onClick={onClose}>
      <div role="dialog" aria-label={title} className="mt-12 w-full max-w-lg rounded-xl bg-gray-900 ring-1 ring-gray-700 p-5 space-y-4" onClick={e => e.stopPropagation()}>
        <h2 className="text-base font-semibold text-gray-100">{title}</h2>
        {children}
      </div>
    </div>
  )
}
