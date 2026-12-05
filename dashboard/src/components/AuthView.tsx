import { useEffect, useState } from 'react'
import { APIError, postJSON, type AuthConfig, type Me } from '../lib/session'

export interface InvitePreview {
  workspace: string
  slug: string
  role: string
  email?: string
  invited_by: string
  expires_at: string
  signup_open: boolean
  already_in?: boolean
  workspace_id: string
}

/** slugify mirrors coord.WorkspaceSlug closely enough to preview an address. */
export function slugify(s: string): string {
  return s.toLowerCase().normalize('NFD').replace(/[̀-ͯ]/g, '').replace(/đ/g, 'd')
    .replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 40)
}

const input = 'w-full px-3 py-2 bg-gray-800 rounded-md border border-gray-700 focus:border-gray-500 focus:outline-none text-sm'

// Sign in, or create an account — Slack's front door.
//
// Three ways in:
//  - bootstrap: nobody has an account yet, so this one becomes the operator
//    and names the workspace the machine already has;
//  - an invite link: the account joins the workspace that sent it;
//  - open signup: the account starts a workspace of its own.
export default function AuthView({ config, invite, inviteToken, onDone, initialMode }: {
  initialMode?: 'signin' | 'signup'
  config: AuthConfig
  invite?: InvitePreview | null
  inviteToken?: string
  onDone: (me: Me) => void
}) {
  // Signing up with an email alone: no invite, no workspace of your own —
  // the account waits for the superadmin to approve it into one.
  const byEmail = !config.bootstrap && !inviteToken && config.signup !== 'open' && !!config.email_signup
  const canSignup = config.accounts && (config.bootstrap || byEmail || (inviteToken ? config.signup !== 'closed' : config.signup === 'open'))
  const [mode, setMode] = useState<'signin' | 'signup' | 'forgot'>(config.bootstrap || (canSignup && (inviteToken || initialMode === 'signup')) ? 'signup' : 'signin')
  const [login, setLogin] = useState('')
  const [password, setPassword] = useState('')
  const [displayName, setDisplayName] = useState('')
  const [username, setUsername] = useState('')
  const [email, setEmail] = useState(invite?.email ?? '')
  const [wsName, setWsName] = useState('')
  const [wsSlug, setWsSlug] = useState('')
  const [slugTouched, setSlugTouched] = useState(false)
  // A Google sign-in that bounced comes back as ?sso_error=…
  const [error, setError] = useState(() => new URLSearchParams(location.search).get('sso_error') ?? '')
  // Password accepted, second factor owed: the code box appears.
  const [needCode, setNeedCode] = useState(false)
  const [code, setCode] = useState('')
  const [busy, setBusy] = useState(false)

  useEffect(() => { if (invite?.email) setEmail(invite.email) }, [invite?.email])
  useEffect(() => { if (!slugTouched) setWsSlug(slugify(wsName)) }, [wsName, slugTouched])
  // A username suggested from the name, until the person types their own.
  const [userTouched, setUserTouched] = useState(false)
  useEffect(() => {
    if (!userTouched) setUsername(slugify(displayName).replace(/-/g, '').slice(0, 32))
  }, [displayName, userTouched])

  const needsWorkspace = mode === 'signup' && !inviteToken && !byEmail
  const acceptInvite = async (me: Me) => {
    if (!inviteToken) return me
    // Signing in with an invite in hand means "and join it".
    return postJSON<Me>('/api/invite/accept', { token: inviteToken })
  }

  const [notice, setNotice] = useState(() => new URLSearchParams(location.search).get('notice') ?? '')
  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    setNotice('')
    try {
      if (mode === 'forgot') {
        await postJSON('/api/password/forgot', { login })
        setNotice(config.reset_by_email
          ? 'Nếu tài khoản có email, một link đặt lại mật khẩu (hạn 1 giờ) vừa được gửi tới đó.'
          : 'Máy này chưa cấu hình email. Nhờ người vận hành chạy: bomclaw user reset-link ' + (login || '<username>'))
      } else if (mode === 'signin') {
        let me: Me
        try {
          me = await postJSON<Me>('/api/login', { login, password, ...(needCode ? { code } : {}) })
        } catch (x) {
          if (x instanceof APIError && x.data?.totp_required) {
            setNeedCode(true)
            return
          }
          throw x
        }
        me = await acceptInvite(me)
        onDone(me)
      } else {
        const me = await postJSON<Me>('/api/signup', byEmail
          ? { by_email: true, email, password, display_name: displayName }
          : {
            username, email, password, display_name: displayName,
            ...(inviteToken ? { invite: inviteToken } : { workspace_name: wsName, workspace_slug: wsSlug }),
          })
        onDone(me)
      }
    } catch (err: any) {
      setError(String(err?.message ?? err))
    } finally {
      setBusy(false)
    }
  }

  const title = config.bootstrap
    ? 'Thiết lập BomClaw'
    : invite ? `Tham gia ${invite.workspace}`
    : mode === 'forgot' ? 'Quên mật khẩu'
    : mode === 'signin' ? 'Đăng nhập' : byEmail ? 'Đăng ký bằng email' : 'Tạo tài khoản'
  const subtitle = config.bootstrap
    ? 'Chưa có tài khoản nào. Tài khoản này sẽ là người vận hành máy (operator).'
    : invite ? `${invite.invited_by || 'Một quản trị viên'} mời bạn vào workspace với vai trò ${invite.role}.`
    : mode === 'forgot' ? 'Nhập username hoặc email của bạn'
    : mode === 'signin' ? 'Đăng nhập bằng email hoặc username'
    : byEmail ? (config.self_serve ? 'Đăng ký xong, bạn tạo workspace cho nhóm mình' : 'Tài khoản mới chờ quản trị viên duyệt vào workspace') : 'Tạo workspace cho công ty của bạn'

  return (
    <div className="h-full overflow-y-auto flex items-center justify-center bg-gray-950 text-gray-100 p-4">
      <form onSubmit={submit} className="w-full max-w-sm p-8 bg-gray-900 rounded-xl border border-gray-800 space-y-4">
        <div className="text-center space-y-1">
          <div className="text-xs uppercase tracking-widest text-gray-500">BomClaw</div>
          <h1 className="text-xl font-semibold tracking-tight">{title}</h1>
          <p className="text-sm text-gray-400">{subtitle}</p>
        </div>

        {canSignup && !config.bootstrap && mode !== 'forgot' && (
          <div className="grid grid-cols-2 gap-1 p-1 bg-gray-800/60 rounded-lg text-sm" role="tablist">
            {(['signin', 'signup'] as const).map(m => (
              <button key={m} type="button" role="tab" aria-selected={mode === m}
                onClick={() => { setMode(m); setError('') }}
                className={`py-1.5 rounded-md ${mode === m ? 'bg-gray-700 text-white' : 'text-gray-400 hover:text-gray-200'}`}>
                {m === 'signin' ? 'Đăng nhập' : byEmail ? 'Đăng ký' : 'Tạo tài khoản'}
              </button>
            ))}
          </div>
        )}

        {mode === 'forgot' ? (
          <input autoFocus value={login} onChange={e => setLogin(e.target.value)}
            placeholder="Username hoặc email" autoComplete="username" className={input} />
        ) : mode === 'signin' ? (
          <>
            <input autoFocus value={login} onChange={e => setLogin(e.target.value)}
              placeholder="Email hoặc username" autoComplete="username" className={input} />
            <input type="password" value={password} onChange={e => setPassword(e.target.value)}
              placeholder="Mật khẩu" autoComplete="current-password" className={input} />
            {needCode && (
              <div>
                <input autoFocus value={code} onChange={e => setCode(e.target.value)} inputMode="numeric"
                  placeholder="Mã 6 số từ ứng dụng xác thực" autoComplete="one-time-code" className={`${input} font-mono tracking-widest`} />
                <p className="mt-1 text-[11px] text-gray-500">Mất điện thoại? Nhập một mã khôi phục (dạng abcd-efgh).</p>
              </div>
            )}
          </>
        ) : (
          <>
            <input autoFocus value={displayName} onChange={e => setDisplayName(e.target.value)}
              placeholder="Tên hiển thị (vd. Nguyễn An)" autoComplete="name" className={input} />
            {!byEmail && <div>
              <input value={username} onChange={e => { setUserTouched(true); setUsername(e.target.value.toLowerCase()) }}
                placeholder="username" autoComplete="username" className={input} />
              <p className="mt-1 text-[11px] text-gray-500">Mọi người @{username || 'username'} để gọi bạn trong phòng.</p>
            </div>}
            <input type="email" value={email} onChange={e => setEmail(e.target.value)} readOnly={!!invite?.email}
              placeholder="Email công việc" autoComplete="email" className={input} />
            <input type="password" value={password} onChange={e => setPassword(e.target.value)}
              placeholder="Mật khẩu (ít nhất 8 ký tự)" autoComplete="new-password" className={input} />
            {byEmail && (
              <p className="text-[11px] text-gray-500">{config.self_serve
                ? 'Username được tạo từ email. Bước kế tiếp: đặt tên workspace của bạn.'
                : 'Username được tạo từ email. Sau khi đăng ký, quản trị viên duyệt bạn vào workspace; tới lúc đó bạn chưa thấy phòng nào.'}</p>
            )}
            {needsWorkspace && (
              <div className="space-y-2 pt-2 border-t border-gray-800">
                <input value={wsName} onChange={e => setWsName(e.target.value)}
                  placeholder={config.bootstrap ? 'Tên workspace (vd. Sun Asterisk)' : 'Tên công ty / workspace'} className={input} />
                {!config.bootstrap && (
                  <div className="flex items-center gap-1 text-sm">
                    <span className="text-gray-500">địa chỉ:</span>
                    <input value={wsSlug} onChange={e => { setSlugTouched(true); setWsSlug(slugify(e.target.value)) }}
                      placeholder="ten-cong-ty" className={`${input} py-1 font-mono text-xs`} />
                  </div>
                )}
              </div>
            )}
          </>
        )}

        {error && <p role="alert" className="text-sm text-red-400">{error}</p>}
        {notice && <p role="status" className="text-sm text-green-400 break-words">{notice}</p>}

        <button type="submit"
          disabled={busy || (mode === 'forgot' ? !login : !password || (mode === 'signin' ? !login || (needCode && !code.trim()) : byEmail ? !email.trim() : !username || (needsWorkspace && !config.bootstrap && !wsName.trim())))}
          className="w-full py-2 bg-blue-600 hover:bg-blue-500 disabled:opacity-50 disabled:cursor-not-allowed rounded-md text-sm font-medium transition-colors">
          {busy ? 'Đang xử lý…'
            : mode === 'forgot' ? 'Gửi link đặt lại'
            : mode === 'signin' ? (inviteToken ? 'Đăng nhập và tham gia' : 'Đăng nhập')
            : inviteToken ? 'Tạo tài khoản và tham gia'
            : byEmail ? 'Đăng ký'
            : config.bootstrap ? 'Bắt đầu' : 'Tạo workspace'}
        </button>

        {config.google && mode !== 'forgot' && (
          <>
            <div className="flex items-center gap-2 text-[11px] text-gray-600"><span className="flex-1 border-t border-gray-800" />hoặc<span className="flex-1 border-t border-gray-800" /></div>
            <a href={`/api/auth/google/start${inviteToken ? `?invite=${encodeURIComponent(inviteToken)}` : ''}`}
              className="w-full flex items-center justify-center gap-2 py-2 rounded-md bg-white text-gray-900 text-sm font-medium hover:bg-gray-100">
              <svg viewBox="0 0 48 48" className="h-4 w-4" aria-hidden="true">
                <path fill="#EA4335" d="M24 9.5c3.5 0 6.6 1.2 9 3.5l6.7-6.7C35.6 2.4 30.2 0 24 0 14.6 0 6.6 5.4 2.6 13.2l7.8 6C12.3 13.4 17.7 9.5 24 9.5z"/>
                <path fill="#4285F4" d="M46.5 24.5c0-1.6-.1-3.1-.4-4.5H24v9h12.7c-.6 3-2.3 5.5-4.8 7.2l7.5 5.8c4.4-4 7.1-10 7.1-17.5z"/>
                <path fill="#FBBC05" d="M10.4 28.8A14.5 14.5 0 0 1 9.5 24c0-1.7.3-3.3.9-4.8l-7.8-6A24 24 0 0 0 0 24c0 3.9.9 7.5 2.6 10.8l7.8-6z"/>
                <path fill="#34A853" d="M24 48c6.5 0 11.9-2.1 15.9-5.8l-7.5-5.8c-2.1 1.4-4.8 2.3-8.4 2.3-6.3 0-11.7-4.2-13.6-9.9l-7.8 6C6.6 42.6 14.6 48 24 48z"/>
              </svg>
              {inviteToken ? 'Tham gia bằng Google' : 'Tiếp tục với Google'}
            </a>
          </>
        )}

        {config.accounts && !config.bootstrap && mode !== 'signup' && (
          <button type="button" onClick={() => { setMode(mode === 'forgot' ? 'signin' : 'forgot'); setError(''); setNotice('') }}
            className="block w-full text-center text-xs text-gray-500 hover:text-gray-300">
            {mode === 'forgot' ? '← Quay lại đăng nhập' : 'Quên mật khẩu?'}
          </button>
        )}

        {!canSignup && config.accounts && !config.bootstrap && (
          <p className="text-center text-xs text-gray-500">
            {config.signup === 'closed'
              ? 'Tài khoản do người vận hành tạo.'
              : 'Chưa có tài khoản? Nhờ quản trị viên workspace gửi link mời.'}
          </p>
        )}
      </form>
    </div>
  )
}
