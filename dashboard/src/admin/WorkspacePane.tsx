import { useCallback, useEffect, useState } from 'react'
import ConnectionsBox from './ConnectionsBox'
import { AgentAvatar } from './AgentAvatar'
import { isOperator, postJSON, usePeople, type Me, type Role, type WorkspaceMember } from '../lib/session'

type Call = (method: string, params?: any) => Promise<any>

interface WorkspaceView {
  id: string; slug: string; name: string; role?: Role
  members: WorkspaceMember[]
  available_agents?: { id: string; display_name: string; provider: string; online: boolean }[]
  can_manage: boolean
  can_manage_bots: boolean
}

interface Invite {
  id: string; email?: string; role: Role; created_by: string
  created_at: string; expires_at: string; max_uses: number; uses: number; revoked?: boolean
}

const btn = 'px-2.5 py-1 rounded-md text-xs ring-1 ring-gray-700 hover:bg-gray-800 disabled:opacity-50'
const field = 'px-2.5 py-1.5 bg-gray-800 rounded-md border border-gray-700 focus:border-gray-500 focus:outline-none text-sm'

// The workspace: who is in it — people and bots — and how more get in.
//
// Slack's "People" page and "Invite people" dialog in one pane. A person sees
// the members; an owner or admin also invites, re-roles and removes; the
// operator also decides which of this machine's bots the workspace has,
// because a bot is a process here with a shell.
export default function WorkspacePane({ call, me }: { call: Call; me: Me }) {
  const [ws, setWs] = useState<WorkspaceView | null>(null)
  const [invites, setInvites] = useState<Invite[]>([])
  const [err, setErr] = useState('')
  const setMembers = usePeople(s => s.setMembers)
  const meID = me.account?.id ?? 'owner'

  const load = useCallback(async () => {
    try {
      const w: WorkspaceView = await call('workspace.get')
      setWs(w)
      setMembers(w.members)
      if (w.can_manage) setInvites((await call('workspace.invites')) || [])
      setErr('')
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
  }, [call, setMembers])
  useEffect(() => { load() }, [load])

  const act = async (fn: () => Promise<any>) => {
    try { await fn(); await load() } catch (e: any) { setErr(String(e?.message ?? e)) }
  }

  if (!ws) {
    return <div className="p-6 text-sm text-gray-500">{err || 'Đang tải workspace…'}</div>
  }
  const people = ws.members.filter(m => m.kind === 'user')
  const bots = ws.members.filter(m => m.kind === 'agent')
  const isOwner = isOperator(me) || ws.role === 'owner'

  return (
    <div className="h-full overflow-y-auto">
      <div className="max-w-3xl mx-auto p-6 space-y-8">
        <Header ws={ws} canRename={isOwner} onRename={name => act(() => call('workspace.update', { name }))} />
        {err && <div role="alert" className="rounded-md bg-red-500/10 ring-1 ring-red-500/30 px-3 py-2 text-sm text-red-300">{err}</div>}

        <PlanBox call={call} />

        <ConnectionsBox call={call} />

        {ws.can_manage && <InviteBox call={call} onCreated={load} />}

        <section>
          <h2 className="text-sm font-semibold text-gray-300 mb-2">Thành viên · {people.length}</h2>
          <ul className="divide-y divide-gray-800 rounded-lg ring-1 ring-gray-800">
            {people.map(p => (
              <li key={p.id} className="flex items-center gap-3 px-3 py-2">
                <AgentAvatar id={p.id} person />
                <div className="min-w-0 flex-1">
                  <div className="text-sm text-gray-100 truncate">
                    {p.display_name}{p.id === meID && <span className="text-gray-500"> (bạn)</span>}
                  </div>
                  <div className="text-xs text-gray-500 truncate">@{p.username}{p.email ? ` · ${p.email}` : ''}</div>
                </div>
                {ws.can_manage && p.id !== meID ? (
                  <select value={p.role} aria-label={`Vai trò của ${p.display_name}`}
                    disabled={!isOwner && p.role === 'owner'}
                    onChange={e => act(() => call('workspace.set_role', { account_id: p.id, role: e.target.value }))}
                    className="h-7 rounded-md bg-gray-900 px-2 text-xs ring-1 ring-gray-700">
                    {isOwner && <option value="owner">owner</option>}
                    {!isOwner && p.role === 'owner' && <option value="owner">owner</option>}
                    <option value="admin">admin</option>
                    <option value="member">member</option>
                  </select>
                ) : (
                  <span className="text-xs text-gray-400">{p.role}</span>
                )}
                {ws.can_manage && p.id !== meID && (isOwner || p.role !== 'owner') && (
                  <button className={`${btn} text-red-300`}
                    onClick={() => confirm(`Gỡ ${p.display_name} khỏi ${ws.name}?`) && act(() => call('workspace.remove_member', { account_id: p.id }))}>
                    Gỡ
                  </button>
                )}
              </li>
            ))}
          </ul>
        </section>

        <section>
          <h2 className="text-sm font-semibold text-gray-300 mb-1">Bot · {bots.length}</h2>
          <p className="text-xs text-gray-500 mb-2">
            Bot là agent chạy trên máy này. @tên-bot trong một phòng để giao việc; chỉ người vận hành mới thêm hoặc gỡ bot khỏi workspace.
          </p>
          <ul className="divide-y divide-gray-800 rounded-lg ring-1 ring-gray-800">
            {bots.length === 0 && <li className="px-3 py-2 text-sm text-gray-500">Workspace này chưa có bot nào.</li>}
            {bots.map(b => (
              <li key={b.id} className="flex items-center gap-3 px-3 py-2">
                <AgentAvatar id={b.id} />
                <div className="min-w-0 flex-1">
                  <div className="text-sm text-gray-100">@{b.id}</div>
                  <div className="text-xs text-gray-500">{b.display_name !== b.id ? b.display_name + ' · ' : ''}{b.online ? 'online' : 'offline'}</div>
                </div>
                {ws.can_manage_bots && (
                  <button className={`${btn} text-red-300`}
                    onClick={() => confirm(`Gỡ bot ${b.id} khỏi ${ws.name}?`) && act(() => call('workspace.remove_agent', { agent_id: b.id, workspace_id: ws.id }))}>
                    Gỡ
                  </button>
                )}
              </li>
            ))}
          </ul>
          {ws.can_manage_bots && (ws.available_agents?.length ?? 0) > 0 && (
            <div className="mt-2 flex flex-wrap gap-2">
              {ws.available_agents!.map(a => (
                <button key={a.id} className={btn}
                  onClick={() => act(() => call('workspace.add_agent', { agent_id: a.id, workspace_id: ws.id }))}>
                  + thêm @{a.id}
                </button>
              ))}
            </div>
          )}
        </section>

        {ws.can_manage && invites.length > 0 && (
          <section>
            <h2 className="text-sm font-semibold text-gray-300 mb-2">Lời mời</h2>
            <ul className="divide-y divide-gray-800 rounded-lg ring-1 ring-gray-800">
              {invites.map(i => {
                const expired = new Date(i.expires_at) < new Date()
                const used = i.max_uses > 0 && i.uses >= i.max_uses
                const state = i.revoked ? 'đã thu hồi' : expired ? 'hết hạn' : used ? 'đã dùng' : 'còn hiệu lực'
                return (
                  <li key={i.id} className="flex items-center gap-3 px-3 py-2 text-sm">
                    <div className="min-w-0 flex-1">
                      <div className="text-gray-200 truncate">{i.email || 'Bất kỳ ai có link'} · {i.role}</div>
                      <div className="text-xs text-gray-500">
                        {i.uses}/{i.max_uses || '∞'} lượt · hết hạn {new Date(i.expires_at).toLocaleString()} · {state}
                      </div>
                    </div>
                    {state === 'còn hiệu lực' && (
                      <button className={btn} onClick={() => act(() => call('workspace.revoke_invite', { id: i.id }))}>Thu hồi</button>
                    )}
                  </li>
                )
              })}
            </ul>
          </section>
        )}

        <AccountBox me={me} />

        {me.enabled && !isOperator(me) && (
          <section className="pt-2">
            <button className={`${btn} text-red-300`}
              onClick={() => confirm(`Rời khỏi ${ws.name}? Bạn sẽ cần một link mời mới để quay lại.`) &&
                act(async () => { await call('workspace.remove_member', { account_id: meID }); location.href = '/app/' })}>
              Rời workspace
            </button>
          </section>
        )}
      </div>
    </div>
  )
}

function Header({ ws, canRename, onRename }: { ws: WorkspaceView; canRename: boolean; onRename: (n: string) => void }) {
  const [editing, setEditing] = useState(false)
  const [name, setName] = useState(ws.name)
  useEffect(() => setName(ws.name), [ws.name])
  return (
    <div className="flex items-end gap-3">
      <div className="grid place-items-center w-12 h-12 rounded-xl bg-indigo-500 text-white text-xl font-bold">
        {ws.name.slice(0, 1).toUpperCase()}
      </div>
      <div className="min-w-0 flex-1">
        {editing ? (
          <form className="flex gap-2" onSubmit={e => { e.preventDefault(); onRename(name); setEditing(false) }}>
            <input autoFocus value={name} onChange={e => setName(e.target.value)} className={field} />
            <button className={btn} type="submit">Lưu</button>
            <button className={btn} type="button" onClick={() => setEditing(false)}>Huỷ</button>
          </form>
        ) : (
          <h1 className="text-xl font-semibold text-gray-100 truncate">
            {ws.name}
            {canRename && <button onClick={() => setEditing(true)} className="ml-2 text-xs text-gray-500 hover:text-gray-300">đổi tên</button>}
          </h1>
        )}
        <div className="text-xs text-gray-500 font-mono">{ws.slug} · vai trò của bạn: {ws.role || 'operator'}</div>
      </div>
    </div>
  )
}

function InviteBox({ call, onCreated }: { call: Call; onCreated: () => void }) {
  const [email, setEmail] = useState('')
  const [role, setRole] = useState<Role>('member')
  const [multi, setMulti] = useState(false)
  const [link, setLink] = useState('')
  const [sent, setSent] = useState('')
  const [copied, setCopied] = useState(false)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')

  const create = async (e: React.FormEvent) => {
    e.preventDefault()
    setBusy(true); setErr(''); setCopied(false)
    try {
      const r = await call('workspace.invite', { email: email.trim(), role, max_uses: multi ? 0 : 1 })
      setLink(location.origin + r.path)
      setSent(r.emailed ? `Đã gửi email mời tới ${email.trim()}.`
        : r.mail_error ? `Không gửi được email (${r.mail_error}) — chép link gửi thủ công.` : '')
      setEmail('')
      onCreated()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }
  const copy = async () => {
    try { await navigator.clipboard.writeText(link); setCopied(true) } catch { /* the link is on screen to copy by hand */ }
  }

  return (
    <section className="rounded-lg ring-1 ring-gray-800 p-4 space-y-3 bg-gray-900/40">
      <h2 className="text-sm font-semibold text-gray-200">Mời người vào workspace</h2>
      <form onSubmit={create} className="flex flex-wrap items-center gap-2">
        <input value={email} onChange={e => setEmail(e.target.value)} type="email"
          placeholder="email (để trống: ai có link cũng dùng được)" className={`${field} flex-1 min-w-[14rem]`} />
        <select value={role} onChange={e => setRole(e.target.value as Role)} aria-label="Vai trò"
          className="h-8 rounded-md bg-gray-900 px-2 text-xs ring-1 ring-gray-700">
          <option value="member">member</option>
          <option value="admin">admin</option>
        </select>
        <label className="flex items-center gap-1 text-xs text-gray-400">
          <input type="checkbox" checked={multi} onChange={e => setMulti(e.target.checked)} /> dùng nhiều lần
        </label>
        <button type="submit" disabled={busy} className="px-3 py-1.5 rounded-md bg-brand hover:bg-brand-hover text-sm disabled:opacity-50">
          {busy ? 'Đang tạo…' : 'Tạo link mời'}
        </button>
      </form>
      {err && <p role="alert" className="text-sm text-red-400">{err}</p>}
      {link && (
        <div className="flex items-center gap-2">
          <input readOnly value={link} onFocus={e => e.target.select()} className={`${field} flex-1 font-mono text-xs`} />
          <button className={btn} onClick={copy}>{copied ? 'Đã chép' : 'Chép'}</button>
        </div>
      )}
      {sent && <p role="status" className="text-xs text-green-400">{sent}</p>}
      {link && <p className="text-xs text-gray-500">Link hết hạn sau 7 ngày. Nó chỉ hiện một lần — chép ngay.</p>}
    </section>
  )
}

function AccountBox({ me }: { me: Me }) {
  const [name, setName] = useState(me.account?.display_name ?? '')
  const [cur, setCur] = useState('')
  const [next, setNext] = useState('')
  const [msg, setMsg] = useState('')
  const [err, setErr] = useState('')
  if (!me.enabled || !me.account) return null

  const saveName = async (e: React.FormEvent) => {
    e.preventDefault(); setMsg(''); setErr('')
    try { await postJSON('/api/profile', { display_name: name }); setMsg('Đã lưu tên hiển thị.') }
    catch (e: any) { setErr(String(e?.message ?? e)) }
  }
  const savePw = async (e: React.FormEvent) => {
    e.preventDefault(); setMsg(''); setErr('')
    try {
      await postJSON('/api/password', { current: cur, new: next })
      location.href = '/app/' // every session ended, this one too
    } catch (e: any) { setErr(String(e?.message ?? e)) }
  }

  return (
    <section className="rounded-lg ring-1 ring-gray-800 p-4 space-y-3">
      <h2 className="text-sm font-semibold text-gray-200">Tài khoản của bạn · @{me.account.username}</h2>
      <form onSubmit={saveName} className="flex gap-2">
        <input value={name} onChange={e => setName(e.target.value)} placeholder="Tên hiển thị" className={`${field} flex-1`} />
        <button className={btn} type="submit">Lưu tên</button>
      </form>
      <form onSubmit={savePw} className="flex flex-wrap gap-2">
        <input type="password" value={cur} onChange={e => setCur(e.target.value)} placeholder="Mật khẩu hiện tại"
          autoComplete="current-password" className={`${field} flex-1 min-w-[10rem]`} />
        <input type="password" value={next} onChange={e => setNext(e.target.value)} placeholder="Mật khẩu mới (≥ 8 ký tự)"
          autoComplete="new-password" className={`${field} flex-1 min-w-[10rem]`} />
        <button className={btn} type="submit" disabled={!cur || !next}>Đổi mật khẩu</button>
      </form>
      {msg && <p className="text-xs text-green-400">{msg}</p>}
      {err && <p role="alert" className="text-xs text-red-400">{err}</p>}
      <TwoFactor me={me} />
    </section>
  )
}

// TwoFactor turns authenticator-app sign-in on and off. On: scan (or type)
// the key, confirm with a code, keep the recovery codes. Off: password and a
// code, so an unattended open tab cannot remove it.
function TwoFactor({ me }: { me: Me }) {
  const [on, setOn] = useState(!!me.account?.totp_enabled)
  const [setup, setSetup] = useState<{ secret: string; uri: string } | null>(null)
  const [code, setCode] = useState('')
  const [pw, setPw] = useState('')
  const [codes, setCodes] = useState<string[]>([])
  const [err, setErr] = useState('')
  const left = me.recovery_codes_left

  const start = async () => {
    setErr('')
    try { setSetup(await postJSON('/api/2fa/setup', {})) } catch (e: any) { setErr(String(e?.message ?? e)) }
  }
  const enable = async (e: React.FormEvent) => {
    e.preventDefault(); setErr('')
    try {
      const r = await postJSON<{ recovery_codes: string[] }>('/api/2fa/enable', { code })
      setCodes(r.recovery_codes); setOn(true); setSetup(null); setCode('')
    } catch (x: any) { setErr(String(x?.message ?? x)) }
  }
  const disable = async (e: React.FormEvent) => {
    e.preventDefault(); setErr('')
    try {
      await postJSON('/api/2fa/disable', { password: pw, code })
      setOn(false); setPw(''); setCode(''); setCodes([])
    } catch (x: any) { setErr(String(x?.message ?? x)) }
  }

  return (
    <div className="pt-3 mt-1 border-t border-gray-800 space-y-2">
      <div className="flex items-center gap-2">
        <h3 className="text-sm text-gray-200">Xác thực hai lớp</h3>
        <span className={`text-[12px] px-1.5 rounded ${on ? 'bg-green-500/15 text-green-300' : 'bg-gray-700 text-gray-400'}`}>{on ? 'đang bật' : 'đang tắt'}</span>
        {on && left !== undefined && left <= 3 && <span className="text-[12px] text-amber-300">còn {left} mã khôi phục</span>}
      </div>
      {codes.length > 0 && (
        <div className="rounded-md bg-amber-500/10 ring-1 ring-amber-500/30 p-3 text-xs text-amber-100 space-y-1">
          <div>Lưu các mã khôi phục này ở nơi an toàn — mỗi mã dùng được một lần khi mất điện thoại. Chúng chỉ hiện lần này.</div>
          <pre className="font-mono grid grid-cols-2 gap-x-4">{codes.join('\n')}</pre>
        </div>
      )}
      {!on && !setup && (
        <button className={btn} onClick={start}>Bật bằng ứng dụng xác thực</button>
      )}
      {!on && setup && (
        <form onSubmit={enable} className="space-y-2 text-xs text-gray-400">
          <p>Trong Google Authenticator / 1Password / Authy, thêm tài khoản bằng khoá này (hoặc mở link trên điện thoại):</p>
          <code className="block font-mono text-sm text-gray-100 break-all select-all">{setup.secret.match(/.{1,4}/g)?.join(' ')}</code>
          <a href={setup.uri} className="text-indigo-300 hover:text-indigo-200 break-all">{setup.uri.slice(0, 60)}…</a>
          <div className="flex gap-2">
            <input value={code} onChange={e => setCode(e.target.value)} inputMode="numeric" autoComplete="one-time-code"
              placeholder="Mã 6 số" className={`${field} w-32 font-mono`} />
            <button className={btn} type="submit" disabled={code.length < 6}>Xác nhận và bật</button>
          </div>
        </form>
      )}
      {on && (
        <form onSubmit={disable} className="flex flex-wrap gap-2">
          <input type="password" value={pw} onChange={e => setPw(e.target.value)} placeholder="Mật khẩu"
            autoComplete="current-password" className={`${field} flex-1 min-w-[8rem]`} />
          <input value={code} onChange={e => setCode(e.target.value)} placeholder="Mã 6 số / mã khôi phục"
            autoComplete="one-time-code" className={`${field} w-48 font-mono`} />
          <button className={`${btn} text-red-300`} type="submit" disabled={!pw || !code}>Tắt</button>
        </form>
      )}
      {err && <p role="alert" className="text-xs text-red-400">{err}</p>}
    </div>
  )
}

// PlanBox is the workspace's plan and what it uses against it
// (coord/plans.go): members, rooms, bots, this month's AI spend.
function PlanBox({ call }: { call: Call }) {
  const [u, setU] = useState<any>(null)
  useEffect(() => { call('workspace.plan').then(setU).catch(() => setU(null)) }, [call])
  if (!u) return null
  const p = u.plan
  const row = (label: string, used: number, max: number, fmt: (n: number) => string = n => String(n)) => {
    const unlimited = max === -1
    const pct = unlimited || max === 0 ? 0 : Math.min(100, (100 * used) / max)
    const full = !unlimited && max > 0 && used >= max
    if (max === 0) {
      return (
        <div key={label} className="min-w-0 flex justify-between text-xs">
          <span className="text-gray-400">{label}</span><span className="text-gray-500">không có trong gói</span>
        </div>
      )
    }
    return (
      <div key={label} className="min-w-0">
        <div className="flex justify-between text-xs"><span className="text-gray-400">{label}</span>
          <span className={`tabular-nums ${full ? 'text-amber-300' : 'text-gray-300'}`}>{fmt(used)} / {unlimited ? '∞' : fmt(max)}</span></div>
        <div className="mt-1 h-1.5 rounded bg-gray-800 overflow-hidden"><div className={`h-full ${full ? 'bg-amber-400' : 'bg-brand'}`} style={{ width: `${pct}%` }} /></div>
      </div>
    )
  }
  return (
    <section className="rounded-lg ring-1 ring-gray-800 p-4 space-y-3">
      <div className="flex flex-wrap items-center gap-2">
        <h2 className="text-sm font-semibold text-gray-300">Gói {p.name}</h2>
        {u.subscription?.period_end && !String(u.subscription.period_end).startsWith('0001') && (
          <span className="text-[12px] text-gray-500">tới {new Date(u.subscription.period_end).toLocaleDateString()}</span>
        )}
        {p.id !== 'internal' && (
          <a href="/pricing" target="_blank" rel="noreferrer" className="ml-auto text-xs text-indigo-300 hover:underline">Xem các gói · nâng gói ↗</a>
        )}
      </div>
      <div className="grid gap-3 sm:grid-cols-2">
        {row('Thành viên', u.members, p.members)}
        {row('Phòng', u.rooms, p.rooms)}
        {row('Bot', u.bots, p.bots)}
      </div>
      <CreditBox call={call} />
      {p.id === 'free' && <p className="text-[12px] text-gray-500">Chạm giới hạn thì không mất gì, chỉ không thêm được. Nâng gói: liên hệ quản trị viên (thanh toán qua chuyển khoản).</p>}
    </section>
  )
}

const fmtCredit = (n: number) => (Math.abs(n) >= 10 ? Math.round(n) : Math.round(n * 10) / 10).toLocaleString('vi-VN')

// CreditBox is the workspace's AI credit (coord/credits.go): what is left this
// month, what was bought, and the turns that spent it. No model names — the
// router picks those; people see the mode (Nhanh / Tự động / Kỹ / Max).
function CreditBox({ call }: { call: Call }) {
  const [c, setC] = useState<any>(null)
  useEffect(() => { call('workspace.credits', { limit: 20 }).then(setC).catch(() => setC(null)) }, [call])
  if (!c) return null
  const b = c.balance
  const tierLabel: Record<string, string> = { T0: 'Nhanh', T1: 'Tự động', T2: 'Kỹ' }
  return (
    <div className="space-y-2 border-t border-gray-800 pt-3">
      <div className="flex flex-wrap items-baseline gap-x-4 gap-y-1">
        <h3 className="text-xs font-semibold text-gray-300">Credit AI</h3>
        {b.unlimited ? (
          <span className="text-xs text-gray-400">không giới hạn · đã dùng {fmtCredit(b.spent_this_month)} tháng này</span>
        ) : (
          <>
            <span className={`text-lg tabular-nums ${b.total <= 0 ? 'text-red-400' : 'text-gray-100'}`}>{fmtCredit(b.total)}</span>
            <span className="text-xs text-gray-400">còn lại · gói tháng này {fmtCredit(b.included_left)}/{fmtCredit(b.included)} · mua thêm {fmtCredit(b.purchased_left)}</span>
          </>
        )}
      </div>
      <p className="text-[12px] text-gray-500">
        1 credit = 1.000đ. Mỗi lượt trừ theo lượng việc thật (token + {c.sandbox_per_minute} credit mỗi phút máy chạy), tối đa một trần mỗi lượt.
        Gõ <code className="text-gray-400">#nhanh</code>, <code className="text-gray-400">#kỹ</code> hoặc <code className="text-gray-400">#max</code> trong tin nhắn để tự chọn mức; không gõ gì thì hệ thống tự chọn.
      </p>
      {c.turns?.length > 0 && (
        <div className="overflow-x-auto">
          <table className="min-w-full text-xs">
            <thead className="text-[11px] uppercase tracking-wide text-gray-500"><tr><th className="py-1 pr-3 text-left">Lúc</th><th className="py-1 pr-3 text-left">Phòng</th><th className="py-1 pr-3 text-left">Mức</th><th className="py-1 text-right">Credit</th></tr></thead>
            <tbody>
              {c.turns.map((t: any) => (
                <tr key={t.trace_id} className="border-t border-gray-800/70">
                  <td className="py-1 pr-3 text-gray-400 whitespace-nowrap">{new Date(t.at).toLocaleString([], { dateStyle: 'short', timeStyle: 'short' })}</td>
                  <td className="py-1 pr-3 text-gray-300">{c.channels?.[t.channel_id] || (t.channel_id ? t.channel_id : 'chat')}</td>
                  <td className="py-1 pr-3 text-gray-400">{t.kind === 'ask' ? 'Hỏi wiki' : tierLabel[t.tier] || '—'}</td>
                  <td className="py-1 text-right tabular-nums text-gray-200">−{fmtCredit(t.credits)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {c.grants?.length > 0 && (
        <p className="text-[12px] text-gray-500">Đã nạp: {c.grants.map((g: any) => `${g.credits > 0 ? '+' : ''}${fmtCredit(g.credits)} (${g.note || g.kind}, ${new Date(g.created_at).toLocaleDateString()})`).join(' · ')}</p>
      )}
    </div>
  )
}
