import { useCallback, useEffect, useMemo, useState } from 'react'
import { usePeople } from '../lib/session'
import { ago } from './format'

type Call = (method: string, params?: any) => Promise<any>

// A workspace's internet policy: what its agents may reach from their
// sandbox (internal/egress, coord/network.go). Modelled on Devin's security
// profiles — open by default, an allowlist or nothing at all, a deny list on
// top, a floor nobody lifts, and the hosts the policy refused listed with an
// "allow" button, the way Devin asks before reaching a blocked host.
//
// Every member sees it (knowing why the agent could not open a page is half
// of asking for it); owners and admins change it. A change applies from the
// agent's next turn.

type Mode = 'open' | 'allowlist' | 'off'

interface Block {
  host: string; reason: string; count: number
  first_at: string; last_at: string; last_agent?: string; last_channel?: string
}

interface NetworkView {
  workspace_id: string
  mode: Mode
  allow: string[]
  deny: string[]
  updated_by?: string
  updated_at?: string
  can_manage: boolean
  sandboxed: boolean
  registries: string[]
  blocked: Block[]
}

const MODES: { id: Mode; title: string; body: string }[] = [
  {
    id: 'open', title: 'Mở Internet (mặc định)',
    body: 'Agent đọc được mọi trang web công khai qua HTTPS/HTTP: tra cứu, đọc tài liệu, tóm tắt tin, cài thư viện. Danh sách chặn bên dưới vẫn áp dụng.',
  },
  {
    id: 'allowlist', title: 'Chỉ trang được phép',
    body: 'Agent chỉ tới được các tên miền trong danh sách cho phép, cộng các registry cần để làm code (GitHub, npm, PyPI, Go).',
  },
  {
    id: 'off', title: 'Tắt Internet',
    body: 'Agent không ra ngoài được. Vẫn trả lời, vẫn dùng tool của bomclaw và file trong workspace. Bước build khi publish vẫn tải được thư viện từ registry.',
  },
]

const REASONS: Record<string, string> = {
  off: 'Internet đang tắt',
  not_allowed: 'Không có trong danh sách cho phép',
  denied: 'Trong danh sách chặn',
  port: 'Cổng ngoài 80/443',
  private: 'Địa chỉ nội bộ',
}

// The floor: refused in every mode, so no button offers to allow it.
const FLOOR = new Set(['port', 'private'])

const btn = 'px-2.5 py-1 rounded-md text-xs ring-1 ring-gray-700 hover:bg-gray-800 disabled:opacity-50'
const area = 'w-full min-h-[6rem] px-2.5 py-1.5 bg-gray-800 rounded-md border border-gray-700 focus:border-gray-500 focus:outline-none text-sm font-mono disabled:opacity-60'

const lines = (s: string) => s.split(/[\n,]+/).map(x => x.trim()).filter(Boolean)
const same = (a: string[], b: string[]) => a.length === b.length && a.every((x, i) => x === b[i])

export default function NetworkPane({ call }: { call: Call }) {
  const [view, setView] = useState<NetworkView | null>(null)
  const [mode, setMode] = useState<Mode>('open')
  const [allow, setAllow] = useState('')
  const [deny, setDeny] = useState('')
  const [err, setErr] = useState('')
  const [saved, setSaved] = useState('')
  const [busy, setBusy] = useState(false)
  const people = usePeople(s => s.people)

  const take = useCallback((v: NetworkView) => {
    setView(v)
    setMode(v.mode)
    setAllow(v.allow.join('\n'))
    setDeny(v.deny.join('\n'))
  }, [])

  const load = useCallback(async () => {
    try {
      take(await call('workspace.network'))
      setErr('')
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
  }, [call, take])
  useEffect(() => { load() }, [load])

  const dirty = useMemo(() => !!view && (mode !== view.mode || !same(lines(allow), view.allow) || !same(lines(deny), view.deny)), [view, mode, allow, deny])

  const save = async (next?: { mode?: Mode; allow?: string[]; deny?: string[] }) => {
    setBusy(true)
    setSaved('')
    try {
      const v: NetworkView = await call('workspace.set_network', {
        mode: next?.mode ?? mode,
        allow: next?.allow ?? lines(allow),
        deny: next?.deny ?? lines(deny),
      })
      take(v)
      setErr('')
      setSaved('Đã lưu. Áp dụng từ lượt chạy kế tiếp của agent.')
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  const dismiss = async (host: string) => {
    try { take(await call('workspace.network_dismiss', { hosts: [host] })) } catch (e: any) { setErr(String(e?.message ?? e)) }
  }

  // What "Cho phép" does depends on why the host was refused.
  const allowHost = (b: Block) => {
    if (!view) return
    if (b.reason === 'denied') {
      // Only an entry naming this host is taken off: lifting "*.x" for one
      // of its names would open all the others too.
      if (!view.deny.includes(b.host)) {
        setErr(`${b.host} bị chặn bởi một mẫu có * trong danh sách chặn. Sửa danh sách chặn ở trên nếu muốn mở nó.`)
        return
      }
      return save({ mode: view.mode, allow: view.allow, deny: view.deny.filter(p => p !== b.host) })
    }
    if (b.reason === 'not_allowed') return save({ mode: view.mode, allow: [...view.allow, b.host], deny: view.deny })
  }

  if (!view) {
    return <div className="p-6 text-sm text-gray-500">{err || 'Đang tải…'}</div>
  }
  const edit = view.can_manage && view.sandboxed
  const who = view.updated_by ? (people[view.updated_by]?.display_name || people[view.updated_by]?.username || view.updated_by) : ''

  return (
    <div className="h-full overflow-y-auto">
      <div className="max-w-3xl mx-auto px-4 py-4 md:p-6 space-y-6">
        <header>
          <h1 className="text-lg font-semibold text-gray-100 max-md:hidden">Bảo mật Internet</h1>
          <p className="mt-1 text-sm text-gray-400">
            Agent của workspace chạy trong sandbox riêng, không có mạng. Mọi kết nối ra ngoài đi qua proxy của hệ thống,
            và proxy làm theo chính sách ở đây.
          </p>
        </header>

        {!view.sandboxed && (
          <div className="rounded-md bg-indigo-500/10 ring-1 ring-indigo-500/30 px-3 py-2 text-sm text-indigo-200">
            Đây là workspace của operator: agent chạy trực tiếp trên máy, không qua sandbox, nên chính sách này không áp dụng.
          </div>
        )}
        {view.sandboxed && !view.can_manage && (
          <div className="rounded-md bg-gray-800/60 ring-1 ring-gray-700 px-3 py-2 text-sm text-gray-300">
            Chỉ owner hoặc admin của workspace sửa được trang này. Cần mở một trang web cho agent thì nhờ họ thêm vào danh sách cho phép.
          </div>
        )}
        {err && <div role="alert" className="rounded-md bg-red-500/10 ring-1 ring-red-500/30 px-3 py-2 text-sm text-red-300">{err}</div>}

        <section className="space-y-2" aria-labelledby="net-mode">
          <h2 id="net-mode" className="text-sm font-semibold text-gray-300">Agent được ra Internet tới đâu</h2>
          <div role="radiogroup" className="space-y-2">
            {MODES.map(m => (
              <label key={m.id}
                className={`flex gap-3 rounded-lg p-3 ring-1 cursor-pointer ${mode === m.id ? 'ring-indigo-500/60 bg-indigo-500/5' : 'ring-gray-800 hover:bg-gray-900/60'} ${edit ? '' : 'cursor-default opacity-90'}`}>
                <input type="radio" name="net-mode" value={m.id} checked={mode === m.id} disabled={!edit}
                  onChange={() => setMode(m.id)} className="mt-1 accent-indigo-500" />
                <span>
                  <span className="block text-sm font-medium text-gray-100">{m.title}</span>
                  <span className="block text-xs text-gray-400 mt-0.5">{m.body}</span>
                </span>
              </label>
            ))}
          </div>
        </section>

        {mode === 'allowlist' && (
          <section className="space-y-2">
            <h2 className="text-sm font-semibold text-gray-300">Danh sách cho phép</h2>
            <p className="text-xs text-gray-400">
              Mỗi dòng một mục: <code>tinhte.vn</code>, <code>*.vnexpress.net</code> (mọi tên miền con), một IP hoặc dải <code>203.0.113.0/24</code>.
              Dán cả đường link cũng được, hệ thống tự lấy tên miền.
            </p>
            <textarea aria-label="Danh sách cho phép" className={area} value={allow} disabled={!edit}
              onChange={e => setAllow(e.target.value)} placeholder={'tinhte.vn\n*.vnexpress.net'} />
            <div className="text-xs text-gray-500">
              <div className="mb-1">Luôn được phép ở chế độ này:</div>
              <div className="flex flex-wrap gap-1.5">
                {view.registries.map(r => <code key={r} className="rounded bg-gray-800/70 px-1.5 py-0.5 text-gray-400 break-all">{r}</code>)}
              </div>
            </div>
          </section>
        )}

        {mode !== 'off' && (
          <section className="space-y-2">
            <h2 className="text-sm font-semibold text-gray-300">Danh sách chặn</h2>
            <p className="text-xs text-gray-400">Những tên miền agent không bao giờ được tới, kể cả khi đang mở Internet. Cùng cú pháp như trên.</p>
            <textarea aria-label="Danh sách chặn" className={area} value={deny} disabled={!edit}
              onChange={e => setDeny(e.target.value)} placeholder={'*.casino.example\npastebin.com'} />
          </section>
        )}

        {edit && (
          <div className="flex items-center gap-3">
            <button type="button" onClick={() => save()} disabled={!dirty || busy}
              className="px-3 py-1.5 rounded-md text-sm bg-brand hover:bg-brand-hover text-white disabled:opacity-50">
              {busy ? 'Đang lưu…' : 'Lưu thay đổi'}
            </button>
            {dirty && <button type="button" className={btn} onClick={() => take(view)}>Huỷ</button>}
            {saved && !dirty && <span role="status" className="text-xs text-emerald-300">{saved}</span>}
          </div>
        )}
        <p className="text-xs text-gray-500">
          Thay đổi áp dụng từ lượt chạy kế tiếp của agent.
          {view.updated_at && ` Sửa lần cuối bởi ${who || 'operator'} · ${ago(view.updated_at)}.`}
          {!view.updated_at && ' Workspace đang dùng mặc định (Mở Internet).'}
        </p>

        <section className="rounded-lg ring-1 ring-gray-800 p-4 space-y-2 bg-gray-900/40">
          <h2 className="text-sm font-semibold text-gray-300">Luôn bị chặn, ở mọi chế độ</h2>
          <ul className="text-xs text-gray-400 list-disc pl-5 space-y-1">
            <li>Mạng nội bộ và địa chỉ private (127.0.0.1, 10.x, 192.168.x, 100.64.x…), kể cả khi một tên miền trỏ về đó.</li>
            <li>Metadata của cloud (169.254.169.254) và các địa chỉ link-local.</li>
            <li>Cổng ngoài 80 và 443: SSH, SMTP, database… của máy ngoài.</li>
            <li>Khoá thật của model không bao giờ vào sandbox: agent chỉ giữ một token dùng cho đúng một lượt chạy.</li>
          </ul>
        </section>

        <section className="space-y-2">
          <div className="flex items-baseline justify-between">
            <h2 className="text-sm font-semibold text-gray-300">Bị chặn gần đây · {view.blocked.length}</h2>
            <button type="button" className={btn} onClick={load}>Tải lại</button>
          </div>
          {view.blocked.length === 0 ? (
            <p className="text-xs text-gray-500">Chưa có kết nối nào bị chặn.</p>
          ) : (
            <div className="rounded-lg ring-1 ring-gray-800 overflow-hidden">
              <table className="w-full text-sm">
                <thead className="bg-gray-900/60 text-xs text-gray-400">
                  <tr>
                    <th className="text-left font-medium px-3 py-2">Tên miền</th>
                    <th className="text-left font-medium px-3 py-2">Lý do</th>
                    <th className="text-right font-medium px-3 py-2">Số lần</th>
                    <th className="text-left font-medium px-3 py-2">Lần cuối</th>
                    {edit && <th className="px-3 py-2"><span className="sr-only">Thao tác</span></th>}
                  </tr>
                </thead>
                <tbody>
                  {view.blocked.map(b => (
                    <tr key={b.host} className="border-t border-gray-800">
                      <td className="px-3 py-2 font-mono text-gray-200 break-all">{b.host}</td>
                      <td className="px-3 py-2 text-xs text-gray-400">{REASONS[b.reason] ?? b.reason}</td>
                      <td className="px-3 py-2 text-right tabular-nums text-gray-300">{b.count}</td>
                      <td className="px-3 py-2 text-xs text-gray-400">{ago(b.last_at)}{b.last_agent ? ` · @${b.last_agent}` : ''}</td>
                      {edit && (
                        <td className="px-3 py-2 text-right whitespace-nowrap space-x-1.5">
                          {!FLOOR.has(b.reason) && b.reason !== 'off' && view.mode !== 'off' && (
                            <button type="button" className={btn} disabled={busy} onClick={() => allowHost(b)}>Cho phép</button>
                          )}
                          <button type="button" className={btn} onClick={() => dismiss(b.host)}>Bỏ qua</button>
                        </td>
                      )}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          {edit && view.mode === 'off' && view.blocked.length > 0 && (
            <p className="text-xs text-gray-500">Internet đang tắt: muốn cho agent tới các trang này, đổi chế độ ở trên.</p>
          )}
        </section>
      </div>
    </div>
  )
}
