import { Fragment, useCallback, useEffect, useMemo, useState } from 'react'

type Call = (method: string, params?: any) => Promise<any>

// Who may do what, machine-wide: the superadmin's page (gateway/channelmanage.go).
//
//   Thành viên — every account: its workspaces and roles, the rooms it
//                manages, superadmin on/off, and disabling it.
//   Phòng      — every room, archived ones too: its managers, read-only,
//                archive, and who is in it.
//
// A room's managers run their own room from inside it; this page is where the
// superadmin sees and changes all of them at once.

interface Workspace { id: string; name: string; role: string }
interface Account {
  id: string
  username: string
  email?: string
  display_name: string
  platform_admin: boolean
  disabled?: boolean
  created_at: string
  workspaces: Workspace[]
  manages: string[]
}
interface Member { kind: 'agent' | 'user'; id: string; role?: string; joined_at: string }
interface Channel {
  id: string
  name: string
  kind: 'channel' | 'dm'
  purpose?: string
  workspace_id: string
  archived_at?: string
  read_only: boolean
  created_by: string
  members: Member[]
}

const isArchived = (c: Channel) => !!c.archived_at && !c.archived_at.startsWith('0001')

export default function AccessPane({ call, meID }: { call: Call; meID: string }) {
  const [tab, setTab] = useState<'members' | 'channels' | 'workspaces'>('members')
  const [accounts, setAccounts] = useState<Account[]>([])
  const [channels, setChannels] = useState<Channel[]>([])
  const [err, setErr] = useState<string | null>(null)
  const [busy, setBusy] = useState('')
  const [allWS, setAllWS] = useState<{ id: string; name: string }[]>([])

  const load = useCallback(async () => {
    try {
      const [a, c, w] = await Promise.all([call('admin.accounts'), call('admin.channels'), call('workspaces.list').catch(() => [])])
      setAccounts(a || []); setChannels(c || []); setAllWS(w || []); setErr(null)
    } catch (e: any) { setErr(String(e?.message ?? e)) }
  }, [call])
  useEffect(() => { load() }, [load])

  const act = async (key: string, method: string, params: any) => {
    setBusy(key)
    try { await call(method, params); await load() } catch (e: any) { setErr(String(e?.message ?? e)) } finally { setBusy('') }
  }

  const names = useMemo(() => {
    const m = new Map<string, string>()
    for (const a of accounts) m.set(a.id, a.display_name || a.username)
    return m
  }, [accounts])
  const wsNames = useMemo(() => {
    const m = new Map<string, string>()
    for (const a of accounts) for (const w of a.workspaces) m.set(w.id, w.name)
    return m
  }, [accounts])
  const roomName = (id: string) => channels.find(c => c.id === id)?.name ?? id

  return (
    <div className="h-full overflow-y-auto p-4 sm:p-6 space-y-5">
      <div className="flex flex-wrap items-center gap-3">
        <h2 className="text-lg font-semibold text-gray-100 max-md:hidden">Phân quyền</h2>
        <div className="flex rounded-md ring-1 ring-gray-700 overflow-hidden text-xs">
          <button onClick={() => setTab('members')} className={`px-3 py-1 ${tab === 'members' ? 'bg-gray-100 text-gray-900' : 'text-gray-300 hover:bg-gray-800'}`}>Thành viên · {accounts.length}</button>
          <button onClick={() => setTab('channels')} className={`px-3 py-1 ${tab === 'channels' ? 'bg-gray-100 text-gray-900' : 'text-gray-300 hover:bg-gray-800'}`}>Phòng · {channels.filter(c => c.kind === 'channel').length}</button>
          <button onClick={() => setTab('workspaces')} className={`px-3 py-1 ${tab === 'workspaces' ? 'bg-gray-100 text-gray-900' : 'text-gray-300 hover:bg-gray-800'}`}>Workspace · gói</button>
        </div>
        <span className="text-xs text-gray-500">Chỉ superadmin thấy trang này. Manager của một phòng tự quản lý phòng đó ngay trong phòng.</span>
      </div>
      {err && <div className="rounded bg-red-950/60 px-3 py-2 text-sm text-red-200">{err} <button onClick={() => setErr(null)} className="ml-2 underline">ẩn</button></div>}

      {tab === 'workspaces' ? (
        <WorkspacesTable call={call} busy={busy} act={act} />
      ) : tab === 'members' ? (
        <div className="overflow-x-auto rounded-lg ring-1 ring-gray-800">
          <table className="min-w-full text-sm">
            <thead className="bg-gray-900/80 text-[12px] uppercase tracking-wide text-gray-400">
              <tr>{['Người', 'Workspace · vai trò', 'Quản lý phòng', 'Superadmin', 'Trạng thái'].map(h => <th key={h} className="px-3 py-2 text-left whitespace-nowrap">{h}</th>)}</tr>
            </thead>
            <tbody>
              {accounts.map(a => (
                <tr key={a.id} className={`border-t border-gray-800 ${a.disabled ? 'opacity-50' : ''}`}>
                  <td className="px-3 py-2">
                    <div className="text-gray-100">{a.display_name || a.username}{a.id === meID && <span className="ml-1 text-[11px] text-gray-500">(bạn)</span>}</div>
                    <div className="text-[12px] text-gray-500">@{a.username}{a.email ? ` · ${a.email}` : ''}</div>
                  </td>
                  <td className="px-3 py-2">
                    {a.workspaces.length === 0 && !a.platform_admin && !a.disabled && (
                      <Approve id={a.id} workspaces={allWS} busy={busy !== ''}
                        onApprove={(ws, role) => act(`ap:${a.id}`, 'admin.add_to_workspace', { account_id: a.id, workspace_id: ws, role })} />
                    )}
                    <div className="flex flex-wrap gap-1">
                      {a.workspaces.length === 0 && a.platform_admin && <span className="text-xs text-gray-600">—</span>}
                      {a.workspaces.map(w => (
                        <span key={w.id} className="rounded px-1.5 py-0.5 text-[12px] ring-1 ring-gray-700 text-gray-300">{w.name} · <span className={w.role === 'owner' ? 'text-amber-300' : w.role === 'admin' ? 'text-indigo-300' : 'text-gray-400'}>{w.role}</span></span>
                      ))}
                    </div>
                  </td>
                  <td className="px-3 py-2">
                    <div className="flex flex-wrap gap-1">
                      {a.manages.length === 0 && <span className="text-xs text-gray-600">—</span>}
                      {a.manages.map(id => <span key={id} className="rounded bg-emerald-500/10 px-1.5 py-0.5 text-[12px] text-emerald-300">#{roomName(id)}</span>)}
                    </div>
                  </td>
                  <td className="px-3 py-2">
                    <Toggle on={a.platform_admin} disabled={busy !== '' || a.id === meID || a.id === 'owner'}
                      title={a.id === meID || a.id === 'owner' ? 'Không tự gỡ superadmin của mình hay của tài khoản đầu tiên' : 'Superadmin: toàn quyền máy (terminal, secrets, mọi workspace)'}
                      onChange={v => act(`sa:${a.id}`, 'admin.account_update', { id: a.id, platform_admin: v })} />
                  </td>
                  <td className="px-3 py-2">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <button disabled={busy !== '' || a.id === meID || a.id === 'owner'}
                        onClick={() => act(`dis:${a.id}`, 'admin.account_update', { id: a.id, disabled: !a.disabled })}
                        className={`rounded px-2 py-0.5 text-xs ring-1 disabled:opacity-40 ${a.disabled ? 'text-emerald-300 ring-emerald-500/40 hover:bg-emerald-500/10' : 'text-red-300 ring-red-500/40 hover:bg-red-500/10'}`}>
                        {a.disabled ? 'Bật lại' : 'Vô hiệu hoá'}
                      </button>
                      <DeleteButton
                        disabled={busy !== '' || a.id === meID || a.id === 'owner' || a.platform_admin}
                        why={a.id === meID || a.id === 'owner' ? 'Không xoá tài khoản của chính mình hay tài khoản đầu tiên'
                          : a.platform_admin ? 'Gỡ superadmin trước khi xoá' : `Xoá ${a.username}: tin nhắn và task của họ vẫn được giữ`}
                        onDelete={() => act(`del:${a.id}`, 'admin.account_delete', { id: a.id })} />
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <ChannelsTable channels={channels} names={names} wsNames={wsNames} busy={busy} act={act} />
      )}
    </div>
  )
}

function ChannelsTable({ channels, names, wsNames, busy, act }: {
  channels: Channel[]; names: Map<string, string>; wsNames: Map<string, string>; busy: string
  act: (key: string, method: string, params: any) => Promise<void>
}) {
  const [open, setOpen] = useState('')
  const [adding, setAdding] = useState('')
  const [showArchived, setShowArchived] = useState(false)
  const rooms = channels.filter(c => c.kind === 'channel' && (showArchived || !isArchived(c)))
  const who = (m: Member) => m.kind === 'agent' ? `${m.id} (bot)` : (names.get(m.id) ?? m.id)

  return (
    <div className="space-y-2">
      <label className="flex items-center gap-2 text-xs text-gray-400">
        <input type="checkbox" checked={showArchived} onChange={e => setShowArchived(e.target.checked)} /> Hiện cả phòng đã archive
      </label>
      <div className="overflow-x-auto rounded-lg ring-1 ring-gray-800">
        <table className="min-w-full text-sm">
          <thead className="bg-gray-900/80 text-[12px] uppercase tracking-wide text-gray-400">
            <tr>{['Phòng', 'Workspace', 'Manager', 'Thành viên', 'Read-only', 'Archive'].map(h => <th key={h} className="px-3 py-2 text-left whitespace-nowrap">{h}</th>)}</tr>
          </thead>
          <tbody>
            {rooms.map(c => {
              const managers = c.members.filter(m => m.kind === 'user' && m.role === 'manager')
              const isOpen = open === c.id
              return (
                <Fragment key={c.id}>
                  <tr className={`border-t border-gray-800 ${isArchived(c) ? 'opacity-50' : ''}`}>
                    <td className="px-3 py-2">
                      <button onClick={() => setOpen(isOpen ? '' : c.id)} className="text-left">
                        <span className="mr-1 text-gray-500">{isOpen ? '▾' : '▸'}</span>
                        <span className="text-gray-100">#{c.name}</span>
                      </button>
                      {c.purpose && <div className="ml-4 max-w-xs truncate text-[12px] text-gray-500">{c.purpose}</div>}
                    </td>
                    <td className="px-3 py-2 text-xs text-gray-400">{wsNames.get(c.workspace_id) ?? c.workspace_id}</td>
                    <td className="px-3 py-2">
                      <div className="flex flex-wrap gap-1">
                        {managers.length === 0 && <span className="text-xs text-gray-600">chỉ admin workspace</span>}
                        {managers.map(m => <span key={m.id} className="rounded bg-emerald-500/10 px-1.5 py-0.5 text-[12px] text-emerald-300">{who(m)}</span>)}
                      </div>
                    </td>
                    <td className="px-3 py-2 text-xs text-gray-400 tabular-nums">{c.members.filter(m => m.kind === 'user').length} người · {c.members.filter(m => m.kind === 'agent').length} bot</td>
                    <td className="px-3 py-2"><Toggle on={c.read_only} disabled={busy !== '' || isArchived(c)} title="Read-only: chỉ manager, admin workspace và bot được nhắn" onChange={v => act(`ro:${c.id}`, 'channels.set_read_only', { channel_id: c.id, read_only: v })} /></td>
                    <td className="px-3 py-2">
                      <button disabled={busy !== ''} onClick={() => act(`ar:${c.id}`, 'channels.archive', { channel_id: c.id, archived: !isArchived(c) })}
                        className="rounded px-2 py-0.5 text-xs text-gray-300 ring-1 ring-gray-700 hover:bg-gray-800 disabled:opacity-40">
                        {isArchived(c) ? 'Mở lại' : 'Archive'}
                      </button>
                    </td>
                  </tr>
                  {isOpen && (
                    <tr className="bg-gray-950/60">
                      <td colSpan={6} className="px-3 py-3">
                        <ul className="space-y-1">
                          {c.members.map(m => (
                            <li key={`${m.kind}:${m.id}`} className="flex items-center gap-2 text-xs">
                              <span className="min-w-0 flex-1 truncate text-gray-200">{who(m)}</span>
                              {m.kind === 'user' && (m.role === 'manager'
                                ? <button disabled={busy !== ''} onClick={() => act(`rl:${c.id}:${m.id}`, 'channels.set_role', { channel_id: c.id, member: m.id, role: '' })} className="rounded px-2 py-0.5 text-emerald-300 ring-1 ring-emerald-500/40 hover:bg-emerald-500/10">Manager ✓ · gỡ</button>
                                : <button disabled={busy !== ''} onClick={() => act(`rl:${c.id}:${m.id}`, 'channels.set_role', { channel_id: c.id, member: m.id, role: 'manager' })} className="rounded px-2 py-0.5 text-gray-300 ring-1 ring-gray-700 hover:bg-gray-800">Cho làm manager</button>)}
                            </li>
                          ))}
                        </ul>
                        <form className="mt-3 flex gap-2" onSubmit={e => {
                          e.preventDefault()
                          const v = adding.trim()
                          if (v) act(`add:${c.id}`, 'channels.add_member', { channel_id: c.id, member: v }).then(() => setAdding(''))
                        }}>
                          <input id={`add-${c.id}`} value={adding} onChange={e => setAdding(e.target.value)} placeholder="username, email đăng nhập hoặc id bot (vd bomclaw2)"
                            className="h-7 w-80 max-w-full rounded bg-gray-900 px-2 text-xs text-gray-100 ring-1 ring-gray-700 outline-none" />
                          <button type="submit" disabled={busy !== '' || !adding.trim()} className="rounded bg-brand px-3 text-xs text-white disabled:opacity-40">Thêm vào phòng</button>
                        </form>
                      </td>
                    </tr>
                  )}
                </Fragment>
              )
            })}
          </tbody>
        </table>
      </div>
    </div>
  )
}

// DeleteButton asks twice: a deleted account does not come back. What the
// person said and did stays, under their old id.
function DeleteButton({ disabled, why, onDelete }: { disabled: boolean; why: string; onDelete: () => void }) {
  const [armed, setArmed] = useState(false)
  useEffect(() => {
    if (!armed) return
    const t = setTimeout(() => setArmed(false), 5000)
    return () => clearTimeout(t)
  }, [armed])
  return armed ? (
    <button onClick={() => { setArmed(false); onDelete() }}
      className="rounded bg-red-600 px-2 py-0.5 text-xs text-white hover:bg-red-500">Xác nhận xoá</button>
  ) : (
    <button disabled={disabled} title={why} onClick={() => setArmed(true)}
      className="rounded px-2 py-0.5 text-xs text-gray-400 ring-1 ring-gray-700 hover:text-red-300 hover:ring-red-500/40 disabled:opacity-40">Xoá</button>
  )
}

// Approve is how an account that signed up with its email alone gets into a
// workspace: until then it reaches no room and no bot.
function Approve({ id, workspaces, busy, onApprove }: {
  id: string; workspaces: { id: string; name: string }[]; busy: boolean
  onApprove: (workspaceID: string, role: string) => void
}) {
  const [ws, setWs] = useState(workspaces[0]?.id ?? '')
  const [role, setRole] = useState('member')
  useEffect(() => { if (!ws && workspaces[0]) setWs(workspaces[0].id) }, [workspaces, ws])
  return (
    <div className="mb-1 flex flex-wrap items-center gap-1.5">
      <span className="rounded bg-amber-500/15 px-1.5 py-0.5 text-[12px] text-amber-300">Chờ duyệt</span>
      <select id={`ap-ws-${id}`} value={ws} onChange={e => setWs(e.target.value)} aria-label="Workspace"
        className="h-6 rounded bg-gray-900 px-1 text-[12px] text-gray-200 ring-1 ring-gray-700">
        {workspaces.map(w => <option key={w.id} value={w.id}>{w.name}</option>)}
      </select>
      <select id={`ap-role-${id}`} value={role} onChange={e => setRole(e.target.value)} aria-label="Vai trò"
        className="h-6 rounded bg-gray-900 px-1 text-[12px] text-gray-200 ring-1 ring-gray-700">
        <option value="member">member</option>
        <option value="admin">admin</option>
      </select>
      <button disabled={busy || !ws} onClick={() => onApprove(ws, role)}
        className="rounded bg-emerald-600 px-2 py-0.5 text-[12px] text-white disabled:opacity-40">Duyệt</button>
    </div>
  )
}

const PLAN_IDS = ['free', 'pro', 'team', 'business', 'internal']

// GrantCredits records a credit pack the workspace bought (coord/credits.go).
function GrantCredits({ ws, busy, act, done }: { ws: string; busy: string; act: (key: string, method: string, params: any) => Promise<void>; done: () => void }) {
  const [n, setN] = useState('')
  return (
    <span className="ml-2 inline-flex items-center gap-1">
      <input id={`credit-${ws}`} value={n} onChange={e => setN(e.target.value.replace(/[^0-9]/g, ''))} placeholder="+credit"
        className="h-6 w-16 rounded bg-gray-900 px-1 text-xs text-gray-100 ring-1 ring-gray-700" />
      <button disabled={busy !== '' || !n} onClick={() => act(`credit:${ws}`, 'admin.grant_credits', { workspace_id: ws, credits: Number(n), kind: 'purchase' }).then(() => { setN(''); done() })}
        className="rounded bg-emerald-700 px-1.5 py-0.5 text-[12px] text-white disabled:opacity-40">Nạp</button>
    </span>
  )
}

// WorkspacesTable is every workspace's plan and usage, and the manual plan
// assignment that stands in for a payment provider (coord/plans.go).
function WorkspacesTable({ call, busy, act }: { call: Call; busy: string; act: (key: string, method: string, params: any) => Promise<void> }) {
  const [rows, setRows] = useState<any[]>([])
  const [edit, setEdit] = useState<Record<string, { plan: string; end: string }>>({})
  const load = useCallback(async () => { try { setRows(await call('admin.workspaces') || []) } catch { /* shown by the page */ } }, [call])
  useEffect(() => { load() }, [load])
  const cap = (n: number) => n === -1 ? '∞' : String(n)
  return (
    <div className="overflow-x-auto rounded-lg ring-1 ring-gray-800">
      <table className="min-w-full text-sm">
        <thead className="bg-gray-900/80 text-[12px] uppercase tracking-wide text-gray-400">
          <tr>{['Workspace', 'Thành viên', 'Phòng', 'Bot', 'Credit AI', 'Gói', 'Hết hạn', ''].map(h => <th key={h} className="px-3 py-2 text-left whitespace-nowrap">{h}</th>)}</tr>
        </thead>
        <tbody>
          {rows.map(w => {
            const u = w.usage, p = u.plan
            const end0 = u.subscription.period_end && !String(u.subscription.period_end).startsWith('0001') ? String(u.subscription.period_end).slice(0, 10) : ''
            const e = edit[w.id] ?? { plan: u.subscription.plan, end: end0 }
            const set = (v: Partial<{ plan: string; end: string }>) => setEdit({ ...edit, [w.id]: { ...e, ...v } })
            const over = (used: number, max: number) => max !== -1 && used >= max ? 'text-amber-300' : 'text-gray-300'
            return (
              <tr key={w.id} className="border-t border-gray-800">
                <td className="px-3 py-2"><div className="text-gray-100">{w.name}</div><div className="text-[12px] text-gray-500">{w.slug}</div></td>
                <td className={`px-3 py-2 tabular-nums ${over(u.members, p.members)}`}>{u.members}/{cap(p.members)}</td>
                <td className={`px-3 py-2 tabular-nums ${over(u.rooms, p.rooms)}`}>{u.rooms}/{cap(p.rooms)}</td>
                <td className="px-3 py-2 tabular-nums text-gray-300">{u.bots}/{cap(p.bots)}</td>
                <td className="px-3 py-2 tabular-nums text-gray-300 whitespace-nowrap">
                  {u.credits?.unlimited ? <span title="chi phí API tương đương tháng này">∞ · ${u.ai_usd_this_month.toFixed(2)}</span>
                    : <span className={u.credits?.total <= 0 ? 'text-red-300' : ''}>{Math.round(u.credits?.total ?? 0)} còn</span>}
                  {!u.credits?.unlimited && <GrantCredits ws={w.id} busy={busy} act={act} done={load} />}
                </td>
                <td className="px-3 py-2">
                  <select id={`plan-${w.id}`} value={e.plan} onChange={ev => set({ plan: ev.target.value })} className="h-7 rounded bg-gray-900 px-1 text-xs text-gray-100 ring-1 ring-gray-700">
                    {PLAN_IDS.map(id => <option key={id} value={id}>{id}</option>)}
                  </select>
                </td>
                <td className="px-3 py-2"><input id={`end-${w.id}`} type="date" value={e.end} onChange={ev => set({ end: ev.target.value })} className="h-7 rounded bg-gray-900 px-1 text-xs text-gray-100 ring-1 ring-gray-700" /></td>
                <td className="px-3 py-2">
                  <div className="flex items-center gap-1.5">
                    <button disabled={busy !== ''} onClick={() => act(`plan:${w.id}`, 'admin.set_plan', { workspace_id: w.id, plan: e.plan, period_end: e.end }).then(load)}
                      className="rounded bg-brand px-2 py-0.5 text-xs text-white disabled:opacity-40">Lưu</button>
                    {w.id !== 'w_default' && (
                      <DeleteButton disabled={busy !== ''} why={`Xoá workspace ${w.name} cùng các phòng, tin nhắn và wiki của nó. Tài khoản vẫn giữ.`}
                        onDelete={() => act(`delws:${w.id}`, 'admin.workspace_delete', { workspace_id: w.id }).then(load)} />
                    )}
                  </div>
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
      <p className="px-3 py-2 text-[12px] text-gray-500 border-t border-gray-800">Gán gói và nạp credit tay sau khi khách chuyển khoản (1 credit = 1.000đ). Để trống "Hết hạn" là không hết hạn; quá hạn thì workspace tự về Free (không mất dữ liệu).</p>
    </div>
  )
}

function Toggle(
{ on, onChange, disabled, title }: { on: boolean; onChange: (v: boolean) => void; disabled?: boolean; title?: string }) {
  return (
    <button role="switch" aria-checked={on} disabled={disabled} title={title} onClick={() => onChange(!on)}
      className={`relative inline-flex h-5 w-9 items-center rounded-full transition-colors disabled:opacity-40 ${on ? 'bg-emerald-500' : 'bg-gray-700'}`}>
      <span className={`inline-block h-4 w-4 rounded-full bg-white transition-transform ${on ? 'translate-x-4' : 'translate-x-0.5'}`} />
    </button>
  )
}
