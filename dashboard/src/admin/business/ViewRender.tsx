import { useState } from 'react'
import { Chip, Value, refsOf, useTitles } from './fields'
import { errText, type Attribute, type BList, type BObject, type Call, type Entry, type RecordT, type ViewResult, type Workflow } from './types'

// One saved view (or an ad-hoc one), laid out as its layout says. Rows are
// records or, for a list view, entries: the record plus its values in that
// process. A field path "entry.x" reads the entry; anything else the record.

interface Props {
  call: Call
  obj: BObject
  list?: BList
  workflows: Workflow[]
  result: ViewResult
  onOpen: (recordID: string) => void
  onChanged: () => void
}

type Row = { record: RecordT; entry?: Entry }

function rowsOf(r: { records?: RecordT[]; entries?: Entry[] }): Row[] {
  if (r.entries?.length) return r.entries.map(e => ({ record: e.record, entry: e }))
  return (r.records ?? []).map(record => ({ record }))
}

export function attrOf(obj: BObject, list: BList | undefined, path: string): Attribute | undefined {
  if (path.startsWith('entry.')) return list?.attributes.find(a => a.slug === path.slice(6))
  const sys: Record<string, Attribute> = {
    created_at: { id: '', slug: 'created_at', name: 'Tạo lúc', type: 'datetime', position: 0, config: {} },
    updated_at: { id: '', slug: 'updated_at', name: 'Sửa lúc', type: 'datetime', position: 0, config: {} },
  }
  return obj.attributes.find(a => a.slug === path) ?? sys[path]
}

function valueAt(row: Row, path: string): any {
  if (path.startsWith('entry.')) return row.entry?.data[path.slice(6)]
  if (path === 'created_at' || path === 'updated_at') return (row.record as any)[path]
  return row.record.data[path]
}

/** categoriesOf maps each state of the workflow owning attr to its category. */
export function categoriesOf(workflows: Workflow[], obj: BObject, attr?: Attribute): Record<string, string> | undefined {
  const w = attr?.config.workflow ? workflows.find(x => x.slug === attr.config.workflow && x.object === obj.slug) : undefined
  return w ? Object.fromEntries(w.states.map(s => [s.key, s.category])) : undefined
}

export default function ViewRender(p: Props) {
  const { result } = p
  const v = result.view
  if (v.layout === 'board') return <Board {...p} />
  if (v.layout === 'timeline') return <Timeline {...p} />
  if (v.layout === 'dashboard') return <Dashboard {...p} />
  return <Table {...p} />
}

function Table({ call, obj, list, workflows, result, onOpen }: Props) {
  const rows = rowsOf(result.rows ?? { total: 0 })
  const cols = result.view.config.columns?.length
    ? result.view.config.columns
    : [...obj.attributes.slice(0, 6).map(a => a.slug), ...(list?.attributes.slice(0, 3).map(a => 'entry.' + a.slug) ?? [])]
  const attrs = cols.map(c => attrOf(obj, list, c)).filter(Boolean) as Attribute[]
  const titles = useTitles(call, [
    ...refsOf(obj.attributes, rows.map(r => r.record.data)),
    ...refsOf(list?.attributes ?? [], rows.map(r => r.entry?.data ?? {})),
  ])
  if (!rows.length) return <Empty />
  return (
    <div className="overflow-x-auto rounded-lg ring-1 ring-gray-800">
      <table className="w-full text-sm">
        <thead>
          <tr className="text-left text-[12px] uppercase tracking-wide text-gray-500 bg-gray-900/60">
            <th className="px-3 py-2 font-medium">{obj.singular}</th>
            {cols.map((c, i) => attrs[i] && attrs[i].slug !== obj.title_attr &&
              <th key={c} className="px-3 py-2 font-medium whitespace-nowrap">{attrs[i]?.name ?? c}</th>)}
          </tr>
        </thead>
        <tbody className="divide-y divide-gray-800">
          {rows.map(r => (
            <tr key={r.entry?.id ?? r.record.id} onClick={() => onOpen(r.record.id)} className="cursor-pointer hover:bg-gray-800/50">
              <td className="px-3 py-2 font-medium text-gray-100 max-w-[18rem] truncate">{r.record.title}</td>
              {cols.map((c, i) => attrs[i] && attrs[i].slug !== obj.title_attr && (
                <td key={c} className="px-3 py-2 text-gray-300 max-w-[16rem]">
                  <Value at={attrs[i]} v={valueAt(r, c)} titles={titles} onOpen={onOpen}
                    categories={categoriesOf(workflows, obj, attrs[i])} />
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
      {result.total > rows.length && <div className="px-3 py-2 text-xs text-gray-500">Đang hiện {rows.length} / {result.total}</div>}
    </div>
  )
}

function Board({ call, obj, list, workflows, result, onOpen, onChanged }: Props) {
  const groupBy = result.view.config.group_by ?? ''
  const at = attrOf(obj, list, groupBy)
  const cats = categoriesOf(workflows, obj, at)
  const [err, setErr] = useState('')
  const [drag, setDrag] = useState<Row | null>(null)
  const [over, setOver] = useState('')

  // Dropping a card asks for the change the column means. A status a
  // workflow owns moves only by a transition into that state; anything else
  // is a plain value change.
  const move = async (row: Row, to: string) => {
    setErr('')
    try {
      if (groupBy.startsWith('entry.') && row.entry) {
        await call('bop.lists.update_entry', { entry: row.entry.id, values: { [groupBy.slice(6)]: to || null } })
      } else if (at?.config.workflow) {
        const av: any[] = (await call('bop.transitions.available', { id: row.record.id })) ?? []
        const tr = av.find(a => a.to === to && a.workflow === at.config.workflow)
        if (!tr) { setErr(`Không có transition nào đưa "${row.record.title}" tới ${to} mà bạn được chạy.`); return }
        if (tr.fields?.length || tr.missing?.length) {
          setErr(`"${tr.name || tr.key}" cần nhập ${[...(tr.fields ?? []), ...(tr.missing ?? [])].join(', ')}: mở record để chạy.`)
          onOpen(row.record.id)
          return
        }
        await call('bop.transitions.run', { transition: { record: row.record.id, transition: tr.key, workflow: tr.workflow } })
      } else {
        await call('bop.records.update', { id: row.record.id, values: { [groupBy]: to || null } })
      }
      onChanged()
    } catch (e) { setErr(errText(e)) }
  }

  return (
    <div className="space-y-2">
      {err && <div role="alert" className="rounded-md bg-red-500/10 ring-1 ring-red-500/30 px-3 py-2 text-sm text-red-300">{err}</div>}
      <div className="flex gap-3 overflow-x-auto pb-2">
        {(result.columns ?? []).map(c => {
          const rows = rowsOf(c)
          return (
            <div key={c.key || '_none'}
              onDragOver={e => { e.preventDefault(); setOver(c.key) }}
              onDragLeave={() => setOver('')}
              onDrop={e => { e.preventDefault(); setOver(''); if (drag) move(drag, c.key); setDrag(null) }}
              className={`w-64 shrink-0 rounded-lg bg-gray-900/60 ring-1 ${over === c.key ? 'ring-indigo-500' : 'ring-gray-800'} flex flex-col max-h-[70vh]`}>
              <div className="flex items-center justify-between px-3 py-2">
                <Chip text={c.label} color={c.color} category={cats?.[c.key]} />
                <span className="text-xs text-gray-500 tabular-nums">{rows.length}</span>
              </div>
              <div className="flex-1 overflow-y-auto px-2 pb-2 space-y-2">
                {rows.map(r => (
                  <button key={r.entry?.id ?? r.record.id} type="button" draggable
                    onDragStart={() => setDrag(r)} onClick={() => onOpen(r.record.id)}
                    className="w-full text-left rounded-md bg-gray-800/80 hover:bg-gray-800 ring-1 ring-gray-700/60 px-2.5 py-2 space-y-1">
                    <div className="text-sm text-gray-100 truncate">{r.record.title}</div>
                    <CardMeta row={r} obj={obj} list={list} skip={groupBy} />
                  </button>
                ))}
                {!rows.length && <div className="text-xs text-gray-600 px-1 py-3 text-center">Kéo thẻ vào đây</div>}
              </div>
            </div>
          )
        })}
      </div>
    </div>
  )
}

// Two short facts on a card: the first select and the first number/currency
// that are not the column itself.
function CardMeta({ row, obj, list, skip }: { row: Row; obj: BObject; list?: BList; skip: string }) {
  const pick: { at: Attribute; v: any }[] = []
  const from = (attrs: Attribute[], data: Record<string, any>, prefix: string) => {
    for (const at of attrs) {
      if (pick.length >= 2 || prefix + at.slug === skip) continue
      if (['select', 'currency', 'number', 'date', 'user'].includes(at.type) && data[at.slug] != null && data[at.slug] !== '') pick.push({ at, v: data[at.slug] })
    }
  }
  if (row.entry && list) from(list.attributes, row.entry.data, 'entry.')
  from(obj.attributes, row.record.data, '')
  if (!pick.length) return null
  return <div className="flex flex-wrap gap-x-2 gap-y-1 text-xs text-gray-400">{pick.map(p => <Value key={p.at.slug} at={p.at} v={p.v} />)}</div>
}

function Timeline({ obj, list, result, onOpen }: Props) {
  const rows = rowsOf(result.rows ?? { total: 0 })
  const { start, end } = result.view.config
  const day = 86400000
  const spans = rows.map(r => {
    const s = new Date(valueAt(r, start!)).getTime()
    const e = end ? new Date(valueAt(r, end) ?? valueAt(r, start!)).getTime() : s
    return { r, s, e: Math.max(e, s) + day }
  }).filter(x => !isNaN(x.s))
  if (!spans.length) return <Empty />
  const min = Math.min(...spans.map(x => x.s)), max = Math.max(...spans.map(x => x.e))
  const width = Math.max(max - min, day)
  // Month ticks across the range.
  const ticks: { at: number; label: string }[] = []
  const d = new Date(min); d.setDate(1)
  while (d.getTime() <= max) {
    if (d.getTime() >= min) ticks.push({ at: (d.getTime() - min) / width * 100, label: d.toLocaleDateString(undefined, { month: 'short', year: '2-digit' }) })
    d.setMonth(d.getMonth() + 1)
  }
  const startAt = attrOf(obj, list, start!)
  return (
    <div className="rounded-lg ring-1 ring-gray-800 p-3 overflow-x-auto">
      <div className="min-w-[560px]">
        <div className="relative h-5 ml-48 text-[12px] text-gray-500">
          {ticks.map(t => <span key={t.at} className="absolute" style={{ left: `${t.at}%` }}>{t.label}</span>)}
        </div>
        <div className="space-y-1">
          {spans.map(({ r, s, e }) => (
            <div key={r.entry?.id ?? r.record.id} className="flex items-center gap-2">
              <button type="button" onClick={() => onOpen(r.record.id)} className="w-46 shrink-0 truncate text-left text-sm text-gray-200 hover:underline">{r.record.title}</button>
              <div className="relative flex-1 h-6 rounded bg-gray-900">
                <div title={`${startAt?.name}: ${new Date(s).toLocaleDateString()}`}
                  className="absolute top-1 bottom-1 rounded bg-indigo-500/60"
                  style={{ left: `${(s - min) / width * 100}%`, width: `${Math.max((e - s) / width * 100, 0.8)}%` }} />
              </div>
            </div>
          ))}
        </div>
      </div>
    </div>
  )
}

function Dashboard({ call, obj, list, workflows, result }: Props) {
  const groupBy = result.view.config.group_by
  const at = groupBy ? attrOf(obj, list, groupBy) : undefined
  // A select's buckets read in its own order (urgent before low), not by size.
  const order = at?.config.options?.map(o => o.value) ?? []
  const groups = [...(result.groups ?? [])].sort((a, b) =>
    order.length ? (order.indexOf(a.key) + 1 || 999) - (order.indexOf(b.key) + 1 || 999) : 0)
  const metrics = (result.view.config.metrics ?? [{ op: 'count' }]).filter(m => m.op !== 'count')
  const titles = useTitles(call, at?.type === 'record' && at.config.target ? [{ target: at.config.target, ids: groups.map(g => String(g.key ?? '')) }] : [])
  const maxCount = Math.max(1, ...groups.map(g => g.count))
  const label = (k: any) => {
    if (k === null || k === undefined || k === '') return 'Chưa có'
    if (!at) return String(k)
    if (at.type === 'record') return titles[k] ?? String(k)
    return at.config.options?.find(o => o.value === k)?.label || String(k)
  }
  const cats = categoriesOf(workflows, obj, at)
  if (!groups.length) return <Empty />
  return (
    <div className="space-y-4">
      <div className="flex flex-wrap gap-3">
        <Stat label="Tổng" value={result.total.toLocaleString()} />
        {metrics.map(m => {
          const key = `${m.op}:${m.attr}`
          const total = groups.reduce((s, g) => s + (g.values?.[key] ?? 0), 0)
          const name = attrOf(obj, list, m.attr ?? '')?.name ?? m.attr
          return <Stat key={key} label={`${m.op} · ${name}`} value={(m.op === 'avg' ? total / groups.length : total).toLocaleString(undefined, { maximumFractionDigits: 2 })} />
        })}
      </div>
      <div className="rounded-lg ring-1 ring-gray-800 divide-y divide-gray-800">
        {groups.map(g => (
          <div key={String(g.key)} className="grid grid-cols-[minmax(0,10rem)_1fr_auto] items-center gap-3 px-3 py-2">
            <div className="truncate text-sm">{at && ['select', 'status'].includes(at.type) && g.key ? <Chip text={label(g.key)} category={cats?.[g.key]} /> : label(g.key)}</div>
            <div className="h-2.5 rounded bg-gray-800 overflow-hidden"><div className="h-full rounded bg-indigo-500/70" style={{ width: `${g.count / maxCount * 100}%` }} /></div>
            <div className="text-xs text-gray-400 tabular-nums text-right">
              {g.count}
              {metrics.map(m => <span key={m.op + m.attr} className="ml-3 text-gray-300">{(g.values?.[`${m.op}:${m.attr}`] ?? 0).toLocaleString(undefined, { maximumFractionDigits: 2 })}</span>)}
            </div>
          </div>
        ))}
      </div>
    </div>
  )
}

function Stat({ label, value }: { label: string; value: string }) {
  return (
    <div className="rounded-lg ring-1 ring-gray-800 px-4 py-3 min-w-36">
      <div className="text-[12px] uppercase tracking-wide text-gray-500">{label}</div>
      <div className="text-xl font-semibold tabular-nums text-gray-100">{value}</div>
    </div>
  )
}

function Empty() {
  return <div className="rounded-lg ring-1 ring-dashed ring-gray-800 px-4 py-10 text-center text-sm text-gray-500">Chưa có gì ở đây.</div>
}
