import { useCallback, useEffect, useMemo, useState } from 'react'
import { Chip, Contributions, SettingsForm, STATUS_LABEL } from './PluginsPane'
import type { PluginStatus, ProjectLoad, ProjectPlugin, ProjectPluginOrigin, ProjectPluginsView } from './types'

type Call = (method: string, params?: any) => Promise<any>

// A project's Plugins (plan §4.1 of plugins-per-project): which plugins a turn
// inside this project loads, for every agent at once. Connectors showed the
// way: a button in the project's header, the choice written into its
// bomclaw.json, and every agent following it on its next turn.
//
// Every row is computed by the same plugins.Load a turn calls (one per agent,
// in the dashboard process — projects.plugins.list), so the dots and their
// reasons are what each agent is acting under right now.

const errText = (e: any) => String(e?.message ?? e)

// Dots: one per agent. Color says the status; the title says why.
const DOT: Record<PluginStatus, string> = {
  active: 'bg-emerald-400',
  pending: 'bg-amber-400',
  broken: 'bg-red-400',
  disabled: 'bg-gray-600',
  elsewhere: 'bg-gray-600',
  available: 'bg-transparent ring-1 ring-inset ring-gray-500',
}

const ORIGIN: Record<ProjectPluginOrigin, { label: string; title: string }> = {
  core: { label: 'core', title: 'Plugin lõi của bomclaw — luôn bật ở mọi dự án' },
  repo: { label: 'repo', title: 'Nằm trong repo của dự án (.agents/plugins) — đi theo code, gỡ khỏi repo để tắt' },
  declared: { label: 'bomclaw.json', title: 'Bật cho dự án trong bomclaw.json "plugins"' },
  library: { label: 'thư viện', title: 'Có sẵn trên máy, chưa bật ở dự án này' },
}

const SWITCH_LOCKED: Partial<Record<ProjectPluginOrigin, string>> = {
  core: 'Plugin lõi — luôn bật',
  repo: 'Nằm trong repo của dự án — gỡ thư mục .agents/plugins/… khỏi repo để tắt',
}

// Order of the "on here" list: what the project chose first, what every
// project has last.
const ORIGIN_ORDER: Record<ProjectPluginOrigin, number> = { repo: 0, declared: 1, core: 2, library: 3 }

const fmt = (n: number) => n.toLocaleString('vi-VN')
const short = (fp?: string) => (fp ? fp.replace(/^sha256:/, '').slice(0, 12) : '')

// Something on this row wants a person: an agent that cannot run it, or code
// that will not run until trusted.
function needsLook(p: ProjectPlugin) {
  return p.agents.some(a => a.status === 'pending' || a.status === 'broken') ||
    (p.enabled && p.needs_trust && (!p.trusted || !!p.trust_stale))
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
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') onClose() }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [onClose])

  const act = useCallback(async (method: string, params: Record<string, any>, done: string) => {
    setBusy(true); setMsg(null)
    try {
      await call(method, { channel_id: channelID, ...params })
      setMsg({ ok: true, text: done })
      await reload()
    } catch (e) {
      setMsg({ ok: false, text: errText(e) })
    } finally {
      setBusy(false)
    }
  }, [call, channelID, reload])

  const on = useMemo(() => (data?.plugins ?? []).filter(p => p.enabled)
    .sort((a, b) => ORIGIN_ORDER[a.origin] - ORIGIN_ORDER[b.origin] || a.name.localeCompare(b.name)), [data])
  const library = useMemo(() => {
    const needle = q.trim().toLowerCase()
    return (data?.plugins ?? []).filter(p => !p.enabled)
      .filter(p => !needle || p.name.toLowerCase().includes(needle) || (p.description ?? '').toLowerCase().includes(needle))
      .sort((a, b) => a.name.localeCompare(b.name))
  }, [data, q])
  const libraryTotal = (data?.plugins ?? []).filter(p => !p.enabled).length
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
              <code className="font-mono text-gray-400">bomclaw.json</code>. Có hiệu lực ở lượt kế tiếp, không cần restart.
            </p>
          </div>
          <button onClick={onClose} aria-label="Đóng" className="h-7 w-7 -mr-1 -mt-1 grid place-items-center rounded text-gray-500 hover:text-gray-200">✕</button>
        </div>

        {data && !data.scoped && (
          <p role="note" className="text-[12px] text-amber-300 bg-amber-500/10 ring-1 ring-amber-500/30 rounded p-2 leading-snug">
            Cờ <code className="font-mono">plugins.project_scoped</code> trên máy này đang tắt: bật hay tắt ở đây vẫn ghi vào
            bomclaw.json, nhưng agent chưa theo danh sách của dự án — chúng vẫn nạp mọi plugin của mình. Tin cậy và cấu hình
            thì có hiệu lực ngay.
          </p>
        )}

        {data && <LoadLine load={data.load} dm={data.load_dm} />}

        {(data?.hints ?? []).map(h => (
          <p key={h} className="text-[12px] text-amber-300/90 leading-snug">💡 {h}</p>
        ))}

        {err && <p role="alert" className="text-xs text-red-400 whitespace-pre-wrap">{err}</p>}
        {msg && <p role="status" className={`text-xs whitespace-pre-wrap ${msg.ok ? 'text-emerald-300' : 'text-red-300'}`}>{msg.text}</p>}
        {!data && !err && <p className="text-xs text-gray-500">Đang tính plugin của từng agent…</p>}

        {data && (
          <section aria-label="Đang bật ở dự án này">
            <h3 className="text-[11px] uppercase tracking-wider text-gray-500 mb-1">Đang bật ở dự án này · {on.length}</h3>
            {on.length === 0 && <p className="text-xs text-gray-600 py-2">Chưa có plugin nào.</p>}
            <ul>
              {on.map(p => (
                <Row key={p.name} p={p} data={data} busy={busy} act={act} />
              ))}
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
              {library.map(p => (
                <Row key={p.name} p={p} data={data} busy={busy} act={act} />
              ))}
              {library.length === 0 && <li className="text-xs text-gray-600 py-2">không có plugin nào khớp</li>}
            </ul>
          </section>
        )}

        {data && !data.can_manage && (
          <p className="text-[12px] text-gray-500">Bạn xem được; bật/tắt dành cho người quản lý phòng, tin cậy và cấu hình cho owner/admin của workspace.</p>
        )}
        {data?.can_trust && (
          <a href="/app/plugins" className="inline-block text-[12px] text-indigo-300">Plugin của từng agent (cài, chép, phạm vi) →</a>
        )}
      </div>
    </div>
  )
}

// LoadLine: what one turn here carries. The biggest agent leads, the rest
// follow quietly — they differ by the agent's own plugins.
function LoadLine({ load, dm }: { load: ProjectLoad[]; dm?: ProjectPluginsView['load_dm'] }) {
  if (!load.length) return null
  const top = [...load].sort((a, b) => b.prompt_chars - a.prompt_chars)[0]
  const tools = (l: ProjectLoad) => (l.tools == null ? '?' : fmt(l.tools) + (l.tools_unknown ? '+?' : ''))
  const detail = load.map(l => `${l.agent_id}: ${fmt(l.prompt_chars)} ký tự · ${l.mcp_servers} MCP · ${tools(l)} tool`).join('\n')
  return (
    <div className="rounded-md ring-1 ring-gray-800 bg-gray-900/40 px-3 py-2" title={detail}>
      <p className="text-xs text-gray-300" data-testid="plugins-load">
        Một lượt ở đây nạp: <span className="font-medium text-gray-100">{fmt(top.prompt_chars)} ký tự</span>
        {' · '}<span className="font-medium text-gray-100">{top.mcp_servers} MCP</span>
        {' · '}<span className="font-medium text-gray-100" title={top.tools == null || top.tools_unknown ? 'Chỉ đếm tool của MCP có sẵn của bomclaw; MCP của bên thứ ba chưa biết có mấy tool' : undefined}>{tools(top)} tool</span>
        {load.length > 1 && <span className="text-gray-500"> ({top.agent_id})</span>}
      </p>
      <p className="mt-0.5 text-[11px] text-gray-500 leading-snug">
        {load.length > 1 && load.filter(l => l !== top).map(l => `${l.agent_id} ${fmt(l.prompt_chars)}`).join(' · ')}
        {dm && <>{load.length > 1 ? ' · ' : ''}ngoài dự án: {fmt(dm.prompt_chars)} ký tự · {dm.mcp_servers} MCP</>}
      </p>
    </div>
  )
}

// Dots: one per agent. Hover (or tap, on a phone) says the status and why.
function Dots({ p, open, onToggle }: { p: ProjectPlugin; open: boolean; onToggle: () => void }) {
  if (!p.agents.length) return null
  const title = p.agents.map(a =>
    `${a.agent_id}${a.online ? '' : ' (offline)'}: ${STATUS_LABEL[a.status] ?? a.status}` +
    (a.reasons?.length ? '\n  • ' + a.reasons.join('\n  • ') : '')).join('\n')
  return (
    <button type="button" onClick={onToggle} title={title} aria-expanded={open}
      aria-label={`Trạng thái theo agent: ${p.agents.map(a => `${a.agent_id} ${STATUS_LABEL[a.status] ?? a.status}`).join(', ')}`}
      className="flex items-center gap-1 h-6 px-1 rounded hover:bg-gray-800/60 cursor-pointer">
      {p.agents.map(a => (
        <span key={a.agent_id} data-agent={a.agent_id} data-status={a.status}
          className={`h-2.5 w-2.5 rounded-full ${DOT[a.status] ?? 'bg-gray-600'} ${a.online ? '' : 'opacity-50'}`} />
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

function Row({ p, data, busy, act }: {
  p: ProjectPlugin; data: ProjectPluginsView; busy: boolean
  act: (method: string, params: Record<string, any>, done: string) => Promise<void>
}) {
  const [why, setWhy] = useState(false)
  const [trusting, setTrusting] = useState(false)
  const [config, setConfig] = useState(false)
  const locked = SWITCH_LOCKED[p.origin]
  const projectTrusted = p.trusted_by === 'project' && !p.trust_stale
  const wantsTrust = p.enabled && p.needs_trust && (!p.trusted || !!p.trust_stale)
  const trouble = p.agents.filter(a => a.status === 'pending' || a.status === 'broken')
  const settings = p.settings ?? []
  const missingRequired = settings.some(s => s.required && !s.set && !s.configured)

  const toggle = () => act('projects.plugins.set', { name: p.name, enabled: !p.enabled },
    p.enabled ? `Đã tắt ${p.name} ở dự án này — ghi vào bomclaw.json` : `Đã bật ${p.name} ở dự án này — ghi vào bomclaw.json`)

  return (
    <li className="border-b border-gray-800/60 last:border-0 py-2" data-plugin={p.name}>
      <div className="flex items-center gap-2 flex-wrap">
        <span className="text-sm text-gray-100 font-medium">{p.name}</span>
        <Chip title={ORIGIN[p.origin].title} tone={p.origin === 'repo' ? 'amber' : 'gray'}>{ORIGIN[p.origin].label}</Chip>
        {p.version && <span className="text-[11px] text-gray-600 font-mono">v{p.version}</span>}
        {p.needs_trust && p.enabled && (projectTrusted
          ? <Chip tone="sky" title={`Đã tin cậy cho mọi agent trong dự án${p.trust_fingerprint ? ` — vân tay ${short(p.trust_fingerprint)}` : ''}`}>đã tin cậy</Chip>
          : p.trusted && !p.trust_stale
            ? <Chip title="Chỉ agent tự tin cậy trong danh sách của nó — các agent khác chưa">tin cậy ở agent</Chip>
            : <Chip tone="amber" title={p.untrusted_reason || 'Lệnh, env và MCP chưa chạy cho tới khi tin cậy'}>{p.trust_stale ? 'code đã đổi' : 'chưa tin cậy'}</Chip>)}

        <div className="ml-auto flex items-center gap-1.5">
          <Dots p={p} open={why} onToggle={() => setWhy(w => !w)} />
          {settings.length > 0 && p.enabled && (
            <button type="button" onClick={() => setConfig(c => !c)} aria-expanded={config}
              title="Cấu hình của plugin ở dự án này — đè giá trị của từng agent"
              className={`px-1.5 py-0.5 text-[12px] rounded ring-1 ${missingRequired
                ? 'ring-amber-500/40 text-amber-300' : 'ring-gray-800 text-gray-400 hover:text-indigo-300 hover:ring-indigo-500/40'}`}>
              cấu hình
            </button>
          )}
          {wantsTrust && (
            <button type="button" disabled={busy || !data.can_trust} onClick={() => setTrusting(t => !t)} aria-expanded={trusting}
              title={data.can_trust ? 'Tin cậy cho mọi agent trong dự án — xem trước những gì sẽ chạy' : 'Chỉ owner hoặc admin của workspace tin cậy được'}
              className="px-1.5 py-0.5 text-[12px] rounded ring-1 ring-amber-500/40 text-amber-300 hover:bg-amber-500/10 disabled:opacity-40 disabled:cursor-not-allowed">
              {p.trust_stale ? 'tin cậy lại…' : 'tin cậy…'}
            </button>
          )}
          {p.enabled && projectTrusted && data.can_trust && (
            <button type="button" disabled={busy}
              onClick={() => { if (confirm(`Bỏ tin cậy "${p.name}" ở dự án ${data.project}?\n\nLệnh, env, MCP và hook của nó dừng ở lượt kế tiếp của mọi agent; skill và prompt vẫn dùng.`)) void act('projects.plugins.trust', { name: p.name, trusted: false }, `Đã bỏ tin cậy ${p.name}`) }}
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
      <Contributions p={p} />

      {why && (
        <ul className="mt-1.5 space-y-0.5 text-[12px]" aria-label={`Trạng thái ${p.name} theo agent`}>
          {p.agents.map(a => (
            <li key={a.agent_id} className="flex gap-2">
              <span className={`mt-1.5 h-2 w-2 shrink-0 rounded-full ${DOT[a.status] ?? 'bg-gray-600'}`} />
              <span className="font-mono text-gray-300">{a.agent_id}</span>
              <span className="text-gray-500">{STATUS_LABEL[a.status] ?? a.status}{a.online ? '' : ' · offline'}{a.reasons?.length ? ' — ' + a.reasons.join('; ') : ''}</span>
            </li>
          ))}
        </ul>
      )}
      {!why && p.enabled && trouble.map(a => (
        <p key={a.agent_id} className={`mt-0.5 text-[12px] ${a.status === 'broken' ? 'text-red-300' : 'text-amber-300'}`}>
          • {a.agent_id}: {a.reasons?.join('; ') || STATUS_LABEL[a.status]}
        </p>
      ))}
      {p.enabled && p.untrusted_reason && <p className="mt-0.5 text-[12px] text-amber-300/80">• {p.untrusted_reason}</p>}

      {trusting && (
        <TrustBox p={p} project={data.project} busy={busy} onCancel={() => setTrusting(false)}
          onTrust={async () => { await act('projects.plugins.trust', { name: p.name, trusted: true }, `Đã tin cậy ${p.name} cho mọi agent trong dự án`); setTrusting(false) }} />
      )}

      {config && settings.length > 0 && (
        data.can_trust
          ? <SettingsForm settings={settings} busy={busy}
              onSave={values => act('projects.plugins.config', { name: p.name, values }, `Đã lưu cấu hình ${p.name} cho dự án`)} />
          : <p className="mt-1 text-[12px] text-gray-500">Chỉ owner hoặc admin của workspace sửa cấu hình được.</p>
      )}
    </li>
  )
}

// TrustBox says exactly what will start running, for every agent in the
// project, before the click that lets it — and which code that is.
function TrustBox({ p, project, busy, onTrust, onCancel }: {
  p: ProjectPlugin; project: string; busy: boolean; onTrust: () => void; onCancel: () => void
}) {
  const runs: [string, string[] | undefined][] = [
    ['lệnh', p.commands], ['MCP', p.mcp], ['hook', p.hooks],
  ]
  const envs = (p.settings ?? []).map(s => s.var).filter(Boolean)
  return (
    <div role="group" aria-label={`Tin cậy ${p.name}`} className="mt-2 rounded-md ring-1 ring-amber-500/30 bg-amber-500/5 p-3 space-y-1.5 text-[12px]">
      <p className="text-gray-200">
        Tin cậy <b>{p.name}</b> cho mọi agent trong <b>{project}</b>? Từ lượt kế tiếp sẽ chạy:
      </p>
      <ul className="space-y-0.5">
        {runs.filter(([, l]) => l?.length).map(([k, l]) => (
          <li key={k} className="text-gray-400">{k}: <span className="font-mono text-gray-200 break-all">{l!.join(k === 'hook' ? ' · ' : ', ')}</span></li>
        ))}
        {envs.length > 0 && <li className="text-gray-400">env: <span className="font-mono text-gray-200 break-all">{envs.map(v => '$' + v).join(' ')}</span></li>}
        {runs.every(([, l]) => !l?.length) && envs.length === 0 && <li className="text-gray-500">không có lệnh, MCP hay hook khai báo</li>}
      </ul>
      {p.hooks?.length ? <p className="text-amber-300/90">Hook chạy trước hoặc sau MỌI lần agent gọi tool khớp.</p> : null}
      <p className="text-gray-400">
        Vân tay code: <span className="font-mono text-gray-200" title={p.fingerprint}>{short(p.fingerprint) || '—'}</span>
        {p.trust_stale && p.trust_fingerprint && <> · lúc tin cậy trước: <span className="font-mono">{short(p.trust_fingerprint)}</span></>}
      </p>
      <p className="text-gray-500">Gắn với code hiện tại: code đổi thì phải tin cậy lại. Đây là code chạy trên máy{p.dir ? <> — đọc trước: <span className="font-mono break-all">{p.dir}</span></> : null}.</p>
      <div className="flex gap-2 pt-1">
        <button type="button" disabled={busy} onClick={onTrust}
          className="h-7 px-3 rounded-lg text-xs font-medium ring-1 ring-amber-500/50 bg-amber-500/15 text-amber-300 hover:bg-amber-500/25 disabled:opacity-40">Tin cậy cho cả dự án</button>
        <button type="button" onClick={onCancel} className="h-7 px-2 text-xs text-gray-400 hover:text-gray-200">huỷ</button>
      </div>
    </div>
  )
}
