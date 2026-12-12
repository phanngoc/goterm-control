import { useCallback, useEffect, useState } from 'react'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { personName, usePeople } from '../../lib/session'
import { goHome, isDenied } from '../../lib/route'
import { Chip, Editor, Value, ago, btn, btnPrimary, field, refsOf, useTitles } from './fields'
import { categoriesOf } from './ViewRender'
import Connections from './Connections'
import { errText, type Attribute, type Available, type BList, type Call, type Context, type EventT, type Grant, type Run, type RuleRun, type Schema } from './types'

// Everything about one record, Attio's record page and Jira's issue view in
// one drawer: values, the moves the workflow allows, what it links to, the
// processes it is in, notes, pipeline runs, activity and who may see it.

export default function RecordDrawer({ call, schema, id, onOpen, onClose, onChanged, onOpenRoom, onOpenTask }: {
  call: Call; schema: Schema; id: string
  onOpen: (id: string) => void; onClose: () => void; onChanged: () => void
  onOpenRoom?: (id: string) => void; onOpenTask?: (id: string) => void
}) {
  const [ctx, setCtx] = useState<Context | null>(null)
  const [runs, setRuns] = useState<Run[]>([])
  const [err, setErr] = useState('')
  const [editing, setEditing] = useState(false)

  const load = useCallback(async () => {
    try {
      const c: Context = await call('bop.records.context', { id })
      setCtx(c); setErr('')
      setRuns((await call('bop.runs.list', { record: id, limit: 10 })) ?? [])
    } catch (e) {
      if (isDenied(e)) { goHome(); return }
      setErr(errText(e)); setCtx(null)
    }
  }, [call, id])
  useEffect(() => { setEditing(false); load() }, [load])
  // A pipeline, a rule or an agent's task in flight moves the record by
  // itself: follow it.
  const busy = runs.some(r => r.status === 'queued' || r.status === 'running')
    || (ctx?.automation ?? []).some(r => r.status === 'queued' || r.status === 'running')
    || (ctx?.links ?? []).some(l => l.kind === 'task' && ['submitted', 'working'].includes(l.status ?? l.state ?? ''))
  useEffect(() => {
    if (!busy) return
    const t = setInterval(load, 4000)
    return () => clearInterval(t)
  }, [busy, load])

  const act = async (fn: () => Promise<any>) => {
    setErr('')
    try { await fn(); await load(); onChanged() } catch (e) { setErr(errText(e)) }
  }

  const obj = ctx?.object
  const titles = useTitles(call, obj && ctx ? refsOf(obj.attributes, [ctx.record.data]) : [])

  return (
    <aside className="fixed inset-y-0 right-0 z-40 w-full max-w-xl bg-gray-950 ring-1 ring-gray-800 shadow-2xl flex flex-col"
      style={{ paddingTop: 'env(safe-area-inset-top, 0px)' }} aria-label="Record">
      <div className="flex items-start gap-3 px-5 py-4 border-b border-gray-800">
        <div className="min-w-0 flex-1">
          <div className="text-[12px] uppercase tracking-wide text-gray-500">{obj?.singular ?? '…'}</div>
          <h2 className="text-lg font-semibold text-gray-100 truncate">{ctx?.record.title ?? id}</h2>
          {ctx && <div className="text-xs text-gray-500">Tạo bởi {actorName(ctx.record.created_by)} · {ago(ctx.record.created_at)}</div>}
        </div>
        <button type="button" onClick={onClose} className={btn} aria-label="Đóng">Đóng</button>
      </div>

      <div className="flex-1 overflow-y-auto px-5 py-4 space-y-6">
        {err && <div role="alert" className="rounded-md bg-red-500/10 ring-1 ring-red-500/30 px-3 py-2 text-sm text-red-300">{err}</div>}
        {!ctx && !err && <div className="text-sm text-gray-500">Đang tải…</div>}
        {ctx && obj && <>
          <Transitions call={call} ctx={ctx} onRun={(t, input) => act(() =>
            call('bop.transitions.run', { transition: { record: id, transition: t.key, workflow: t.workflow, input } }))} />

          <section className="space-y-2">
            <div className="flex items-center justify-between">
              <h3 className="text-sm font-semibold text-gray-300">Thông tin</h3>
              {!editing && <button type="button" className={btn} onClick={() => setEditing(true)}>Sửa</button>}
            </div>
            {editing
              ? <EditValues call={call} attrs={obj.attributes} data={ctx.record.data}
                  onCancel={() => setEditing(false)}
                  onSave={values => act(async () => { await call('bop.records.update', { id, values }); setEditing(false) })} />
              : <dl className="grid grid-cols-[minmax(0,9rem)_1fr] gap-x-4 gap-y-2 text-sm">
                  {obj.attributes.map(at => (
                    <div key={at.slug} className="contents">
                      <dt className="text-gray-500 truncate">{at.name}</dt>
                      <dd className="min-w-0 text-gray-200"><Value at={at} v={ctx.record.data[at.slug]} titles={titles} onOpen={onOpen}
                        categories={categoriesOf(schema.workflows ?? [], obj, at)} /></dd>
                    </div>
                  ))}
                </dl>}
          </section>

          {(ctx.related?.length || ctx.backlinks?.length) ? (
            <section className="space-y-2">
              <h3 className="text-sm font-semibold text-gray-300">Liên kết</h3>
              {ctx.related?.map(g => (
                <div key={g.attribute} className="text-sm">
                  <span className="text-gray-500">{obj.attributes.find(a => a.slug === g.attribute)?.name ?? g.attribute}: </span>
                  {g.records.map((r, i) => <span key={r.id}>{i > 0 && ', '}<button type="button" className="text-indigo-300 hover:underline" onClick={() => onOpen(r.id)}>{r.title}</button></span>)}
                </div>
              ))}
              {ctx.backlinks?.map(b => (
                <div key={b.record + b.attribute} className="text-sm">
                  <span className="text-gray-500">{b.object}.{b.attribute} ← </span>
                  <button type="button" className="text-indigo-300 hover:underline" onClick={() => onOpen(b.record)}>{b.title}</button>
                </div>
              ))}
            </section>
          ) : null}

          <Connections call={call} ctx={ctx} links={ctx.links ?? []} onAct={act} onOpenRoom={onOpenRoom} onOpenTask={onOpenTask} />
          <ListsSection call={call} schema={schema} ctx={ctx} onAct={act} />
          <Notes call={call} ctx={ctx} onAct={act} />
          {runs.length > 0 && <Runs call={call} runs={runs} />}
          {(ctx.automation?.length ?? 0) > 0 && <Automation runs={ctx.automation!} />}
          <Activity events={ctx.activity ?? []} />
          <AccessSection call={call} id={id} onAct={act} />

          <section className="pt-2 border-t border-gray-800">
            <button type="button" className={btn + ' text-red-300'} onClick={() => {
              if (window.confirm?.(`Xoá ${ctx.record.title}?`) === false) return
              act(async () => { await call('bop.records.delete', { id }); onClose() })
            }}>Xoá record</button>
          </section>
        </>}
      </div>
    </aside>
  )
}

function actorName(actor: string): string {
  const [kind, ...rest] = actor.split(':')
  const id = rest.join(':')
  const { people, meID } = usePeople.getState()
  if (kind === 'user') return personName(id, people, meID)
  if (kind === 'agent') return `🤖 ${id}`
  if (id.startsWith('rule:')) return `⚡ rule ${id.slice(5)}`
  if (id.startsWith('pipeline:')) return `⚙ pipeline ${id.slice(9)}`
  if (id.startsWith('task:')) return '🤖 task'
  return id || actor
}

function Transitions({ call, ctx, onRun }: { call: Call; ctx: Context; onRun: (t: Available, input?: Record<string, any>) => void }) {
  const [open, setOpen] = useState<Available | null>(null)
  const [input, setInput] = useState<Record<string, any>>({})
  const ts = ctx.transitions ?? []
  const wf = ts[0]?.workflow
  if (!ts.length) return null
  const attrOf = (s: string) => ctx.object.attributes.find(a => a.slug === s)
  return (
    <section className="space-y-2">
      <div className="flex flex-wrap items-center gap-2">
        <span className="text-xs text-gray-500">{wf}:</span>
        {ts.map(t => (
          <button key={t.workflow + t.key} type="button" className={btnPrimary}
            onClick={() => (t.fields?.length || t.missing?.length) ? (setOpen(t), setInput({})) : onRun(t)}>
            {t.name || t.key} → {t.to}
          </button>
        ))}
      </div>
      {open && (
        <form className="rounded-lg ring-1 ring-gray-800 p-3 space-y-2" onSubmit={e => { e.preventDefault(); onRun(open, input); setOpen(null) }}>
          <div className="text-sm text-gray-300">{open.name || open.key}</div>
          {[...(open.fields ?? []), ...(open.missing ?? []).filter(m => !open.fields?.includes(m))].map(slug => {
            const at = attrOf(slug)
            if (!at) return null
            const isField = open.fields?.includes(slug)
            return (
              <label key={slug} className="block space-y-1">
                <span className="text-xs text-gray-500">{at.name}{!isField && ' (điền ở phần Thông tin trước)'}</span>
                {isField && <Editor at={at} value={input[slug]} call={call} onChange={v => setInput(s => ({ ...s, [slug]: v }))} />}
              </label>
            )
          })}
          <div className="flex gap-2"><button type="submit" className={btnPrimary}>Chạy</button><button type="button" className={btn} onClick={() => setOpen(null)}>Huỷ</button></div>
        </form>
      )}
    </section>
  )
}

export function EditValues({ call, attrs, data, onSave, onCancel, saveLabel = 'Lưu' }: {
  call: Call; attrs: Attribute[]; data: Record<string, any>
  onSave: (values: Record<string, any>) => void; onCancel: () => void; saveLabel?: string
}) {
  const [draft, setDraft] = useState<Record<string, any>>({ ...data })
  const editable = attrs.filter(a => !a.config.workflow)
  const changed = () => {
    const out: Record<string, any> = {}
    for (const at of editable) {
      if (JSON.stringify(draft[at.slug] ?? null) !== JSON.stringify(data[at.slug] ?? null)) out[at.slug] = draft[at.slug] ?? null
    }
    return out
  }
  return (
    <form className="space-y-3" onSubmit={e => { e.preventDefault(); onSave(changed()) }}>
      {editable.map((at, i) => (
        <label key={at.slug} className="block space-y-1">
          <span className="text-xs text-gray-400">{at.name}{at.required && <span className="text-red-400"> *</span>}</span>
          <Editor at={at} value={draft[at.slug]} call={call} autoFocus={i === 0} onChange={v => setDraft(s => ({ ...s, [at.slug]: v }))} />
        </label>
      ))}
      <div className="flex gap-2"><button type="submit" className={btnPrimary}>{saveLabel}</button><button type="button" className={btn} onClick={onCancel}>Huỷ</button></div>
    </form>
  )
}

function ListsSection({ call, schema, ctx, onAct }: { call: Call; schema: Schema; ctx: Context; onAct: (fn: () => Promise<any>) => void }) {
  const lists: BList[] = (schema.lists ?? []).filter(l => l.object === ctx.object.slug)
  const [edit, setEdit] = useState<string>('')
  if (!lists.length) return null
  const entries = ctx.lists ?? []
  return (
    <section className="space-y-2">
      <h3 className="text-sm font-semibold text-gray-300">Quy trình</h3>
      {lists.map(l => {
        const e = entries.find(x => x.list === l.slug)
        return (
          <div key={l.slug} className="rounded-lg ring-1 ring-gray-800 p-3 space-y-2">
            <div className="flex items-center justify-between">
              <span className="text-sm text-gray-200">{l.name}</span>
              {!e && <button type="button" className={btn} onClick={() => onAct(() => call('bop.lists.add', { list: l.slug, record: ctx.record.id, values: {} }))}>Thêm vào</button>}
              {e && edit !== e.id && <span className="flex gap-2">
                <button type="button" className={btn} onClick={() => setEdit(e.id)}>Sửa</button>
                <button type="button" className={btn} onClick={() => onAct(() => call('bop.lists.remove_entry', { entry: e.id }))}>Bỏ ra</button>
              </span>}
            </div>
            {e && (edit === e.id
              ? <EditValues call={call} attrs={l.attributes} data={e.data} onCancel={() => setEdit('')}
                  onSave={values => { setEdit(''); onAct(() => call('bop.lists.update_entry', { entry: e.id, values })) }} />
              : <dl className="grid grid-cols-[minmax(0,8rem)_1fr] gap-x-3 gap-y-1 text-sm">
                  {l.attributes.map(at => <div key={at.slug} className="contents"><dt className="text-gray-500">{at.name}</dt><dd><Value at={at} v={e.data[at.slug]} /></dd></div>)}
                </dl>)}
          </div>
        )
      })}
    </section>
  )
}

function Notes({ call, ctx, onAct }: { call: Call; ctx: Context; onAct: (fn: () => Promise<any>) => void }) {
  const [title, setTitle] = useState('')
  const [body, setBody] = useState('')
  const notes = ctx.notes ?? []
  return (
    <section className="space-y-2">
      <h3 className="text-sm font-semibold text-gray-300">Ghi chú</h3>
      {notes.map(n => (
        <article key={n.id} className="rounded-lg ring-1 ring-gray-800 p-3">
          <div className="flex items-baseline justify-between gap-2">
            <div className="text-sm font-medium text-gray-100">{n.title}</div>
            <div className="text-[12px] text-gray-500">v{n.version} · {actorName(n.updated_by)} · {ago(n.updated_at)}</div>
          </div>
          <div className="prose prose-invert prose-sm max-w-none mt-1"><ReactMarkdown remarkPlugins={[remarkGfm]}>{n.body}</ReactMarkdown></div>
        </article>
      ))}
      {(ctx.mentioned_in ?? []).map(n => (
        <div key={n.id} className="text-xs text-gray-400">Được nhắc trong <span className="text-gray-200">{n.title}</span></div>
      ))}
      <form className="space-y-2" onSubmit={e => {
        e.preventDefault()
        if (!body.trim()) return
        onAct(async () => { await call('bop.notes.create', { note: { record: ctx.record.id, title: title || 'Ghi chú', body } }); setTitle(''); setBody('') })
      }}>
        <input id="bop-note-title" className={field} placeholder="Tiêu đề" value={title} onChange={e => setTitle(e.target.value)} />
        <textarea id="bop-note-body" className={field + ' min-h-16'} placeholder="Vì sao, bối cảnh, quyết định… (markdown; dán rec_… để liên kết)" value={body} onChange={e => setBody(e.target.value)} />
        <button type="submit" className={btn} disabled={!body.trim()}>Thêm ghi chú</button>
      </form>
    </section>
  )
}

const runTone: Record<string, string> = { success: 'green', failure: 'red', running: 'blue', queued: 'yellow', cancelled: '', skipped: '', pending: '' }

function Runs({ call, runs }: { call: Call; runs: Run[] }) {
  const [open, setOpen] = useState<Run | null>(null)
  const show = async (id: string) => {
    if (open?.id === id) { setOpen(null); return }
    try { setOpen(await call('bop.runs.get', { id })) } catch { /* listed, so visible */ }
  }
  return (
    <section className="space-y-2">
      <h3 className="text-sm font-semibold text-gray-300">Pipeline</h3>
      {runs.map(r => (
        <div key={r.id} className="rounded-lg ring-1 ring-gray-800">
          <button type="button" onClick={() => show(r.id)} className="w-full flex items-center gap-2 px-3 py-2 text-left">
            <Chip text={r.status} color={runTone[r.status]} />
            <span className="text-sm text-gray-200">{r.pipeline}</span>
            <span className="text-xs text-gray-500 truncate">{r.trigger} · {ago(r.created_at)}</span>
          </button>
          {open?.id === r.id && (
            <div className="border-t border-gray-800 px-3 py-2 space-y-2">
              {open.error && <div className="text-xs text-red-300">{open.error}</div>}
              {open.jobs?.map(j => (
                <details key={j.job} className="text-sm">
                  <summary className="cursor-pointer flex items-center gap-2">
                    <Chip text={j.status} color={runTone[j.status]} /><span>{j.job}</span><span className="text-xs text-gray-500">{j.uses}</span>
                    {j.outputs?.url && <a href={j.outputs.url} target="_blank" rel="noreferrer" className="text-xs text-indigo-300 hover:underline">{String(j.outputs.url)}</a>}
                  </summary>
                  {j.error && <div className="mt-1 text-xs text-red-300">{j.error}</div>}
                  {j.log && <pre className="mt-1 max-h-60 overflow-auto rounded bg-black/40 p-2 text-[12px] leading-relaxed text-gray-300 whitespace-pre-wrap">{j.log}</pre>}
                </details>
              ))}
            </div>
          )}
        </div>
      ))}
    </section>
  )
}

const kindLabel: Record<string, string> = {
  'record.created': 'tạo', 'record.updated': 'sửa', 'transition': 'chuyển trạng thái',
  'relation.linked': 'liên kết', 'relation.unlinked': 'bỏ liên kết', 'note.added': 'thêm ghi chú',
  'note.updated': 'sửa ghi chú', 'list.added': 'thêm vào quy trình', 'list.updated': 'cập nhật quy trình',
  'list.removed': 'bỏ khỏi quy trình', 'pipeline.queued': 'xếp pipeline', 'pipeline.succeeded': 'pipeline xong',
  'pipeline.failed': 'pipeline lỗi', 'access.changed': 'đổi quyền xem',
  'link.added': 'gắn', 'link.removed': 'bỏ gắn', 'task.finished': 'task kết thúc',
}

function summary(e: EventT): string {
  const d = e.data ?? {}
  if (e.kind === 'transition') return `${d.from} → ${d.to}`
  if (e.kind === 'record.updated') return Object.keys(d).join(', ')
  if (e.kind.startsWith('pipeline.')) return d.pipeline + (d.error ? ` — ${d.error}` : '')
  if (e.kind.startsWith('list.')) return d.list
  if (e.kind.startsWith('note.')) return d.title ?? ''
  if (e.kind.startsWith('link.')) return `${linkKind[d.kind] ?? d.kind} ${d.title || d.ref}`
  if (e.kind === 'task.finished') return `${d.title ?? d.task}: ${d.state}`
  return ''
}

const linkKind: Record<string, string> = { room: 'room', task: 'task', message: 'tin nhắn' }
const ruleStatus: Record<string, string> = { success: 'xong', failure: 'lỗi', skipped: 'bỏ qua', queued: 'chờ', running: 'đang chạy' }

function Automation({ runs }: { runs: RuleRun[] }) {
  return (
    <section className="space-y-2">
      <h3 className="text-sm font-semibold text-gray-300">Automation</h3>
      <ul className="space-y-1">
        {runs.map(r => (
          <li key={r.id}>
            <details className="text-sm">
              <summary className="cursor-pointer flex items-center gap-2">
                <Chip text={ruleStatus[r.status] ?? r.status} color={runTone[r.status]} />
                <span className="text-gray-200">{r.rule}</span>
                <span className="text-xs text-gray-500 truncate">{r.trigger} · {ago(r.created_at)}</span>
              </summary>
              {r.error && <div className="mt-1 text-xs text-red-300">{r.error}</div>}
              {r.log && <pre className="mt-1 rounded bg-black/40 p-2 text-[12px] text-gray-300 whitespace-pre-wrap">{r.log}</pre>}
            </details>
          </li>
        ))}
      </ul>
    </section>
  )
}

function Activity({ events }: { events: EventT[] }) {
  if (!events.length) return null
  return (
    <section className="space-y-2">
      <h3 className="text-sm font-semibold text-gray-300">Hoạt động</h3>
      <ol className="space-y-1.5">
        {events.map(e => (
          <li key={e.id} className="flex gap-2 text-xs">
            <span className="text-gray-500 w-24 shrink-0">{ago(e.at)}</span>
            <span className="text-gray-300 min-w-0"><span className="text-gray-100">{actorName(e.actor)}</span> {kindLabel[e.kind] ?? e.kind} <span className="text-gray-500">{summary(e)}</span></span>
          </li>
        ))}
      </ol>
    </section>
  )
}

function AccessSection({ call, id, onAct }: { call: Call; id: string; onAct: (fn: () => Promise<any>) => void }) {
  const [grants, setGrants] = useState<Grant[] | null>(null)
  const [subject, setSubject] = useState('role:member')
  const [level, setLevel] = useState<'view' | 'edit'>('view')
  const people = usePeople(s => s.people)
  useEffect(() => { call('bop.access.get', { id }).then(setGrants).catch(() => setGrants(null)) }, [call, id])
  if (grants === null) return null
  const save = (gs: Grant[]) => onAct(async () => setGrants(await call('bop.access.set', { id, grants: gs })))
  return (
    <section className="space-y-2">
      <h3 className="text-sm font-semibold text-gray-300">Ai được xem</h3>
      {grants.length === 0
        ? <p className="text-xs text-gray-500">Theo chính sách của object. Thêm người dưới đây để giới hạn record này: chỉ admin, người tạo và những người được thêm mới thấy.</p>
        : <ul className="space-y-1">{grants.map(g => (
            <li key={g.subject} className="flex items-center gap-2 text-sm">
              <span className="flex-1 text-gray-200">{subjectName(g.subject, people)}</span><Chip text={g.level === 'edit' ? 'sửa' : 'xem'} />
              <button type="button" className="text-gray-500 hover:text-gray-200" aria-label="Bỏ" onClick={() => save(grants.filter(x => x.subject !== g.subject))}>×</button>
            </li>))}
            <li><button type="button" className={btn} onClick={() => save([])}>Bỏ giới hạn</button></li>
          </ul>}
      <div className="flex flex-wrap gap-2">
        <select id="bop-access-subject" className={field + ' w-auto flex-1'} value={subject} onChange={e => setSubject(e.target.value)}>
          <option value="role:member">Mọi member</option>
          <option value="role:admin">Admin</option>
          {Object.values(people).map(p => <option key={p.id} value={`user:${p.id}`}>{p.display_name}</option>)}
        </select>
        <select id="bop-access-level" className={field + ' w-auto'} value={level} onChange={e => setLevel(e.target.value as any)}>
          <option value="view">xem</option><option value="edit">sửa</option>
        </select>
        <button type="button" className={btn} onClick={() => save([...grants.filter(g => g.subject !== subject), { subject, level }])}>Thêm</button>
      </div>
    </section>
  )
}

function subjectName(s: string, people: Record<string, any>): string {
  const [kind, id] = s.split(':')
  if (kind === 'role') return id === 'member' ? 'Mọi member' : id === 'admin' ? 'Admin' : 'Owner'
  if (kind === 'user') return people[id]?.display_name ?? id
  return `🤖 ${id}`
}
