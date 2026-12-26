import { useCallback, useEffect, useState } from 'react'
import { SHEET_ROW } from '../mobile/Sheet'
import { ProjectBindings, type Binding, type Conn } from './ConnectionsBox'

type Call = (method: string, params?: any) => Promise<any>

// A project's Connectors (coord v37, docs/connections.md): which of the
// workspace's named connections the project uses, per environment. The
// connections themselves — values, sharing, rotation — live on the
// workspace's Connections page; a project only binds them. Agents do the
// same with connection_bind, and ask an admin with connection_request.

const errText = (e: any) => String(e?.message ?? e)

function useProjectConnections(call: Call) {
  const [data, setData] = useState<any>(null)
  const [err, setErr] = useState<string | null>(null)
  const reload = useCallback(async () => {
    try { setData(await call('connections.list')); setErr(null) } catch (e) { setErr(errText(e)) }
  }, [call])
  useEffect(() => { void reload() }, [reload])
  return { data, err, reload }
}

export default function ConnectorsButton({ call, channelID, projectName, compact, row }: {
  call: Call; channelID: string; projectName?: string
  /** compact drops the label below a narrow container (the room header). */
  compact?: boolean
  /** row draws it as a line of the phone's room sheet. */
  row?: boolean
}) {
  const [open, setOpen] = useState(false)
  const { data, err, reload } = useProjectConnections(call)
  const bound: Binding[] = (data?.bindings ?? []).filter((b: Binding) => b.channel_id === channelID)
  const broken = bound.filter(b => b.status !== 'active').length
  const connectors = Array.from(new Set(bound.map(b => b.connector)))
  return (
    <>
      <button
        onClick={() => { setOpen(true); void reload() }}
        title={connectors.length ? `Connectors: ${connectors.join(', ')}` : 'Connectors — Stripe, email, Google, AI…'}
        aria-label="Connectors"
        className={row ? SHEET_ROW : `relative shrink-0 flex items-center gap-1.5 h-7 px-2.5 rounded-full text-[12px] cursor-pointer
          text-fg-muted ring-1 ring-line-strong bg-surface hover:bg-surface-hover hover:text-fg transition-colors duration-150
          focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-fg`}
      >
        <PlugIcon className={row ? 'h-5 w-5 shrink-0 text-fg-muted' : 'h-3.5 w-3.5'} />
        <span className={row ? '' : compact ? 'hidden @6xl:inline' : 'hidden md:inline'}>Connectors</span>
        {connectors.length > 0 && (
          <span className={`min-w-4 h-4 px-1 hidden @md:grid place-items-center rounded-full text-[11px] font-semibold
            ${broken ? 'bg-warn/15 text-warn' : 'bg-surface-hover text-fg-muted'}`}>{connectors.length}</span>
        )}
      </button>
      {open && (
        <ProjectConnectorsDialog call={call} channelID={channelID} projectName={projectName}
          data={data} err={err} reload={reload} onClose={() => { setOpen(false); void reload() }} />
      )}
    </>
  )
}

function ProjectConnectorsDialog({ call, channelID, projectName, data, err, reload, onClose }: {
  call: Call; channelID: string; projectName?: string; data: any; err: string | null
  reload: () => Promise<void>; onClose: () => void
}) {
  const [busy, setBusy] = useState(false)
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null)
  const [want, setWant] = useState('')
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') onClose() }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [onClose])
  const act = async (fn: () => Promise<any>) => {
    setBusy(true); setMsg(null)
    try { await fn(); await reload() } catch (e) { setMsg({ ok: false, text: errText(e) }) } finally { setBusy(false) }
  }
  const conns: Conn[] = data?.connections ?? []
  const byId = Object.fromEntries(conns.map(c => [c.id, c]))
  const projects = (data?.projects ?? []).some((p: any) => p.id === channelID)
    ? data.projects : [...(data?.projects ?? []), { id: channelID, name: projectName ?? channelID }]
  const choices: { id: string; title: string }[] = data?.connectors ?? []

  // "Nhờ agent": the agent binds a shared connection itself (any env), or
  // asks an admin for one; it never asks for a key in chat.
  const askAgent = () => act(async () => {
    if (!want) return
    const chans: any[] = (await call('channels.list')) || []
    const ch = chans.find(x => x.id === channelID)
    const agent = ch?.members?.find((m: any) => m.kind === 'agent')?.id || 'bomclaw'
    const title = choices.find(c => c.id === want)?.title ?? want
    await call('channels.post', {
      channel_id: channelID, notify: [agent],
      body: `@${agent} tích hợp ${title} vào dự án này: connections_list để xem kết nối ${want} của workspace; có thì connection_bind (preview dùng bản test nếu có, prod bản live), chưa có thì connection_request. Đọc connection_guide ${want} rồi viết code gọi qua gateway (BOMCLAW_APP_KEY ở code server) — không đưa khóa vào code hay chat.`,
    })
    setMsg({ ok: true, text: 'Đã nhờ agent — xem trong phòng' })
  })

  return (
    <div className="fixed inset-0 z-50 flex items-start justify-center bg-black/60 p-2 sm:p-4 overflow-y-auto" onClick={onClose}>
      <div role="dialog" aria-label="Connectors của dự án" onClick={e => e.stopPropagation()}
        className="w-full max-w-2xl mt-[8vh] rounded-xl bg-gray-950 ring-1 ring-gray-800 shadow-xl p-5 space-y-4">
        <div className="flex items-start gap-3">
          <PlugIcon className="h-5 w-5 text-gray-400 mt-0.5" />
          <div className="min-w-0 flex-1">
            <h2 className="text-sm font-semibold text-gray-100">Connectors · {projectName ?? channelID}</h2>
            <p className="text-[12px] text-gray-500">Dự án gắn kết nối của workspace theo môi trường. Code gọi qua gateway: <code>/{'<connector>'}/</code> là kết nối gắn cho môi trường đang chạy. Khóa không bao giờ vào code.</p>
          </div>
          <button onClick={onClose} aria-label="Đóng" className="text-gray-500 hover:text-gray-200">✕</button>
        </div>
        {err && <p role="alert" className="text-xs text-red-400">{err}</p>}
        {msg && <p role="status" className={`text-xs ${msg.ok ? 'text-emerald-300' : 'text-red-300'}`}>{msg.text}</p>}
        {data && (
          <ProjectBindings call={call} projects={projects} bindings={data.bindings ?? []} conns={conns} byId={byId}
            canManage={!!data.can_manage} busy={busy} act={act} only={channelID} />
        )}
        <div className="rounded-md ring-1 ring-gray-800 p-3 space-y-2">
          <div className="text-xs text-gray-300">Nhờ agent tích hợp vào app</div>
          <div className="flex flex-wrap gap-2">
            <select value={want} onChange={e => setWant(e.target.value)} aria-label="Dịch vụ"
              className="h-8 rounded bg-gray-900 px-2 text-xs text-gray-100 ring-1 ring-gray-700">
              <option value="">Chọn dịch vụ…</option>
              {choices.map(c => <option key={c.id} value={c.id}>{c.title}</option>)}
            </select>
            <button disabled={busy || !want} onClick={askAgent}
              className="h-8 px-3 rounded-lg text-xs font-medium text-white bg-gradient-to-b from-violet-500 to-violet-600 disabled:opacity-40">Nhờ agent</button>
          </div>
        </div>
        <a href="/app/workspace#connections" className="inline-block text-[12px] text-indigo-300">Quản lý kết nối của workspace (tạo, đổi khóa, chia sẻ) →</a>
      </div>
    </div>
  )
}

export function PlugIcon({ className = '' }: { className?: string }) {
  return (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" className={className} aria-hidden>
      <path d="M7 2.75v3.5M13 2.75v3.5M5 6.25h10v3a5 5 0 0 1-10 0v-3ZM10 14.25v3" />
    </svg>
  )
}
