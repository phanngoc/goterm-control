import { usePhone } from '../lib/phone'
import { useCallback, useEffect, useState } from 'react'
import type {
  AgentPayload, Channel, CommandPayload, HeartbeatPayload, Schedule, ScheduleKind, SchedulePage,
  ScheduleRunPage, ScheduleRunStatus, ScheduleState, ScheduleView,
} from './types'
import { ago, isZeroTime, rel, truncate } from './format'

type Call = (method: string, params?: any) => Promise<any>

// The gateway stores "never again" (a one-shot that has fired) as this far
// future instant so next_run_at can stay NOT NULL and sort last.
const NEVER = '9999-'

const STATUS_STYLE: Record<string, string> = {
  ok:      'bg-emerald-500/15 text-emerald-300 ring-emerald-500/30',
  pending: 'bg-amber-500/15 text-amber-300 ring-amber-500/30',
  failed:  'bg-red-500/15 text-red-300 ring-red-500/30',
  skipped: 'bg-gray-500/15 text-gray-400 ring-gray-500/30',
}
function statusStyle(s?: string) {
  return STATUS_STYLE[s ?? ''] ?? 'bg-gray-500/15 text-gray-500 ring-gray-500/30'
}

const PAYLOAD_STYLE: Record<string, string> = {
  agent:     'bg-fuchsia-500/15 text-fuchsia-300 ring-fuchsia-500/30',
  command:   'bg-indigo-500/15 text-indigo-300 ring-indigo-500/30',
  heartbeat: 'bg-rose-500/15 text-rose-300 ring-rose-500/30',
}

// payloadText is the one-line summary of what a firing does.
function payloadText(s: Schedule): string {
  switch (s.payload_kind) {
    case 'agent': {
      const p = s.payload as AgentPayload
      return 'task: ' + p.title + (p.to ? ` → ${p.to}` : '') + (p.quiet ? ' (quiet)' : '')
    }
    case 'command': {
      const p = s.payload as CommandPayload
      return 'sh: ' + p.cmd
    }
    case 'heartbeat': {
      const p = s.payload as HeartbeatPayload
      return 'look at the scratchpad' + (p.active_hours ? ` · ${p.active_hours}` : '')
    }
  }
  return s.payload_kind
}

// nextText: what the NEXT column says. Order matters — a disabled one-shot
// that already fired is "done", not "disabled".
function nextText(s: Schedule): string {
  const done = s.next_run_at.startsWith(NEVER)
  if (done) return s.enabled ? 'never' : 'done'
  if (!s.enabled) return 'disabled'
  const t = new Date(s.next_run_at)
  return `${t.toLocaleString([], { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })} (${rel(s.next_run_at)})`
}

function duration(startISO: string, endISO?: string): string {
  if (isZeroTime(endISO)) return '…'
  const secs = Math.max(0, Math.round((new Date(endISO!).getTime() - new Date(startISO).getTime()) / 1000))
  return secs >= 60 ? `${Math.round(secs / 60)}m` : `${secs}s`
}

// Pager is "1–20 / 45  ‹ ›" for any offset-paged list.
function Pager({ offset, limit, total, onOffset }: {
  offset: number; limit: number; total: number; onOffset: (o: number) => void
}) {
  if (total === 0) return null
  const last = Math.min(offset + limit, total)
  const page = Math.floor(offset / limit) + 1
  const pages = Math.max(1, Math.ceil(total / limit))
  const btn = 'px-2 py-1 rounded ring-1 ring-gray-800 text-gray-300 hover:bg-gray-800 disabled:opacity-30 disabled:cursor-not-allowed'
  return (
    <div className="flex items-center gap-2 text-xs text-gray-500">
      <span>{offset + 1}–{last} / {total}</span>
      <button className={btn} disabled={offset === 0} onClick={() => onOffset(0)} title="Trang đầu">«</button>
      <button className={btn} disabled={offset === 0} onClick={() => onOffset(Math.max(0, offset - limit))} title="Trang trước">‹</button>
      <span className="tabular-nums">trang {page}/{pages}</span>
      <button className={btn} disabled={last >= total} onClick={() => onOffset(offset + limit)} title="Trang sau">›</button>
      <button className={btn} disabled={last >= total} onClick={() => onOffset((pages - 1) * limit)} title="Trang cuối">»</button>
    </div>
  )
}

const RUN_FILTERS: { value: '' | ScheduleRunStatus; label: string }[] = [
  { value: '', label: 'tất cả' },
  { value: 'ok', label: 'ok' },
  { value: 'failed', label: 'failed' },
  { value: 'skipped', label: 'skipped' },
  { value: 'pending', label: 'pending' },
]
const RUN_PAGE = 20

function fullTime(iso: string): string {
  return new Date(iso).toLocaleString([], { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit' })
}

// RunHistory is one schedule's firings, newest first, paged and filterable by
// status. Only what schedules.run_retention_days keeps (30 days by default).
function RunHistory({ call, scheduleID }: { call: Call; scheduleID: string }) {
  const [status, setStatus] = useState<'' | ScheduleRunStatus>('')
  const [offset, setOffset] = useState(0)
  const [page, setPage] = useState<ScheduleRunPage | null>(null)
  const [err, setErr] = useState<string | null>(null)
  const [open, setOpen] = useState<Record<string, boolean>>({})

  const load = useCallback(() => {
    call('schedules.runs', { id: scheduleID, status: status || undefined, limit: RUN_PAGE, offset })
      .then((p: ScheduleRunPage) => { setPage(p); setErr(null) })
      .catch((e: any) => setErr(String(e?.message ?? e)))
  }, [call, scheduleID, status, offset])

  useEffect(() => {
    load()
    // Only the newest page changes under you: a pending run settles, a new
    // firing lands. Older pages are history and stay put while you read them.
    if (offset !== 0) return
    const t = setInterval(load, 5000)
    return () => clearInterval(t)
  }, [load, offset])

  const counts = page?.counts ?? {}
  const all = Object.values(counts).reduce((a, b) => a + (b ?? 0), 0)

  return (
    <div>
      <div className="flex items-center gap-2 mb-2 flex-wrap">
        <span className="text-[12px] uppercase tracking-wider text-gray-600">Lịch sử chạy</span>
        <div className="flex gap-1 flex-wrap">
          {RUN_FILTERS.map(f => {
            const n = f.value ? (counts[f.value] ?? 0) : all
            if (f.value && n === 0 && status !== f.value) return null
            const on = status === f.value
            return (
              <button key={f.value || 'all'} onClick={() => { setStatus(f.value); setOffset(0) }}
                className={`text-[12px] px-2 py-0.5 rounded ring-1 ${on ? 'bg-gray-700 text-white ring-gray-600' : `${f.value ? statusStyle(f.value) : 'text-gray-400 ring-gray-800'} hover:brightness-125`}`}>
                {f.label} <span className="tabular-nums opacity-80">{n}</span>
              </button>
            )
          })}
        </div>
      </div>

      {err && <div className="text-xs text-red-300">{err}</div>}
      {!page && !err && <div className="text-xs text-gray-600">Loading…</div>}
      {page && page.runs.length === 0 && (
        <div className="text-xs text-gray-600">{status ? `không có lần chạy ${status}` : 'chưa chạy lần nào'}</div>
      )}

      {page && page.runs.length > 0 && (
        <table className="w-full text-xs">
          <thead>
            <tr className="text-[11px] uppercase tracking-wider text-gray-600 text-left">
              <th className="pb-1 pr-2 font-medium">bắt đầu</th>
              <th className="pb-1 pr-2 font-medium">status</th>
              <th className="pb-1 pr-2 font-medium">thời lượng</th>
              <th className="pb-1 font-medium">kết quả</th>
            </tr>
          </thead>
          <tbody className="align-top">
            {page.runs.map(r => {
              const expanded = !!open[r.id]
              return (
                <tr key={r.id} className="border-t border-gray-800/70">
                  <td className="py-1.5 pr-2 whitespace-nowrap">
                    <div className="text-gray-300 tabular-nums">{fullTime(r.started_at)}</div>
                    <div className="text-gray-600">{ago(r.started_at)}</div>
                  </td>
                  <td className="py-1.5 pr-2"><span className={`px-1.5 rounded ring-1 ${statusStyle(r.status)}`}>{r.status}</span></td>
                  <td className="py-1.5 pr-2 text-gray-400 tabular-nums">{duration(r.started_at, r.ended_at)}</td>
                  <td className="py-1.5 min-w-0">
                    <div className="flex items-baseline gap-2">
                      {r.task_id
                        ? <span className="font-mono text-gray-400 truncate" title={r.task_id}>task {r.task_id.slice(0, 12)}…</span>
                        : <span className={r.exit_code ? 'text-red-300' : 'text-gray-500'}>exit {r.exit_code}</span>}
                      {r.output && (
                        <button onClick={() => setOpen(o => ({ ...o, [r.id]: !expanded }))} className="ml-auto text-indigo-300 hover:text-indigo-200 shrink-0">
                          {expanded ? 'ẩn output' : 'xem output'}
                        </button>
                      )}
                    </div>
                    {r.output && !expanded && (
                      <div className="mt-0.5 font-mono text-[12px] text-gray-500 truncate max-w-[22rem]" title={truncate(r.output, 300)}>
                        {r.output.split('\n').find(l => l.trim()) ?? ''}
                      </div>
                    )}
                    {r.output && expanded && (
                      <pre className="mt-1 text-[12px] text-gray-300 bg-gray-900 rounded p-2 ring-1 ring-gray-800 whitespace-pre-wrap break-words max-h-80 overflow-y-auto">
                        {r.output}
                      </pre>
                    )}
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      )}

      {page && (
        <div className="mt-2 flex items-center">
          <span className="text-[12px] text-gray-600">giữ {`schedules.run_retention_days`} ngày (mặc định 30)</span>
          <div className="ml-auto"><Pager offset={offset} limit={RUN_PAGE} total={page.total} onOffset={setOffset} /></div>
        </div>
      )}
    </div>
  )
}

function ScheduleDrawer({ call, id, onClose, onChanged }: {
  call: Call; id: string; onClose: () => void; onChanged: () => void
}) {
  const [view, setView] = useState<ScheduleView | null>(null)
  const [err, setErr] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const load = useCallback(() => {
    call('schedules.get', { id, limit: 1 })
      .then((v: ScheduleView) => { setView(v); setErr(null) })
      .catch((e: any) => setErr(String(e?.message ?? e)))
  }, [call, id])

  useEffect(() => {
    load()
    const t = setInterval(load, 10_000)
    return () => clearInterval(t)
  }, [load])
  // Bumped after an action so the history reloads (a "run now" adds a row).
  const [historyKey, setHistoryKey] = useState(0)

  const act = async (method: string, params: any, closeAfter = false) => {
    setBusy(true)
    try {
      await call(method, params)
      onChanged()
      if (closeAfter) onClose(); else { load(); setHistoryKey(k => k + 1) }
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  const s = view?.schedule
  const done = s?.next_run_at.startsWith(NEVER)

  return (
    <div className="fixed inset-0 z-40 flex justify-end bg-black/50" onClick={onClose}>
      <div className="w-[680px] max-w-full h-full bg-gray-950 ring-1 ring-gray-800 flex flex-col" onClick={e => e.stopPropagation()}>
        <div className="px-4 py-3 border-b border-gray-800 flex items-center gap-2">
          <span className="text-sm font-medium text-gray-100">Schedule</span>
          <span className="font-mono text-xs text-gray-500 truncate">{s?.name ?? id}</span>
          <button onClick={onClose} aria-label="Đóng" className="ml-auto text-gray-500 hover:text-gray-300 text-sm max-md:h-10 max-md:w-10">✕</button>
        </div>

        <div className="flex-1 overflow-y-auto p-4 space-y-4">
          {err && <div className="text-xs text-red-300 bg-red-500/10 ring-1 ring-red-500/30 rounded p-2">{err}</div>}
          {!view && !err && <div className="text-sm text-gray-500">Loading…</div>}

          {s && (
            <>
              <div>
                <div className="flex items-center gap-2 flex-wrap">
                  <span className={`text-[11px] px-1.5 py-0.5 rounded ring-1 ${PAYLOAD_STYLE[s.payload_kind] ?? ''}`}>{s.payload_kind}</span>
                  <span className={`text-[11px] px-1.5 py-0.5 rounded ring-1 ${s.enabled ? 'bg-emerald-500/15 text-emerald-300 ring-emerald-500/30' : 'bg-gray-500/15 text-gray-400 ring-gray-500/30'}`}>
                    {s.enabled ? 'enabled' : 'disabled'}
                  </span>
                  {s.system && <span className="text-[11px] px-1.5 py-0.5 rounded ring-1 bg-gray-500/15 text-gray-300 ring-gray-500/30" title="Owned by the gateway; change it in config.yaml">system</span>}
                  {s.skip_missed && <span className="text-[11px] text-gray-500" title="After downtime it re-arms instead of running the missed firing">skip missed</span>}
                </div>
                <h3 className="mt-2 text-base text-gray-100">{s.name}</h3>
                <div className="mt-1 text-sm text-gray-300 font-mono">{view!.when}</div>
                <div className="mt-2 text-sm text-gray-300">{payloadText(s)}</div>
                {s.payload_kind === 'agent' && (s.payload as AgentPayload).body && (
                  <pre className="mt-2 text-xs text-gray-300 bg-gray-900 rounded p-3 ring-1 ring-gray-800 whitespace-pre-wrap break-words">
                    {(s.payload as AgentPayload).body}
                  </pre>
                )}
                {s.payload_kind === 'command' && (
                  <div className="mt-1 text-xs text-gray-500">
                    {(s.payload as CommandPayload).cwd && <>cwd {(s.payload as CommandPayload).cwd} · </>}
                    timeout {(s.payload as CommandPayload).timeout_s || 'gateway default'}{(s.payload as CommandPayload).timeout_s ? 's' : ''}
                  </div>
                )}
              </div>

              <dl className="grid grid-cols-2 gap-2 text-xs">
                <div><dt className="text-gray-600">next</dt><dd className="text-gray-300">{nextText(s)}</dd></div>
                <div><dt className="text-gray-600">last</dt><dd className="text-gray-300">{!isZeroTime(s.last_run_at) ? <>{s.last_status} · {ago(s.last_run_at)}</> : '—'}</dd></div>
                <div><dt className="text-gray-600">owner</dt><dd className="font-mono text-gray-300">{s.owner_agent || 'any gateway'}</dd></div>
                <div><dt className="text-gray-600">created by</dt><dd className="font-mono text-gray-300">{s.created_by}</dd></div>
                <div><dt className="text-gray-600">time zone</dt><dd className="font-mono text-gray-300">{s.tz}</dd></div>
                <div>
                  <dt className="text-gray-600">failures in a row</dt>
                  <dd className={s.consecutive_failures > 0 ? 'text-red-300' : 'text-gray-300'}>
                    {s.consecutive_failures}{s.consecutive_failures > 0 && <span className="text-gray-500"> · turns itself off at 10</span>}
                  </dd>
                </div>
              </dl>

              <RunHistory key={historyKey} call={call} scheduleID={s.id} />
            </>
          )}
        </div>

        {s && (
          <div className="px-4 py-3 border-t border-gray-800 flex gap-2 flex-wrap">
            {s.enabled && !done && (
              <button onClick={() => act('schedules.run', { id: s.id })} disabled={busy}
                className="px-3 py-1.5 text-sm rounded ring-1 ring-indigo-500/40 bg-indigo-500/10 text-indigo-300 hover:bg-indigo-500/20 disabled:opacity-50"
                title="Fire on the next tick (within a second here), then resume the cadence">
                Run now
              </button>
            )}
            {!done && (
              <button onClick={() => act('schedules.toggle', { id: s.id, enabled: !s.enabled })} disabled={busy}
                className="px-3 py-1.5 text-sm rounded ring-1 ring-gray-600 bg-gray-800 text-gray-200 hover:bg-gray-700 disabled:opacity-50"
                title={s.enabled ? 'Keep the row and its history; nothing fires' : 'Next run computed from now; failure streak reset'}>
                {s.enabled ? 'Disable' : 'Enable'}
              </button>
            )}
            {!s.system && (
              <button onClick={() => { if (confirm(`Remove schedule "${s.name}" and its run history?`)) act('schedules.delete', { id: s.id }, true) }} disabled={busy}
                className="ml-auto px-3 py-1.5 text-sm rounded ring-1 ring-red-500/40 bg-red-500/10 text-red-300 hover:bg-red-500/20 disabled:opacity-50">
                Remove
              </button>
            )}
            {s.system && <span className="ml-auto self-center text-[12px] text-gray-600">heartbeat rows follow config.yaml</span>}
          </div>
        )}
      </div>
    </div>
  )
}

const SPEC_HINT: Record<ScheduleKind, { placeholder: string; help: string }> = {
  cron:  { placeholder: '0 8 * * 1-5', help: '5 fields (min hour dom month dow) or @daily / @hourly. Day-of-month AND day-of-week set → fires when EITHER matches.' },
  every: { placeholder: '30m', help: 'Go duration: 10m, 1h30m. Minimum 1m. Counts from each firing.' },
  at:    { placeholder: '2026-09-07T09:00', help: 'One-shot, read in the time zone below. Switches itself off after it runs.' },
}

function NewScheduleForm({ call, agents, onCreated }: { call: Call; agents: string[]; onCreated: () => void }) {
  const [open, setOpen] = useState(false)
  const [name, setName] = useState('')
  const [kind, setKind] = useState<ScheduleKind>('cron')
  const [spec, setSpec] = useState('')
  const [tz, setTz] = useState('')
  const [payloadKind, setPayloadKind] = useState<'agent' | 'command'>('agent')
  const [title, setTitle] = useState('')
  const [body, setBody] = useState('')
  const [to, setTo] = useState('')
  const [quiet, setQuiet] = useState(false)
  const [cmd, setCmd] = useState('')
  const [cwd, setCwd] = useState('')
  const [timeout, setTimeoutS] = useState('')
  const [owner, setOwner] = useState('')
  const [skipMissed, setSkipMissed] = useState(false)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<string | null>(null)

  const ready = name.trim() && spec.trim() && (payloadKind === 'agent' ? title.trim() : cmd.trim())

  const create = async () => {
    if (!ready) return
    setBusy(true)
    try {
      const payload = payloadKind === 'agent'
        ? { title: title.trim(), body: body.trim() || undefined, to: to || undefined, quiet: quiet || undefined }
        : { cmd: cmd.trim(), cwd: cwd.trim() || undefined, timeout_s: timeout ? Number(timeout) : undefined }
      await call('schedules.create', {
        name: name.trim(), kind, spec: spec.trim(), tz: tz.trim() || undefined,
        payload_kind: payloadKind, payload,
        owner_agent: owner || undefined, skip_missed: skipMissed || undefined,
      })
      setName(''); setSpec(''); setTitle(''); setBody(''); setCmd(''); setCwd(''); setTimeoutS(''); setQuiet(false); setSkipMissed(false)
      setErr(null)
      setOpen(false)
      onCreated()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  const field = 'px-3 py-2 text-sm bg-gray-950 rounded ring-1 ring-gray-800 focus:ring-gray-600 outline-none text-gray-200 placeholder:text-gray-600'

  if (!open) {
    return (
      <div className="p-4 border-b border-gray-800 bg-gray-900/40 flex items-center gap-3">
        <button onClick={() => setOpen(true)}
          className="px-4 py-2 text-sm rounded bg-gray-100 text-gray-900 font-medium hover:bg-white max-md:w-full">
          New schedule
        </button>
        <span className="text-xs text-gray-500 max-md:hidden">
          A schedule creates a task or runs a command at the appointed time. The gateway that has
          <code className="mx-1 font-mono text-gray-400">schedules.enabled</code> fires it; results go to Telegram.
        </span>
      </div>
    )
  }

  return (
    <div className="p-4 border-b border-gray-800 bg-gray-900/40 space-y-3">
      <div className="flex gap-2 max-md:flex-col">
        <input value={name} onChange={e => setName(e.target.value)} placeholder="name (unique, e.g. morning-briefing)" className={`flex-1 ${field}`} />
        <select value={owner} onChange={e => setOwner(e.target.value)} className={field} title="Which gateway fires it">
          <option value="">any gateway</option>
          {agents.map(a => <option key={a} value={a}>only {a}</option>)}
        </select>
      </div>

      <div className="flex gap-2 items-start max-md:flex-col max-md:items-stretch">
        <div className="flex rounded ring-1 ring-gray-800 overflow-hidden shrink-0">
          {(['cron', 'every', 'at'] as ScheduleKind[]).map(k => (
            <button key={k} onClick={() => setKind(k)}
              className={`px-3 py-2 text-sm ${kind === k ? 'bg-gray-700 text-white' : 'bg-gray-950 text-gray-400 hover:text-gray-200'}`}>
              {k}
            </button>
          ))}
        </div>
        <div className="flex-1">
          <input value={spec} onChange={e => setSpec(e.target.value)} placeholder={SPEC_HINT[kind].placeholder} className={`w-full font-mono ${field}`} />
          <div className="mt-1 text-[12px] text-gray-500">{SPEC_HINT[kind].help}</div>
        </div>
        <input value={tz} onChange={e => setTz(e.target.value)} placeholder="tz (machine's)" title="IANA zone, e.g. Asia/Ho_Chi_Minh. Empty = the gateway machine's zone." className={`w-44 max-md:w-full ${field}`} />
      </div>

      <div className="flex gap-2 items-start max-md:flex-col max-md:items-stretch">
        <div className="flex rounded ring-1 ring-gray-800 overflow-hidden shrink-0">
          {(['agent', 'command'] as const).map(k => (
            <button key={k} onClick={() => setPayloadKind(k)}
              className={`px-3 py-2 text-sm ${payloadKind === k ? 'bg-gray-700 text-white' : 'bg-gray-950 text-gray-400 hover:text-gray-200'}`}>
              {k === 'agent' ? 'agent task' : 'shell command'}
            </button>
          ))}
        </div>
        {payloadKind === 'agent' ? (
          <div className="flex-1 space-y-2">
            <div className="flex gap-2">
              <input value={title} onChange={e => setTitle(e.target.value)} placeholder="task title — what the agent should do" className={`flex-1 ${field}`} />
              <select value={to} onChange={e => setTo(e.target.value)} className={field}>
                <option value="">any agent</option>
                {agents.map(a => <option key={a} value={a}>{a}</option>)}
              </select>
            </div>
            <textarea value={body} onChange={e => setBody(e.target.value)} rows={2} placeholder="details (optional)" className={`w-full resize-none ${field}`} />
            <label className="flex items-center gap-2 text-xs text-gray-400">
              <input type="checkbox" checked={quiet} onChange={e => setQuiet(e.target.checked)} />
              quiet — record the result, do not send it to Telegram
            </label>
          </div>
        ) : (
          <div className="flex-1 space-y-2">
            <input value={cmd} onChange={e => setCmd(e.target.value)} placeholder="df -h /" className={`w-full font-mono ${field}`} />
            <div className="flex gap-2">
              <input value={cwd} onChange={e => setCwd(e.target.value)} placeholder="cwd (optional)" className={`flex-1 font-mono ${field}`} />
              <input value={timeout} onChange={e => setTimeoutS(e.target.value.replace(/\D/g, ''))} placeholder="timeout s" className={`w-28 ${field}`} />
            </div>
            <div className="text-[12px] text-gray-500">Runs inside the gateway with no model; output is kept (8 KB). Exit ≠ 0 counts as a failure.</div>
          </div>
        )}
      </div>

      <div className="flex items-center gap-3 flex-wrap">
        <label className="flex items-center gap-2 text-xs text-gray-400">
          <input type="checkbox" checked={skipMissed} onChange={e => setSkipMissed(e.target.checked)} />
          skip missed — after downtime, re-arm instead of running the missed firing once
        </label>
        <div className="ml-auto flex gap-2">
          <button onClick={() => { setOpen(false); setErr(null) }} className="px-3 py-2 text-sm text-gray-400 hover:text-gray-200">Cancel</button>
          <button onClick={create} disabled={!ready || busy}
            className="px-4 py-2 text-sm rounded bg-gray-100 text-gray-900 font-medium hover:bg-white disabled:opacity-40 disabled:cursor-not-allowed">
            Create
          </button>
        </div>
      </div>
      {err && <div className="text-xs text-red-300">{err}</div>}
    </div>
  )
}

const PAGE_SIZES = [20, 50, 100]

export default function SchedulesPane({ call, agents }: { call: Call; agents: string[] }) {
  const phone = usePhone()
  const [page, setPage] = useState<SchedulePage | null>(null)
  const [openID, setOpenID] = useState<string | null>(null)
  const [err, setErr] = useState<string | null>(null)

  // Which project's clocks these are. "" is all of them; "-" is the
  // machine-wide ones — the heartbeat, anything set up before projects — which
  // belong to no project and would vanish the day this starts scoping.
  const [project, setProject] = useState('')
  const [projects, setProjects] = useState<Channel[]>([])
  const [search, setSearch] = useState('')
  const [query, setQuery] = useState('') // search, after the typing settles
  const [state, setState] = useState<ScheduleState>('')
  const [kind, setKind] = useState('')
  const [limit, setLimit] = useState(PAGE_SIZES[0])
  const [offset, setOffset] = useState(0)

  useEffect(() => {
    call('channels.list')
      .then((cs: Channel[]) => setProjects((cs || []).filter(c => c.workspace)))
      .catch(() => {})
  }, [call])

  useEffect(() => {
    const t = setTimeout(() => setQuery(search.trim()), 300)
    return () => clearTimeout(t)
  }, [search])

  // Any change of filter starts again at the first page.
  useEffect(() => { setOffset(0) }, [project, query, state, kind, limit])

  const load = useCallback(async () => {
    try {
      const p: SchedulePage = await call('schedules.query', {
        channel_id: project || undefined, search: query || undefined,
        state: state || undefined, payload_kind: kind || undefined, limit, offset,
      })
      // A delete or a filter can leave the page past the end; step back.
      if (p.schedules.length === 0 && p.total > 0 && offset > 0) {
        setOffset(Math.max(0, (Math.ceil(p.total / limit) - 1) * limit))
        return
      }
      setPage(p)
      setErr(null)
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
  }, [call, project, query, state, kind, limit, offset])

  useEffect(() => {
    load()
    const id = setInterval(load, 10_000)
    return () => clearInterval(id)
  }, [load])

  const quick = async (method: string, params: any) => {
    try {
      await call(method, params)
      load()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
  }

  const rows = page?.schedules ?? []
  const filtered = !!(project || query || state || kind)
  const sel = 'px-2 py-1 bg-gray-950 rounded ring-1 ring-gray-800 text-gray-200 outline-none'

  return (
    <div className="h-full flex flex-col">
      <NewScheduleForm call={call} agents={agents} onCreated={load} />
      <div className="flex items-center gap-3 px-4 pt-3 text-xs flex-wrap max-md:flex-nowrap max-md:overflow-x-auto max-md:[&>*]:shrink-0 max-md:pb-2">
        <input
          value={search}
          onChange={e => setSearch(e.target.value)}
          placeholder="tìm theo tên, lệnh, tiêu đề task…"
          className={`w-64 max-md:w-52 ${sel} placeholder:text-gray-600`}
        />
        <label className="flex items-center gap-1.5">
          <span className="text-gray-500">trạng thái</span>
          <select value={state} onChange={e => setState(e.target.value as ScheduleState)} className={sel}>
            <option value="">tất cả</option>
            <option value="enabled">đang bật</option>
            <option value="disabled">đã tắt</option>
            <option value="failing">đang lỗi</option>
          </select>
        </label>
        <label className="flex items-center gap-1.5">
          <span className="text-gray-500">loại</span>
          <select value={kind} onChange={e => setKind(e.target.value)} className={sel}>
            <option value="">tất cả</option>
            <option value="command">command</option>
            <option value="agent">agent</option>
            <option value="heartbeat">heartbeat</option>
          </select>
        </label>
        {projects.length > 0 && (
          <label className="flex items-center gap-1.5">
            <span className="text-gray-500">dự án</span>
            <select value={project} onChange={e => setProject(e.target.value)} className={sel}>
              <option value="">tất cả</option>
              {projects.map(c => <option key={c.id} value={c.id}>{c.name}</option>)}
              <option value="-">không thuộc dự án nào</option>
            </select>
          </label>
        )}
        {filtered && (
          <button onClick={() => { setSearch(''); setQuery(''); setState(''); setKind(''); setProject('') }}
            className="text-gray-400 hover:text-gray-200">xoá lọc</button>
        )}
      </div>
      {err && <div className="px-4 pt-3 text-xs text-red-300">{err}</div>}

      <div className="flex-1 overflow-y-auto p-4">
        {page && rows.length === 0 ? (
          filtered ? (
            <div className="rounded-lg ring-1 ring-dashed ring-gray-800 p-6 text-sm text-gray-500">Không có schedule nào khớp bộ lọc.</div>
          ) : (
            <div className="rounded-lg ring-1 ring-dashed ring-gray-800 p-6 text-sm text-gray-500">
              No schedules yet. Create one above, or from a shell:
              <pre className="mt-2 text-xs text-gray-400 font-mono">bomclaw schedule add --name disk --every 10m --command "df -h /"</pre>
            </div>
          )
        ) : phone ? (
          <ul className="-mx-4 -mt-2">
            {rows.map(s => {
              const done = s.next_run_at.startsWith(NEVER)
              return (
                <li key={s.id} className={`border-b border-gray-800/70 px-4 py-3 ${s.enabled ? '' : 'opacity-60'}`}>
                  <button onClick={() => setOpenID(s.id)} className="block w-full text-left">
                    <span className="flex items-center gap-2">
                      <span className="min-w-0 truncate text-[15px] font-medium text-gray-100">{s.name}</span>
                      <span className={`shrink-0 text-[11px] px-1.5 rounded ring-1 ${PAYLOAD_STYLE[s.payload_kind] ?? ''}`}>{s.payload_kind}</span>
                    </span>
                    <span className="mt-1 block truncate font-mono text-xs text-gray-400">{s.when}</span>
                    <span className="mt-1 block truncate text-xs text-gray-500">{payloadText(s)}</span>
                  </button>
                  <div className="mt-1.5 flex items-center gap-2 text-xs text-gray-500">
                    {!isZeroTime(s.last_run_at) && (<>
                      <span className={`px-1.5 rounded ring-1 ${statusStyle(s.last_status)}`}>{s.last_status}</span>
                      <span>{ago(s.last_run_at)}</span>
                    </>)}
                    <span className="ml-auto" />
                    {s.enabled && !done && <button onClick={() => quick('schedules.run', { id: s.id })} className="h-9 rounded-md px-3 text-indigo-300 ring-1 ring-gray-800">Chạy</button>}
                    {!done && <button onClick={() => quick('schedules.toggle', { id: s.id, enabled: !s.enabled })} className="h-9 rounded-md px-3 text-gray-300 ring-1 ring-gray-800">{s.enabled ? 'Tắt' : 'Bật'}</button>}
                  </div>
                </li>
              )
            })}
          </ul>
        ) : (
          <table className="w-full text-sm">
            <thead>
              <tr className="text-[12px] uppercase tracking-wider text-gray-500 text-left">
                <th className="pb-2 pr-3 font-medium">name</th>
                <th className="pb-2 pr-3 font-medium">when</th>
                <th className="pb-2 pr-3 font-medium">next</th>
                <th className="pb-2 pr-3 font-medium">last</th>
                <th className="pb-2 pr-3 font-medium">does</th>
                <th className="pb-2 pr-3 font-medium">owner</th>
                <th className="pb-2 font-medium"></th>
              </tr>
            </thead>
            <tbody className="align-top">
              {rows.map(s => {
                const done = s.next_run_at.startsWith(NEVER)
                return (
                  <tr key={s.id} onClick={() => setOpenID(s.id)}
                    className={`border-t border-gray-800/70 hover:bg-gray-900/60 cursor-pointer ${s.enabled ? '' : 'opacity-60'} ${openID === s.id ? 'bg-gray-900/60' : ''}`}
                    title="Xem chi tiết và lịch sử chạy">
                    <td className="py-2 pr-3 whitespace-nowrap">
                      <span className="text-gray-100">{s.name}</span>
                      <div className="mt-0.5 flex gap-1">
                        <span className={`text-[11px] px-1.5 rounded ring-1 ${PAYLOAD_STYLE[s.payload_kind] ?? ''}`}>{s.payload_kind}</span>
                        {s.system && <span className="text-[11px] px-1.5 rounded ring-1 bg-gray-500/15 text-gray-300 ring-gray-500/30">system</span>}
                      </div>
                    </td>
                    <td className="py-2 pr-3 font-mono text-xs text-gray-300 whitespace-nowrap">{s.when}</td>
                    <td className="py-2 pr-3 text-xs text-gray-300 whitespace-nowrap">{nextText(s)}</td>
                    <td className="py-2 pr-3 text-xs whitespace-nowrap">
                      {!isZeroTime(s.last_run_at) ? (
                        <span className="flex items-center gap-1.5">
                          <span className={`px-1.5 rounded ring-1 ${statusStyle(s.last_status)}`}>{s.last_status}</span>
                          {s.consecutive_failures > 1 && <span className="text-red-300">×{s.consecutive_failures}</span>}
                          <span className="text-gray-500">{ago(s.last_run_at)}</span>
                        </span>
                      ) : <span className="text-gray-600">—</span>}
                    </td>
                    <td className="py-2 pr-3 text-xs text-gray-300 max-w-[18rem] truncate" title={payloadText(s)}>{payloadText(s)}</td>
                    <td className="py-2 pr-3 font-mono text-xs text-gray-400">{s.owner_agent || 'any'}</td>
                    <td className="py-2 text-xs whitespace-nowrap text-right" onClick={e => e.stopPropagation()}>
                      {s.enabled && !done && (
                        <button onClick={() => quick('schedules.run', { id: s.id })} className="text-indigo-300 hover:text-indigo-200 mr-3" title="Fire on the next tick">run</button>
                      )}
                      {!done && (
                        <button onClick={() => quick('schedules.toggle', { id: s.id, enabled: !s.enabled })} className="text-gray-400 hover:text-gray-200">
                          {s.enabled ? 'disable' : 'enable'}
                        </button>
                      )}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        )}
      </div>

      {page && page.total > 0 && (
        <div className="px-4 py-2 border-t border-gray-800 flex items-center gap-3">
          <label className="flex items-center gap-1.5 text-xs text-gray-500">
            mỗi trang
            <select value={limit} onChange={e => setLimit(Number(e.target.value))} className={sel}>
              {PAGE_SIZES.map(n => <option key={n} value={n}>{n}</option>)}
            </select>
          </label>
          <div className="ml-auto"><Pager offset={offset} limit={limit} total={page.total} onOffset={setOffset} /></div>
        </div>
      )}

      {openID && <ScheduleDrawer call={call} id={openID} onClose={() => setOpenID(null)} onChanged={load} />}
    </div>
  )
}
