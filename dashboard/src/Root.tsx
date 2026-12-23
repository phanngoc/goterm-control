import { useEffect, useState } from 'react'
import App from './App'
import AuthView, { type InvitePreview } from './components/AuthView'
import { postJSON, type AuthConfig, type Me } from './lib/session'

export type { Me } from './lib/session'

/** resetToken reads /reset/<token>. */
function resetToken(): string {
  const m = /^(?:\/app)?\/reset\/([A-Za-z0-9_-]+)\/?$/.exec(location.pathname)
  return m ? m[1] : ''
}

/** inviteToken reads /invite/<token> from the address bar. */
function inviteToken(): string {
  const m = /^(?:\/app)?\/invite\/([A-Za-z0-9_-]+)\/?$/.exec(location.pathname)
  return m ? m[1] : ''
}

// Root gates the whole app behind /api/me: the WebSocket only connects (App
// only mounts) once there is a valid login session — or when the gateway
// reports auth is disabled (local-only setups).
//
// An invite link (/invite/<token>) is handled here too, signed in or not:
// signed out, it is the sign-up screen for that workspace; signed in, a Join
// button.
export default function Root() {
  const [me, setMe] = useState<Me | null | undefined>(undefined)
  const [config, setConfig] = useState<AuthConfig | null>(null)
  const token = inviteToken()
  const [invite, setInvite] = useState<InvitePreview | null | undefined>(token ? undefined : null)
  const [inviteErr, setInviteErr] = useState('')

  useEffect(() => {
    fetch('/api/me')
      .then(async r => setMe(r.ok ? await r.json() : null))
      .catch(() => setMe(null))
    fetch('/api/auth/config')
      .then(async r => setConfig(r.ok ? await r.json() : { enabled: true, signup: 'closed', bootstrap: false, accounts: false }))
      .catch(() => setConfig({ enabled: true, signup: 'closed', bootstrap: false, accounts: false }))
    if (token) {
      fetch(`/api/invite?token=${encodeURIComponent(token)}`)
        .then(async r => {
          const d = await r.json().catch(() => ({}))
          if (r.ok) setInvite(d)
          else { setInvite(null); setInviteErr(d?.error || 'Link mời không hợp lệ') }
        })
        .catch(() => { setInvite(null); setInviteErr('Không kết nối được máy chủ') })
    }
  }, [token])

  const logout = async () => {
    try { await fetch('/api/logout', { method: 'POST' }) } catch {}
    setMe(null)
    history.replaceState(null, '', '/app/')
  }

  if (me === undefined || config === null || invite === undefined) {
    return <div className="h-full flex items-center justify-center bg-gray-950 text-gray-500 text-sm">Loading...</div>
  }

  const reset = resetToken()
  if (reset) {
    return <ResetView token={reset} />
  }

  if (token) {
    if (inviteErr) {
      return <Notice title="Link mời không dùng được" body={inviteErr} action={me ? 'Về workspace' : 'Đăng nhập'} onAction={() => { location.href = '/app/' }} />
    }
    if (me && invite) {
      return <JoinCard me={me} invite={invite} token={token} />
    }
    if (!me) {
      return <AuthView config={config} invite={invite} inviteToken={token} onDone={() => { location.href = '/app/' }} />
    }
  }

  if (me === null) {
    // The landing page's buttons land on /app/signup and /app/login.
    const wantsSignup = /^\/app\/signup\/?$/.test(location.pathname)
    return <AuthView config={config} initialMode={wantsSignup ? 'signup' : 'signin'}
      onDone={m => {
        setMe(m)
        if (!m.account?.workspace_id) history.replaceState(null, '', '/app/new-workspace' + location.search)
        // A link to a task or a room asked for a login on the way: stay on it.
        else if (/^\/app\/(login|signup)\/?$/.test(location.pathname)) history.replaceState(null, '', '/app/')
      }} />
  }
  if (me.enabled && !me.account?.workspace_id && !me.account?.platform_admin && config.self_serve) {
    // Signed up, no workspace yet: the next step is making one.
    return <NewWorkspace me={me} onDone={m => { setMe(m); history.replaceState(null, '', '/app/') }} onLogout={logout} />
  }
  if (me.enabled && !me.account?.workspace_id && !me.account?.platform_admin) {
    return <Notice title="Tài khoản đang chờ duyệt"
      body={`Tài khoản ${me.account?.email || '@' + (me.account?.username ?? '')} đã được tạo nhưng chưa thuộc workspace nào. Quản trị viên sẽ duyệt bạn vào workspace; sau đó tải lại trang này. Có link mời thì mở link đó cũng được.`}

      action="Đăng xuất" onAction={logout} />
  }
  return <App me={me} onLogout={me.enabled ? logout : undefined} />
}

/** NewWorkspace is the step after signing up: a workspace of your own, on
 *  Free, with you as its owner. It has no bots — those are the operator's to
 *  give (coord/plans.go). */
function NewWorkspace({ me, onDone, onLogout }: { me: Me; onDone: (m: Me) => void; onLogout: () => void }) {
  const wanted = new URLSearchParams(location.search).get('plan') ?? ''
  const [name, setName] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const create = async (e: React.FormEvent) => {
    e.preventDefault()
    setBusy(true); setErr('')
    try {
      const slug = name.normalize('NFD').replace(/[̀-ͯ]/g, '').replace(/đ/gi, 'd').toLowerCase()
        .replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 40)
      onDone(await postJSON<Me>('/api/workspaces', { name: name.trim(), slug }))
    } catch (x: any) { setErr(String(x?.message ?? x)); setBusy(false) }
  }
  return (
    <div className="h-full overflow-y-auto flex items-center justify-center bg-gray-950 text-gray-100 p-4">
      <form onSubmit={create} className="w-full max-w-sm p-8 bg-gray-900 rounded-xl border border-gray-800 space-y-4">
        <div className="text-center space-y-1">
          <div className="text-xs uppercase tracking-widest text-gray-500">BomClaw</div>
          <h1 className="text-xl font-semibold tracking-tight">Tạo workspace</h1>
          <p className="text-sm text-gray-400">Chào {me.account?.display_name || me.account?.username}. Workspace là nơi công ty hoặc nhóm của bạn làm việc: mời người, tạo phòng cho từng dự án.</p>
        </div>
        <input id="ws-name" autoFocus value={name} onChange={e => setName(e.target.value)} placeholder="Tên công ty / nhóm (vd. Acme)"
          className="w-full px-3 py-2 bg-gray-800 border border-gray-700 rounded-md text-sm focus:outline-none focus:border-indigo-500" />
        <p className="text-[12px] text-gray-500">
          Bắt đầu ở gói <b>Free</b>: 5 thành viên, 3 phòng.{wanted && wanted !== 'free' ? ` Bạn chọn gói ${wanted} — sau khi tạo, liên hệ quản trị viên để kích hoạt.` : ''}
        </p>
        {err && <p role="alert" className="text-sm text-red-400">{err}</p>}
        <button type="submit" disabled={busy || !name.trim()}
          className="w-full py-2 bg-brand hover:bg-brand-hover disabled:opacity-50 rounded-md text-sm font-medium">{busy ? 'Đang tạo…' : 'Tạo workspace'}</button>
        <button type="button" onClick={onLogout} className="block w-full text-center text-xs text-gray-500 hover:text-gray-300">Đăng xuất</button>
      </form>
    </div>
  )
}

function JoinCard({ me, invite, token }: { me: Me; invite: InvitePreview; token: string }) {
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const join = async () => {
    setBusy(true); setErr('')
    try {
      await postJSON('/api/invite/accept', { token })
      location.href = '/app/'
    } catch (e: any) {
      setErr(String(e?.message ?? e)); setBusy(false)
    }
  }
  if (invite.already_in) {
    return <Notice title={`Bạn đã ở trong ${invite.workspace}`} body="Không cần dùng link này nữa."
      action="Mở workspace" onAction={async () => {
        await postJSON('/api/workspace/switch', { workspace_id: invite.workspace_id }).catch(() => {})
        location.href = '/app/'
      }} />
  }
  return (
    <div className="h-full flex items-center justify-center bg-gray-950 text-gray-100 p-4">
      <div className="w-full max-w-sm p-8 bg-gray-900 rounded-xl border border-gray-800 space-y-4 text-center">
        <div className="text-xs uppercase tracking-widest text-gray-500">Lời mời</div>
        <h1 className="text-xl font-semibold">{invite.workspace}</h1>
        <p className="text-sm text-gray-400">
          {invite.invited_by || 'Một quản trị viên'} mời bạn tham gia với vai trò <b>{invite.role}</b>.
          Bạn đang đăng nhập là <b>@{me.account?.username}</b>.
        </p>
        {err && <p role="alert" className="text-sm text-red-400">{err}</p>}
        <button onClick={join} disabled={busy}
          className="w-full py-2 bg-brand hover:bg-brand-hover disabled:opacity-50 rounded-md text-sm font-medium">
          {busy ? 'Đang tham gia…' : `Tham gia ${invite.workspace}`}
        </button>
        <a href="/" className="block text-xs text-gray-500 hover:text-gray-300">Để sau</a>
      </div>
    </div>
  )
}

function Notice({ title, body, action, onAction }: { title: string; body: string; action: string; onAction: () => void }) {
  return (
    <div className="h-full flex items-center justify-center bg-gray-950 text-gray-100 p-4">
      <div className="w-full max-w-sm p-8 bg-gray-900 rounded-xl border border-gray-800 space-y-3 text-center">
        <h1 className="text-lg font-semibold">{title}</h1>
        <p className="text-sm text-gray-400">{body}</p>
        <button onClick={onAction} className="mt-2 px-4 py-2 bg-gray-800 hover:bg-gray-700 rounded-md text-sm">{action}</button>
      </div>
    </div>
  )
}

// ResetView sets a new password from an emailed (or operator-made) link, and
// signs in with it.
function ResetView({ token }: { token: string }) {
  const [pw, setPw] = useState('')
  const [pw2, setPw2] = useState('')
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (pw !== pw2) { setErr('Hai mật khẩu không khớp'); return }
    setBusy(true); setErr('')
    try {
      const r = await postJSON<any>('/api/password/reset', { token, new: pw })
      // With two-factor on, the new password still needs the code at sign-in.
      location.href = r?.totp_required ? '/?notice=' + encodeURIComponent('Đã đặt mật khẩu mới — đăng nhập kèm mã xác thực') : '/'
    } catch (x: any) {
      setErr(String(x?.message ?? x)); setBusy(false)
    }
  }
  const field = 'w-full px-3 py-2 bg-gray-800 rounded-md border border-gray-700 focus:border-gray-500 focus:outline-none text-sm'
  return (
    <div className="h-full flex items-center justify-center bg-gray-950 text-gray-100 p-4">
      <form onSubmit={submit} className="w-full max-w-sm p-8 bg-gray-900 rounded-xl border border-gray-800 space-y-4">
        <div className="text-center space-y-1">
          <div className="text-xs uppercase tracking-widest text-gray-500">BomClaw</div>
          <h1 className="text-xl font-semibold">Đặt mật khẩu mới</h1>
          <p className="text-sm text-gray-400">Mọi phiên đăng nhập cũ của tài khoản sẽ bị đăng xuất.</p>
        </div>
        <input autoFocus type="password" value={pw} onChange={e => setPw(e.target.value)}
          placeholder="Mật khẩu mới (ít nhất 8 ký tự)" autoComplete="new-password" className={field} />
        <input type="password" value={pw2} onChange={e => setPw2(e.target.value)}
          placeholder="Nhập lại mật khẩu" autoComplete="new-password" className={field} />
        {err && <p role="alert" className="text-sm text-red-400">{err}</p>}
        <button type="submit" disabled={busy || !pw || !pw2}
          className="w-full py-2 bg-brand hover:bg-brand-hover disabled:opacity-50 rounded-md text-sm font-medium">
          {busy ? 'Đang lưu…' : 'Đặt mật khẩu và đăng nhập'}
        </button>
        <a href="/" className="block text-center text-xs text-gray-500 hover:text-gray-300">Về trang đăng nhập</a>
      </form>
    </div>
  )
}
