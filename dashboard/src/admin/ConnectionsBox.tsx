import { useCallback, useEffect, useMemo, useState } from 'react'

type Call = (method: string, params?: any) => Promise<any>

type Field = { Env: string; Label: string; Placeholder: string; Help: string; Secret: boolean; Required: boolean; Public: boolean }
type Choice = { id: string; title: string; short: string; category: string; personal: boolean; auth: string; fields: Field[] | null }
export type Conn = {
  id: string; connector: string; title: string; kind: 'managed' | 'workspace' | 'personal'; owner?: string; mine: boolean
  share: string; share_with?: string[]; account_hint?: string; status: string; verified_at?: string; label?: string
  name: string; is_default: boolean; delivery: 'proxy' | 'env'; rotated_at?: string
}
export type Binding = { channel_id: string; env: 'all' | 'preview' | 'prod'; connector: string; connection_id: string; name?: string; status?: string; bound_by: string; bound_kind: string; bound_at: string }
type Req = { id: number; channel_id?: string; connector: string; why?: string; requested_by?: string; status: string; created_at: string }
type Ev = { id: number; connection_id?: string; connector?: string; action: string; actor?: string; actor_kind: string; project?: string; detail?: string; at: string }
type Project = { id: string; name: string }

const managedTitle: Record<string, string> = {
  email: 'Email gửi đi', search: 'Tìm kiếm web', read: 'Đọc trang web', storage: 'Lưu trữ file',
}
const managedNote: Record<string, string> = {
  email: '0,1 credit/email', search: '0,2 credit/lần', read: '0,05 credit/trang', storage: '1 credit/GB/tháng',
}
const envLabel: Record<string, string> = { all: 'mọi môi trường', preview: 'Preview', prod: 'PROD' }
const actionLabel: Record<string, string> = {
  create: 'tạo', rotate: 'đổi khóa', rename: 'đổi tên', share: 'chia sẻ', default: 'đặt mặc định', delivery: 'cách giao',
  bind: 'gắn', unbind: 'bỏ gắn', disable: 'tắt', enable: 'bật', delete: 'xoá', reveal_env: 'giao giá trị thô', request: 'xin kết nối',
  request_done: 'xong yêu cầu', request_declined: 'từ chối yêu cầu',
}
const when = (t?: string) => t ? new Date(t).toLocaleString('vi-VN', { dateStyle: 'short', timeStyle: 'short' }) : ''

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
  const [values, setValues] = useState<Record<string, string>>({})
  const [newName, setNewName] = useState('')
  const [domain, setDomain] = useState('')
  const [rotating, setRotating] = useState('')
  const [events, setEvents] = useState<Ev[] | null>(null)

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

  const act = async (fn: () => Promise<any>) => {
    setBusy(true); setErr(''); setNote('')
    try { await fn(); await load() } catch (e: any) { setErr(String(e?.message ?? e)) } finally { setBusy(false) }
  }

  const conns: Conn[] = data?.connections ?? []
  const byId = useMemo(() => Object.fromEntries(conns.map(c => [c.id, c])), [conns])
  if (!data) return err ? <p className="text-xs text-red-400">{err}</p> : null
  const choice: Choice | undefined = data.connectors?.find((c: Choice) => c.id === picking)
  const projects: Project[] = data.projects ?? []
  const bindings: Binding[] = data.bindings ?? []
  const requests: Req[] = data.requests ?? []
  const projectName = (id?: string) => projects.find(p => p.id === id)?.name ?? id ?? ''
  const field = 'h-8 rounded bg-gray-900 px-2 text-xs text-gray-100 ring-1 ring-gray-700 min-w-0'
  const small = 'h-6 rounded bg-gray-900 px-1 text-[11px] text-gray-300 ring-1 ring-gray-700'
  const canChange = (c: Conn) => c.mine || (c.kind === 'workspace' && data.can_manage)

  const connect = () => act(async () => {
    const r = await call('connections.create', { connector: picking, values, name: newName.trim() || undefined })
    setPicking(''); setValues({}); setNewName('')
    if (r?.verify_error) setErr(`Đã lưu ${r.name}, nhưng kiểm tra thất bại: ${r.verify_error}`)
    else setNote(`Đã tạo ${r.name}${r.account_hint ? ' — ' + r.account_hint : ''}`)
  })
  const rotate = (id: string) => act(async () => {
    const r = await call('connections.rotate', { id, values })
    setRotating(''); setValues({})
    if (r?.verify_error) setErr(`Đã thay khóa, nhưng kiểm tra thất bại: ${r.verify_error}`)
    else setNote('Đã thay khóa' + (r.account_hint ? ' — ' + r.account_hint : ''))
  })
  const rename = (c: Conn) => {
    const n = prompt(`Tên mới cho ${c.name} (chữ thường, số, dấu gạch):`, c.name)
    if (n && n !== c.name) void act(() => call('connections.update', { id: c.id, name: n }))
  }
  const fieldsFor = (connector: string): Field[] => data.connectors?.find((x: Choice) => x.id === connector)?.fields ?? []
  const valueInputs = (fields: Field[], keep?: boolean) => fields.map(f => (
    <label key={f.Env} className="grid gap-1 text-[11px] text-gray-400">
      <span>{f.Label}{f.Required && !keep ? ' *' : ''}{f.Public ? ' (công khai)' : ''}</span>
      <input id={`conn-${f.Env}`} type={f.Secret ? 'password' : 'text'} autoComplete="off"
        placeholder={keep ? 'để trống = giữ giá trị cũ' : f.Placeholder}
        value={values[f.Env] ?? ''} onChange={e => setValues({ ...values, [f.Env]: e.target.value })} className={field} />
      {f.Help && !keep && <span className="text-gray-500">{f.Help}</span>}
    </label>
  ))

  const tabs: [Tab, string][] = [['conns', 'Kết nối'], ['projects', 'Dự án'], ['requests', `Yêu cầu${requests.length ? ' · ' + requests.length : ''}`], ['log', 'Nhật ký']]

  return (
    <section id="connections" className="rounded-lg ring-1 ring-gray-800 p-4 space-y-4">
      <div className="flex flex-wrap items-baseline gap-2">
        <h2 className="text-sm font-semibold text-gray-300">Kết nối</h2>
        <span className="text-[11px] text-gray-500">Khóa dán ở đây được mã hoá và không ai đọc lại được — kể cả admin và agent. Agent và app gọi qua gateway bằng <b>tên</b> kết nối.</span>
      </div>
      <div role="tablist" className="flex gap-1 border-b border-gray-800">
        {tabs.map(([k, label]) => (
          <button key={k} role="tab" aria-selected={tab === k} onClick={() => setTab(k)}
            className={`px-3 py-1.5 text-xs -mb-px border-b-2 ${tab === k ? 'border-sky-500 text-gray-100' : 'border-transparent text-gray-500 hover:text-gray-300'}`}>{label}</button>
        ))}
      </div>
      {err && <p role="alert" className="text-xs text-red-400">{err}</p>}
      {note && <p className="text-xs text-emerald-300">{note}</p>}

      {tab === 'conns' && <>
      <div>
        <h3 className="text-xs font-semibold text-gray-400 mb-1">BomClaw cung cấp · trừ credit</h3>
        <div className="grid gap-2 sm:grid-cols-2">
          {(data.managed ?? []).map((id: string) => (
            <div key={id} className="rounded-md bg-gray-900/60 ring-1 ring-gray-800 px-3 py-2 text-xs">
              <div className="text-gray-200">{managedTitle[id] ?? id}</div>
              <div className="text-gray-500">{managedNote[id]}
                {id === 'email' && data.email && ` · hôm nay ${data.email.sent_today}/${data.email.per_day === -1 ? '∞' : data.email.per_day}`}
                {id === 'storage' && data.storage && ` · đã dùng ${(data.storage.used_bytes / (1 << 30)).toFixed(2)}/${data.storage.limit_gb === -1 ? '∞' : data.storage.limit_gb} GB`}
              </div>
            </div>
          ))}
        </div>
      </div>

      {data.email && (
        <div className="space-y-2">
          <h3 className="text-xs font-semibold text-gray-400">Tên miền gửi email</h3>
          <p className="text-[11px] text-gray-500">
            Chưa có tên miền đã xác minh thì email gửi từ <code>no-reply@{data.email.shared_domain}</code>, trả lời về email của owner workspace.
          </p>
          {(data.email.domains ?? []).map((d: any) => (
            <div key={d.domain} className="rounded-md ring-1 ring-gray-800 p-2 text-xs space-y-1">
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-gray-200">{d.domain}</span>
                <span className={d.status === 'verified' ? 'text-emerald-300' : 'text-amber-300'}>{d.status === 'verified' ? 'đã xác minh' : 'chờ DNS'}</span>
                {data.can_manage && d.status !== 'verified' && (
                  <button disabled={busy} onClick={() => act(() => call('email.domain_check', { domain: d.domain }))} className="ml-auto rounded bg-gray-800 px-2 py-0.5 text-gray-200">Kiểm tra lại</button>
                )}
                {data.can_manage && (
                  <button disabled={busy} onClick={() => act(() => call('email.domain_delete', { domain: d.domain }))} className="rounded px-2 py-0.5 text-red-300">Xoá</button>
                )}
              </div>
              {d.status !== 'verified' && (d.records ?? []).length > 0 && (
                <div className="overflow-x-auto">
                  <table className="min-w-full text-[11px]">
                    <thead className="text-gray-500"><tr><th className="pr-3 text-left">Loại</th><th className="pr-3 text-left">Tên</th><th className="text-left">Giá trị</th></tr></thead>
                    <tbody>
                      {d.records.map((r: any, i: number) => (
                        <tr key={i} className="border-t border-gray-800/70">
                          <td className="pr-3 text-gray-300">{r.type ?? r.record}</td>
                          <td className="pr-3 font-mono text-gray-300 break-all">{r.name}</td>
                          <td className="font-mono text-gray-400 break-all">{r.value}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </div>
          ))}
          {data.can_manage && (
            <div className="flex gap-2">
              <input id="email-domain" value={domain} onChange={e => setDomain(e.target.value)} placeholder="congty.vn" className={`${field} flex-1`} />
              <button disabled={busy || !domain.trim()} onClick={() => act(async () => { await call('email.domain_add', { domain }); setDomain('') })}
                className="rounded bg-sky-600 px-3 text-xs text-white disabled:opacity-40">Thêm tên miền</button>
            </div>
          )}
        </div>
      )}

      <div className="space-y-2">
        <h3 className="text-xs font-semibold text-gray-400">Tài khoản đã kết nối</h3>
        {conns.length === 0 && <p className="text-[11px] text-gray-500">Chưa có. Agent sẽ gửi yêu cầu (tab Yêu cầu) khi một dự án cần dịch vụ nào.</p>}
        <ul className="divide-y divide-gray-800 rounded-md ring-1 ring-gray-800">
          {conns.map(c => (
            <li key={c.id} className="px-3 py-2 text-xs space-y-2">
              <div className="flex flex-wrap items-center gap-2">
                <code className="text-gray-100 font-semibold">{c.name}</code>
                <span className="text-gray-400">{c.title}</span>
                <span className="rounded bg-gray-800 px-1.5 text-[10px] text-gray-400">{c.kind === 'personal' ? (c.mine ? 'của bạn' : 'cá nhân') : 'workspace'}</span>
                {c.is_default && <span className="rounded bg-sky-500/15 px-1.5 text-[10px] text-sky-300" title="Dự án không gắn kết nối nào cho connector này thì dùng cái này">mặc định</span>}
                {c.delivery === 'env' && <span className="rounded bg-amber-500/15 px-1.5 text-[10px] text-amber-300" title="Giá trị thô được đưa vào app khi publish">env</span>}
                {c.account_hint && <span className="text-gray-500 truncate max-w-[16rem]" title={c.account_hint}>{c.account_hint}</span>}
                {c.status !== 'active' && <span className="text-amber-300">đã tắt</span>}
              </div>
              {canChange(c) && (
                <div className="flex flex-wrap items-center gap-1">
                  {c.kind === 'workspace' && (
                    <select value={c.share} aria-label="Ai được dùng" disabled={busy}
                      onChange={e => { const share = e.target.value; act(() => call('connections.share', { id: c.id, share, with: share === 'list' ? c.share_with ?? [] : [] })) }}
                      className={small}>
                      <option value="workspace">Mọi dự án</option>
                      <option value="list">Dự án chọn</option>
                      <option value="private">Chỉ mình tôi</option>
                    </select>
                  )}
                  {c.kind === 'workspace' && c.share === 'list' && (
                    <select multiple value={c.share_with ?? []} aria-label="Dự án được dùng" disabled={busy}
                      onChange={e => { const w = Array.from(e.target.selectedOptions).map(o => o.value); act(() => call('connections.share', { id: c.id, share: 'list', with: w })) }}
                      className="rounded bg-gray-900 px-1 text-[11px] text-gray-300 ring-1 ring-gray-700 h-16">
                      {projects.map(p => <option key={p.id} value={p.id}>{p.name}</option>)}
                    </select>
                  )}
                  <button disabled={busy} onClick={() => rename(c)} className="rounded bg-gray-800 px-2 py-0.5 text-gray-200">Đổi tên</button>
                  {c.kind === 'workspace' && !c.is_default && (
                    <button disabled={busy} onClick={() => act(() => call('connections.update', { id: c.id, default: true }))} className="rounded bg-gray-800 px-2 py-0.5 text-gray-200">Đặt mặc định</button>
                  )}
                  {c.kind === 'workspace' && data.can_manage && (
                    <select value={c.delivery} aria-label="Cách giao" disabled={busy}
                      onChange={e => {
                        const delivery = e.target.value
                        if (delivery === 'env' && !confirm(`Giá trị thô của ${c.name} sẽ được đưa vào app (Worker/Fly secret) mỗi lần publish. Chỉ dùng khi SDK bắt buộc đọc khóa từ env. Tiếp tục?`)) return
                        act(() => call('connections.update', { id: c.id, delivery }))
                      }} className={small}>
                      <option value="proxy">Qua gateway</option>
                      <option value="env">Giá trị thô (env)</option>
                    </select>
                  )}
                  <button disabled={busy} onClick={() => { setRotating(rotating === c.id ? '' : c.id); setValues({}) }} className="rounded bg-gray-800 px-2 py-0.5 text-gray-200">Đổi khóa</button>
                  <button disabled={busy} onClick={() => act(() => call('connections.verify', { id: c.id }))} className="rounded bg-gray-800 px-2 py-0.5 text-gray-200">Kiểm tra</button>
                  <button disabled={busy} onClick={() => act(() => call('connections.update', { id: c.id, status: c.status === 'active' ? 'disabled' : 'active' }))} className="rounded px-2 py-0.5 text-gray-300">{c.status === 'active' ? 'Tắt' : 'Bật'}</button>
                  <button disabled={busy} onClick={() => { if (confirm(`Xoá ${c.name}? Các dự án đang gắn sẽ mất nó.`)) void act(() => call('connections.delete', { id: c.id })) }} className="rounded px-2 py-0.5 text-red-300">Xoá</button>
                </div>
              )}
              {rotating === c.id && (
                <div className="rounded-md ring-1 ring-gray-800 p-3 space-y-2">
                  {valueInputs(fieldsFor(c.connector), true)}
                  <div className="flex gap-2">
                    <button disabled={busy} onClick={() => rotate(c.id)} className="rounded bg-emerald-700 px-3 py-1 text-xs text-white disabled:opacity-40">Lưu khóa mới và kiểm tra</button>
                    <button disabled={busy} onClick={() => { setRotating(''); setValues({}) }} className="rounded px-3 py-1 text-xs text-gray-400">Huỷ</button>
                  </div>
                </div>
              )}
            </li>
          ))}
        </ul>
      </div>

      <div className="space-y-2">
        <div className="flex flex-wrap items-center gap-2">
          <select id="connect-pick" value={picking} onChange={e => { setPicking(e.target.value); setValues({}); setNewName('') }}
            className="h-8 rounded bg-gray-900 px-2 text-xs text-gray-100 ring-1 ring-gray-700">
            <option value="">+ Kết nối dịch vụ…</option>
            {(data.connectors ?? []).filter((c: Choice) => c.personal || data.can_manage).map((c: Choice) => (
              <option key={c.id} value={c.id}>{c.title}{c.personal ? ' (tài khoản của bạn)' : ''}</option>
            ))}
          </select>
          {!data.can_manage && <span className="text-[11px] text-gray-500">Kết nối của workspace do owner/admin tạo; bạn tự kết nối được tài khoản cá nhân.</span>}
        </div>
        {choice && (
          <div className="rounded-md ring-1 ring-gray-800 p-3 space-y-2">
            <p className="text-[11px] text-gray-400">{choice.short}</p>
            {choice.id === 'google-oauth' && data.google_oauth && (
              <p className="text-[11px] text-gray-400">Tuỳ chọn: workspace dùng OAuth client riêng thay cho của BomClaw. Trên Google Cloud, thêm Authorized redirect URI <code className="text-gray-200 break-all">{data.google_oauth.redirect_uri}</code>. Các tài khoản Google đã kết nối trước đó vẫn dùng client cũ.</p>
            )}
            {choice.auth === 'oauth' && data.google_oauth && (
              <p className="text-[11px] text-gray-500">{!data.google_oauth.ready ? 'Chưa có OAuth client — admin thêm "Google OAuth client" ở danh sách trên.'
                : data.google_oauth.own ? 'Đăng nhập bằng OAuth client của workspace.' : 'Đăng nhập bằng OAuth client của BomClaw.'}</p>
            )}
            {choice.auth === 'oauth'
              ? <a href={`/api/connectors/oauth/start?id=${encodeURIComponent(choice.id)}`} target="_blank" rel="noopener"
                  onClick={e => { e.preventDefault(); window.open(`/api/connectors/oauth/start?id=${encodeURIComponent(choice.id)}`, 'bomclaw-oauth', 'width=520,height=680') }}
                  className="inline-flex rounded bg-white px-3 py-1 text-xs font-medium text-gray-900">Đăng nhập Google</a>
              : <>
                  <label className="grid gap-1 text-[11px] text-gray-400">
                    <span>Tên (để trống để hệ thống gợi ý, vd {choice.id}-live / {choice.id}-test)</span>
                    <input value={newName} onChange={e => setNewName(e.target.value.toLowerCase())} placeholder={`${choice.id}-live`} className={field} />
                  </label>
                  {valueInputs(choice.fields ?? [])}
                  <div className="flex gap-2">
                    <button disabled={busy} onClick={connect} className="rounded bg-emerald-700 px-3 py-1 text-xs text-white disabled:opacity-40">Lưu và kiểm tra</button>
                    <button disabled={busy} onClick={() => { setPicking(''); setValues({}) }} className="rounded px-3 py-1 text-xs text-gray-400">Huỷ</button>
                  </div>
                </>}
          </div>
        )}
      </div>
      </>}

      {tab === 'projects' && (
        <ProjectBindings call={call} projects={projects} bindings={bindings} conns={conns} byId={byId}
          canManage={!!data.can_manage} busy={busy} act={act} />
      )}

      {tab === 'requests' && (
        <div className="space-y-2">
          {requests.length === 0 && <p className="text-[11px] text-gray-500">Không có yêu cầu nào đang mở. Agent gửi yêu cầu (connection_request) khi dự án cần một dịch vụ chưa kết nối.</p>}
          <ul className="divide-y divide-gray-800 rounded-md ring-1 ring-gray-800">
            {requests.map(r => (
              <li key={r.id} className="flex flex-wrap items-center gap-2 px-3 py-2 text-xs">
                <code className="text-gray-100">{r.connector}</code>
                {r.channel_id && <span className="text-gray-400">cho {projectName(r.channel_id)}</span>}
                {r.why && <span className="text-gray-300">— {r.why}</span>}
                <span className="text-gray-500">{r.requested_by} · {when(r.created_at)}</span>
                {data.can_manage && (
                  <span className="ml-auto flex gap-1">
                    <button disabled={busy} onClick={() => { setTab('conns'); setPicking(r.connector); setValues({}) }} className="rounded bg-emerald-700 px-2 py-0.5 text-white">Kết nối ngay</button>
                    <button disabled={busy} onClick={() => act(() => call('connections.requests', { close: r.id, as: 'declined' }))} className="rounded px-2 py-0.5 text-gray-400">Từ chối</button>
                  </span>
                )}
              </li>
            ))}
          </ul>
        </div>
      )}

      {tab === 'log' && (
        <div className="overflow-x-auto">
          {!events ? <p className="text-[11px] text-gray-500">Đang tải…</p> : events.length === 0 ? <p className="text-[11px] text-gray-500">Chưa có gì.</p> : (
            <table className="min-w-full text-[11px]">
              <thead className="text-gray-500"><tr><th className="pr-3 text-left">Lúc</th><th className="pr-3 text-left">Ai</th><th className="pr-3 text-left">Việc</th><th className="pr-3 text-left">Kết nối</th><th className="text-left">Chi tiết</th></tr></thead>
              <tbody>
                {events.map(e => (
                  <tr key={e.id} className="border-t border-gray-800/70">
                    <td className="pr-3 text-gray-500 whitespace-nowrap">{when(e.at)}</td>
                    <td className="pr-3 text-gray-300">{e.actor}{e.actor_kind === 'agent' ? ' (agent)' : ''}</td>
                    <td className={`pr-3 ${e.action === 'reveal_env' ? 'text-amber-300' : 'text-gray-200'}`}>{actionLabel[e.action] ?? e.action}</td>
                    <td className="pr-3 text-gray-300">{(e.connection_id && byId[e.connection_id]?.name) || e.connector}</td>
                    <td className="text-gray-400">{e.project ? projectName(e.project) + ' · ' : ''}{envLabel[e.detail ?? ''] ?? e.detail}</td>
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
  if (shown.length === 0) return <p className="text-[11px] text-gray-500">Workspace chưa có dự án.</p>
  return (
    <div className="space-y-3">
      {shown.map(p => {
        const bs = bindings.filter(b => b.channel_id === p.id)
        const options = bindable(p.id)
        return (
          <div key={p.id} className="rounded-md ring-1 ring-gray-800 p-3 space-y-2">
            {!only && <div className="text-xs text-gray-200 font-medium">{p.name}</div>}
            {bs.length === 0 && <p className="text-[11px] text-gray-500">Chưa gắn kết nối nào — mỗi connector dùng kết nối mặc định của workspace.</p>}
            {bs.length > 0 && (
              <table className="min-w-full text-[11px]">
                <thead className="text-gray-500"><tr><th className="pr-3 text-left">Connector</th><th className="pr-3 text-left">Môi trường</th><th className="pr-3 text-left">Kết nối</th><th className="pr-3 text-left">Bởi</th><th /></tr></thead>
                <tbody>
                  {bs.map(b => (
                    <tr key={b.connector + b.env} className="border-t border-gray-800/70">
                      <td className="pr-3 text-gray-300">{b.connector}</td>
                      <td className="pr-3 text-gray-300">{envLabel[b.env]}</td>
                      <td className="pr-3"><code className={b.status === 'active' ? 'text-gray-100' : 'text-amber-300'}>{b.name || byId[b.connection_id]?.name || '(đã xoá)'}</code>{b.status !== 'active' && ' · ' + (b.status === 'deleted' ? 'đã xoá' : 'đã tắt')}</td>
                      <td className="pr-3 text-gray-500">{b.bound_by}{b.bound_kind === 'agent' ? ' (agent)' : ''}</td>
                      <td className="text-right">{canManage && <button disabled={busy} onClick={() => act(() => call('connections.bind', { project: p.id, env: b.env, connector: b.connector, connection: '' }))} className="text-red-300">Bỏ</button>}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
            {canManage && (adding?.project === p.id ? (
              <div className="flex flex-wrap items-center gap-2">
                <select value={adding.connection} onChange={e => setAdding({ ...adding, connection: e.target.value })} aria-label="Kết nối"
                  className="h-7 rounded bg-gray-900 px-1 text-[11px] text-gray-200 ring-1 ring-gray-700">
                  <option value="">Chọn kết nối…</option>
                  {options.map(c => <option key={c.id} value={c.name}>{c.name} · {c.title}</option>)}
                </select>
                <select value={adding.env} onChange={e => setAdding({ ...adding, env: e.target.value })} aria-label="Môi trường"
                  className="h-7 rounded bg-gray-900 px-1 text-[11px] text-gray-200 ring-1 ring-gray-700">
                  <option value="all">Mọi môi trường</option><option value="preview">Preview</option><option value="prod">PROD</option>
                </select>
                <button disabled={busy || !adding.connection} onClick={() => act(async () => { await call('connections.bind', { project: p.id, env: adding.env, connection: adding.connection }); setAdding(null) })}
                  className="rounded bg-emerald-700 px-2 py-0.5 text-[11px] text-white disabled:opacity-40">Gắn</button>
                <button onClick={() => setAdding(null)} className="text-[11px] text-gray-400">Huỷ</button>
                {options.length === 0 && <span className="text-[11px] text-gray-500">Chưa có kết nối nào chia sẻ cho dự án này.</span>}
              </div>
            ) : (
              <button onClick={() => setAdding({ project: p.id, connection: '', env: 'all' })} className="text-[11px] text-sky-300">+ Gắn kết nối</button>
            ))}
          </div>
        )
      })}
    </div>
  )
}
