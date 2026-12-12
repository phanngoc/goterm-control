import { useCallback, useEffect, useState } from 'react'
import TokenUsage from './TokenUsage'
import { ago } from './format'

type Call = (method: string, params?: any) => Promise<any>

type Kind = 'setup_token' | 'access_token' | 'api_key'
type Role = 'primary' | 'failover'

interface TokenLive {
  agent_id: string
  current?: boolean
  uses?: number
  turns: number
  cooling_until?: string
  last_error?: string
  sessions?: number
}

interface TokenView {
  id: string
  name: string
  kind: Kind
  masked: string
  rotate: boolean
  note?: string
  role: Role
  purposes: string[]
  fingerprint: string
  status?: string
  status_detail?: string
  verified_at?: string
  expires?: string
  expires_in_days?: number
  source?: string
  agents?: string[]
  last_used?: string
  added: string
  updated: string
  live?: TokenLive[]
}

interface ProviderView {
  provider: string
  title: string
  vendor?: boolean
  env?: string
  keys_url?: string
  placeholder?: string
  region?: string
  rotate_every: number
  tokens: TokenView[]
  agents: string[]
  other?: TokenLive[]
  other_names?: string[]
}

const PROVIDER_LABEL: Record<string, string> = { claude: 'Claude Code', codex: 'Codex' }

const KINDS: Record<string, { kind: Kind; label: string; help: string; placeholder: string }[]> = {
  claude: [
    {
      kind: 'setup_token', label: 'setup-token',
      help: 'Chạy `claude setup-token` trên máy có trình duyệt (cần gói Pro/Max/Team), dán token in ra. Hiệu lực một năm.',
      placeholder: 'sk-ant-oat01-…',
    },
    {
      kind: 'api_key', label: 'API key',
      help: 'Key từ console.anthropic.com — tính tiền theo token, không theo gói.',
      placeholder: 'sk-ant-api03-…',
    },
  ],
  codex: [
    {
      kind: 'access_token', label: 'access token',
      help: 'Token đăng nhập ChatGPT (như `codex login --with-access-token`). Token này hết hạn sau một thời gian — khi đó sửa và dán token mới.',
      placeholder: 'eyJ…',
    },
    {
      kind: 'api_key', label: 'API key',
      help: 'Key từ platform.openai.com — tính tiền theo token.',
      placeholder: 'sk-proj-…',
    },
  ],
}

const KIND_LABEL: Record<Kind, string> = { setup_token: 'setup-token', access_token: 'access token', api_key: 'API key' }

// StatusBadges says what the last check (or a failed turn) found, when a
// setup-token runs out, and where a credential came from.
function StatusBadges({ t }: { t: TokenView }) {
  const days = t.expires_in_days
  return (
    <>
      {t.role === 'failover' && (
        <span title="Chỉ dùng khi mọi tài khoản chính đang nghỉ (hết hạn mức) — key Console tính tiền theo token"
          className="text-[11px] px-1.5 py-0.5 rounded ring-1 ring-violet-500/30 text-violet-300">dự phòng</span>
      )}
      {t.status === 'ok' && <span title={t.status_detail} className="text-[11px] px-1.5 py-0.5 rounded ring-1 ring-emerald-500/30 text-emerald-300">✓ kiểm {t.verified_at ? ago(t.verified_at) : ''}</span>}
      {t.status === 'auth_failed' && <span title={t.status_detail} className="text-[11px] px-1.5 py-0.5 rounded ring-1 ring-red-500/40 text-red-300">✗ không xác thực được</span>}
      {t.status === 'error' && <span title={t.status_detail} className="text-[11px] px-1.5 py-0.5 rounded ring-1 ring-amber-500/30 text-amber-300">lỗi khi kiểm</span>}
      {days !== undefined && days !== null && (
        <span title={t.expires ? `hết hạn ${new Date(t.expires).toLocaleDateString()}` : ''}
          className={`text-[11px] px-1.5 py-0.5 rounded ring-1 ${days <= 0 ? 'ring-red-500/40 text-red-300' : days < 30 ? 'ring-amber-500/30 text-amber-300' : 'ring-gray-700 text-gray-500'}`}>
          {days <= 0 ? 'đã hết hạn' : `còn ${days} ngày`}
        </span>
      )}
      {t.purposes?.includes('connector') && <span title="Connector gateway cũng dùng key này cho app" className="text-[11px] px-1.5 py-0.5 rounded ring-1 ring-indigo-500/30 text-indigo-300">connector</span>}
      {t.source && t.source !== 'dashboard' && <span className="text-[11px] text-gray-600">từ {t.source}</span>}
      {t.fingerprint && <span title="Dấu vân tay: cùng một key ở hai chỗ có cùng dấu" className="text-[11px] text-gray-600 font-mono">#{t.fingerprint}</span>}
    </>
  )
}

function until(stamp?: string): string {
  if (!stamp) return ''
  const ms = new Date(stamp).getTime() - Date.now()
  if (ms <= 0) return ''
  const m = Math.round(ms / 60000)
  return m >= 60 ? `${Math.floor(m / 60)}h${String(m % 60).padStart(2, '0')}` : `${m}m`
}

// LiveLine is how each agent is using one account right now.
function LiveLine({ l, every }: { l: TokenLive; every: number }) {
  const cooling = until(l.cooling_until)
  return (
    <div className="flex flex-wrap items-baseline gap-x-2 text-[12px]">
      <span className="font-mono text-gray-400">{l.agent_id}</span>
      {l.current && (
        <span className="px-1 rounded ring-1 ring-emerald-500/30 bg-emerald-500/10 text-emerald-300">
          đang dùng{every > 0 ? ` · ${l.uses ?? 0}/${every}` : ''}
        </span>
      )}
      <span className="text-gray-500">{l.turns} lượt</span>
      {cooling && <span className="text-amber-300">nghỉ {cooling}</span>}
      {l.last_error && <span className="text-red-300/90 truncate max-w-full" title={l.last_error}>{l.last_error}</span>}
    </div>
  )
}

// tokenName turns what someone types into a usable name: Vietnamese (or any)
// diacritics dropped, đ → d, spaces → "-", everything else that cannot be in
// a name removed. "Tiến" becomes "tien", so typing a person's name just works
// instead of leaving a disabled button with no reason.
function tokenName(s: string): string {
  return s
    .normalize('NFD').replace(/[\u0300-\u036f]/g, '')
    .replace(/[đĐ]/g, 'd')
    .toLowerCase()
    .replace(/\s+/g, '-')
    .replace(/[^a-z0-9_.-]/g, '')
    .slice(0, 48)
}

// nameProblem says why a name cannot be saved, or "" when it can.
function nameProblem(name: string, taken: string[]): string {
  if (!name) return 'Cần một tên.'
  if (!/^[a-z0-9]/.test(name)) return 'Tên phải bắt đầu bằng chữ hoặc số.'
  if (taken.includes(name)) return `Đã có token tên "${name}".`
  return ''
}

interface Draft {
  old_name?: string
  name: string
  kind: Kind
  value: string
  rotate: boolean
  note: string
  role: Role
  agents: string[]
}

// TokenForm adds a token, or edits one. Editing never shows the value — the
// server does not send it — so an empty value field means "keep it".
function TokenForm({ provider, initial, taken, busy, onSave, onCancel, allAgents, kindsOverride }: {
  provider: string; initial?: TokenView; taken: string[]; busy: boolean; allAgents: string[]
  onSave: (d: Draft) => Promise<boolean>; onCancel: () => void
  kindsOverride?: { kind: Kind; label: string; help: string; placeholder: string }[]
}) {
  const kinds = kindsOverride ?? KINDS[provider]
  const [d, setD] = useState<Draft>(() => initial
    ? { old_name: initial.name, name: initial.name, kind: initial.kind, value: '', rotate: initial.rotate, note: initial.note ?? '',
        role: initial.role ?? 'primary', agents: initial.agents ?? [] }
    : { name: '', kind: kinds[0].kind, value: '', rotate: true, note: '', role: 'primary', agents: [] })
  const meta = kinds.find(k => k.kind === d.kind) ?? kinds[0]
  const editing = !!initial
  const problem = nameProblem(d.name, taken.filter(n => n !== initial?.name))
    || (!editing && d.value.trim() === '' ? 'Dán giá trị token vào ô "giá trị".' : '')
  const valid = problem === ''

  return (
    <div className="rounded-lg ring-1 ring-indigo-500/30 bg-gray-950/60 p-3 space-y-2">
      <div className="flex flex-wrap gap-2">
        <label className="flex-1 min-w-[10rem]">
          <span className="block text-[11px] uppercase tracking-wider text-gray-600">tên</span>
          <input
            value={d.name}
            onChange={e => setD({ ...d, name: tokenName(e.target.value) })}
            placeholder="vd: tien, max-ngoc — dấu và khoảng trắng tự bỏ"
            className="w-full mt-0.5 px-2 py-1 text-xs bg-gray-900 rounded ring-1 ring-gray-800 focus:ring-gray-600 text-gray-200 outline-none font-mono"
          />
        </label>
        <label>
          <span className="block text-[11px] uppercase tracking-wider text-gray-600">loại</span>
          <select
            value={d.kind}
            onChange={e => setD({ ...d, kind: e.target.value as Kind })}
            className="mt-0.5 px-2 py-1 text-xs bg-gray-900 rounded ring-1 ring-gray-800 text-gray-200 outline-none"
          >
            {kinds.map(k => <option key={k.kind} value={k.kind}>{k.label}</option>)}
          </select>
        </label>
      </div>
      <label className="block">
        <span className="block text-[11px] uppercase tracking-wider text-gray-600">giá trị</span>
        <input
          type="password"
          autoComplete="off"
          value={d.value}
          onChange={e => setD({ ...d, value: e.target.value })}
          placeholder={editing ? `${initial!.masked} — để trống để giữ nguyên` : meta.placeholder}
          className="w-full mt-0.5 px-2 py-1 text-xs bg-gray-900 rounded ring-1 ring-gray-800 focus:ring-gray-600 text-gray-200 outline-none font-mono"
        />
        <span className="block mt-1 text-[12px] text-gray-500">{meta.help}</span>
      </label>
      {(provider === 'claude' || provider === 'codex') && (
        <label className="block">
          <span className="block text-[11px] uppercase tracking-wider text-gray-600">vai trò</span>
          <select value={d.role} onChange={e => setD({ ...d, role: e.target.value as Role })}
            className="mt-0.5 px-2 py-1 text-xs bg-gray-900 rounded ring-1 ring-gray-800 text-gray-200 outline-none">
            <option value="primary">chính — vào vòng xoay</option>
            <option value="failover">dự phòng — chỉ khi mọi tài khoản chính đang nghỉ</option>
          </select>
          <span className="block mt-1 text-[12px] text-gray-500">Key Console (tính tiền theo token) nên để dự phòng: gói subscription dùng trước, hết hạn mức mới tới nó.</span>
        </label>
      )}
      {allAgents.length > 1 && (
        <div className="text-xs text-gray-300">
          <span className="block text-[11px] uppercase tracking-wider text-gray-600">agent được dùng</span>
          <div className="mt-1 flex flex-wrap items-center gap-3">
            {allAgents.map(a => (
              <label key={a} className="flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={d.agents.length === 0 || d.agents.includes(a)}
                  onChange={e => {
                    const cur = d.agents.length === 0 ? allAgents : d.agents
                    const next = e.target.checked ? [...new Set([...cur, a])] : cur.filter(x => x !== a)
                    setD({ ...d, agents: next.length === allAgents.length ? [] : next })
                  }} />
                <span className="font-mono">{a}</span>
              </label>
            ))}
            <span className="text-[12px] text-gray-500">— bỏ chọn để agent đó không dùng</span>
          </div>
        </div>
      )}
      <label className="block">
        <span className="block text-[11px] uppercase tracking-wider text-gray-600">ghi chú</span>
        <input
          value={d.note}
          onChange={e => setD({ ...d, note: e.target.value })}
          placeholder="của ai, gói gì…"
          className="w-full mt-0.5 px-2 py-1 text-xs bg-gray-900 rounded ring-1 ring-gray-800 focus:ring-gray-600 text-gray-200 outline-none"
        />
      </label>
      <label className="flex items-center gap-2 text-xs text-gray-300">
        <input type="checkbox" checked={d.rotate} onChange={e => setD({ ...d, rotate: e.target.checked })} />
        Cho vào vòng xoay
        <span className="text-[12px] text-gray-500">— tắt nếu chỉ muốn dùng khi chọn đích danh (vd tài khoản của đồng nghiệp)</span>
      </label>
      <div className="flex items-center gap-2 pt-1">
        <button
          disabled={!valid || busy}
          onClick={async () => { if (await onSave(d)) onCancel() }}
          className="px-3 py-1 text-xs rounded bg-gray-100 text-gray-900 font-medium hover:bg-white disabled:opacity-40"
        >
          {editing ? 'Lưu' : 'Thêm'}
        </button>
        <button onClick={onCancel} className="text-xs text-gray-500 hover:text-gray-300">huỷ</button>
        {problem
          ? <span className="text-[12px] text-amber-300">{problem}</span>
          : <span className="ml-auto text-[12px] text-gray-600">Lưu trong coord.db, giá trị được mã hóa · agent dùng từ lượt kế tiếp</span>}
      </div>
    </div>
  )
}

function ProviderSection({ call, pv, busy, act }: {
  call: Call; pv: ProviderView; busy: boolean
  act: (method: string, params: any, confirmText?: string) => Promise<boolean>
}) {
  const [adding, setAdding] = useState(false)
  const [editing, setEditing] = useState<string | null>(null)
  const [every, setEvery] = useState(String(pv.rotate_every || ''))
  useEffect(() => { setEvery(String(pv.rotate_every || '')) }, [pv.rotate_every])

  const save = (d: Draft) => act('tokens.save', {
    provider: pv.provider, old_name: d.old_name, name: d.name, kind: d.kind,
    value: d.value, rotate: d.rotate, note: d.note, role: d.role, agents: d.agents,
  })

  const n = parseInt(every || '0', 10)
  const everyChanged = !Number.isNaN(n) && n !== (pv.rotate_every || 0)

  return (
    <section className="rounded-lg ring-1 ring-gray-800 bg-gray-900/40 p-4">
      <header className="flex flex-wrap items-baseline gap-2 pb-3 border-b border-gray-800">
        <h3 className="text-sm text-gray-100 font-medium">{pv.title || PROVIDER_LABEL[pv.provider]}</h3>
        <span className="text-[12px] text-gray-500">
          {pv.agents.length ? `dùng bởi ${pv.agents.join(', ')}` : 'chưa có agent nào chạy provider này'}
        </span>
        <div className="ml-auto flex items-center gap-1.5 text-xs text-gray-400">
          đổi token sau
          <input
            value={every}
            onChange={e => setEvery(e.target.value.replace(/[^0-9]/g, ''))}
            placeholder="0"
            className="w-14 px-1.5 py-0.5 text-xs text-center bg-gray-950 rounded ring-1 ring-gray-800 text-gray-200 outline-none"
          />
          lượt
          {everyChanged && (
            <button
              disabled={busy}
              onClick={() => act('tokens.settings', { provider: pv.provider, rotate_every: n })}
              className="px-2 py-0.5 text-[12px] rounded bg-gray-100 text-gray-900 hover:bg-white disabled:opacity-40"
            >
              lưu
            </button>
          )}
        </div>
      </header>
      <p className="pt-2 text-[12px] text-gray-500 leading-relaxed">
        {(pv.rotate_every || 0) > 0
          ? <>Mỗi tài khoản trong vòng xoay phục vụ <strong className="text-gray-300">{pv.rotate_every}</strong> lượt (đếm trên mọi hội thoại) rồi chuyển sang cái kế tiếp — kể cả giữa một hội thoại. Cái nào hết hạn mức hay bị từ chối thì tự bỏ qua, và lượt đang chạy chuyển ngay sang cái kế tiếp.</>
          : <>0 = mỗi hội thoại ở yên trên tài khoản nó bắt đầu (theo <code>accounts.rotate_every</code> trong config). Token vẫn được dùng để chia hội thoại mới, và để chạy tiếp khi một tài khoản hết hạn mức.</>}
      </p>

      {pv.tokens.length > 0 && (
        <TokenUsage call={call} provider={pv.provider}
          lastUsed={Object.fromEntries(pv.tokens.map(t => [t.name, t.last_used]))} />
      )}

      <ul className="mt-3 space-y-2">
        {pv.tokens.length === 0 && !adding && (
          <li className="text-xs text-gray-600">chưa có token nào</li>
        )}
        {pv.tokens.map(t => editing === t.name ? (
          <li key={t.name}>
            <TokenForm provider={pv.provider} initial={t} taken={pv.tokens.map(x => x.name)} busy={busy} onSave={save} onCancel={() => setEditing(null)} allAgents={pv.agents} />
          </li>
        ) : (
          <li key={t.name} className="rounded ring-1 ring-gray-800 px-3 py-2">
            <div className="flex flex-wrap items-baseline gap-2">
              <span className="text-sm text-gray-100 font-mono">{t.name}</span>
              <span className="text-[11px] px-1.5 py-0.5 rounded ring-1 ring-gray-700 text-gray-400">{KIND_LABEL[t.kind]}</span>
              <span className="text-[12px] text-gray-500 font-mono">{t.masked}</span>
              {!t.rotate && (
                <span title="Chỉ dùng khi chọn đích danh" className="text-[11px] px-1.5 py-0.5 rounded ring-1 ring-amber-500/30 text-amber-300">ngoài vòng xoay</span>
              )}
              {!!t.agents?.length && (
                <span title="Chỉ các agent này dùng" className="text-[11px] px-1.5 py-0.5 rounded ring-1 ring-indigo-500/30 text-indigo-300">chỉ {t.agents.join(', ')}</span>
              )}
              <StatusBadges t={t} />
              <span className="text-[12px] text-gray-500">{t.last_used ? `dùng ${ago(t.last_used)}` : 'chưa dùng'}</span>
              <div className="ml-auto flex items-center gap-1.5">
                {t.kind === 'api_key' && <VerifyButton call={call} provider={pv.provider} name={t.name} />}
                <button
                  disabled={busy}
                  onClick={() => act('tokens.save', { provider: pv.provider, old_name: t.name, name: t.name, kind: t.kind, rotate: !t.rotate, note: t.note, role: t.role, purposes: t.purposes, agents: t.agents })}
                  className="px-1.5 py-0.5 text-[12px] rounded ring-1 ring-gray-800 text-gray-400 hover:text-gray-200"
                >
                  {t.rotate ? 'bỏ khỏi vòng xoay' : 'cho vào vòng xoay'}
                </button>
                <button
                  onClick={() => { setEditing(t.name); setAdding(false) }}
                  className="px-1.5 py-0.5 text-[12px] rounded ring-1 ring-gray-800 text-gray-400 hover:text-indigo-300"
                >
                  sửa
                </button>
                <button
                  disabled={busy}
                  onClick={() => act('tokens.delete', { provider: pv.provider, name: t.name },
                    `Xoá token "${t.name}" của ${PROVIDER_LABEL[pv.provider]}?\n\nCác hội thoại đang chạy trên nó sẽ chuyển sang tài khoản khác trong vòng xoay ở lượt kế tiếp.`)}
                  className="px-1.5 py-0.5 text-[12px] rounded ring-1 ring-gray-800 text-gray-500 hover:text-red-300 hover:ring-red-500/40"
                >
                  xoá
                </button>
              </div>
            </div>
            {t.note && <p className="mt-0.5 text-[12px] text-gray-500">{t.note}</p>}
            {t.status === 'auth_failed' && t.status_detail && <p className="mt-0.5 text-[12px] text-red-300/90">{t.status_detail}</p>}
            {(t.live?.length ?? 0) > 0
              ? <div className="mt-1 space-y-0.5">{t.live!.map(l => <LiveLine key={l.agent_id} l={l} every={pv.rotate_every} />)}</div>
              : <p className="mt-1 text-[12px] text-gray-600">chưa agent nào báo về token này (agent offline, hoặc chưa tới lượt kế tiếp)</p>}
          </li>
        ))}
        {adding && (
          <li><TokenForm provider={pv.provider} taken={pv.tokens.map(x => x.name)} busy={busy} onSave={save} onCancel={() => setAdding(false)} allAgents={pv.agents} /></li>
        )}
      </ul>

      {!adding && (
        <button
          onClick={() => { setAdding(true); setEditing(null) }}
          className="mt-3 px-2.5 py-1 text-xs rounded ring-1 ring-gray-700 text-gray-300 hover:text-indigo-300 hover:ring-indigo-500/40"
        >
          + thêm token
        </button>
      )}

      {(pv.other?.length ?? 0) > 0 && (
        <div className="mt-4 pt-3 border-t border-gray-800">
          <div className="text-[11px] uppercase tracking-wider text-gray-600 mb-1">
            còn trong config.yaml — đọc giá trị từ biến môi trường nên không chuyển vào kho được (login CLI không còn được dùng)
          </div>
          <ul className="space-y-1">
            {pv.other!.map((l, i) => (
              <li key={`${l.agent_id}-${i}`}>
                <span className="text-xs text-gray-300 font-mono mr-2">{pv.other_names?.[i]}</span>
                <LiveLine l={l} every={pv.rotate_every} />
              </li>
            ))}
          </ul>
        </div>
      )}
    </section>
  )
}

// VerifyButton checks a stored API key against its provider, from the server.
function VerifyButton({ call, provider, name }: { call: Call; provider: string; name: string }) {
  const [res, setRes] = useState<{ ok: boolean; detail: string } | null>(null)
  const [busy, setBusy] = useState(false)
  return (
    <span className="inline-flex items-center gap-1.5 min-w-0">
      <button disabled={busy} onClick={async () => {
        setBusy(true)
        try { setRes(await call('tokens.verify', { provider, name })) } catch (e: any) { setRes({ ok: false, detail: String(e?.message ?? e) }) } finally { setBusy(false) }
      }} className="px-1.5 py-0.5 text-[12px] rounded ring-1 ring-gray-800 text-gray-400 hover:text-emerald-300 disabled:opacity-40">
        {busy ? 'đang kiểm…' : 'kiểm tra'}
      </button>
      {res && <span className={`text-[12px] truncate max-w-[16rem] ${res.ok ? 'text-emerald-300' : 'text-red-300'}`} title={res.detail}>{res.ok ? '✓ ' : '✗ '}{res.detail}</span>}
    </span>
  )
}

// VendorSection is one model provider's API keys (credentials/vendors.go):
// no rotation settings — opencode agents get the first key that serves them,
// as the variable the provider's tools read.
function VendorSection({ call, pv, busy, act }: {
  call: Call; pv: ProviderView; busy: boolean
  act: (method: string, params: any, confirmText?: string) => Promise<boolean>
}) {
  const [adding, setAdding] = useState(false)
  const kinds = [{ kind: 'api_key' as Kind, label: 'API key',
    help: `Tạo key tại ${pv.keys_url}. Agent chạy opencode nhận nó qua biến ${pv.env}${pv.region ? ` · máy chủ API: ${pv.region}` : ''}.`,
    placeholder: pv.placeholder || '' }]
  const save = (d: Draft) => act('tokens.save', { provider: pv.provider, old_name: d.old_name, name: d.name, kind: 'api_key',
    value: d.value, rotate: true, note: d.note, agents: d.agents })
  return (
    <section className="rounded-lg ring-1 ring-gray-800 bg-gray-900/40 p-3">
      <header className="flex flex-wrap items-baseline gap-2">
        <h3 className="text-sm text-gray-100 font-medium">{pv.title}</h3>
        <code className="text-[11px] text-gray-500">{pv.env}</code>
        {pv.region && <span className="text-[11px] text-gray-500">{pv.region}</span>}
        <a href={pv.keys_url} target="_blank" rel="noreferrer" className="ml-auto text-[12px] text-indigo-300 hover:underline">lấy key ↗</a>
      </header>
      <ul className="mt-2 space-y-1.5">
        {pv.tokens.length === 0 && !adding && <li className="text-[12px] text-gray-600">chưa có key</li>}
        {pv.tokens.map(t => (
          <li key={t.name} className="flex flex-wrap items-center gap-2 rounded ring-1 ring-gray-800 px-2 py-1.5">
            <span className="text-xs text-gray-100 font-mono">{t.name}</span>
            <span className="text-[12px] text-gray-500 font-mono">{t.masked}</span>
            {!!t.agents?.length && <span className="text-[11px] px-1.5 rounded ring-1 ring-indigo-500/30 text-indigo-300">chỉ {t.agents.join(', ')}</span>}
            <StatusBadges t={t} />
            <span className="ml-auto flex items-center gap-1.5">
              <VerifyButton call={call} provider={pv.provider} name={t.name} />
              <button disabled={busy} onClick={() => act('tokens.delete', { provider: pv.provider, name: t.name }, `Xoá key "${t.name}" của ${pv.title}?`)}
                className="px-1.5 py-0.5 text-[12px] rounded ring-1 ring-gray-800 text-gray-500 hover:text-red-300">xoá</button>
            </span>
          </li>
        ))}
        {adding && <li><TokenForm provider={pv.provider} kindsOverride={kinds} taken={pv.tokens.map(x => x.name)} busy={busy}
          onSave={async d => { const ok = await save(d); if (ok) setAdding(false); return ok }} onCancel={() => setAdding(false)} allAgents={pv.agents} /></li>}
      </ul>
      {!adding && <button onClick={() => setAdding(true)} className="mt-2 px-2 py-0.5 text-[12px] rounded ring-1 ring-gray-700 text-gray-300 hover:text-indigo-300">+ thêm API key</button>}
    </section>
  )
}

interface AuditFinding { level: 'warn' | 'info'; code: string; text: string }
interface AuditReport { key_source: string; findings: AuditFinding[]; entries: { source: string; name: string }[] }

const KEY_SOURCE: Record<string, string> = {
  keychain: 'macOS Keychain', env: 'biến BOMCLAW_VAULT_KEY', file: 'file cạnh coord.db', new: 'chưa tạo',
}

// AuditPanel is everywhere a credential still lives on this machine, and
// what to do about it (credentials.Audit).
function AuditPanel({ call, onImported }: { call: Call; onImported: (v: ProviderView[]) => void }) {
  const [rep, setRep] = useState<AuditReport | null>(null)
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const load = useCallback(async () => {
    try { setRep(await call('tokens.audit')) } catch { /* the page works without it */ }
  }, [call])
  useEffect(() => { load() }, [load])
  if (!rep) return null
  const warns = rep.findings.filter(f => f.level === 'warn')
  const canImport = rep.findings.some(f => f.code === 'env_not_imported')
  return (
    <div className={`mb-4 max-w-3xl rounded-lg ring-1 p-3 text-xs ${warns.length ? 'ring-amber-500/30 bg-amber-500/5' : 'ring-gray-800 bg-gray-900/40'}`}>
      <div className="flex flex-wrap items-center gap-2">
        <span className="text-gray-200 font-medium">Kho khóa</span>
        <span className="text-gray-500">giá trị mã hóa bằng khóa vault ở <span className="text-gray-300">{KEY_SOURCE[rep.key_source] ?? rep.key_source}</span></span>
        {warns.length > 0 && <span className="text-amber-300">{warns.length} việc cần xử lý</span>}
        <span className="ml-auto flex items-center gap-2">
          {canImport && (
            <button disabled={busy} onClick={async () => {
              setBusy(true)
              try { onImported((await call('tokens.import_env')) || []); await load() } finally { setBusy(false) }
            }} className="px-2 py-0.5 rounded bg-gray-100 text-gray-900 hover:bg-white disabled:opacity-40">nhập key từ .env</button>
          )}
          <button onClick={() => setOpen(!open)} className="text-gray-400 hover:text-gray-200">{open ? 'thu gọn' : `chi tiết (${rep.findings.length})`}</button>
        </span>
      </div>
      {(open ? rep.findings : warns.slice(0, 3)).map((f, i) => (
        <p key={i} className={`mt-1 ${f.level === 'warn' ? 'text-amber-200/90' : 'text-gray-500'}`}>{f.level === 'warn' ? '! ' : '· '}{f.text}</p>
      ))}
      {open && (
        <p className="mt-2 text-gray-600">Chạy <code>bomclaw credentials audit</code> để xem đủ danh sách {rep.entries.length} chỗ đang giữ credential (kho, .env, secrets.yaml, login CLI).</p>
      )}
    </div>
  )
}

// AccountsPane manages the credentials agents run on, per provider: the
// tokens and API keys they rotate through. Values are write-only here — the
// server keeps them and shows only a mask.
export default function AccountsPane({ call }: { call: Call }) {
  const [views, setViews] = useState<ProviderView[]>([])
  const [err, setErr] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const load = useCallback(async () => {
    try {
      setViews((await call('tokens.list')) || [])
      setErr(null)
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
  }, [call])

  // Live status (which token is current, cooldowns) changes with every turn.
  useEffect(() => {
    load()
    const t = setInterval(load, 10000)
    return () => clearInterval(t)
  }, [load])

  const act = useCallback(async (method: string, params: any, confirmText?: string) => {
    if (confirmText && !confirm(confirmText)) return false
    setBusy(true)
    try {
      setViews((await call(method, params)) || [])
      setErr(null)
      return true
    } catch (e: any) {
      setErr(String(e?.message ?? e))
      return false
    } finally {
      setBusy(false)
    }
  }, [call])

  return (
    <div className="h-full overflow-y-auto p-4">
      <div className="mb-4 max-w-3xl">
        <h2 className="text-sm text-gray-200 font-medium">Tài khoản</h2>
        <p className="mt-1 text-xs text-gray-500 leading-relaxed">
          Token và API key các agent dùng, theo từng provider. Thêm nhiều cái để chia tải: khi một tài khoản hết hạn
          mức, agent tự chuyển sang cái kế tiếp. Giá trị chỉ ghi được, không đọc lại được — trang này chỉ hiện vài
          ký tự cuối. Mỗi tài khoản là setup-token hoặc API key — login CLI không còn dùng cho pool.
        </p>
      </div>
      <AuditPanel call={call} onImported={setViews} />
      {err && <div className="mb-3 text-xs text-red-300 bg-red-500/10 ring-1 ring-red-500/30 rounded p-2 max-w-3xl">{err}</div>}
      <div className="grid grid-cols-1 xl:grid-cols-2 gap-4">
        {views.filter(pv => !pv.vendor).map(pv => <ProviderSection key={pv.provider} call={call} pv={pv} busy={busy} act={act} />)}
      </div>
      <div className="mt-6 mb-2 max-w-3xl">
        <h2 className="text-sm text-gray-200 font-medium">API key của các model khác</h2>
        <p className="mt-1 text-xs text-gray-500 leading-relaxed">
          OpenAI (ChatGPT), DeepSeek, Kimi, GLM, Qwen, MiniMax, Gemini, OpenRouter, xAI. Agent chạy qua opencode nhận key
          qua biến môi trường quen thuộc của từng hãng — key trong kho thắng dòng cùng tên trong .env; trong sandbox của
          khách, key ở lại proxy, agent chỉ thấy token của lượt. Key Claude của Console nhập ở mục Claude Code bên trên
          (loại "API key", vai trò dự phòng). Bấm "kiểm tra" để máy chủ thử key với hãng — giá trị không bao giờ hiện lại.
        </p>
      </div>
      <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-3">
        {views.filter(pv => pv.vendor).map(pv => <VendorSection key={pv.provider} call={call} pv={pv} busy={busy} act={act} />)}
      </div>
    </div>
  )
}
