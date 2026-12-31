import { useCallback, useEffect, useRef, useState } from 'react'
import { ago } from './format'

type Call = (method: string, params?: any) => Promise<any>

// What the ship engine keeps for a project, under its two environments: every
// deployment with its log (and the way back to an earlier one), the project's
// own variables per environment, and its wiring to GitHub and its database
// copies. The ledger is shared by the Publish button, the agents' publish
// tool, the CLI, pipelines and GitHub — whoever asked, it shows here.

export type Deployment = {
  id: string
  channel_id: string
  slot?: string
  kind: 'deploy' | 'rollback' | 'destroy'
  status: 'queued' | 'running' | 'succeeded' | 'failed' | 'cancelled'
  trigger: string
  actor_kind?: string
  actor_id?: string
  commit?: string
  branch?: string
  subject?: string
  source?: string
  dirty?: number
  with_db?: boolean
  dry_run?: boolean
  target_id?: string
  pr?: number
  url?: string
  version_id?: string
  health?: string
  error?: string
  created_at: string
  started_at?: string
  finished_at?: string
}

type EnvVar = {
  name: string; scope: string; kind: 'config' | 'secret'; value?: string; digest?: string; filled: boolean
  build: boolean; runtime: boolean; required?: boolean; why?: string; generate?: string
  actor_kind?: 'human' | 'agent'; updated_by?: string; updated_at?: string
}
type VarChange = { name: string; what: 'added' | 'changed' | 'removed'; kind: string; needs_build: boolean }
type VarProposal = { id: string; name: string; scope: string; value?: string; build: boolean; runtime: boolean; unset?: boolean; proposed_by: string; created_at: string }
type VarsView = {
  vars: EnvVar[]; missing: Record<string, EnvVar[]>; staged: VarChange[]; staged_since?: string
  proposals: VarProposal[]; policy: { workspace_id: string; mode: string; required: boolean; default_required: boolean }
}
const PUBLIC_PREFIXES = ['VITE_', 'NEXT_PUBLIC_', 'PUBLIC_', 'NUXT_PUBLIC_', 'EXPO_PUBLIC_', 'REACT_APP_', 'GATSBY_']
const isPublicName = (n: string) => PUBLIC_PREFIXES.some(p => n.startsWith(p))
type Backup = { name: string; bytes: number; at: string }
type GitHubInfo = {
  repo?: string; webhook_url?: string; secret?: string; auto: boolean; branch?: string
  previews: boolean; previews_supported: boolean; note?: string
}

const btn = 'h-7 px-2.5 text-[12px] rounded-md ring-1 cursor-pointer transition-colors duration-200 disabled:opacity-40 disabled:cursor-not-allowed ' +
  'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-indigo-400'
const field = 'h-8 px-2 text-xs rounded-md bg-gray-900 ring-1 ring-gray-700 text-gray-100 placeholder:text-gray-600 ' +
  'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-indigo-400'

const statusLook: Record<Deployment['status'], { label: string; cls: string }> = {
  queued: { label: 'chờ', cls: 'bg-gray-500/15 text-gray-300 ring-gray-500/30' },
  running: { label: 'đang chạy', cls: 'bg-indigo-500/15 text-indigo-300 ring-indigo-500/30' },
  succeeded: { label: 'xong', cls: 'bg-emerald-500/15 text-emerald-300 ring-emerald-500/30' },
  failed: { label: 'lỗi', cls: 'bg-red-500/15 text-red-300 ring-red-500/30' },
  cancelled: { label: 'đã huỷ', cls: 'bg-gray-500/15 text-gray-400 ring-gray-500/30' },
}

const triggerLabel: Record<string, string> = {
  button: 'nút Publish', agent: 'agent', cli: 'CLI', pipeline: 'pipeline', webhook: 'GitHub', auto: 'tự động', schedule: 'lịch',
}

function what(d: Deployment): string {
  const where = d.slot === 'dev' ? 'DEV' : d.slot ? `preview ${d.slot}` : 'PROD'
  if (d.kind === 'rollback') return `Rollback ${where}`
  if (d.kind === 'destroy') return `Xoá ${where}`
  return d.dry_run ? `Dry run ${where}` : `Publish ${where}`
}

function took(d: Deployment): string {
  if (!d.started_at || !d.finished_at) return ''
  const s = Math.max(0, Math.round((Date.parse(d.finished_at) - Date.parse(d.started_at)) / 1000))
  return s < 60 ? `${s}s` : `${Math.floor(s / 60)}m${String(s % 60).padStart(2, '0')}s`
}

const TABS = [
  { id: 'deploys', label: 'Deploys' },
  { id: 'vars', label: 'Biến môi trường' },
  { id: 'ops', label: 'GitHub & sao lưu' },
] as const
type Tab = typeof TABS[number]['id']

export default function ShipPane({ call, channelID, busy, hasDatabase, onChanged }: {
  call: Call; channelID: string
  // busy: a deployment of this project is queued or running — poll faster.
  busy: boolean
  hasDatabase: boolean
  onChanged: () => void
}) {
  const [tab, setTab] = useState<Tab>('deploys')
  return (
    <section className="rounded-xl ring-1 ring-gray-800 bg-gray-900/40">
      <div role="tablist" aria-label="Ship engine" className="flex items-center gap-1 px-3 pt-2 border-b border-gray-800">
        {TABS.map(t => (
          <button key={t.id} role="tab" aria-selected={tab === t.id} onClick={() => setTab(t.id)}
            className={`h-8 px-3 text-xs rounded-t-md cursor-pointer transition-colors duration-200 border-b-2 -mb-px focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-indigo-400 ${
              tab === t.id ? 'border-indigo-400 text-gray-100' : 'border-transparent text-gray-500 hover:text-gray-300'}`}>
            {t.label}
          </button>
        ))}
      </div>
      <div className="p-4">
        {tab === 'deploys' && <Deploys call={call} channelID={channelID} busy={busy} onChanged={onChanged} />}
        {tab === 'vars' && <Vars call={call} channelID={channelID} />}
        {tab === 'ops' && <Ops call={call} channelID={channelID} hasDatabase={hasDatabase} />}
      </div>
    </section>
  )
}

function Deploys({ call, channelID, busy, onChanged }: { call: Call; channelID: string; busy: boolean; onChanged: () => void }) {
  const [list, setList] = useState<Deployment[] | null>(null)
  const [err, setErr] = useState<string | null>(null)
  const [open, setOpen] = useState<string | null>(null)
  const [log, setLog] = useState('')
  const logBox = useRef<HTMLPreElement>(null)

  const load = useCallback(async () => {
    try {
      const r = await call('env.history', { channel_id: channelID, limit: 30 })
      setList(r?.deployments ?? [])
      setErr(null)
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
  }, [call, channelID])

  const active = busy || !!list?.some(d => d.status === 'queued' || d.status === 'running')
  useEffect(() => { void load() }, [load])
  useEffect(() => {
    const t = setInterval(load, active ? 1500 : 15000)
    return () => clearInterval(t)
  }, [load, active])

  const openRow = list?.find(d => d.id === open)
  const openLive = openRow?.status === 'running' || openRow?.status === 'queued'
  useEffect(() => {
    if (!open) return
    let alive = true
    const read = async () => {
      try {
        const r = await call('env.logs', { channel_id: channelID, id: open })
        if (alive) setLog(r?.logs ?? '')
      } catch { /* the row may be gone */ }
    }
    void read()
    if (!openLive) return () => { alive = false }
    const t = setInterval(read, 1200)
    return () => { alive = false; clearInterval(t) }
  }, [open, openLive, call, channelID])
  useEffect(() => {
    if (logBox.current) logBox.current.scrollTop = logBox.current.scrollHeight
  }, [log])

  const act = async (method: string, params: any, sure?: string) => {
    if (sure && !confirm(sure)) return
    try {
      await call(method, { channel_id: channelID, ...params })
      setErr(null)
      await load()
      onChanged()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
  }

  // The newest successful real PROD deployment is what is live: there is
  // nothing to roll back to in it.
  const liveID = list?.find(d => !d.slot && d.status === 'succeeded' && !d.dry_run && d.kind !== 'destroy')?.id

  if (list === null && !err) return <div className="text-xs text-gray-500">Đang tải…</div>
  return (
    <div className="space-y-3">
      {err && <div role="alert" className="text-xs text-red-300 whitespace-pre-wrap rounded-lg bg-red-500/10 ring-1 ring-red-500/30 p-2.5">{err}</div>}
      {list?.length === 0 && (
        <div className="text-xs text-gray-500">
          Chưa có lần deploy nào qua bomclaw. Mọi lần publish — từ nút, agent, CLI, pipeline hay GitHub — sẽ hiện ở đây kèm log.
        </div>
      )}
      <ul className="space-y-1.5">
        {list?.map(d => {
          const look = statusLook[d.status]
          const isOpen = open === d.id
          const canRollback = !d.slot && d.status === 'succeeded' && !d.dry_run && d.kind !== 'destroy' && d.id !== liveID
          const canCancel = d.status === 'queued' || d.status === 'running'
          return (
            <li key={d.id} className={`rounded-lg ring-1 ${isOpen ? 'ring-gray-600 bg-gray-900/70' : 'ring-gray-800'}`}>
              <div className="flex items-center gap-2 px-3 py-2 min-w-0">
                <span className={`shrink-0 text-[11px] font-medium px-1.5 py-0.5 rounded ring-1 ${look.cls}`}>{look.label}</span>
                <button onClick={() => { setLog(''); setOpen(isOpen ? null : d.id) }} aria-expanded={isOpen}
                  className="min-w-0 flex-1 text-left cursor-pointer rounded focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-indigo-400">
                  <div className="flex items-center gap-2 min-w-0 text-xs text-gray-200">
                    <span className="shrink-0 font-medium">{what(d)}</span>
                    {d.commit && (
                      <span className="shrink-0 font-mono text-[12px] px-1.5 py-px rounded bg-gray-800/80 ring-1 ring-gray-700 text-gray-200" title={d.commit}>
                        {d.commit.slice(0, 7)}{d.source === 'workdir' && d.dirty ? `+${d.dirty}` : ''}
                      </span>
                    )}
                    {d.subject && <span className="truncate text-gray-400" title={d.subject}>{d.subject}</span>}
                    {d.id === liveID && <span className="shrink-0 text-[11px] text-emerald-300">● đang live</span>}
                  </div>
                  <div className="mt-0.5 flex flex-wrap items-center gap-x-2 text-[12px] text-gray-500">
                    <span>{d.actor_id || '—'} · {triggerLabel[d.trigger] ?? d.trigger}</span>
                    <span>{ago(d.created_at)}</span>
                    {took(d) && <span>{took(d)}</span>}
                    {d.source === 'workdir' && d.dirty ? <span className="text-amber-300">kèm {d.dirty} file chưa commit</span> : null}
                    {d.with_db && <span className="text-orange-300">kèm database</span>}
                    {d.health && <span className={d.health.startsWith('ok') ? 'text-emerald-300' : 'text-amber-300'}>health {d.health}</span>}
                    {d.error && <span className="text-red-300 truncate max-w-full" title={d.error}>{d.error}</span>}
                  </div>
                </button>
                {d.url && d.status === 'succeeded' && d.kind !== 'destroy' && (
                  <a href={d.url} target="_blank" rel="noreferrer" className="shrink-0 text-[12px] text-indigo-300 hover:underline">mở ↗</a>
                )}
                {canRollback && (
                  <button className={`${btn} shrink-0 ring-amber-500/40 text-amber-200 hover:bg-amber-500/15`}
                    onClick={() => act('env.rollback', { id: d.id }, `Đưa PROD về bản ${d.commit?.slice(0, 7) ?? d.id}?`)}>
                    Về bản này
                  </button>
                )}
                {canCancel && (
                  <button className={`${btn} shrink-0 ring-gray-700 text-gray-300 hover:bg-gray-800`}
                    onClick={() => act('env.cancel', { id: d.id })}>
                    Huỷ
                  </button>
                )}
              </div>
              {isOpen && (
                <pre ref={logBox} className="max-h-72 overflow-auto border-t border-gray-800 bg-black/60 p-3 text-[12px] leading-relaxed font-mono text-gray-300 whitespace-pre-wrap rounded-b-lg">
                  {log || (d.status === 'queued' ? 'Đang chờ lượt — mỗi dự án chỉ chạy một lần deploy tại một thời điểm.' : 'Không còn log (đã dọn bớt).')}
                </pre>
              )}
            </li>
          )
        })}
      </ul>
    </div>
  )
}

const SCOPES = [
  { id: 'all', label: 'mọi môi trường' },
  { id: 'dev', label: 'DEV' },
  { id: 'preview', label: 'Preview (PR)' },
  { id: 'prod', label: 'PROD' },
]
const scopeCls: Record<string, string> = {
  all: 'bg-gray-500/15 text-gray-300', dev: 'bg-indigo-500/15 text-indigo-300',
  preview: 'bg-violet-500/15 text-violet-300', prod: 'bg-orange-500/15 text-orange-300',
}

function Vars({ call, channelID }: { call: Call; channelID: string }) {
  const [view, setView] = useState<VarsView | null>(null)
  const [err, setErr] = useState<string | null>(null)
  const [note, setNote] = useState<string | null>(null)
  const [name, setName] = useState('')
  const [value, setValue] = useState('')
  const [scope, setScope] = useState('all')
  const [build, setBuild] = useState(false)
  const [runtime, setRuntime] = useState(true)
  const [secret, setSecret] = useState(false)
  const [fill, setFill] = useState<Record<string, string>>({})
  const [working, setWorking] = useState(false)

  const load = useCallback(async () => {
    try {
      setView(await call('env.vars', { channel_id: channelID }))
      setErr(null)
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
  }, [call, channelID])
  useEffect(() => { void load() }, [load])

  const run = async (fn: () => Promise<any>, done?: string) => {
    setWorking(true)
    try {
      await fn()
      setErr(null)
      if (done) setNote(done)
      await load()
      return true
    } catch (e: any) {
      setErr(String(e?.message ?? e))
      return false
    } finally {
      setWorking(false)
    }
  }
  const publicName = isPublicName(name.trim())
  const save = async (e: React.FormEvent) => {
    e.preventDefault()
    const ok = await run(() => call('env.setvar', { channel_id: channelID, name: name.trim(), value, scope,
      build: build || publicName, runtime: publicName ? false : runtime, secret }))
    if (ok) { setName(''); setValue('') }
  }
  const remove = (v: EnvVar) => {
    if (!confirm(`Xoá ${v.name} (${v.scope})?`)) return
    void run(() => call('env.unsetvar', { channel_id: channelID, name: v.name, scope: v.scope }))
  }
  const fillSecret = async (v: EnvVar) => {
    const val = fill[v.name + v.scope] ?? ''
    if (!val) return
    if (await run(() => call('env.setvar', { channel_id: channelID, name: v.name, scope: v.scope, value: val, secret: true, runtime: true }))) {
      setFill(f => ({ ...f, [v.name + v.scope]: '' }))
    }
  }
  const generate = (v: EnvVar) => run(() => call('env.generatevar', { channel_id: channelID, name: v.name, scope: v.scope, generate: v.generate || 'hex32' }),
    `${v.name}: đã tạo giá trị ngẫu nhiên (không ai thấy giá trị).`)
  const decide = (p: VarProposal, approve: boolean) => run(() => call('env.decideproposal', { channel_id: channelID, id: p.id, approve }))
  const apply = async () => {
    setWorking(true)
    try {
      const r = await call('env.applyvars', { channel_id: channelID })
      setNote(`Đã áp ${r.applied?.length ?? 0} biến phía server vào PROD, không build lại.` +
        (r.needs_build?.length ? ` Còn cần publish cho biến build: ${r.needs_build.join(', ')}.` : ''))
      setErr(null)
      await load()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setWorking(false)
    }
  }
  const setPolicy = (mode: string) => run(() => call('env.policy', { channel_id: channelID, set: true, mode }))

  const vars = view?.vars ?? null
  const missingProd = view?.missing?.prod ?? []
  const slots = (vars ?? []).filter(v => v.kind === 'secret' && !v.filled)
  const staged = view?.staged ?? []
  const pol = view?.policy

  return (
    <div className="space-y-3">
      <p className="text-xs text-gray-400">
        Biến riêng của dự án, theo từng môi trường; giá trị của một môi trường thắng giá trị “mọi môi trường”.
        <b> Cấu hình</b> đọc được (agent cũng sửa được). <b>Secret</b> được mã hóa ngay khi lưu và không hiện lại — chỉ còn dấu vân tay.
        Biến <b>build</b> (tên <code>VITE_…</code>, <code>NEXT_PUBLIC_…</code>) nằm trong bundle nên công khai, không bao giờ là secret.
      </p>
      {err && <div role="alert" className="text-xs text-red-300 whitespace-pre-wrap rounded-lg bg-red-500/10 ring-1 ring-red-500/30 p-2.5">{err}</div>}
      {note && <div className="text-xs text-emerald-300 rounded-lg bg-emerald-500/10 ring-1 ring-emerald-500/30 p-2.5">{note}</div>}

      {pol && (
        <div className="flex flex-wrap items-center gap-2 text-[12px] text-gray-400 rounded-lg ring-1 ring-gray-800 px-3 py-2">
          <span>Agent publish PROD:</span>
          <span className={pol.required ? 'text-amber-300' : 'text-emerald-300'}>{pol.required ? 'chờ người duyệt' : 'tự làm'}</span>
          <select className={`${field} ml-auto py-0.5`} value={pol.mode} disabled={working} onChange={e => void setPolicy(e.target.value)}>
            <option value="">mặc định ({pol.default_required ? 'cần duyệt — workspace khách' : 'tự làm — workspace của owner'})</option>
            <option value="required">luôn cần người duyệt</option>
            <option value="off">agent tự publish</option>
          </select>
        </div>
      )}

      {missingProd.length > 0 && (
        <div className="text-xs rounded-lg ring-1 ring-amber-500/30 bg-amber-500/10 p-2.5 text-amber-200">
          PROD sẽ không publish được cho tới khi có: {missingProd.map(v => `${v.name} (${v.why})`).join(', ')}.
        </div>
      )}

      {slots.length > 0 && (
        <div className="rounded-lg ring-1 ring-indigo-500/30 bg-indigo-500/5 p-3 space-y-2">
          <div className="text-xs text-indigo-200 font-medium">Secret agent đang xin — điền ở đây, agent không thấy giá trị</div>
          {slots.map(v => (
            <div key={v.name + v.scope} className="grid gap-1.5 sm:grid-cols-[auto_1fr_auto_auto] items-center text-xs">
              <span className="font-mono text-gray-100">{v.name} <span className={`text-[11px] px-1 rounded ${scopeCls[v.scope] ?? scopeCls.all}`}>{SCOPES.find(s => s.id === v.scope)?.label ?? v.scope}</span>
                {v.required && <span className="ml-1 text-[11px] text-amber-300">bắt buộc</span>}</span>
              <input className={`${field} font-mono`} type="password" autoComplete="off" placeholder={v.why || 'giá trị'}
                value={fill[v.name + v.scope] ?? ''} onChange={e => setFill(f => ({ ...f, [v.name + v.scope]: e.target.value }))} />
              <button disabled={working || !(fill[v.name + v.scope] ?? '')} onClick={() => void fillSecret(v)}
                className={`${btn} ring-indigo-500/50 bg-indigo-500/15 text-indigo-200 hover:bg-indigo-500/25`}>Lưu</button>
              <button disabled={working} onClick={() => void generate(v)} title="Máy chủ tạo giá trị ngẫu nhiên — hợp cho khóa ký cookie/webhook do chính app dùng"
                className={`${btn} ring-gray-700 text-gray-300 hover:bg-gray-800`}>Tạo ngẫu nhiên</button>
              {v.why && <span className="sm:col-span-4 text-[12px] text-gray-500">Để làm gì: {v.why} · xin bởi {v.updated_by}</span>}
            </div>
          ))}
        </div>
      )}

      {(view?.proposals?.length ?? 0) > 0 && (
        <div className="rounded-lg ring-1 ring-violet-500/30 bg-violet-500/5 p-3 space-y-1.5">
          <div className="text-xs text-violet-200 font-medium">Agent đề xuất đổi biến PROD — chờ bạn duyệt</div>
          {view!.proposals.map(p => (
            <div key={p.id} className="flex flex-wrap items-center gap-2 text-xs">
              <span className="font-mono text-gray-100">{p.unset ? 'xoá' : 'đặt'} {p.name}{p.unset ? '' : ` = ${p.value}`}</span>
              <span className={`text-[11px] px-1 rounded ${scopeCls[p.scope] ?? scopeCls.all}`}>{SCOPES.find(s => s.id === p.scope)?.label ?? p.scope}</span>
              <span className="text-[12px] text-gray-500">bởi {p.proposed_by}</span>
              <span className="ml-auto flex gap-1.5">
                <button disabled={working} onClick={() => void decide(p, true)} className={`${btn} ring-emerald-500/50 bg-emerald-500/15 text-emerald-200`}>Duyệt</button>
                <button disabled={working} onClick={() => void decide(p, false)} className={`${btn} ring-gray-700 text-gray-400`}>Từ chối</button>
              </span>
            </div>
          ))}
        </div>
      )}

      {staged.length > 0 && (
        <div className="flex flex-wrap items-center gap-2 text-xs rounded-lg ring-1 ring-orange-500/30 bg-orange-500/5 px-3 py-2">
          <span className="text-orange-200">Khác bản PROD đang chạy ({view?.staged_since}):</span>
          {staged.map(c => (
            <span key={c.name} className="font-mono text-gray-300">{c.name}<span className="text-gray-500"> {c.what === 'added' ? 'thêm' : c.what === 'removed' ? 'bỏ' : 'đổi'}{c.needs_build ? ' · cần build' : ''}</span></span>
          ))}
          {staged.some(c => !c.needs_build) && (
            <button disabled={working} onClick={() => void apply()} title="Đẩy biến phía server (runtime/secret) vào app đang chạy, không build lại — Cloudflare Worker, Fly.io"
              className={`${btn} ml-auto ring-orange-500/50 bg-orange-500/15 text-orange-200 hover:bg-orange-500/25`}>Áp ngay</button>
          )}
        </div>
      )}

      {vars && vars.length > 0 && (
        <ul className="divide-y divide-gray-800 rounded-lg ring-1 ring-gray-800">
          {vars.map(v => (
            <li key={v.name + v.scope} className="flex items-center gap-2 px-3 py-2 text-xs min-w-0">
              <span className={`shrink-0 text-[11px] px-1.5 py-0.5 rounded ${scopeCls[v.scope] ?? scopeCls.all}`}>
                {SCOPES.find(s => s.id === v.scope)?.label ?? v.scope}
              </span>
              <span className="font-mono text-gray-100 shrink-0">{v.name}</span>
              {v.kind === 'secret'
                ? <span className="font-mono text-gray-500 truncate min-w-0 flex-1">
                    🔒 {v.filled ? <span title="dấu vân tay — đổi khi giá trị đổi">#{v.digest}</span> : <span className="text-amber-300">chưa điền</span>}
                  </span>
                : <span className="font-mono text-gray-500 truncate min-w-0 flex-1" title={v.value}>= {v.value}</span>}
              <span className="shrink-0 text-[11px] text-gray-500">{[v.build && 'build', v.runtime && 'runtime'].filter(Boolean).join(' · ')}</span>
              {v.actor_kind && <span className="shrink-0 text-[11px] text-gray-600" title={v.updated_at}>{v.actor_kind === 'agent' ? '🤖' : '👤'} {v.updated_by}</span>}
              <button onClick={() => remove(v)} aria-label={`Xoá ${v.name}`}
                className={`${btn} shrink-0 ring-gray-700 text-gray-400 hover:text-red-300 hover:bg-gray-800`}>Xoá</button>
            </li>
          ))}
        </ul>
      )}
      {vars?.length === 0 && <div className="text-xs text-gray-500">Chưa có biến nào.</div>}
      <form onSubmit={save} className="grid gap-2 sm:grid-cols-[1fr_1.4fr_auto] items-end">
        <label className="grid gap-1 text-[12px] text-gray-500">Tên
          <input className={`${field} font-mono`} value={name} onChange={e => setName(e.target.value)} placeholder="API_BASE_URL" required pattern="[A-Za-z_][A-Za-z0-9_]*" />
        </label>
        <label className="grid gap-1 text-[12px] text-gray-500">Giá trị
          <input className={`${field} font-mono`} value={value} onChange={e => setValue(e.target.value)} type={secret ? 'password' : 'text'} autoComplete="off" />
        </label>
        <label className="grid gap-1 text-[12px] text-gray-500">Môi trường
          <select className={field} value={scope} onChange={e => setScope(e.target.value)}>
            {SCOPES.map(s => <option key={s.id} value={s.id}>{s.label}</option>)}
          </select>
        </label>
        <div className="sm:col-span-3 flex flex-wrap items-center gap-x-4 gap-y-2 text-xs text-gray-400">
          <label className="flex items-center gap-1.5 cursor-pointer"><input type="checkbox" checked={secret && !publicName} disabled={publicName || build}
            onChange={e => setSecret(e.target.checked)} className="accent-indigo-400" />secret (mã hóa, không hiện lại)</label>
          <label className="flex items-center gap-1.5 cursor-pointer"><input type="checkbox" checked={runtime && !publicName} disabled={publicName} onChange={e => setRuntime(e.target.checked)} className="accent-indigo-400" />runtime (app đang chạy)</label>
          <label className="flex items-center gap-1.5 cursor-pointer"><input type="checkbox" checked={build || publicName} disabled={publicName || secret}
            onChange={e => setBuild(e.target.checked)} className="accent-indigo-400" />build (vào bundle — công khai)</label>
          {scope === 'all' && secret && <span className="text-[12px] text-amber-300/90">“mọi môi trường”: giá trị này cũng tới Preview và DEV.</span>}
          <button type="submit" disabled={!name.trim() || working} className={`${btn} ml-auto ring-indigo-500/50 bg-indigo-500/15 text-indigo-200 hover:bg-indigo-500/25`}>Lưu biến</button>
        </div>
      </form>
    </div>
  )
}

function Ops({ call, channelID, hasDatabase }: { call: Call; channelID: string; hasDatabase: boolean }) {
  const [gh, setGh] = useState<GitHubInfo | null>(null)
  const [backups, setBackups] = useState<Backup[] | null>(null)
  const [err, setErr] = useState<string | null>(null)
  const [working, setWorking] = useState(false)
  const [show, setShow] = useState(false)

  const load = useCallback(async () => {
    try {
      const [g, b] = await Promise.all([
        call('env.github', { channel_id: channelID }),
        hasDatabase ? call('env.backups', { channel_id: channelID }) : Promise.resolve({ backups: [] }),
      ])
      setGh(g); setBackups(b?.backups ?? []); setErr(null)
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
  }, [call, channelID, hasDatabase])
  useEffect(() => { void load() }, [load])

  const backupNow = async () => {
    setWorking(true)
    try {
      await call('env.backup', { channel_id: channelID })
      await load()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setWorking(false)
    }
  }

  return (
    <div className="space-y-4">
      {err && <div role="alert" className="text-xs text-red-300 whitespace-pre-wrap rounded-lg bg-red-500/10 ring-1 ring-red-500/30 p-2.5">{err}</div>}
      <div className="space-y-2">
        <h3 className="text-xs font-semibold text-gray-200">GitHub</h3>
        {gh ? (
          <>
            <dl className="grid grid-cols-[110px_1fr] gap-x-2 gap-y-1.5 text-xs">
              <dt className="text-gray-500">Repo</dt>
              <dd className="text-gray-200 font-mono min-w-0 truncate">{gh.repo || <span className="font-sans text-gray-500">thư mục dự án chưa nối GitHub</span>}</dd>
              <dt className="text-gray-500">Tự deploy</dt>
              <dd className={gh.auto ? 'text-emerald-300' : 'text-gray-500'}>
                {gh.auto ? `bật — khi push lên ${gh.branch || 'nhánh mặc định'}` : 'tắt (mặc định)'}
              </dd>
              <dt className="text-gray-500">Preview cho PR</dt>
              <dd className={gh.previews ? (gh.previews_supported ? 'text-emerald-300' : 'text-amber-300') : 'text-gray-500'}>
                {gh.previews ? (gh.previews_supported ? 'bật' : 'đã khai báo nhưng nhà cung cấp này chưa hỗ trợ') : 'tắt (mặc định)'}
              </dd>
              <dt className="text-gray-500">Webhook URL</dt>
              <dd className="font-mono text-gray-200 break-all">{gh.webhook_url || <span className="font-sans text-amber-300">{gh.note}</span>}</dd>
              <dt className="text-gray-500">Secret</dt>
              <dd className="font-mono text-gray-200 break-all">
                {show ? gh.secret : '••••••••••••'}
                <button onClick={() => setShow(s => !s)} className="ml-2 font-sans text-[12px] text-indigo-300 hover:underline cursor-pointer">{show ? 'ẩn' : 'hiện'}</button>
              </dd>
            </dl>
            <p className="text-[12px] text-gray-500 leading-relaxed">
              Bật trong <code className="font-mono">bomclaw.json</code>:{' '}
              <code className="font-mono text-gray-300">{'"deploy": { "auto": {"branch": "main"}, "previews": true, "health": {"path": "/"} }'}</code>.
              Tạo webhook: <code className="font-mono text-gray-300">bomclaw env github {channelID} --install</code> (sự kiện push và pull_request, JSON).
              PR từ fork không bao giờ được build.
            </p>
          </>
        ) : <div className="text-xs text-gray-500">Đang tải…</div>}
      </div>

      {hasDatabase && (
        <div className="space-y-2 pt-3 border-t border-gray-800">
          <div className="flex items-center gap-2">
            <h3 className="text-xs font-semibold text-gray-200">Sao lưu database PROD</h3>
            <button onClick={backupNow} disabled={working} className={`${btn} ml-auto ring-gray-700 text-gray-300 hover:bg-gray-800`}>
              {working ? 'Đang sao lưu…' : 'Sao lưu ngay'}
            </button>
          </div>
          <p className="text-[12px] text-gray-500">
            Trước mỗi lần publish kèm database, bản PROD hiện tại luôn được sao lưu; không sao lưu được thì không ghi đè.
            Khôi phục: <code className="font-mono text-gray-300">bomclaw env restore {channelID} &lt;tên file&gt; --yes</code>.
          </p>
          {backups && backups.length > 0 ? (
            <ul className="divide-y divide-gray-800 rounded-lg ring-1 ring-gray-800">
              {backups.map(b => (
                <li key={b.name} className="flex items-center gap-3 px-3 py-1.5 text-xs">
                  <span className="font-mono text-gray-200">{b.name}</span>
                  <span className="text-gray-500">{(b.bytes / 1024).toFixed(0)} KB</span>
                  <span className="ml-auto text-gray-500">{ago(b.at)}</span>
                </li>
              ))}
            </ul>
          ) : <div className="text-xs text-gray-500">Chưa có bản sao lưu nào.</div>}
        </div>
      )}
    </div>
  )
}
