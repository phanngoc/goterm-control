import { useMemo, useState } from 'react'
import { btn, btnPrimary, field } from './fields'
import { describeStep, describeWhen } from './AutomationPane'
import { errText, type Filter, type Rule, type RuleAction, type Schema } from './types'

// A rule as a form: Khi … · Nếu … · Thì …. Everything the JSON can say that a
// person would want to say is here; the JSON stays one tab away for the rest
// (and for what an agent or a bundle writes). Switching tabs converts both ways,
// so nothing typed in one is lost in the other.

const EVENTS: [string, string][] = [
  ['record.created', 'được tạo'], ['record.updated', 'được sửa'], ['transition', 'chuyển trạng thái'],
  ['note.added', 'có ghi chú mới'], ['list.added', 'vào quy trình'], ['list.updated', 'cập nhật trong quy trình'],
  ['relation.linked', 'được liên kết'], ['link.added', 'được gắn room/task/tin nhắn'], ['task.finished', 'task của agent kết thúc'],
  ['pipeline.succeeded', 'pipeline chạy xong'], ['pipeline.failed', 'pipeline lỗi'], ['record.deleted', 'bị xoá'],
]
const EVERY: [string, string][] = [['15m', '15 phút'], ['1h', '1 giờ'], ['6h', '6 giờ'], ['24h', 'ngày'], ['168h', 'tuần']]
const OPS: [string, string][] = [
  ['eq', '='], ['neq', '≠'], ['contains', 'chứa'], ['gt', '>'], ['gte', '≥'], ['lt', '<'], ['lte', '≤'],
  ['is_empty', 'trống'], ['not_empty', 'có giá trị'], ['category', 'nhóm trạng thái'],
]
const STEP_TYPES: [string, string][] = [
  ['set', 'Đặt giá trị'], ['clear', 'Xoá giá trị'], ['transition', 'Chuyển trạng thái'], ['create', 'Tạo record'],
  ['post', 'Gửi tin vào room'], ['task', 'Giao task cho agent'], ['pipeline', 'Chạy pipeline'], ['http', 'Kiểm tra URL'],
]

type Cond = { attr: string; op: string; value: string }
type Step = { type: string; attribute?: string; value?: string; transition?: string; object?: string; values?: string
  pipeline?: string; channel?: string; text?: string; title?: string; body?: string; assign?: string; project?: string; url?: string }
type Form = {
  slug: string; name: string; object: string; disabled?: boolean
  mode: 'event' | 'every'; event: string; every: string; state: string; transition: string; attribute: string; list: string; pipeline: string
  join: 'and' | 'or'; conds: Cond[]; steps: Step[]
}

const parseVal = (s: string): any => {
  const t = s.trim()
  if (t === 'true') return true
  if (t === 'false') return false
  if (t !== '' && !isNaN(Number(t)) && !/^0\d/.test(t)) return Number(t)
  return s
}
const kv = (s = '') => Object.fromEntries(s.split('\n').map(l => l.trim()).filter(Boolean).map(l => {
  const i = l.indexOf('=')
  return i < 0 ? [l, ''] : [l.slice(0, i).trim(), parseVal(l.slice(i + 1).trim())]
}))
const unkv = (o?: Record<string, any>) => Object.entries(o ?? {}).map(([k, v]) => `${k}=${typeof v === 'string' ? v : JSON.stringify(v)}`).join('\n')

export function toForm(r: Rule): Form | null {
  const conds: Cond[] = []
  let join: Form['join'] = 'and'
  const leaf = (f: Filter) => !!f.attr && !f.and && !f.or && !f.not
  if (r.if) {
    const list = r.if.and ?? r.if.or ?? [r.if]
    if (r.if.or) join = 'or'
    if (!list.every(leaf)) return null // nested logic: JSON only
    for (const f of list) conds.push({ attr: f.attr!, op: f.op ?? 'eq', value: f.value === undefined ? '' : typeof f.value === 'string' ? f.value : JSON.stringify(f.value) })
  }
  const steps: Step[] = []
  for (const a of r.do) {
    const w = a.with ?? {}
    if (a.type === 'uses' && a.uses === 'post') steps.push({ type: 'post', channel: String(w.channel ?? w.room ?? ''), text: String(w.text ?? '') })
    else if (a.type === 'uses' && a.uses === 'task') steps.push({ type: 'task', title: String(w.title ?? ''), body: String(w.body ?? ''), assign: String(w.assign ?? ''), project: String(w.project ?? '') })
    else if (a.type === 'uses' && a.uses === 'http') steps.push({ type: 'http', url: String(w.url ?? '') })
    else if (a.type === 'uses') return null
    else steps.push({ type: a.type, attribute: a.attribute, value: a.value === undefined ? '' : typeof a.value === 'string' ? a.value : JSON.stringify(a.value),
      transition: a.transition, object: a.object, values: unkv(a.values), pipeline: a.pipeline })
  }
  const w = r.when
  return {
    slug: r.slug, name: r.name ?? '', object: r.object, disabled: r.disabled,
    mode: w.every ? 'every' : 'event', event: w.event ?? 'record.created', every: w.every ?? '24h',
    state: w.state ?? '', transition: w.transition ?? '', attribute: w.attribute ?? '', list: w.list ?? '', pipeline: w.pipeline ?? '',
    join, conds, steps,
  }
}

export function fromForm(f: Form): Rule {
  const when: Rule['when'] = f.mode === 'every' ? { every: f.every } : { event: f.event }
  if (f.mode === 'event') {
    if (f.event === 'transition') { if (f.state) when.state = f.state; if (f.transition) when.transition = f.transition }
    if (f.event === 'record.updated' && f.attribute) when.attribute = f.attribute
    if (f.event.startsWith('list.') && f.list) when.list = f.list
    if (f.event.startsWith('pipeline.') && f.pipeline) when.pipeline = f.pipeline
  }
  const leaves: Filter[] = f.conds.filter(c => c.attr).map(c => ({
    attr: c.attr, op: c.op, ...(['is_empty', 'not_empty'].includes(c.op) ? {} : { value: parseVal(c.value) }),
  }))
  const iff = leaves.length === 0 ? undefined : leaves.length === 1 ? leaves[0] : f.join === 'or' ? { or: leaves } : { and: leaves }
  const doSteps: RuleAction[] = f.steps.map(s => {
    switch (s.type) {
      case 'set': return { type: 'set', attribute: s.attribute, value: parseVal(s.value ?? '') }
      case 'clear': return { type: 'clear', attribute: s.attribute }
      case 'transition': return { type: 'transition', transition: s.transition }
      case 'create': return { type: 'create', object: s.object, values: kv(s.values) }
      case 'pipeline': return { type: 'pipeline', pipeline: s.pipeline }
      case 'post': return { type: 'uses', uses: 'post', with: { channel: s.channel, text: s.text } }
      case 'task': return { type: 'uses', uses: 'task', with: { title: s.title, ...(s.body ? { body: s.body } : {}), ...(s.assign ? { assign: s.assign } : {}), ...(s.project ? { project: s.project } : {}) } }
      case 'http': return { type: 'uses', uses: 'http', with: { url: s.url } }
    }
    return { type: s.type }
  })
  return { slug: f.slug, ...(f.name ? { name: f.name } : {}), object: f.object, ...(f.disabled ? { disabled: true } : {}), when, ...(iff ? { if: iff } : {}), do: doSteps }
}

const slugify = (s: string) => s.normalize('NFD').replace(/[̀-ͯ]/g, '').replace(/đ/gi, 'd').toLowerCase()
  .replace(/[^a-z0-9]+/g, '_').replace(/^_+|_+$/g, '').replace(/^(\d)/, 'r_$1').slice(0, 40)

export default function RuleBuilder({ schema, initial, isNew, onSave, onCancel }: {
  schema: Schema; initial: Rule; isNew: boolean; onSave: (r: Rule) => Promise<boolean>; onCancel: () => void
}) {
  const start = toForm(initial)
  const [tab, setTab] = useState<'form' | 'json'>(start ? 'form' : 'json')
  const [f, setF] = useState<Form>(start ?? toForm({ slug: '', object: schema.objects[0]?.slug ?? '', when: { event: 'record.created' }, do: [] })!)
  const [text, setText] = useState(JSON.stringify(initial, null, 2))
  const [err, setErr] = useState('')

  const obj = schema.objects.find(o => o.slug === f.object)
  const attrs = obj?.attributes ?? []
  const wf = schema.workflows?.find(w => w.object === f.object)
  const lists = schema.lists?.filter(l => l.object === f.object) ?? []
  const pipes = schema.pipelines?.filter(p => p.object === f.object) ?? []
  const set = (p: Partial<Form>) => setF(x => ({ ...x, ...p }))
  const setStep = (i: number, p: Partial<Step>) => set({ steps: f.steps.map((s, j) => j === i ? { ...s, ...p } : s) })
  const setCond = (i: number, p: Partial<Cond>) => set({ conds: f.conds.map((c, j) => j === i ? { ...c, ...p } : c) })
  const rule = useMemo(() => fromForm(f), [f])
  const objName = obj?.singular ?? f.object

  const switchTab = (t: 'form' | 'json') => {
    setErr('')
    if (t === 'json') { setText(JSON.stringify(fromForm(f), null, 2)); setTab('json'); return }
    try {
      const back = toForm(JSON.parse(text))
      if (!back) { setErr('Rule này dùng điều kiện lồng nhau hoặc runner khác: chỉ sửa được bằng JSON.'); return }
      setF(back); setTab('form')
    } catch (e) { setErr('JSON không hợp lệ: ' + errText(e)) }
  }

  const submit = async () => {
    setErr('')
    let r: Rule
    if (tab === 'json') { try { r = JSON.parse(text) } catch (e) { setErr('JSON không hợp lệ: ' + errText(e)); return } }
    else {
      r = { ...rule, slug: rule.slug || slugify(rule.name ?? '') }
      if (!r.slug) { setErr('Đặt tên cho rule.'); return }
      if (!r.do.length) { setErr('Thêm ít nhất một bước "Thì".'); return }
    }
    if (await onSave(r)) onCancel()
  }

  const attrSel = (v: string | undefined, on: (v: string) => void, label: string, filter = (_: typeof attrs[0]) => true) => (
    <select aria-label={label} className={field + ' py-0.5 text-xs'} value={v ?? ''} onChange={e => on(e.target.value)}>
      <option value="">— trường —</option>
      {attrs.filter(filter).map(a => <option key={a.slug} value={a.slug}>{a.name}</option>)}
    </select>
  )

  return (
    <div className="rounded-lg ring-1 ring-gray-700 p-3 space-y-3 text-sm" data-testid="rule-builder">
      <div className="flex gap-1.5">
        <button type="button" className={btn + (tab === 'form' ? ' bg-gray-800' : '')} onClick={() => tab !== 'form' && switchTab('form')}>Biểu mẫu</button>
        <button type="button" className={btn + (tab === 'json' ? ' bg-gray-800' : '')} onClick={() => tab !== 'json' && switchTab('json')}>JSON</button>
      </div>

      {tab === 'json' ? (
        <textarea id="bop-rule-json" aria-label="Rule JSON" spellCheck={false} className={field + ' font-mono text-xs min-h-72'} value={text} onChange={e => setText(e.target.value)} />
      ) : (<>
        <div className="grid gap-2 sm:grid-cols-3">
          <label className="text-xs text-gray-400 space-y-1">Tên rule
            <input id="rule-name" className={field} value={f.name} placeholder="Báo room khi chốt deal" onChange={e => set({ name: e.target.value, ...(isNew ? { slug: slugify(e.target.value) } : {}) })} /></label>
          <label className="text-xs text-gray-400 space-y-1">Mã
            <input id="rule-slug" className={field} value={f.slug} disabled={!isNew} onChange={e => set({ slug: e.target.value })} /></label>
          <label className="text-xs text-gray-400 space-y-1">Áp dụng cho
            <select id="rule-object" className={field} value={f.object} onChange={e => set({ object: e.target.value, state: '', transition: '', attribute: '', list: '', pipeline: '', conds: [] })}>
              {schema.objects.map(o => <option key={o.slug} value={o.slug}>{o.plural}</option>)}</select></label>
        </div>

        <fieldset className="space-y-1.5">
          <legend className="text-xs font-semibold text-amber-300">KHI</legend>
          <div className="flex flex-wrap items-center gap-2">
            <select id="rule-mode" aria-label="Kiểu kích hoạt" className={field + ' w-auto py-0.5 text-xs'} value={f.mode} onChange={e => set({ mode: e.target.value as Form['mode'] })}>
              <option value="event">{objName} …</option><option value="every">Theo lịch, mỗi …</option></select>
            {f.mode === 'every'
              ? <select id="rule-every" aria-label="Chu kỳ" className={field + ' w-auto py-0.5 text-xs'} value={f.every} onChange={e => set({ every: e.target.value })}>
                  {EVERY.map(([k, l]) => <option key={k} value={k}>{l}</option>)}
                  {!EVERY.some(([k]) => k === f.every) && <option value={f.every}>{f.every}</option>}</select>
              : <select id="rule-event" aria-label="Sự kiện" className={field + ' w-auto py-0.5 text-xs'} value={f.event} onChange={e => set({ event: e.target.value })}>
                  {EVENTS.map(([k, l]) => <option key={k} value={k}>{l}</option>)}</select>}
            {f.mode === 'event' && f.event === 'transition' && wf && <>
              <span className="text-xs text-gray-400">sang</span>
              <select id="rule-state" aria-label="Trạng thái" className={field + ' w-auto py-0.5 text-xs'} value={f.state} onChange={e => set({ state: e.target.value })}>
                <option value="">bất kỳ</option>{wf.states.map(s => <option key={s.key} value={s.key}>{s.name ?? s.key}</option>)}</select>
            </>}
            {f.mode === 'event' && f.event === 'record.updated' && <>
              <span className="text-xs text-gray-400">ở trường</span>{attrSel(f.attribute, v => set({ attribute: v }), 'Trường được sửa')}</>}
            {f.mode === 'event' && f.event.startsWith('list.') && lists.length > 0 &&
              <select aria-label="Quy trình" className={field + ' w-auto py-0.5 text-xs'} value={f.list} onChange={e => set({ list: e.target.value })}>
                <option value="">quy trình bất kỳ</option>{lists.map(l => <option key={l.slug} value={l.slug}>{l.name}</option>)}</select>}
            {f.mode === 'event' && f.event.startsWith('pipeline.') && pipes.length > 0 &&
              <select aria-label="Pipeline" className={field + ' w-auto py-0.5 text-xs'} value={f.pipeline} onChange={e => set({ pipeline: e.target.value })}>
                <option value="">pipeline bất kỳ</option>{pipes.map(p => <option key={p.slug} value={p.slug}>{p.slug}</option>)}</select>}
          </div>
        </fieldset>

        <fieldset className="space-y-1.5">
          <legend className="text-xs font-semibold text-indigo-300">NẾU <span className="font-normal text-gray-500">(không bắt buộc)</span></legend>
          {f.conds.length > 1 && <select aria-label="Kết hợp" className={field + ' w-auto py-0.5 text-xs'} value={f.join} onChange={e => set({ join: e.target.value as Form['join'] })}>
            <option value="and">thoả TẤT CẢ</option><option value="or">thoả MỘT trong</option></select>}
          {f.conds.map((c, i) => {
            const at = attrs.find(a => a.slug === c.attr)
            const opts = at?.config.options
            return (
              <div key={i} className="flex flex-wrap items-center gap-2">
                {attrSel(c.attr, v => setCond(i, { attr: v }), `Điều kiện ${i + 1}`)}
                <select aria-label="Phép so sánh" className={field + ' w-auto py-0.5 text-xs'} value={c.op} onChange={e => setCond(i, { op: e.target.value })}>
                  {OPS.map(([k, l]) => <option key={k} value={k}>{l}</option>)}</select>
                {!['is_empty', 'not_empty'].includes(c.op) && (opts?.length && c.op !== 'category'
                  ? <select aria-label="Giá trị" className={field + ' w-auto py-0.5 text-xs'} value={c.value} onChange={e => setCond(i, { value: e.target.value })}>
                      <option value="">—</option>{opts.map(o => <option key={o.value} value={o.value}>{o.label || o.value}</option>)}</select>
                  : c.op === 'category'
                  ? <select aria-label="Nhóm" className={field + ' w-auto py-0.5 text-xs'} value={c.value} onChange={e => setCond(i, { value: e.target.value })}>
                      <option value="todo">chưa làm</option><option value="in_progress">đang làm</option><option value="done">xong</option></select>
                  : <input aria-label="Giá trị" className={field + ' w-40 py-0.5 text-xs'} value={c.value} onChange={e => setCond(i, { value: e.target.value })} />)}
                <button type="button" className={btn} aria-label="Bỏ điều kiện" onClick={() => set({ conds: f.conds.filter((_, j) => j !== i) })}>✕</button>
              </div>
            )
          })}
          <button type="button" className={btn} onClick={() => set({ conds: [...f.conds, { attr: '', op: 'eq', value: '' }] })}>+ Điều kiện</button>
        </fieldset>

        <fieldset className="space-y-2">
          <legend className="text-xs font-semibold text-emerald-300">THÌ</legend>
          {f.steps.map((s, i) => (
            <div key={i} className="rounded-md ring-1 ring-gray-800 p-2 space-y-1.5">
              <div className="flex items-center gap-2">
                <span className="text-xs text-gray-500">{i + 1}.</span>
                <select aria-label={`Bước ${i + 1}`} className={field + ' w-auto py-0.5 text-xs'} value={s.type} onChange={e => setStep(i, { type: e.target.value })}>
                  {STEP_TYPES.map(([k, l]) => <option key={k} value={k}>{l}</option>)}</select>
                <button type="button" className={btn + ' ml-auto'} aria-label="Bỏ bước" onClick={() => set({ steps: f.steps.filter((_, j) => j !== i) })}>✕</button>
              </div>
              {(s.type === 'set' || s.type === 'clear') && <div className="flex flex-wrap gap-2 items-center">
                {attrSel(s.attribute, v => setStep(i, { attribute: v }), 'Trường', a => !a.config.workflow)}
                {s.type === 'set' && (() => {
                  const opts = attrs.find(a => a.slug === s.attribute)?.config.options
                  return opts?.length
                    ? <select aria-label="Giá trị mới" className={field + ' w-auto py-0.5 text-xs'} value={s.value ?? ''} onChange={e => setStep(i, { value: e.target.value })}>
                        <option value="">—</option>{opts.map(o => <option key={o.value} value={o.value}>{o.label || o.value}</option>)}</select>
                    : <input aria-label="Giá trị mới" className={field + ' w-48 py-0.5 text-xs'} placeholder="giá trị hoặc ${record.x}" value={s.value ?? ''} onChange={e => setStep(i, { value: e.target.value })} />
                })()}
              </div>}
              {s.type === 'transition' && (wf
                ? <select aria-label="Bước chuyển" className={field + ' w-auto py-0.5 text-xs'} value={s.transition ?? ''} onChange={e => setStep(i, { transition: e.target.value })}>
                    <option value="">—</option>{wf.transitions.map(t => <option key={t.key} value={t.key}>{t.name ?? t.key} → {t.to}</option>)}</select>
                : <span className="text-xs text-gray-500">{objName} không có workflow.</span>)}
              {s.type === 'create' && <div className="space-y-1">
                <select aria-label="Tạo loại" className={field + ' w-auto py-0.5 text-xs'} value={s.object ?? ''} onChange={e => setStep(i, { object: e.target.value })}>
                  <option value="">—</option>{schema.objects.map(o => <option key={o.slug} value={o.slug}>{o.singular}</option>)}</select>
                <textarea aria-label="Giá trị" className={field + ' font-mono text-xs min-h-16'} placeholder={'name=${record.name}\nstage=new'} value={s.values ?? ''} onChange={e => setStep(i, { values: e.target.value })} />
              </div>}
              {s.type === 'pipeline' && <select aria-label="Pipeline" className={field + ' w-auto py-0.5 text-xs'} value={s.pipeline ?? ''} onChange={e => setStep(i, { pipeline: e.target.value })}>
                <option value="">—</option>{pipes.map(p => <option key={p.slug} value={p.slug}>{p.slug}</option>)}</select>}
              {s.type === 'post' && <div className="grid gap-1.5 sm:grid-cols-[10rem_1fr]">
                <input aria-label="Room" className={field + ' py-0.5 text-xs'} placeholder="room (vd sales)" value={s.channel ?? ''} onChange={e => setStep(i, { channel: e.target.value })} />
                <input aria-label="Nội dung" className={field + ' py-0.5 text-xs'} placeholder="🎉 ${record.name} — @bomclaw sẽ được gọi" value={s.text ?? ''} onChange={e => setStep(i, { text: e.target.value })} />
              </div>}
              {s.type === 'task' && <div className="grid gap-1.5 sm:grid-cols-3">
                <input aria-label="Tiêu đề task" className={field + ' py-0.5 text-xs sm:col-span-3'} placeholder="Tra cứu ${record.name}" value={s.title ?? ''} onChange={e => setStep(i, { title: e.target.value })} />
                <textarea aria-label="Mô tả task" className={field + ' text-xs sm:col-span-3 min-h-14'} placeholder="Agent cần làm gì, cập nhật trường nào bằng bop_update…" value={s.body ?? ''} onChange={e => setStep(i, { body: e.target.value })} />
                <select aria-label="Giao cho" className={field + ' py-0.5 text-xs'} value={s.assign ?? ''} onChange={e => setStep(i, { assign: e.target.value })}>
                  <option value="">agent bất kỳ</option>{['bomclaw', 'bomclaw2', 'bomclaw3'].map(a => <option key={a} value={a}>🤖 {a}</option>)}</select>
                <input aria-label="Project room" className={field + ' py-0.5 text-xs sm:col-span-2'} placeholder="project room (tuỳ chọn)" value={s.project ?? ''} onChange={e => setStep(i, { project: e.target.value })} />
              </div>}
              {s.type === 'http' && <input aria-label="URL" className={field + ' py-0.5 text-xs'} placeholder="https://… (chờ tới khi trả 200)" value={s.url ?? ''} onChange={e => setStep(i, { url: e.target.value })} />}
            </div>
          ))}
          <button type="button" className={btn} onClick={() => set({ steps: [...f.steps, { type: 'post' }] })}>+ Bước</button>
        </fieldset>

        <p className="text-xs text-gray-400 rounded-md bg-gray-800/50 px-3 py-2" data-testid="rule-sentence">
          <span className="text-amber-300">⚡</span> {describeWhen(rule, objName)}{rule.if ? ' (có điều kiện)' : ''} → {rule.do.length ? rule.do.map(describeStep).join(', rồi ') : '…'}.
          <span className="block mt-1 text-gray-500">Dùng <code>${'{record.<trường>}'}</code> trong nội dung để chèn giá trị của record.</span>
        </p>
      </>)}

      {err && <div role="alert" className="rounded-md bg-red-500/10 ring-1 ring-red-500/30 px-3 py-2 text-red-300 whitespace-pre-wrap">{err}</div>}
      <div className="flex gap-2"><button type="button" className={btnPrimary} onClick={submit}>Lưu rule</button><button type="button" className={btn} onClick={onCancel}>Huỷ</button></div>
    </div>
  )
}
