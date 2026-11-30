import { useCallback, useEffect, useState } from 'react'
import { Chip, ago, btn, btnPrimary, field } from './fields'
import { errText, type Call, type Rule, type RuleAction, type RuleRun, type Schema } from './types'

// Automation rules, Jira-style: when this happens to a record, if it
// matches, do these steps. Each rule reads as a sentence, so a person can
// tell what the workspace does on its own without reading JSON; the JSON is
// one click away, because that is also what an agent or a bundle writes.

const EXAMPLE: Rule = {
  slug: 'won_announce', name: 'Báo #sales khi chốt deal', object: 'deal',
  when: { event: 'transition', state: 'won' },
  do: [
    { type: 'uses', uses: 'post', with: { channel: 'sales', text: '🎉 ${record.name} đã chốt' } },
    { type: 'uses', uses: 'task', with: { title: 'Onboard ${record.name}', assign: 'bomclaw', project: 'sales' } },
  ],
}

const EVENT: Record<string, string> = {
  'record.created': 'được tạo', 'record.updated': 'được sửa', 'record.deleted': 'bị xoá', transition: 'chuyển trạng thái',
  'relation.linked': 'được liên kết', 'relation.unlinked': 'bị bỏ liên kết', 'note.added': 'có ghi chú mới', 'note.updated': 'ghi chú được sửa',
  'list.added': 'vào quy trình', 'list.updated': 'cập nhật trong quy trình', 'list.removed': 'rời quy trình',
  'pipeline.succeeded': 'pipeline chạy xong', 'pipeline.failed': 'pipeline lỗi', 'link.added': 'được gắn room/task/tin nhắn',
  'task.finished': 'task của agent kết thúc',
}

export function describeWhen(r: Rule, objName: string): string {
  const w = r.when
  if (w.every) return `Mỗi ${w.every}, với từng ${objName} khớp điều kiện`
  let s = `Khi ${objName} ${EVENT[w.event ?? ''] ?? w.event}`
  if (w.transition) s += ` (bước ${w.transition})`
  if (w.state) s += ` sang ${w.state}`
  if (w.attribute) s += ` ở trường ${w.attribute}`
  if (w.list) s += ` ${w.list}`
  if (w.pipeline) s += ` (${w.pipeline})`
  return s
}

export function describeStep(a: RuleAction): string {
  const w = a.with ?? {}
  switch (a.type) {
    case 'set': return `đặt ${a.attribute} = ${JSON.stringify(a.value)}`
    case 'clear': return `xoá ${a.attribute}`
    case 'transition': return `chạy bước ${a.transition}`
    case 'create': return `tạo ${a.object}`
    case 'pipeline': return `chạy pipeline ${a.pipeline}`
    case 'uses':
      if (a.uses === 'post') return `gửi tin vào #${String(w.channel ?? w.room ?? '?').replace(/^#/, '')}`
      if (a.uses === 'task') return `giao task cho 🤖 ${w.assign ?? 'agent'}${w.project ? ` (#${w.project})` : ''}`
      if (a.uses === 'http') return `gọi ${w.url ?? 'URL'}`
      return `chạy ${a.uses}`
  }
  return a.type
}

const tone: Record<string, string> = { success: 'green', failure: 'red', running: 'blue', queued: 'yellow' }
const statusLabel: Record<string, string> = { success: 'xong', failure: 'lỗi', skipped: 'bỏ qua', queued: 'chờ', running: 'đang chạy' }

export default function AutomationPane({ call, schema, onChanged, onOpenRecord }: {
  call: Call; schema: Schema; onChanged: () => void; onOpenRecord: (id: string) => void
}) {
  const [rules, setRules] = useState<Rule[]>(schema.rules ?? [])
  const [runs, setRuns] = useState<RuleRun[]>([])
  const [only, setOnly] = useState('')
  const [editing, setEditing] = useState<string | null>(null)
  const [text, setText] = useState('')
  const [err, setErr] = useState('')

  const load = useCallback(async () => {
    try {
      setRules((await call('bop.rules.list')) ?? [])
      setRuns((await call('bop.rules.runs', { rule: only, limit: 50 })) ?? [])
      setErr('')
    } catch (e) { setErr(errText(e)) }
  }, [call, only])
  useEffect(() => { load() }, [load])
  useEffect(() => {
    if (!runs.some(r => r.status === 'queued' || r.status === 'running')) return
    const t = setInterval(load, 3000)
    return () => clearInterval(t)
  }, [runs, load])

  const objName = (slug: string) => schema.objects.find(o => o.slug === slug)?.singular ?? slug
  const save = async (r: Rule) => {
    setErr('')
    try { await call('bop.rules.define', { spec: r }); await load(); onChanged(); return true } catch (e) { setErr(errText(e)); return false }
  }
  const edit = (r?: Rule) => { setEditing(r?.slug ?? ''); setText(JSON.stringify(r ?? EXAMPLE, null, 2)) }

  return (
    <div className="space-y-5">
      <p className="text-sm text-gray-400 max-w-3xl">
        Rule chạy khi record thay đổi hoặc theo lịch. Rule có thể sửa record, chạy pipeline, gửi tin vào room và giao task cho agent.
        Task của agent kết thúc thì rule khác có thể đi tiếp. Rule không tự gọi lại chính nó, và một chuỗi rule dừng ở độ sâu 3.
      </p>
      {err && <div role="alert" className="rounded-md bg-red-500/10 ring-1 ring-red-500/30 px-3 py-2 text-sm text-red-300 whitespace-pre-wrap">{err}</div>}

      <div className="flex items-center gap-2">
        <h3 className="text-sm font-semibold text-gray-300 mr-auto">Rules <span className="text-gray-500 font-normal">{rules.length}</span></h3>
        <button type="button" className={btnPrimary} onClick={() => edit()}>+ Rule</button>
      </div>

      {editing !== null && (
        <form className="rounded-lg ring-1 ring-gray-700 p-3 space-y-2" onSubmit={async e => {
          e.preventDefault()
          let r: Rule
          try { r = JSON.parse(text) } catch (x) { setErr('JSON không hợp lệ: ' + errText(x)); return }
          if (await save(r)) setEditing(null)
        }}>
          <div className="text-xs text-gray-400">
            Template: <code>$record.x</code>, <code>{'${record.title}'}</code>, <code>{'${event.to}'}</code>, <code>{'${event.amount.from}'}</code>, <code>$jobs.&lt;id&gt;.&lt;output&gt;</code>.
            Bước: <code>set</code> · <code>clear</code> · <code>transition</code> · <code>create</code> · <code>pipeline</code> · <code>uses</code> (<code>post</code>, <code>task</code>, <code>http</code>).
          </div>
          <textarea id="bop-rule-json" aria-label="Rule JSON" spellCheck={false} className={field + ' font-mono text-xs min-h-72'} value={text} onChange={e => setText(e.target.value)} />
          <div className="flex gap-2"><button type="submit" className={btnPrimary}>Lưu</button><button type="button" className={btn} onClick={() => setEditing(null)}>Huỷ</button></div>
        </form>
      )}

      <ul className="space-y-2">
        {rules.length === 0 && <li className="text-sm text-gray-500">Chưa có rule nào.</li>}
        {rules.map(r => (
          <li key={r.slug} className={`rounded-lg ring-1 ring-gray-800 p-3 space-y-1.5 ${r.disabled ? 'opacity-60' : ''}`}>
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-medium text-gray-100">{r.name || r.slug}</span>
              <span className="text-xs text-gray-500">{r.slug}</span>
              {r.disabled && <Chip text="tắt" />}
              <span className="ml-auto flex gap-1.5">
                <button type="button" className={btn} onClick={() => setOnly(o => o === r.slug ? '' : r.slug)}>{only === r.slug ? 'Mọi lần chạy' : 'Lần chạy'}</button>
                <button type="button" className={btn} onClick={() => save({ ...r, disabled: !r.disabled })}>{r.disabled ? 'Bật' : 'Tắt'}</button>
                <button type="button" className={btn} onClick={() => edit(r)}>Sửa</button>
                <button type="button" className={btn + ' text-red-300'} onClick={async () => {
                  if (window.confirm?.(`Xoá rule ${r.slug}?`) === false) return
                  try { await call('bop.rules.delete', { slug: r.slug }); await load() } catch (e) { setErr(errText(e)) }
                }}>Xoá</button>
              </span>
            </div>
            <p className="text-sm text-gray-300">
              <span className="text-amber-300">⚡</span> {describeWhen(r, objName(r.object))}{r.if ? ' (có điều kiện)' : ''} → {r.do.map(describeStep).join(', rồi ')}.
            </p>
          </li>
        ))}
      </ul>

      <section className="space-y-2">
        <h3 className="text-sm font-semibold text-gray-300">Lần chạy gần đây{only && <span className="font-normal text-gray-500"> · {only}</span>}</h3>
        {runs.length === 0 && <p className="text-sm text-gray-500">Chưa có.</p>}
        <ul className="space-y-1">
          {runs.map(r => (
            <li key={r.id}>
              <details className="rounded-md ring-1 ring-gray-800/70 px-3 py-1.5">
                <summary className="cursor-pointer flex flex-wrap items-center gap-2 text-sm">
                  <Chip text={statusLabel[r.status] ?? r.status} color={tone[r.status]} />
                  <span className="text-gray-200">{r.rule}</span>
                  <span className="text-xs text-gray-500">{r.trigger}</span>
                  <button type="button" className="text-xs text-blue-300 hover:underline" onClick={e => { e.preventDefault(); onOpenRecord(r.record) }}>record</button>
                  <span className="ml-auto text-xs text-gray-600">{ago(r.created_at)}</span>
                </summary>
                {r.error && <div className="mt-1 text-xs text-red-300">{r.error}</div>}
                {r.log && <pre className="mt-1 rounded bg-black/40 p-2 text-[11px] text-gray-300 whitespace-pre-wrap">{r.log}</pre>}
              </details>
            </li>
          ))}
        </ul>
      </section>
    </div>
  )
}
