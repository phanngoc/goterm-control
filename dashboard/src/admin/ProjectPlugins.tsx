import { useCallback, useEffect, useMemo, useState } from 'react'
import { Chip, Contributions, SettingsForm, STATUS_LABEL } from './PluginsPane'
import type {
  HubSetting, ProjectAgentLoad, ProjectAgentStatus, ProjectPlugin, ProjectPluginSource, ProjectPluginsView,
} from './types'

type Call = (method: string, params?: any) => Promise<any>

// A project's Plugins (plan §4.1 of plugins-per-project): which plugins a turn
// inside this project loads, for every agent at once. Connectors showed the
// way: a button in the project's header, the choice written into its
// bomclaw.json, and every agent following it on its next turn.
//
// Every row is computed by the same plugins.Load a turn calls (one per agent,
// in the dashboard process — projects.plugins.list), so the dots and their
// reasons are what each agent is acting under right now. For a member who is
// not the operator, paths arrive relative to the project (or as ~ and
// <agent id>): nothing here treats them as absolute.

const errText = (e: any) => String(e?.message ?? e)

// ErrTrustCodeChanged (internal/gateway/plugintrust.go): the code moved
// between the list the person looked at and their click.
const codeChanged = (e: string) => /changed since it was shown|\(shown [^,]+, now /.test(e)

// Dots: one per agent. Color says the status; the title says why.
const DOT: Record<ProjectAgentStatus, string> = {
  active: 'bg-emerald-400',
  pending: 'bg-amber-400',
  broken: 'bg-red-400',
  disabled: 'bg-gray-600',
  elsewhere: 'bg-gray-600',
  available: 'bg-transparent ring-1 ring-inset ring-gray-500',
  absent: 'bg-transparent ring-1 ring-inset ring-gray-700',
}

function statusLabel(s: ProjectAgentStatus) {
  if (s === 'available') return 'chưa bật ở dự án'
  if (s === 'absent') return 'agent này không có'
  return STATUS_LABEL[s] ?? s
}

const SOURCE: Record<ProjectPluginSource, { label: string; title: string }> = {
  core: { label: 'core', title: 'Plugin lõi của bomclaw — luôn bật ở mọi dự án' },
  repo: { label: 'repo', title: 'Nằm trong repo của dự án (.agents/plugins) — đi theo code, gỡ khỏi repo để tắt' },
  project: { label: 'bomclaw.json', title: 'Bật cho dự án trong bomclaw.json "plugins"' },
  library: { label: 'thư viện', title: 'Có trên máy (ở ít nhất một agent), chưa bật ở dự án này' },
}

const SWITCH_LOCKED: Partial<Record<ProjectPluginSource, string>> = {
  core: 'Plugin lõi — luôn bật',
  repo: 'Nằm trong repo của dự án — gỡ thư mục .agents/plugins/… khỏi repo để tắt',
}

// Order of the "on here" list: what the project chose first, what every
// project has last.
const SOURCE_ORDER: Record<ProjectPluginSource, number> = { repo: 0, project: 1, core: 2, library: 3 }

const fmt = (n: number) => n.toLocaleString('vi-VN')
const short = (fp?: string) => (fp ? fp.replace(/^sha256:/, '').slice(0, 12) : '')
const when = (t?: string) => (t ? new Date(t).toLocaleString('vi-VN') : '')

// Where the code comes from, in words — what a person reads before trusting.
function codeFrom(p: ProjectPlugin): string {
  switch (p.origin) {
    case 'repo': return `trong repo của dự án${p.path ? ': ' + p.path : ''}`
    case 'installed': {
      const s = p.install
      if (!s) return 'cài từ nguồn git'
      return `cài từ ${s.url}${s.ref ? '@' + s.ref : ''}${s.path ? ' · ' + s.path : ''}${s.commit ? ' · commit ' + s.commit.slice(0, 10) : ''}`
    }
    case 'bundled': return 'đi kèm bomclaw'
    case 'agent': return 'plugin do agent viết hoặc sửa trên máy'
    case 'missing': return `chưa có ở agent nào${p.declared_source ? ' — bomclaw.json ghi nguồn ' + p.declared_source : ''}`
  }
}

// Loaded in a turn here: on for the project — or, while plugins.project_scoped
// is off, on any agent that has it (every agent plugin loads then). Trust,
// untrust and config act on what is loaded, not only on what is declared.
const loaded = (p: ProjectPlugin, scoped: boolean) =>
  p.enabled || (!scoped && p.agents.some(a => a.status === 'active' || a.status === 'pending'))

// A trust the project holds, but for code the plugin no longer has.
const staleTrust = (p: ProjectPlugin) => !!p.trust_stale || (!p.trusted && !!p.trusted_by)
// Agents whose next turn here would leave its code off for want of a trust.
const untrustedAgents = (p: ProjectPlugin) => p.agents.filter(a => a.untrusted)

// Something on this row wants a person: an agent that cannot run it, or code
// that will not run until trusted.
function needsLook(p: ProjectPlugin) {
  return p.agents.some(a => a.status === 'pending' || a.status === 'broken') ||
    (p.enabled && p.needs_trust && !p.trusted && untrustedAgents(p).length > 0)
}

export function PuzzleIcon({ className = '' }: { className?: string }) {
  return (
    <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" className={className} aria-hidden>
      <path d="M8 3.5a1.75 1.75 0 0 1 3.5 0V5H15v3.5h-1.5a1.75 1.75 0 0 0 0 3.5H15v3.5h-3.5V14a1.75 1.75 0 0 0-3.5 0v1.5H4.5V12H6a1.75 1.75 0 0 0 0-3.5H4.5V5H8V3.5Z" />
    </svg>
  )
}

// PluginsButton is the header button, beside Connectors. It loads nothing
// until opened: the list runs plugins.Load once per agent.
export default function PluginsButton({ call, channelID, projectName, compact }: {
  call: Call; channelID: string; projectName?: string
  /** compact drops the label below a narrow container (the room header). */
  compact?: boolean
}) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <button
        onClick={() => setOpen(true)}
        title="Plugins của dự án — bật, tin cậy, cấu hình cho mọi agent"
        aria-label="Plugins"
        className="relative shrink-0 flex items-center gap-1.5 h-7 px-2.5 rounded-full text-[12px] cursor-pointer
          text-fg-muted ring-1 ring-line-strong bg-surface hover:bg-surface-hover hover:text-fg transition-colors duration-150
          focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-fg"
      >
        <PuzzleIcon className="h-3.5 w-3.5" />
        <span className={compact ? 'hidden @6xl:inline' : 'hidden md:inline'}>Plugins</span>
      </button>
      {open && <ProjectPluginsDialog call={call} channelID={channelID} projectName={projectName} onClose={() => setOpen(false)} />}
    </>
  )
}

type Act = (method: string, params: Record<string, any>, done: (v: ProjectPluginsView) => string) => Promise<boolean>

export function ProjectPluginsDialog({ call, channelID, projectName, onClose }: {
  call: Call; channelID: string; projectName?: string; onClose: () => void
}) {
  const [data, setData] = useState<ProjectPluginsView | null>(null)
  const [err, setErr] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null)
  const [q, setQ] = useState('')

  const reload = useCallback(async () => {
    try { setData(await call('projects.plugins.list', { channel_id: channelID })); setErr(null) } catch (e) { setErr(errText(e)) }
  }, [call, channelID])
  useEffect(() => { void reload() }, [reload])
  useEffect(() => {
    // Escape in a field leaves the field (a half-typed config stays); anywhere
    // else it closes the dialog.
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      const t = e.target as HTMLElement | null
      if (t?.closest?.('input, select, textarea')) { t.blur(); return }
      onClose()
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [onClose])

  // Every method answers with the view as it is after the change, so one
  // round trip both does it and redraws.
  const act: Act = useCallback(async (method, params, done) => {
    setBusy(true); setMsg(null)
    try {
      const v: ProjectPluginsView = await call(method, { channel_id: channelID, ...params })
      setData(v)
      setMsg({ ok: true, text: done(v) })
      return true
    } catch (e) {
      const text = errText(e)
      if (method === 'projects.plugins.trust' && codeChanged(text)) {
        setMsg({ ok: false, text: `Code của ${params.name} vừa đổi sau khi hiện ở đây — xem lại rồi tin cậy. (${text})` })
        await reload()
      } else {
        setMsg({ ok: false, text })
      }
      return false
    } finally {
      setBusy(false)
    }
  }, [call, channelID, reload])

  const online = useMemo(() => new Map((data?.agents ?? []).map(a => [a.agent_id, a.online])), [data])
  const on = useMemo(() => (data?.plugins ?? []).filter(p => p.enabled)
    .sort((a, b) => SOURCE_ORDER[a.source] - SOURCE_ORDER[b.source] || a.name.localeCompare(b.name)), [data])
  const library = useMemo(() => {
    const needle = q.trim().toLowerCase()
    return (data?.plugins ?? []).filter(p => !p.enabled)
      .filter(p => !needle || p.name.toLowerCase().includes(needle) || (p.description ?? '').toLowerCase().includes(needle))
      .sort((a, b) => a.name.localeCompare(b.name))
  }, [data, q])
  const libraryTotal = (data?.plugins ?? []).filter(p => !p.enabled).length
  const looks = on.filter(needsLook).length
  const name = data?.project || projectName || channelID

  return (
    <div className="fixed inset-0 z-50 flex items-start justify-center bg-black/60 p-2 sm:p-4 overflow-y-auto" onClick={onClose}>
      <div role="dialog" aria-label="Plugins của dự án" onClick={e => e.stopPropagation()}
        className="w-full max-w-2xl mt-2 sm:mt-[6vh] rounded-xl bg-gray-950 ring-1 ring-gray-800 shadow-xl p-3 sm:p-5 space-y-4">
        <div className="flex items-start gap-3">
          <PuzzleIcon className="h-5 w-5 text-gray-400 mt-0.5 shrink-0" />
          <div className="min-w-0 flex-1">
            <h2 className="text-sm font-semibold text-gray-100">Plugins · {name}</h2>
            <p className="text-[12px] text-gray-500 leading-snug">
              Plugin bật ở đây nạp cho <em>mọi</em> agent khi làm việc trong dự án này; lựa chọn ghi vào{' '}
              <code className="font-mono text-gray-400" title={data?.dir}>bomclaw.json</code>. Có hiệu lực ở lượt kế tiếp, không cần restart.
            </p>
          </div>
          <button onClick={onClose} aria-label="Đóng" className="h-7 w-7 -mr-1 -mt-1 grid place-items-center rounded text-gray-500 hover:text-gray-200">✕</button>
        </div>

        {data && !data.project_scoped && (
          <p role="note" data-testid="plugins-unscoped" className="text-[12px] text-amber-300 bg-amber-500/10 ring-1 ring-amber-500/30 rounded p-2 leading-snug">
            Danh sách của dự án <b>chưa có hiệu lực</b> cho lượt chạy: cờ <code className="font-mono">plugins.project_scoped</code> đang
            tắt, nên agent vẫn nạp mọi plugin của mình. Bật hay tắt ở đây vẫn ghi vào bomclaw.json và áp dụng khi cờ bật.
            Tin cậy và cấu hình thì có hiệu lực ngay.
          </p>
        )}

        {data && <LoadLine agents={data.agents} />}

        {(data?.hints ?? []).map(h => (
          <p key={h} className="text-[12px] text-amber-300/90 leading-snug">💡 {h}</p>
        ))}

        {err && <p role="alert" className="text-xs text-red-400 whitespace-pre-wrap">{err}</p>}
        {msg && <p role="status" className={`text-xs whitespace-pre-wrap break-words ${msg.ok ? 'text-emerald-300' : 'text-red-300'}`}>{msg.text}</p>}
        {!data && !err && <p className="text-xs text-gray-500">Đang tính plugin của từng agent…</p>}

        {data && (
          <section aria-label="Đang bật ở dự án này">
            <h3 className="text-[11px] uppercase tracking-wider text-gray-500 mb-1">
              Đang bật ở dự án này · {on.length}
              {looks > 0 && <span className="normal-case tracking-normal text-amber-300"> · {looks} cần xem</span>}
            </h3>
            {on.length === 0 && <p className="text-xs text-gray-600 py-2">Chưa có plugin nào.</p>}
            <ul>
              {on.map(p => <Row key={p.name} p={p} data={data} online={online} busy={busy} act={act} />)}
            </ul>
          </section>
        )}

        {data && libraryTotal > 0 && (
          <section aria-label="Thêm từ thư viện">
            <div className="flex items-center gap-2 mb-1">
              <h3 className="text-[11px] uppercase tracking-wider text-gray-500">Thêm từ thư viện · {libraryTotal}</h3>
              {libraryTotal > 6 && (
                <input value={q} onChange={e => setQ(e.target.value)} placeholder="tìm…" aria-label="Tìm plugin trong thư viện"
                  className="ml-auto w-32 sm:w-44 px-2 py-0.5 text-xs bg-gray-900 rounded ring-1 ring-gray-800 focus:ring-gray-600 text-gray-200 outline-none" />
              )}
            </div>
            <ul>
              {library.map(p => <Row key={p.name} p={p} data={data} online={online} busy={busy} act={act} />)}
              {library.length === 0 && <li className="text-xs text-gray-600 py-2">không có plugin nào khớp</li>}
            </ul>
          </section>
        )}

        {!!data?.errors?.length && (
          <details className="text-[12px] text-red-300/90">
            <summary className="cursor-pointer text-gray-500">{data.errors.length} lỗi khi đọc plugin</summary>
            <ul className="mt-1 space-y-0.5 font-mono break-all">{data.errors.map(e => <li key={e}>{e}</li>)}</ul>
          </details>
        )}

        {data && !data.can_manage && (
          <p className="text-[12px] text-gray-500">Bạn xem được; bật/tắt dành cho người quản lý phòng, tin cậy và cấu hình cho owner/admin của workspace.</p>
        )}
        {data?.dir && (
          <a href="/app/plugins" className="inline-block text-[12px] text-indigo-300">Plugin của từng agent (cài, chép, phạm vi) →</a>
        )}
      </div>
    </div>
  )
}

// LoadLine: what one turn here carries. The biggest agent leads, the rest
// follow quietly — they differ by the agent's own plugins.
function LoadLine({ agents }: { agents: ProjectAgentLoad[] }) {
  if (!agents.length) return null
  const top = [...agents].sort((a, b) => b.here.prompt_chars - a.here.prompt_chars)[0]
  const tools = (n: number, unknown: number) => fmt(n) + (unknown ? '+?' : '')
  const detail = agents.map(a =>
    `${a.agent_id}${a.online ? '' : ' (offline)'}: ${fmt(a.here.prompt_chars)} ký tự · ${a.here.mcp_servers} MCP · ${tools(a.here.tools, a.here.tools_unknown)} tool · ${a.here.plugins} plugin` +
    ` — ngoài dự án ${fmt(a.dm.prompt_chars)} ký tự · ${a.dm.mcp_servers} MCP`).join('\n')
  const h = top.here
  return (
    <div className="rounded-md ring-1 ring-gray-800 bg-gray-900/40 px-3 py-2" title={detail}>
      <p className="text-xs text-gray-300" data-testid="plugins-load">
        Một lượt ở đây nạp: <span className="font-medium text-gray-100">{fmt(h.prompt_chars)} ký tự</span>
        {' · '}<span className="font-medium text-gray-100">{h.mcp_servers} MCP</span>
        {' · '}<span className="font-medium text-gray-100"
          title={h.tools_unknown ? `Chỉ đếm tool của MCP có sẵn của bomclaw; ${h.tools_unknown} MCP khác chưa biết có mấy tool` : undefined}>
          {tools(h.tools, h.tools_unknown)} tool</span>
        {agents.length > 1 && <span className="text-gray-500"> ({top.agent_id})</span>}
      </p>
      <p className="mt-0.5 text-[11px] text-gray-500 leading-snug">
        {agents.length > 1 && agents.filter(a => a !== top).map(a => `${a.agent_id} ${fmt(a.here.prompt_chars)}`).join(' · ')}
        {agents.length > 1 ? ' · ' : ''}ngoài dự án: {fmt(top.dm.prompt_chars)} ký tự · {top.dm.mcp_servers} MCP
      </p>
    </div>
  )
}

// Dots: one per agent. Hover (or tap, on a phone) says the status and why.
function Dots({ p, online, open, onToggle }: { p: ProjectPlugin; online: Map<string, boolean>; open: boolean; onToggle: () => void }) {
  if (!p.agents.length) return null
  const title = p.agents.map(a =>
    `${a.agent_id}${online.get(a.agent_id) === false ? ' (offline)' : ''}: ${statusLabel(a.status)}${a.untrusted ? ' — code chưa chạy (chưa tin cậy)' : ''}` +
    (a.reasons?.length ? '\n  • ' + a.reasons.join('\n  • ') : '')).join('\n')
  return (
    <button type="button" onClick={onToggle} title={title} aria-expanded={open}
      aria-label={`Trạng thái theo agent: ${p.agents.map(a => `${a.agent_id} ${statusLabel(a.status)}`).join(', ')}`}
      data-testid="plugin-dots"
      className="flex items-center gap-1 h-6 px-1 rounded hover:bg-gray-800/60 cursor-pointer">
      {p.agents.map(a => (
        <span key={a.agent_id} data-agent={a.agent_id} data-status={a.status}
          data-untrusted={a.untrusted ? 'true' : undefined}
          className={`h-2.5 w-2.5 rounded-full ${a.untrusted && a.status === 'active' ? 'bg-amber-400' : DOT[a.status] ?? 'bg-gray-600'} ${online.get(a.agent_id) === false ? 'opacity-50' : ''}`} />
      ))}
    </button>
  )
}

function Switch({ on, disabled, title, onChange, label }: {
  on: boolean; disabled?: boolean; title: string; onChange: () => void; label: string
}) {
  return (
    <button type="button" role="switch" aria-checked={on} aria-label={label} title={title} disabled={disabled} onClick={onChange}
      className={`relative shrink-0 h-5 w-9 rounded-full transition-colors duration-150 cursor-pointer disabled:cursor-not-allowed
        ${on ? 'bg-emerald-500' : 'bg-gray-700'} ${disabled ? 'opacity-50' : ''}
        focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-indigo-400`}>
      <span className={`absolute top-0.5 h-4 w-4 rounded-full bg-white shadow transition-[left] duration-150 ${on ? 'left-[1.125rem]' : 'left-0.5'}`} />
    </button>
  )
}

function TrustChip({ p, scoped }: { p: ProjectPlugin; scoped: boolean }) {
  if (!p.needs_trust || !loaded(p, scoped)) return null
  const off = untrustedAgents(p)
  if (p.trusted && off.length > 0) {
    return <Chip tone="amber" title={`Dự án đã tin cậy bản code ${short(p.fingerprint)}, nhưng ${off.map(a => a.agent_id).join(', ')} có bản khác — code ở đó chưa chạy`}>{`đã tin cậy · ${off.length} agent bản khác`}</Chip>
  }
  if (p.trusted) {
    return <Chip tone="sky" title={`Dự án đã tin cậy cho mọi agent${p.trusted_by ? ` — ${p.trusted_by}` : ''}${p.trusted_at ? `, ${when(p.trusted_at)}` : ''} · vân tay ${short(p.fingerprint)}`}>đã tin cậy</Chip>
  }
  if (staleTrust(p)) {
    return <Chip tone="amber" title={p.untrusted_reason || `Dự án đã tin cậy bản code trước${p.trusted_by ? ` (${p.trusted_by})` : ''}; code đổi nên cần tin cậy lại`}>code đã đổi</Chip>
  }
  // untrusted is only decided for an agent that loads it: a plugin every
  // agent has off (disabled, pinned elsewhere) is untrusted nowhere and
  // trusted nowhere either.
  const loading = p.agents.filter(a => a.status === 'active' || a.status === 'pending')
  if (loading.length > 0 && untrustedAgents(p).length === 0) {
    return <Chip title="Mỗi agent đang tự tin cậy nó trong danh sách của mình — dự án chưa tin cậy cho mọi agent">agent tự tin cậy</Chip>
  }
  return <Chip tone="amber" title="Lệnh, env, MCP và hook chưa chạy cho tới khi tin cậy">chưa tin cậy</Chip>
}

function Row({ p, data, online, busy, act }: {
  p: ProjectPlugin; data: ProjectPluginsView; online: Map<string, boolean>; busy: boolean; act: Act
}) {
  const [why, setWhy] = useState(false)
  // The code the trust box opened on: what the person is reading. A redraw
  // (another row's action) may bring newer code; the box then says so, and
  // the click still sends this one, so the server refuses what was not read.
  const [trusting, setTrusting] = useState<string | null>(null)
  const [config, setConfig] = useState(false)
  const locked = SWITCH_LOCKED[p.source]
  const isLoaded = loaded(p, data.project_scoped)
  const wantsTrust = isLoaded && p.needs_trust && !p.trusted && p.origin !== 'missing'
  const trouble = p.agents.filter(a => a.status === 'pending' || a.status === 'broken')
  // SettingsForm is the hub's: "configured" there is "the project holds a value" here.
  const settings: HubSetting[] = useMemo(() => (p.settings ?? []).map(s => ({ ...s, configured: s.set })), [p.settings])
  const missingRequired = settings.some(s => s.required && !s.set && !s.default)

  const toggle = () => act('projects.plugins.set', { name: p.name, enabled: !p.enabled }, v => {
    const c = v.change
    if (c && !c.changed) return `${p.name}: không đổi gì (${c.message})`
    return p.enabled ? `Đã tắt ${p.name} ở dự án này — ghi vào bomclaw.json` : `Đã bật ${p.name} ở dự án này — ghi vào bomclaw.json`
  })

  return (
    <li className="border-b border-gray-800/60 last:border-0 py-2" data-plugin={p.name}>
      <div className="flex items-center gap-2 flex-wrap">
        <span className="text-sm text-gray-100 font-medium">{p.name}</span>
        <Chip title={SOURCE[p.source].title} tone={p.source === 'repo' ? 'amber' : 'gray'}>{SOURCE[p.source].label}</Chip>
        {p.origin === 'installed' && <Chip title={codeFrom(p)}>git</Chip>}
        {p.origin === 'missing' && <Chip tone="amber" title={codeFrom(p)}>chưa cài</Chip>}
        {p.version && <span className="text-[11px] text-gray-600 font-mono">v{p.version}</span>}
        <TrustChip p={p} scoped={data.project_scoped} />

        <div className="ml-auto flex items-center gap-1.5">
          <Dots p={p} online={online} open={why} onToggle={() => setWhy(w => !w)} />
          {settings.length > 0 && isLoaded && (
            <button type="button" onClick={() => setConfig(c => !c)} aria-expanded={config}
              title="Cấu hình của plugin ở dự án này — đè giá trị của từng agent"
              className={`px-1.5 py-0.5 text-[12px] rounded ring-1 ${missingRequired
                ? 'ring-amber-500/40 text-amber-300' : 'ring-gray-800 text-gray-400 hover:text-indigo-300 hover:ring-indigo-500/40'}`}>
              cấu hình
            </button>
          )}
          {wantsTrust && (
            <button type="button" disabled={busy || !data.can_trust || !p.fingerprint} onClick={() => setTrusting(t => (t ? null : p.fingerprint ?? null))} aria-expanded={!!trusting}
              title={!data.can_trust ? 'Chỉ owner hoặc admin của workspace tin cậy được'
                : !p.fingerprint ? 'Không đọc được code của plugin để lấy vân tay' : 'Tin cậy cho mọi agent trong dự án — xem trước những gì sẽ chạy'}
              className="px-1.5 py-0.5 text-[12px] rounded ring-1 ring-amber-500/40 text-amber-300 hover:bg-amber-500/10 disabled:opacity-40 disabled:cursor-not-allowed">
              {staleTrust(p) ? 'tin cậy lại…' : 'tin cậy…'}
            </button>
          )}
          {isLoaded && (p.trusted || !!p.trusted_by) && data.can_trust && (
            <button type="button" disabled={busy}
              onClick={() => { if (confirm(`Bỏ tin cậy "${p.name}" ở dự án ${data.project}?\n\nLệnh, env, MCP và hook của nó dừng ở lượt kế tiếp của mọi agent; skill và prompt vẫn dùng.`)) void act('projects.plugins.trust', { name: p.name, trusted: false }, () => `Đã bỏ tin cậy ${p.name}`) }}
              title="Bỏ tin cậy cho cả dự án"
              className="px-1.5 py-0.5 text-[12px] rounded ring-1 ring-gray-800 text-gray-500 hover:text-amber-300">
              bỏ tin cậy
            </button>
          )}
          <Switch on={p.enabled} label={`${p.enabled ? 'Tắt' : 'Bật'} ${p.name} ở dự án này`}
            disabled={busy || !!locked || !data.can_manage}
            title={locked ?? (!data.can_manage ? 'Chỉ người quản lý phòng đổi được' : p.enabled ? 'Tắt ở dự án này — agent không nạp nó trong dự án từ lượt sau' : 'Bật ở dự án này — mọi agent nạp nó từ lượt sau')}
            onChange={toggle} />
        </div>
      </div>

      {p.description && <p className="mt-0.5 text-xs text-gray-500 leading-snug line-clamp-2">{p.description}</p>}
      {(p.skills?.length || p.commands?.length || p.mcp?.length || p.hooks?.length) ? (
        <div className="flex flex-wrap items-start gap-1">
          {p.kind === 'plugin' && !!p.skills?.length && (
            <span className="mt-1"><Chip title={p.skills.join(', ')}>{p.skills.length} skill</Chip></span>
          )}
          <Contributions p={p} />
        </div>
      ) : null}

      {why && (
        <ul className="mt-1.5 space-y-0.5 text-[12px]" aria-label={`Trạng thái ${p.name} theo agent`}>
          {p.agents.map(a => (
            <li key={a.agent_id} className="flex gap-2">
              <span className={`mt-1.5 h-2 w-2 shrink-0 rounded-full ${DOT[a.status] ?? 'bg-gray-600'}`} />
              <span className="font-mono text-gray-300">{a.agent_id}</span>
              <span className="text-gray-500 break-words min-w-0">{statusLabel(a.status)}{a.untrusted ? ' — code chưa chạy (chưa tin cậy)' : ''}{online.get(a.agent_id) === false ? ' · offline' : ''}{a.reasons?.length ? ' — ' + a.reasons.join('; ') : ''}</span>
            </li>
          ))}
          <li className="text-gray-600 pl-4">code: {codeFrom(p)}</li>
        </ul>
      )}
      {!why && isLoaded && trouble.map(a => (
        <p key={a.agent_id} className={`mt-0.5 text-[12px] break-words ${a.status === 'broken' ? 'text-red-300' : 'text-amber-300'}`}>
          • {a.agent_id}: {a.reasons?.join('; ') || statusLabel(a.status)}
        </p>
      ))}
      {isLoaded && p.untrusted_reason && <p className="mt-0.5 text-[12px] text-amber-300/80 break-words">• {p.untrusted_reason}</p>}

      {trusting && wantsTrust && (
        <TrustBox p={p} project={data.project} busy={busy} opened={trusting} onCancel={() => setTrusting(null)}
          onReread={() => setTrusting(p.fingerprint ?? null)}
          onTrust={async () => {
            const ok = await act('projects.plugins.trust', { name: p.name, trusted: true, fingerprint: trusting },
              () => `Đã tin cậy ${p.name} cho mọi agent trong dự án`)
            // Refused as "vừa đổi": the list reloads and the box asks for a
            // re-read before the newer code can be trusted.
            if (ok) setTrusting(null)
          }} />
      )}

      {config && settings.length > 0 && (
        data.can_trust
          ? <SettingsForm settings={settings} busy={busy}
              onSave={values => act('projects.plugins.config', { name: p.name, values }, () => `Đã lưu cấu hình ${p.name} cho dự án`)} />
          : <p className="mt-1 text-[12px] text-gray-500">Chỉ owner hoặc admin của workspace sửa cấu hình được.</p>
      )}
    </li>
  )
}

// TrustBox says exactly what will start running, for every agent in the
// project, before the click that lets it — and which code that is. The trust
// is held to that code: the fingerprint shown is the one sent.
function TrustBox({ p, project, busy, opened, onTrust, onCancel, onReread }: {
  p: ProjectPlugin; project: string; busy: boolean; opened: string
  onTrust: () => void; onCancel: () => void; onReread: () => void
}) {
  const moved = !!p.fingerprint && p.fingerprint !== opened
  const runs: [string, string[] | undefined][] = [
    ['lệnh', p.commands], ['MCP', p.mcp], ['hook', p.hooks],
  ]
  // env: what the manifest sets in every turn (NODE_OPTIONS, PATH… run code
  // on their own). The settings' variables are only values handed to it.
  const envs = p.env ?? []
  const vars = (p.settings ?? []).map(s => s.var).filter(Boolean)
  const listed = runs.some(([, l]) => l?.length) || envs.length > 0
  return (
    <div role="group" aria-label={`Tin cậy ${p.name}`} className="mt-2 rounded-md ring-1 ring-amber-500/30 bg-amber-500/5 p-3 space-y-1.5 text-[12px]">
      <p className="text-gray-200">
        Tin cậy <b>{p.name}</b> cho mọi agent trong <b>{project}</b>? Từ lượt kế tiếp sẽ chạy:
      </p>
      <ul className="space-y-0.5">
        {runs.filter(([, l]) => l?.length).map(([k, l]) => (
          <li key={k} className="text-gray-400">{k}: <span className="font-mono text-gray-200 break-all">{l!.join(k === 'hook' ? ' · ' : ', ')}</span></li>
        ))}
        {envs.length > 0 && <li className="text-gray-400">env của mọi lượt: <span className="font-mono text-gray-200 break-all">{envs.join(' ')}</span></li>}
        {vars.length > 0 && <li className="text-gray-400">cấu hình nhận qua: <span className="font-mono text-gray-200 break-all">{vars.map(v => '$' + v).join(' ')}</span></li>}
        {/* needs_trust says it runs code: never tell the person nothing will. */}
        {!listed && <li className="text-amber-300/90">Plugin này chạy code mà danh sách không kể ra (env, thư mục bin/) — đọc plugin.yaml trước khi tin cậy.</li>}
      </ul>
      {p.hooks?.length ? <p className="text-amber-300/90">Hook chạy trước hoặc sau MỌI lần agent gọi tool khớp.</p> : null}
      <p className="text-gray-400">
        Vân tay code: <span className="font-mono text-gray-200" title={p.fingerprint} data-testid="trust-fingerprint">{short(p.fingerprint) || '—'}</span>
        {staleTrust(p) && p.trusted_by && <> · lần trước do {p.trusted_by} tin cậy, cho bản code cũ</>}
      </p>
      <p className="text-gray-500 break-words">Gắn với đúng code này: code đổi thì phải tin cậy lại. Code {codeFrom(p)}.</p>
      {moved && (
        <p role="alert" className="text-amber-300">
          Code vừa đổi khi hộp này đang mở ({short(opened)} → {short(p.fingerprint)}) — đọc lại danh sách trên rồi xác nhận.{' '}
          <button type="button" onClick={onReread} className="underline">Đã đọc lại</button>
        </p>
      )}
      <div className="flex gap-2 pt-1">
        <button type="button" disabled={busy || moved} onClick={onTrust}
          className="h-7 px-3 rounded-lg text-xs font-medium ring-1 ring-amber-500/50 bg-amber-500/15 text-amber-300 hover:bg-amber-500/25 disabled:opacity-40">Tin cậy cho cả dự án</button>
        <button type="button" onClick={onCancel} className="h-7 px-2 text-xs text-gray-400 hover:text-gray-200">huỷ</button>
      </div>
    </div>
  )
}
