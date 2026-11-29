import { useEffect, useState } from 'react'
import App from './App'
import AuthView, { type InvitePreview } from './components/AuthView'
import { postJSON, type AuthConfig, type Me } from './lib/session'

export type { Me } from './lib/session'

/** inviteToken reads /invite/<token> from the address bar. */
function inviteToken(): string {
  const m = /^\/invite\/([A-Za-z0-9_-]+)\/?$/.exec(location.pathname)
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
    history.replaceState(null, '', '/')
  }

  if (me === undefined || config === null || invite === undefined) {
    return <div className="h-full flex items-center justify-center bg-gray-950 text-gray-500 text-sm">Loading...</div>
  }

  if (token) {
    if (inviteErr) {
      return <Notice title="Link mời không dùng được" body={inviteErr} action={me ? 'Về workspace' : 'Đăng nhập'} onAction={() => { location.href = '/' }} />
    }
    if (me && invite) {
      return <JoinCard me={me} invite={invite} token={token} />
    }
    if (!me) {
      return <AuthView config={config} invite={invite} inviteToken={token} onDone={() => { location.href = '/' }} />
    }
  }

  if (me === null) {
    return <AuthView config={config} onDone={m => { setMe(m); history.replaceState(null, '', '/') }} />
  }
  if (me.enabled && !me.account?.workspace_id && !me.account?.platform_admin) {
    return <Notice title="Bạn chưa thuộc workspace nào"
      body="Nhờ quản trị viên của công ty gửi link mời, rồi mở link đó."
      action="Đăng xuất" onAction={logout} />
  }
  return <App me={me} onLogout={me.enabled ? logout : undefined} />
}

function JoinCard({ me, invite, token }: { me: Me; invite: InvitePreview; token: string }) {
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const join = async () => {
    setBusy(true); setErr('')
    try {
      await postJSON('/api/invite/accept', { token })
      location.href = '/'
    } catch (e: any) {
      setErr(String(e?.message ?? e)); setBusy(false)
    }
  }
  if (invite.already_in) {
    return <Notice title={`Bạn đã ở trong ${invite.workspace}`} body="Không cần dùng link này nữa."
      action="Mở workspace" onAction={async () => {
        await postJSON('/api/workspace/switch', { workspace_id: invite.workspace_id }).catch(() => {})
        location.href = '/'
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
          className="w-full py-2 bg-blue-600 hover:bg-blue-500 disabled:opacity-50 rounded-md text-sm font-medium">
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
