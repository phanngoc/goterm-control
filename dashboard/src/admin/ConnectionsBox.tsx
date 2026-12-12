import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Banner, Chip, Drawer, Field, Logo, Menu, Popover, StatusDot, ago, btn, card, cx, input, panel, sectionTitle } from '../ui/kit'

type Call = (method: string, params?: any) => Promise<any>

type Field = { Env: string; Label: string; Placeholder: string; Help: string; Secret: boolean; Required: boolean; Public: boolean }
type Choice = { id: string; title: string; short: string; category: string; personal: boolean; auth: string; icon?: string; color?: string; fields: Field[] | null }
export type Conn = {
  id: string; connector: string; title: string; kind: 'managed' | 'workspace' | 'personal'; owner?: string; mine: boolean
  share: string; share_with?: string[]; account_hint?: string; status: string; verified_at?: string; label?: string
  name: string; is_default: boolean; delivery: 'proxy' | 'env'; rotated_at?: string
}
export type Binding = { channel_id: string; env: 'all' | 'preview' | 'prod'; connector: string; connection_id: string; name?: string; status?: string; bound_by: string; bound_kind: string; bound_at: string }
type Req = { id: number; channel_id?: string; connector: string; why?: string; requested_by?: string; status: string; created_at: string }
type Ev = { id: number; connection_id?: string; connector?: string; action: string; actor?: string; actor_kind: string; project?: string; detail?: string; at: string }
type Project = { id: string; name: string }

const OAUTH_CLIENT = 'google-oauth'
const managedTitle: Record<string, string> = {
  email: 'Email gửi đi', search: 'Tìm kiếm web', read: 'Đọc trang web', storage: 'Lưu trữ file',
}
const managedNote: Record<string, string> = {
  email: '0,1 credit/email', search: '0,2 credit/lần', read: '0,05 credit/trang', storage: '1 credit/GB/tháng',
}
const envLabel: Record<string, string> = { all: 'Mọi môi trường', preview: 'Preview', prod: 'PROD' }
const actionLabel: Record<string, string> = {
  create: 'tạo', rotate: 'đổi khóa', rename: 'đổi tên', share: 'chia sẻ', default: 'đặt mặc định', delivery: 'cách giao',
  bind: 'gắn', unbind: 'bỏ gắn', disable: 'tắt', enable: 'bật', delete: 'xoá', reveal_env: 'giao giá trị thô', request: 'xin kết nối',
  request_done: 'xong yêu cầu', request_declined: 'từ chối yêu cầu',
}
const when = (t?: string) => t ? new Date(t).toLocaleString('vi-VN', { dateStyle: 'short', timeStyle: 'short' }) : ''
const th = 'py-2 pr-4 text-left text-[12px] font-medium text-gray-500'
const td = 'py-2 pr-4 align-top'

type Tab = 'conns' | 'projects' | 'requests' | 'log'

// ConnectionsBox is a workspace's connections (coord v37, docs/connections.md):
// BomClaw's own services, the workspace's accounts by name (stripe-live), each
// person's own, which project uses which in which environment, what agents
// asked for, and who did what. Values go in here and never come back — agents
// and apps call through the connector gateway, which puts the key on.
export default function ConnectionsBox({ call }: { call: Call }) {
  const [data, setData] = useState<any>(null)
  const [err, setErr] = useState('')
  const [note, setNote] = useState('')
  const [busy, setBusy] = useState(false)
  const [tab, setTab] = useState<Tab>('conns')
  const [picking, setPicking] = useState('')
  const [events, setEvents] = useState<Ev[] | null>(null)
  const addRef = useRef<HTMLDivElement>(null)

  const load = useCallback(async () => {
    try { setData(await call('connections.list')); setErr('') } catch (e: any) { setErr(String(e?.message ?? e)) }
  }, [call])
  useEffect(() => { load() }, [load])
  useEffect(() => {
    if (tab !== 'log') return
    call('connections.events', { limit: 200 }).then(r => setEvents(r.events ?? []), e => setErr(String(e?.message ?? e)))
  }, [tab, call, data])
  // A Google sign-in ends in a popup that tells us.
  useEffect(() => {
    const on = (e: MessageEvent) => {
      if (e.origin !== location.origin || e.data?.type !== 'bomclaw-connector') return
      if (e.data.ok) setNote(e.data.message); else setErr(e.data.message)
      void load()
    }
    window.addEventListener('message', on)
    return () => window.removeEventListener('message', on)
  }, [load])

  const act = useCallback(async (fn: () => Promise<any>) => {
    setBusy(true); setErr(''); setNote('')
    try { await fn(); await load() } catch (e: any) { setErr(String(e?.message ?? e)) } finally { setBusy(false) }
  }, [load])

  const conns: Conn[] = data?.connections ?? []
  const byId = useMemo(() => Object.fromEntries(conns.map(c => [c.id, c])), [conns])
  if (!data) return err ? <Banner tone="danger">{err}</Banner> : null
  const choices: Choice[] = data.connectors ?? []
  const choiceOf = (id: string) => choices.find(c => c.id === id)
  const projects: Project[] = data.projects ?? []
  const bindings: Binding[] = data.bindings ?? []
  const requests: Req[] = data.requests ?? []
  const projectName = (id?: string) => projects.find(p => p.id === id)?.name ?? id ?? ''
  const pickable = choices.filter(c => c.personal || data.can_manage)

  const signIn = (id: string) => window.open(`/api/connectors/oauth/start?id=${encodeURIComponent(id)}`, 'bomclaw-oauth', 'width=520,height=680')
  const pick = (c: Choice) => {
    // A Google account goes straight to Google's sign-in: there is nothing to fill in.
    if (c.auth === 'oauth' && data.google_oauth?.ready) { signIn(c.id); return }
    setPicking(c.id)
  }

  const tabs: [Tab, string, number][] = [['conns', 'Kết nối', 0], ['projects', 'Dự án', 0], ['requests', 'Yêu cầu', requests.length], ['log', 'Nhật ký', 0]]

  return (
    <section id="connections" className={cx(panel, 'p-5 space-y-5')}>
      <div className="flex items-start justify-between gap-4">
        <div className="min-w-0 flex-1">
          <h2 className="text-lg font-semibold text-gray-100">Kết nối</h2>
          <p className="mt-0.5 max-w-2xl text-[13px] text-gray-500">Khoá được mã hoá; agent và app gọi qua gateway bằng <b className="text-gray-300">tên</b> kết nối và không bao giờ thấy khoá — kể cả admin cũng không đọc lại được.</p>
        </div>
        {pickable.length > 0 && (
          <button className={cx(btn.primary, 'shrink-0')} onClick={() => { setTab('conns'); setTimeout(() => addRef.current?.scrollIntoView({ behavior: 'smooth', block: 'start' }), 0) }}>+ Kết nối dịch vụ</button>
        )}
      </div>

      <div role="tablist" className="flex gap-1 border-b border-gray-800">
        {tabs.map(([k, label, n]) => (
          <button key={k} role="tab" aria-selected={tab === k} onClick={() => setTab(k)}
            className={cx('-mb-px flex items-center gap-1.5 border-b-2 px-3 py-2 text-[13px] transition-colors',
              tab === k ? 'border-indigo-500 font-medium text-gray-100' : 'border-transparent text-gray-500 hover:text-gray-300')}>
            {label}{n > 0 && <span className="rounded-full bg-amber-500/15 px-1.5 text-[12px] text-amber-300">{n}</span>}
          </button>
        ))}
      </div>

      {err && <Banner tone="danger" onClose={() => setErr('')}>{err}</Banner>}
      {note && <Banner tone="ok" onClose={() => setNote('')}>{note}</Banner>}

      {tab === 'conns' && <>
        <div className="space-y-2.5">
          <h3 className={sectionTitle}>Tài khoản đã kết nối · {conns.length}</h3>
          {conns.length === 0 && <p className="text-[13px] text-gray-500">Chưa có. Agent sẽ gửi yêu cầu (tab Yêu cầu) khi một dự án cần dịch vụ nào.</p>}
          {conns.map(c => (
            <ConnCard key={c.id} c={c} choice={choiceOf(c.connector)} projects={projects} canManage={!!data.can_manage}
              busy={busy} act={act} call={call} setNote={setNote} setErr={setErr} />
          ))}
          {conns.some(c => c.connector === OAUTH_CLIENT) && (
            <p className="text-[12px] text-gray-500">Google OAuth client chỉ dùng để đăng nhập Google, nên không có chia sẻ, mặc định hay chế độ giao.</p>
          )}
        </div>

        {pickable.length > 0 && (
          <div ref={addRef} className="space-y-2.5 scroll-mt-4">
            <h3 className={sectionTitle}>Thêm dịch vụ</h3>
            <ServicePicker choices={pickable} onPick={pick} />
            {!data.can_manage && <p className="text-[12px] text-gray-500">Kết nối của workspace do owner/admin tạo; bạn tự kết nối được tài khoản cá nhân.</p>}
          </div>
        )}

        <div className="space-y-2.5">
          <h3 className={sectionTitle}>BomClaw cung cấp · trừ credit</h3>
          <div className="grid grid-cols-2 gap-2 lg:grid-cols-4">
            {(data.managed ?? []).map((id: string) => (
              <div key={id} className={cx(card, 'px-3 py-2.5')}>
                <div className="text-[13px] font-medium text-gray-200">{managedTitle[id] ?? id}</div>
                <div className="text-[12px] text-gray-500">{managedNote[id]}
                  {id === 'email' && data.email && ` · hôm nay ${data.email.sent_today}/${data.email.per_day === -1 ? '∞' : data.email.per_day}`}
                  {id === 'storage' && data.storage && ` · ${(data.storage.used_bytes / (1 << 30)).toFixed(2)}/${data.storage.limit_gb === -1 ? '∞' : data.storage.limit_gb} GB`}
                </div>
              </div>
            ))}
          </div>
          {data.email && <EmailDomains data={data} call={call} busy={busy} act={act} />}
        </div>

        <Drawer open={!!picking} onClose={() => setPicking('')}
          title={picking && choiceOf(picking) ? <span className="flex items-center gap-3"><Logo {...logoOf(choiceOf(picking)!)} size="h-8 w-8" />Kết nối {choiceOf(picking)!.title}</span> : ''}>
          {picking && choiceOf(picking) && (
            <CreateForm key={picking} choice={choiceOf(picking)!} data={data} busy={busy} signIn={signIn}
              onCancel={() => setPicking('')}
              onSave={(params) => act(async () => {
                const r = await call('connections.create', params)
                setPicking('')
                if (r?.verify_error) setErr(`Đã lưu ${r.name}, nhưng kiểm tra thất bại: ${r.verify_error}`)
                else setNote(`Đã tạo ${r.name}${r.account_hint ? ' — ' + r.account_hint : ''}`)
              })} />
          )}
        </Drawer>
      </>}

      {tab === 'projects' && (
        <ProjectBindings call={call} projects={projects} bindings={bindings} conns={conns} byId={byId}
          canManage={!!data.can_manage} busy={busy} act={act} />
      )}

      {tab === 'requests' && (
        <div className="space-y-2">
          {requests.length === 0 && <p className="text-[13px] text-gray-500">Không có yêu cầu nào đang mở. Agent gửi yêu cầu (connection_request) khi dự án cần một dịch vụ chưa kết nối.</p>}
          {requests.map(r => {
            const ch = choiceOf(r.connector)
            return (
              <div key={r.id} className={cx(card, 'flex flex-wrap items-center gap-3 px-4 py-3')}>
                <Logo {...(ch ? logoOf(ch) : { title: r.connector })} size="h-8 w-8" />
                <div className="min-w-0 flex-1">
                  <div className="text-[13px] text-gray-100"><b className="font-medium">{ch?.title ?? r.connector}</b>{r.channel_id && <span className="text-gray-400"> cho {projectName(r.channel_id)}</span>}</div>
                  <div className="text-[12px] text-gray-500">{r.why ? r.why + ' · ' : ''}{r.requested_by} · {ago(r.created_at)}</div>
                </div>
                {data.can_manage && <>
                  <button disabled={busy} onClick={() => { setTab('conns'); if (ch) pick(ch) }} className={btn.primary}>Kết nối ngay</button>
                  <button disabled={busy} onClick={() => act(() => call('connections.requests', { close: r.id, as: 'declined' }))} className={btn.ghost}>Từ chối</button>
                </>}
              </div>
            )
          })}
        </div>
      )}

      {tab === 'log' && (
        <div className="overflow-x-auto">
          {!events ? <p className="text-[13px] text-gray-500">Đang tải…</p> : events.length === 0 ? <p className="text-[13px] text-gray-500">Chưa có gì.</p> : (
            <table className="min-w-full text-[13px]">
              <thead className="border-b border-gray-800"><tr><th className={th}>Lúc</th><th className={th}>Ai</th><th className={th}>Việc</th><th className={th}>Kết nối</th><th className={th}>Chi tiết</th></tr></thead>
              <tbody>
                {events.map(e => (
                  <tr key={e.id} className="border-b border-gray-800/60">
                    <td className={cx(td, 'whitespace-nowrap text-gray-500')}>{when(e.at)}</td>
                    <td className={cx(td, 'text-gray-300')}>{e.actor}{e.actor_kind === 'agent' ? ' (agent)' : ''}</td>
                    <td className={cx(td, e.action === 'reveal_env' ? 'text-amber-300' : 'text-gray-200')}>{actionLabel[e.action] ?? e.action}</td>
                    <td className={cx(td, 'font-mono text-gray-300')}>{(e.connection_id && byId[e.connection_id]?.name) || e.connector}</td>
                    <td className={cx(td, 'text-gray-400')}>{e.project ? projectName(e.project) + ' · ' : ''}{envLabel[e.detail ?? ''] ?? e.detail}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      )}
    </section>
  )
}

const logoOf = (c: Choice) => ({ icon: c.icon, color: c.color, title: c.title })

// ConnCard is one connection: what it is and whether it works at a glance,
// one main action (Kiểm tra), who may use it as a chip, the rest under ⋯.
function ConnCard({ c, choice, projects, canManage, busy, act, call, setNote, setErr }: {
  c: Conn; choice?: Choice; projects: Project[]; canManage: boolean; busy: boolean
  act: (fn: () => Promise<any>) => Promise<void>; call: Call; setNote: (s: string) => void; setErr: (s: string) => void
}) {
  const [renaming, setRenaming] = useState(false)
  const [name, setName] = useState(c.name)
  const [rotating, setRotating] = useState(false)
  const [values, setValues] = useState<Record<string, string>>({})
  const canChange = c.mine || (c.kind === 'workspace' && canManage)
  const isClient = c.connector === OAUTH_CLIENT
  const shared = c.kind === 'workspace' && !isClient
  const active = c.status === 'active'
  const status = !active ? <StatusDot tone="neutral">Đã tắt</StatusDot>
    : c.verified_at && new Date(c.verified_at).getFullYear() > 2000 ? <StatusDot tone="ok">Hoạt động · kiểm tra {ago(c.verified_at)}</StatusDot>
    : <StatusDot tone="warn">Chưa kiểm tra</StatusDot>

  const saveName = () => {
    const n = name.trim().toLowerCase()
    setRenaming(false)
    if (n && n !== c.name) void act(() => call('connections.update', { id: c.id, name: n }))
    else setName(c.name)
  }
  const rotate = () => act(async () => {
    const r = await call('connections.rotate', { id: c.id, values })
    setRotating(false); setValues({})
    if (r?.verify_error) setErr(`Đã thay khóa, nhưng kiểm tra thất bại: ${r.verify_error}`)
    else setNote('Đã thay khóa' + (r.account_hint ? ' — ' + r.account_hint : ''))
  })

  return (
    <div className={cx(card, 'px-4 py-3 transition-colors hover:ring-gray-700', !active && 'opacity-70')}>
      <div className="flex flex-wrap items-center gap-3 sm:flex-nowrap">
        <Logo {...(choice ? logoOf(choice) : { title: c.title })} />
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            {renaming
              ? <input autoFocus value={name} onChange={e => setName(e.target.value.toLowerCase())} onBlur={saveName}
                  onKeyDown={e => { if (e.key === 'Enter') saveName(); if (e.key === 'Escape') { setName(c.name); setRenaming(false) } }}
                  aria-label="Tên kết nối" className={cx(input, '!h-7 !w-56 font-mono')} />
              : <code className="font-mono text-[14px] font-semibold text-gray-100">{c.name}</code>}
            <Chip>{c.title}</Chip>
            {c.kind === 'personal' && <Chip>{c.mine ? 'của bạn' : 'cá nhân'}</Chip>}
            {c.is_default && !isClient && <Chip tone="brand" title="Dự án không gắn kết nối nào cho dịch vụ này thì dùng cái này">mặc định</Chip>}
            {c.delivery === 'env' && <Chip tone="warn" title="Giá trị thô được đưa vào app khi publish">env</Chip>}
          </div>
          <div className="mt-0.5 flex flex-wrap gap-x-3 gap-y-0.5 text-[12px] text-gray-500">
            {status}
            {c.account_hint && <span className="max-w-md truncate" title={c.account_hint}>{c.account_hint}</span>}
          </div>
        </div>
        {canChange && (
          <div className="flex shrink-0 items-center gap-1.5">
            {shared && <ShareChip c={c} projects={projects} busy={busy} act={act} call={call} />}
            {!isClient && <button disabled={busy} onClick={() => act(() => call('connections.verify', { id: c.id }))} className={btn.secondary}>Kiểm tra</button>}
            <Menu disabled={busy} items={[
              { label: 'Đổi tên', onClick: () => setRenaming(true) },
              { label: 'Đổi khoá', onClick: () => { setRotating(true); setValues({}) } },
              shared && !c.is_default && { label: 'Đặt làm mặc định', onClick: () => act(() => call('connections.update', { id: c.id, default: true })) },
              shared && canManage && (c.delivery === 'env'
                ? { label: 'Giao qua gateway', hint: 'khuyên dùng', onClick: () => act(() => call('connections.update', { id: c.id, delivery: 'proxy' })) }
                : { label: 'Giao giá trị thô (env)…', onClick: () => {
                    if (confirm(`Giá trị thô của ${c.name} sẽ được đưa vào app (Worker/Fly secret) mỗi lần publish. Chỉ dùng khi SDK bắt buộc đọc khoá từ env. Tiếp tục?`))
                      void act(() => call('connections.update', { id: c.id, delivery: 'env' }))
                  } }),
              'sep',
              { label: active ? 'Tạm tắt' : 'Bật lại', onClick: () => act(() => call('connections.update', { id: c.id, status: active ? 'disabled' : 'active' })) },
              { label: 'Xoá…', danger: true, onClick: () => { if (confirm(`Xoá ${c.name}? Các dự án đang gắn sẽ mất nó.`)) void act(() => call('connections.delete', { id: c.id })) } },
            ]} />
          </div>
        )}
      </div>
      {rotating && (
        <div className="mt-3 space-y-3 rounded-lg bg-gray-950/50 p-3 ring-1 ring-gray-800">
          {(choice?.fields ?? []).map(f => (
            <Field key={f.Env} label={f.Label}>
              <input type={f.Secret ? 'password' : 'text'} autoComplete="off" placeholder="để trống = giữ giá trị cũ"
                value={values[f.Env] ?? ''} onChange={e => setValues({ ...values, [f.Env]: e.target.value })} className={input} />
            </Field>
          ))}
          <div className="flex justify-end gap-2">
            <button onClick={() => { setRotating(false); setValues({}) }} className={btn.ghost}>Huỷ</button>
            <button disabled={busy} onClick={rotate} className={btn.primary}>Lưu khoá mới và kiểm tra</button>
          </div>
        </div>
      )}
    </div>
  )
}

// ShareChip says who may use a workspace connection and changes it in place:
// every project, the ticked ones (each tick saves), or only its creator.
function ShareChip({ c, projects, busy, act, call }: {
  c: Conn; projects: Project[]; busy: boolean; act: (fn: () => Promise<any>) => Promise<void>; call: Call
}) {
  const [q, setQ] = useState('')
  const picked = c.share_with ?? []
  const label = c.share === 'workspace' ? 'Mọi dự án' : c.share === 'list' ? `${picked.length} dự án` : 'Chỉ mình tôi'
  const set = (share: string, w: string[] = []) => act(() => call('connections.share', { id: c.id, share, with: w }))
  const opt = (key: string, title: string, sub: string, on: boolean, click: () => void) => (
    <button key={key} disabled={busy} onClick={click} className={cx('flex w-full items-start gap-2.5 rounded-lg px-2.5 py-2 text-left hover:bg-gray-800', on && 'bg-indigo-500/10')}>
      <span className={cx('mt-0.5 h-4 w-4 shrink-0 rounded-full', on ? 'border-[5px] border-indigo-500' : 'border-[1.5px] border-gray-600')} />
      <span><span className="block text-[13px] font-medium text-gray-100">{title}</span><span className="block text-[12px] text-gray-500">{sub}</span></span>
    </button>
  )
  const shown = projects.filter(p => p.name.toLowerCase().includes(q.toLowerCase()))
  return (
    <Popover width="w-80" trigger={(open, toggle) => (
      <button onClick={toggle} aria-expanded={open} aria-label="Ai được dùng"
        className="inline-flex h-8 items-center gap-1.5 rounded-full px-3 text-[12px] text-gray-300 ring-1 ring-gray-700 hover:text-gray-100 hover:ring-indigo-500/60">
        {label}<span className="text-gray-500">▾</span>
      </button>
    )}>
      {() => (
        <div className="grid gap-0.5">
          {opt('ws', 'Mọi dự án', 'Mọi dự án trong workspace đều dùng được', c.share === 'workspace', () => set('workspace'))}
          {opt('list', 'Dự án được chọn', `${picked.length} / ${projects.length} dự án`, c.share === 'list', () => c.share !== 'list' && set('list', picked))}
          {c.share === 'list' && (
            <div className="ml-9 mr-1 mb-1 space-y-1">
              {projects.length > 6 && <input value={q} onChange={e => setQ(e.target.value)} placeholder="Tìm dự án…" className={cx(input, '!h-8')} />}
              <div className="max-h-52 overflow-y-auto">
                {shown.map(p => {
                  const on = picked.includes(p.id)
                  return (
                    <label key={p.id} className="flex cursor-pointer items-center gap-2 rounded-md px-1.5 py-1 text-[13px] text-gray-200 hover:bg-gray-800">
                      <input type="checkbox" checked={on} disabled={busy} className="accent-indigo-500"
                        onChange={() => set('list', on ? picked.filter(x => x !== p.id) : [...picked, p.id])} />
                      {p.name}
                    </label>
                  )
                })}
              </div>
            </div>
          )}
          {opt('me', 'Chỉ mình tôi', 'Không dự án nào khác dùng được', c.share === 'private', () => set('private'))}
        </div>
      )}
    </Popover>
  )
}

// ServicePicker: a searchable grid of services; picking one opens its form
// (or Google's sign-in straight away).
function ServicePicker({ choices, onPick }: { choices: Choice[]; onPick: (c: Choice) => void }) {
  const [q, setQ] = useState('')
  const k = q.trim().toLowerCase()
  const shown = choices.filter(c => !k || [c.title, c.id, c.category, c.short].some(x => x?.toLowerCase().includes(k)))
    .sort((a, b) => Number(a.id === OAUTH_CLIENT) - Number(b.id === OAUTH_CLIENT))
  return (
    <div className="space-y-2.5">
      <input id="connect-search" value={q} onChange={e => setQ(e.target.value)} placeholder="Tìm: Stripe, Gmail, OpenAI…" className={input} />
      <div className="grid grid-cols-[repeat(auto-fill,minmax(11rem,1fr))] gap-2">
        {shown.map(c => (
          <button key={c.id} onClick={() => onPick(c)} title={c.short}
            className={cx(card, 'flex items-center gap-2.5 px-3 py-2.5 text-left transition-all hover:ring-indigo-500/60 hover:shadow-[0_0_0_3px] hover:shadow-indigo-500/15')}>
            <Logo {...logoOf(c)} size="h-8 w-8" />
            <span className="min-w-0">
              <span className="block truncate text-[13px] font-medium text-gray-100">{c.title.replace(/ \(tài khoản của bạn\)$/, '')}</span>
              <span className="block truncate text-[12px] text-gray-500">{c.personal ? 'Tài khoản của bạn' : c.id === OAUTH_CLIENT ? 'Cài đặt đăng nhập Google' : c.short}</span>
            </span>
          </button>
        ))}
        {shown.length === 0 && <p className="text-[13px] text-gray-500">Không có dịch vụ nào khớp "{q}".</p>}
      </div>
    </div>
  )
}

// CreateForm: only what the service needs, the name already suggested.
function CreateForm({ choice, data, busy, signIn, onCancel, onSave }: {
  choice: Choice; data: any; busy: boolean; signIn: (id: string) => void; onCancel: () => void
  onSave: (params: Record<string, any>) => void
}) {
  const [values, setValues] = useState<Record<string, string>>({})
  const [name, setName] = useState('')
  const [share, setShare] = useState('workspace')
  const fields = choice.fields ?? []
  const missing = fields.some(f => f.Required && !values[f.Env]?.trim())
  const workspaceKind = !choice.personal && choice.id !== OAUTH_CLIENT
  if (choice.auth === 'oauth') {
    const g = data.google_oauth
    return (
      <div className="space-y-4">
        <p className="text-[13px] text-gray-400">{choice.short}</p>
        <p className="text-[13px] text-gray-500">{!g?.ready ? 'Chưa có Google OAuth client — admin thêm "Google OAuth client" trong danh sách dịch vụ trước.'
          : g.own ? 'Đăng nhập bằng OAuth client của workspace.' : 'Đăng nhập bằng OAuth client của BomClaw.'}</p>
        <div className="flex justify-end gap-2">
          <button onClick={onCancel} className={btn.ghost}>Huỷ</button>
          <button disabled={!g?.ready} onClick={() => { signIn(choice.id); onCancel() }} className={btn.primary}>Đăng nhập Google</button>
        </div>
      </div>
    )
  }
  return (
    <form className="space-y-4" onSubmit={e => { e.preventDefault(); if (!missing) onSave({ connector: choice.id, values, name: name.trim() || undefined, share: workspaceKind ? share : undefined }) }}>
      <p className="text-[13px] text-gray-400">{choice.short}</p>
      {choice.id === OAUTH_CLIENT && data.google_oauth && (
        <p className="rounded-lg bg-gray-950/50 p-3 text-[12px] text-gray-400 ring-1 ring-gray-800">Workspace sẽ đăng nhập Google bằng client này thay cho của BomClaw. Trên Google Cloud, thêm Authorized redirect URI <code className="break-all text-gray-200">{data.google_oauth.redirect_uri}</code>. Tài khoản Google đã kết nối trước đó vẫn dùng client cũ.</p>
      )}
      {fields.map((f, i) => (
        <Field key={f.Env} label={<>{f.Label}{f.Required ? <span className="text-red-300"> *</span> : ''}{f.Public ? <span className="font-normal text-gray-500"> · công khai</span> : ''}</>} hint={f.Help}>
          <input id={`conn-${f.Env}`} autoFocus={i === 0} type={f.Secret ? 'password' : 'text'} autoComplete="off" placeholder={f.Placeholder}
            value={values[f.Env] ?? ''} onChange={e => setValues({ ...values, [f.Env]: e.target.value })} className={cx(input, f.Secret && 'font-mono')} />
        </Field>
      ))}
      <Field label="Tên" hint="Để trống: hệ thống đặt theo loại khoá, vd stripe-live hoặc stripe-test.">
        <input value={name} onChange={e => setName(e.target.value.toLowerCase())} placeholder={`${choice.id}-live · tự đề xuất`} className={cx(input, 'font-mono')} />
      </Field>
      {workspaceKind && (
        <Field label="Dùng cho">
          <select value={share} onChange={e => setShare(e.target.value)} className={input}>
            <option value="workspace">Mọi dự án</option>
            <option value="private">Chỉ mình tôi (chọn dự án sau)</option>
          </select>
        </Field>
      )}
      <div className="flex justify-end gap-2 pt-1">
        <button type="button" onClick={onCancel} className={btn.ghost}>Huỷ</button>
        <button type="submit" disabled={busy || missing} className={btn.primary}>{busy ? 'Đang kiểm tra…' : 'Lưu và kiểm tra'}</button>
      </div>
    </form>
  )
}

// EmailDomains: the sending domain, folded to one line until someone adds one.
function EmailDomains({ data, call, busy, act }: { data: any; call: Call; busy: boolean; act: (fn: () => Promise<any>) => Promise<void> }) {
  const [adding, setAdding] = useState(false)
  const [domain, setDomain] = useState('')
  const domains: any[] = data.email.domains ?? []
  return (
    <div className="space-y-2 pt-1">
      <p className="text-[12px] text-gray-500">
        {domains.length === 0 ? <>Email gửi từ <code className="font-mono text-gray-300">no-reply@{data.email.shared_domain}</code>, trả lời về email của owner workspace.</> : 'Tên miền gửi email:'}
        {data.can_manage && !adding && <button onClick={() => setAdding(true)} className="ml-2 text-indigo-300 hover:text-indigo-200">+ Thêm tên miền riêng</button>}
      </p>
      {domains.map(d => (
        <div key={d.domain} className={cx(card, 'space-y-2 px-3 py-2.5 text-[13px]')}>
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-medium text-gray-100">{d.domain}</span>
            {d.status === 'verified' ? <Chip tone="ok">đã xác minh</Chip> : <Chip tone="warn">chờ DNS</Chip>}
            <span className="ml-auto flex gap-1">
              {data.can_manage && d.status !== 'verified' && <button disabled={busy} onClick={() => act(() => call('email.domain_check', { domain: d.domain }))} className={btn.secondary}>Kiểm tra lại</button>}
              {data.can_manage && <button disabled={busy} onClick={() => act(() => call('email.domain_delete', { domain: d.domain }))} className={btn.danger}>Xoá</button>}
            </span>
          </div>
          {d.status !== 'verified' && (d.records ?? []).length > 0 && (
            <div className="overflow-x-auto">
              <table className="min-w-full text-[12px]">
                <thead><tr><th className={th}>Loại</th><th className={th}>Tên</th><th className={th}>Giá trị</th></tr></thead>
                <tbody>
                  {d.records.map((r: any, i: number) => (
                    <tr key={i} className="border-t border-gray-800/60">
                      <td className={cx(td, 'text-gray-300')}>{r.type ?? r.record}</td>
                      <td className={cx(td, 'break-all font-mono text-gray-300')}>{r.name}</td>
                      <td className={cx(td, 'break-all font-mono text-gray-400')}>{r.value}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      ))}
      {adding && (
        <form className="flex gap-2" onSubmit={e => { e.preventDefault(); if (domain.trim()) void act(async () => { await call('email.domain_add', { domain }); setDomain(''); setAdding(false) }) }}>
          <input id="email-domain" autoFocus value={domain} onChange={e => setDomain(e.target.value)} placeholder="congty.vn" className={input} />
          <button type="button" onClick={() => setAdding(false)} className={btn.ghost}>Huỷ</button>
          <button type="submit" disabled={busy || !domain.trim()} className={btn.primary}>Thêm</button>
        </form>
      )}
    </div>
  )
}

// ProjectBindings: per project, which connection each connector uses in
// each environment. A connector with no binding falls back to the
// workspace's default.
export function ProjectBindings({ call, projects, bindings, conns, byId, canManage, busy, act, only }: {
  call: Call; projects: Project[]; bindings: Binding[]; conns: Conn[]; byId: Record<string, Conn>
  canManage: boolean; busy: boolean; act: (fn: () => Promise<any>) => Promise<void>; only?: string
}) {
  const [adding, setAdding] = useState<{ project: string; connection: string; env: string } | null>(null)
  const shown = only ? projects.filter(p => p.id === only) : projects
  const bindable = (projectID: string) => conns.filter(c => c.kind === 'workspace' && c.status === 'active' &&
    (c.share === 'workspace' || (c.share === 'list' && (c.share_with ?? []).includes(projectID))))
  if (shown.length === 0) return <p className="text-[13px] text-gray-500">Workspace chưa có dự án.</p>
  return (
    <div className="space-y-2.5">
      {shown.map(p => {
        const bs = bindings.filter(b => b.channel_id === p.id)
        const options = bindable(p.id)
        return (
          <div key={p.id} className={cx(card, 'space-y-2.5 px-4 py-3')}>
            {!only && <div className="text-[14px] font-medium text-gray-100">{p.name}</div>}
            {bs.length === 0 && <p className="text-[13px] text-gray-500">Chưa gắn kết nối nào — mỗi dịch vụ dùng kết nối mặc định của workspace.</p>}
            {bs.length > 0 && (
              <table className="min-w-full text-[13px]">
                <thead className="border-b border-gray-800"><tr><th className={th}>Dịch vụ</th><th className={th}>Môi trường</th><th className={th}>Kết nối</th><th className={th}>Bởi</th><th /></tr></thead>
                <tbody>
                  {bs.map(b => (
                    <tr key={b.connector + b.env} className="border-b border-gray-800/60 last:border-0">
                      <td className={cx(td, 'text-gray-300')}>{b.connector}</td>
                      <td className={td}>{b.env === 'prod' ? <Chip tone="warn">PROD</Chip> : b.env === 'preview' ? <Chip tone="brand">Preview</Chip> : <Chip>Mọi môi trường</Chip>}</td>
                      <td className={td}><code className={b.status === 'active' ? 'font-mono text-gray-100' : 'font-mono text-amber-300'}>{b.name || byId[b.connection_id]?.name || '(đã xoá)'}</code>{b.status !== 'active' && ' · ' + (b.status === 'deleted' ? 'đã xoá' : 'đã tắt')}</td>
                      <td className={cx(td, 'text-gray-500')}>{b.bound_by}{b.bound_kind === 'agent' ? ' (agent)' : ''}</td>
                      <td className="py-1 text-right">{canManage && <button disabled={busy} onClick={() => act(() => call('connections.bind', { project: p.id, env: b.env, connector: b.connector, connection: '' }))} className={btn.danger}>Bỏ</button>}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
            {canManage && (adding?.project === p.id ? (
              <div className="flex flex-wrap items-center gap-2">
                <select value={adding.connection} onChange={e => setAdding({ ...adding, connection: e.target.value })} aria-label="Kết nối"
                  className={cx(input, '!w-auto')}>
                  <option value="">Chọn kết nối…</option>
                  {options.map(c => <option key={c.id} value={c.name}>{c.name} · {c.title}</option>)}
                </select>
                <select value={adding.env} onChange={e => setAdding({ ...adding, env: e.target.value })} aria-label="Môi trường"
                  className={cx(input, '!w-auto')}>
                  <option value="all">Mọi môi trường</option><option value="preview">Preview</option><option value="prod">PROD</option>
                </select>
                <button disabled={busy || !adding.connection} onClick={() => act(async () => { await call('connections.bind', { project: p.id, env: adding.env, connection: adding.connection }); setAdding(null) })}
                  className={btn.primary}>Gắn</button>
                <button onClick={() => setAdding(null)} className={btn.ghost}>Huỷ</button>
                {options.length === 0 && <span className="text-[13px] text-gray-500">Chưa có kết nối nào chia sẻ cho dự án này.</span>}
              </div>
            ) : (
              <button onClick={() => setAdding({ project: p.id, connection: '', env: 'all' })} className="text-[13px] font-medium text-indigo-300 hover:text-indigo-200">+ Gắn kết nối</button>
            ))}
          </div>
        )
      })}
    </div>
  )
}
