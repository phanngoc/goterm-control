import { useCallback, useEffect, useState } from 'react'

type Call = (method: string, params?: any) => Promise<any>

type Field = { Env: string; Label: string; Placeholder: string; Help: string; Secret: boolean; Required: boolean; Public: boolean }
type Choice = { id: string; title: string; short: string; category: string; personal: boolean; auth: string; fields: Field[] | null }
type Conn = {
  id: string; connector: string; title: string; kind: 'managed' | 'workspace' | 'personal'; owner?: string; mine: boolean
  share: string; account_hint?: string; status: string; verified_at?: string; label?: string
}

const managedTitle: Record<string, string> = {
  email: 'Email gửi đi', search: 'Tìm kiếm web', read: 'Đọc trang web', storage: 'Lưu trữ file',
}
const managedNote: Record<string, string> = {
  email: '0,1 credit/email', search: '0,2 credit/lần', read: '0,05 credit/trang', storage: '1 credit/GB/tháng',
}

// ConnectionsBox is a workspace's connections (coord/connections.go): BomClaw's
// own services, the workspace's accounts and each person's own. Keys go in
// here and are never shown again — agents and published apps call through
// the connector gateway, which puts the key on the request.
export default function ConnectionsBox({ call }: { call: Call }) {
  const [data, setData] = useState<any>(null)
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const [picking, setPicking] = useState('')
  const [values, setValues] = useState<Record<string, string>>({})
  const [domain, setDomain] = useState('')

  const load = useCallback(async () => {
    try { setData(await call('connections.list')); setErr('') } catch (e: any) { setErr(String(e?.message ?? e)) }
  }, [call])
  useEffect(() => { load() }, [load])

  const act = async (fn: () => Promise<any>) => {
    setBusy(true); setErr('')
    try { await fn(); await load() } catch (e: any) { setErr(String(e?.message ?? e)) } finally { setBusy(false) }
  }

  if (!data) return err ? <p className="text-xs text-red-400">{err}</p> : null
  const choice: Choice | undefined = data.connectors?.find((c: Choice) => c.id === picking)
  const conns: Conn[] = data.connections ?? []
  const field = 'h-8 rounded bg-gray-900 px-2 text-xs text-gray-100 ring-1 ring-gray-700 min-w-0'

  const connect = () => act(async () => {
    const r = await call('connections.create', { connector: picking, values })
    setPicking(''); setValues({})
    if (r?.verify_error) setErr(`Đã lưu, nhưng kiểm tra thất bại: ${r.verify_error}`)
  })

  return (
    <section id="connections" className="rounded-lg ring-1 ring-gray-800 p-4 space-y-4">
      <div className="flex flex-wrap items-baseline gap-2">
        <h2 className="text-sm font-semibold text-gray-300">Kết nối</h2>
        <span className="text-[11px] text-gray-500">Khóa dán ở đây được mã hoá và không ai đọc lại được — kể cả admin và agent.</span>
      </div>
      {err && <p role="alert" className="text-xs text-red-400">{err}</p>}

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
        {conns.length === 0 && <p className="text-[11px] text-gray-500">Chưa có. Agent và app sẽ báo khi cần kết nối dịch vụ nào.</p>}
        <ul className="divide-y divide-gray-800 rounded-md ring-1 ring-gray-800">
          {conns.map(c => (
            <li key={c.id} className="flex flex-wrap items-center gap-2 px-3 py-2 text-xs">
              <span className="text-gray-200">{c.title}</span>
              <span className="rounded bg-gray-800 px-1.5 text-[10px] text-gray-400">{c.kind === 'personal' ? (c.mine ? 'của bạn' : 'cá nhân') : 'workspace'}</span>
              {c.account_hint && <span className="text-gray-500 truncate max-w-[16rem]" title={c.account_hint}>{c.account_hint}</span>}
              {c.status !== 'active' && <span className="text-amber-300">{c.status}</span>}
              {(c.mine || (c.kind === 'workspace' && data.can_manage)) && (
                <span className="ml-auto flex items-center gap-1">
                  {c.kind === 'workspace' && (
                    <select value={c.share} aria-label="Ai được dùng" disabled={busy}
                      onChange={e => { const share = e.target.value; act(() => call('connections.share', { id: c.id, share })) }}
                      className="h-6 rounded bg-gray-900 px-1 text-[11px] text-gray-300 ring-1 ring-gray-700">
                      <option value="workspace">Cả workspace</option>
                      <option value="private">Chỉ mình tôi</option>
                    </select>
                  )}
                  <button disabled={busy} onClick={() => act(() => call('connections.verify', { id: c.id }))} className="rounded bg-gray-800 px-2 py-0.5 text-gray-200">Kiểm tra</button>
                  <button disabled={busy} onClick={() => act(() => call('connections.delete', { id: c.id }))} className="rounded px-2 py-0.5 text-red-300">Gỡ</button>
                </span>
              )}
            </li>
          ))}
        </ul>
      </div>

      <div className="space-y-2">
        <div className="flex flex-wrap items-center gap-2">
          <select id="connect-pick" value={picking} onChange={e => { setPicking(e.target.value); setValues({}) }}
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
            {choice.auth === 'oauth'
              ? <p className="text-[11px] text-amber-300">Đăng nhập Google cho kết nối này sẽ có ở bản sau; hiện dán refresh token nếu bạn có.</p>
              : null}
            {(choice.fields ?? []).map(f => (
              <label key={f.Env} className="grid gap-1 text-[11px] text-gray-400">
                <span>{f.Label}{f.Required ? ' *' : ''}{f.Public ? ' (công khai)' : ''}</span>
                <input id={`conn-${f.Env}`} type={f.Secret ? 'password' : 'text'} autoComplete="off" placeholder={f.Placeholder}
                  value={values[f.Env] ?? ''} onChange={e => setValues({ ...values, [f.Env]: e.target.value })} className={field} />
                {f.Help && <span className="text-gray-500">{f.Help}</span>}
              </label>
            ))}
            <div className="flex gap-2">
              <button disabled={busy} onClick={connect} className="rounded bg-emerald-700 px-3 py-1 text-xs text-white disabled:opacity-40">Lưu và kiểm tra</button>
              <button disabled={busy} onClick={() => { setPicking(''); setValues({}) }} className="rounded px-3 py-1 text-xs text-gray-400">Huỷ</button>
            </div>
          </div>
        )}
      </div>
    </section>
  )
}
