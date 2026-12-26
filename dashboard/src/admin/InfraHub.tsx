import { useCallback, useEffect, useMemo, useState } from 'react'
import type { Overview as OverviewData } from './types'
import Overview from './Overview'
import CloudPane from './CloudPane'
import { MachinePane } from './InfraPane'
import BurnPane from './BurnPane'
import EconomicsPane from './EconomicsPane'
import StatusBar from '../components/StatusBar'
import { ago } from './format'
import { navigate, type InfraTab } from '../lib/route'
import { btn, card, Chip, cx, sectionTitle } from '../ui/kit'

type Call = (method: string, params?: any) => Promise<any>

// Infra: the platform in one place. It used to be six pages that each held a
// piece and linked to the others — Status (agents, 24h numbers), Infra
// (Cloud + this machine), Kết nối (the keys for the same clouds), Economics,
// Token burn — and none of them said what was wrong. Now:
//
//   Tổng quan   one screen: alerts, agents, machine, clouds, spend, credit
//   Cảnh báo    every open alert from every source (gateway/alerts.go),
//               acknowledged here; the bad ones reach the owner's Telegram
//   Cloud       providers, their keys, traffic and the projects on them
//   Máy này     apps, LaunchAgents, ports
//   Credit      every workspace's AI credit this month
//   Token       model spend by room, person and day
//   Hiệu quả    agents' economics
//
// The keys for the workspace's apps (Stripe, Google, …) are another thing —
// a project's connections — and stay on Connectors.

export interface Alert {
  id: string; source: string; severity: 'bad' | 'warn'; title: string; detail?: string; link?: string
  workspace_id?: string; first_seen?: string; last_seen?: string; resolved_at?: string
  notified_at?: string; acked_at?: string; acked_by?: string
}
interface Alerts { open: Alert[]; resolved: Alert[] }

interface CreditBalance {
  unlimited: boolean; included: number; included_left: number; purchased_left: number
  total: number; spent_this_month: number; month_end: string
}
interface CreditRow { id: string; name: string; slug: string; plan: string; balance: CreditBalance }

const TABS: { id: InfraTab; label: string }[] = [
  { id: 'overview', label: 'Tổng quan' },
  { id: 'alerts', label: 'Cảnh báo' },
  { id: 'cloud', label: 'Cloud' },
  { id: 'machine', label: 'Máy này' },
  { id: 'credit', label: 'Credit' },
  { id: 'tokens', label: 'Token' },
  { id: 'economics', label: 'Hiệu quả agent' },
]

const SOURCE: Record<string, string> = {
  prod: 'PROD', schedule: 'Lịch', machine: 'Máy', agent: 'Agent', cloud: 'Cloud', credit: 'Credit', credential: 'Khoá model', turn_stalled: 'Lượt treo',
}

const num = (n: number) => Math.round(n).toLocaleString('vi-VN')
const usd = (n: number) => (n >= 100 ? `$${n.toFixed(0)}` : `$${n.toFixed(2)}`)
const gb = (b: number) => `${(b / 2 ** 30).toFixed(b >= 100 * 2 ** 30 ? 0 : 1)} GB`

/** useAlerts polls the open alerts: the hub's tab badge and its first tab. */
export function useAlerts(call: Call, enabled = true, every = 60000) {
  const [data, setData] = useState<Alerts | null>(null)
  const [err, setErr] = useState<string | null>(null)
  const load = useCallback(async (refresh = false) => {
    try { setData(await call('infra.alerts', { refresh })); setErr(null) } catch (e: any) { setErr(String(e?.message ?? e)) }
  }, [call])
  useEffect(() => {
    if (!enabled) return
    void load()
    const t = setInterval(() => load(), every)
    return () => clearInterval(t)
  }, [load, every, enabled])
  return { data, err, reload: load }
}

// The open tab, scrolled into view where the row is wider than the screen.
const showTab = (el: HTMLElement | null) => el?.scrollIntoView({ block: 'nearest', inline: 'center' })

export default function InfraHub({ call, tab, onTab, overview, agents, alerts }: {
  call: Call; tab: InfraTab; onTab: (t: InfraTab) => void
  overview: OverviewData | null; agents: string[]
  /** the sidebar's poll, shared so the badge and the page agree */
  alerts: ReturnType<typeof useAlerts>
}) {
  const needs = (alerts.data?.open ?? []).filter(a => !a.acked_at)
  const bad = needs.filter(a => a.severity === 'bad').length

  return (
    <div className="h-full flex flex-col">
      <div className="flex items-end gap-4 px-2 md:px-4 pt-1 md:pt-3 border-b border-gray-800 shrink-0 overflow-x-auto">
        <h2 className="text-sm text-gray-200 font-medium pb-2 shrink-0 max-md:hidden">Hạ tầng</h2>
        <div role="tablist" className="flex gap-1">
          {TABS.map(t => (
            <button key={t.id} role="tab" aria-selected={tab === t.id} ref={tab === t.id ? showTab : undefined} onClick={() => onTab(t.id)}
              className={cx('px-3 pb-2 pt-1 max-md:py-2.5 max-md:text-[14px] text-xs border-b-2 -mb-px cursor-pointer transition-colors whitespace-nowrap inline-flex items-center gap-1.5',
                tab === t.id ? 'border-indigo-400 text-gray-100' : 'border-transparent text-gray-500 hover:text-gray-300')}>
              {t.label}
              {t.id === 'alerts' && needs.length > 0 && (
                <span className={cx('min-w-4 h-4 px-1 rounded-full text-[11px] leading-4 text-center',
                  bad ? 'bg-red-500/80 text-white' : 'bg-amber-500/70 text-gray-950')}>{needs.length}</span>
              )}
            </button>
          ))}
        </div>
      </div>
      <div className="flex-1 min-h-0">
        {tab === 'overview' && <OverviewTab call={call} overview={overview} alerts={alerts.data} onTab={onTab} />}
        {tab === 'alerts' && <AlertsTab call={call} alerts={alerts} />}
        {tab === 'cloud' && <div className="h-full overflow-y-auto p-4"><CloudPane call={call} /></div>}
        {tab === 'machine' && <MachinePane call={call} />}
        {tab === 'credit' && <CreditTab call={call} />}
        {tab === 'tokens' && <BurnPane call={call} />}
        {tab === 'economics' && <EconomicsPane call={call} agents={agents} />}
      </div>
    </div>
  )
}

// --- Tổng quan ---------------------------------------------------------------

type Tone = 'ok' | 'warn' | 'danger' | 'neutral'
const toneText: Record<Tone, string> = { ok: 'text-emerald-300', warn: 'text-amber-300', danger: 'text-red-300', neutral: 'text-gray-100' }

function Tile({ label, value, sub, tone = 'neutral', onClick }: { label: string; value: string; sub?: string; tone?: Tone; onClick?: () => void }) {
  return (
    <button onClick={onClick} disabled={!onClick}
      className={cx(card, 'text-left px-4 py-3 min-w-0 transition-colors', onClick && 'hover:ring-gray-600 cursor-pointer')}>
      <div className={sectionTitle}>{label}</div>
      <div className={cx('mt-1 text-2xl font-semibold tabular-nums truncate', toneText[tone])}>{value}</div>
      {sub && <div className="mt-0.5 text-xs text-gray-500 truncate">{sub}</div>}
    </button>
  )
}

interface Snapshot {
  host: { load: number[]; cpus: number; mem_total: number; mem_used: number; disk_total: number; disk_free: number }
  apps?: { status: string }[]
}
interface CloudSummary { providers: { name: string; title: string; built: boolean; connected: boolean; metrics?: { requests: number; errors: number } }[] }
interface BurnSummary { total: { cost_usd: number; calls: number }; days: { day: string; cost_usd: number }[] }

function OverviewTab({ call, overview, alerts, onTab }: {
  call: Call; overview: OverviewData | null; alerts: Alerts | null; onTab: (t: InfraTab) => void
}) {
  const [snap, setSnap] = useState<Snapshot | null>(null)
  const [cloud, setCloud] = useState<CloudSummary | null>(null)
  const [credits, setCredits] = useState<CreditRow[] | null>(null)
  const [burn, setBurn] = useState<BurnSummary | null>(null)

  useEffect(() => {
    let live = true
    const load = () => {
      // Each part on its own: a slow cloud API must not hold up the machine.
      call('infra.snapshot').then(v => live && setSnap(v), () => {})
      call('cloud.status').then(v => live && setCloud(v), () => {})
      call('infra.credits').then(v => live && setCredits(v?.workspaces ?? []), () => {})
      call('burn.get', { days: 14 }).then(v => live && setBurn(v), () => {})
    }
    load()
    const t = setInterval(load, 60000)
    return () => { live = false; clearInterval(t) }
  }, [call])

  const open = alerts?.open ?? []
  const bad = open.filter(a => a.severity === 'bad').length
  const agentsOn = overview?.agents.filter(a => a.online).length ?? 0
  const agentsAll = overview?.agents.length ?? 0
  const h = snap?.host
  const diskFree = h && h.disk_total ? h.disk_free / h.disk_total : 1
  const apps = snap?.apps ?? []
  const appsUp = apps.filter(a => a.status === 'running').length
  const conn = (cloud?.providers ?? []).filter(p => p.built && p.connected)
  const req = conn.reduce((s, p) => s + (p.metrics?.requests ?? 0), 0)
  const errs = conn.reduce((s, p) => s + (p.metrics?.errors ?? 0), 0)
  const days = burn?.days ?? []
  const last7 = days.slice(-7).reduce((s, d) => s + d.cost_usd, 0)
  const today = days.length ? days[days.length - 1].cost_usd : 0
  // Every workspace that can run out: a plan's allowance or trial credit.
  const metered = (credits ?? []).filter(c => !c.balance.unlimited)
  const low = metered.filter(c => c.balance.total < creditFloor(c.balance))

  return (
    <div className="h-full overflow-y-auto p-4 sm:p-6 space-y-6">
      <div className="grid grid-cols-2 md:grid-cols-3 xl:grid-cols-6 gap-3">
        <Tile label="Cảnh báo" value={open.length ? String(open.length) : 'Ổn'}
          sub={open.length ? `${bad} nghiêm trọng` : 'không có gì đang hỏng'}
          tone={bad ? 'danger' : open.length ? 'warn' : 'ok'} onClick={() => onTab('alerts')} />
        <Tile label="Agent" value={overview ? `${agentsOn}/${agentsAll}` : '…'} sub="đang chạy"
          tone={overview && agentsOn < agentsAll ? 'warn' : 'ok'} />
        <Tile label="Máy" value={h ? `${h.load[0].toFixed(1)}` : '…'}
          sub={h ? `tải/${h.cpus} CPU · RAM ${Math.round(100 * h.mem_used / Math.max(1, h.mem_total))}% · đĩa trống ${gb(h.disk_free)}` : ''}
          tone={!h ? 'neutral' : diskFree < 0.05 ? 'danger' : diskFree < 0.1 || h.load[0] > h.cpus ? 'warn' : 'ok'}
          onClick={() => onTab('machine')} />
        <Tile label="App" value={snap ? `${appsUp}/${apps.length}` : '…'} sub="đang chạy trên máy"
          tone={snap && appsUp < apps.filter(a => a.status !== 'stopped').length ? 'warn' : 'neutral'} onClick={() => onTab('machine')} />
        <Tile label="Cloud 24h" value={cloud ? num(req) : '…'}
          sub={cloud ? `request · ${req ? ((100 * errs) / req).toFixed(1) : '0'}% lỗi · ${conn.length} nhà cung cấp` : ''}
          tone={req >= 100 && errs > 0.05 * req ? 'warn' : 'neutral'} onClick={() => onTab('cloud')} />
        <Tile label="Chi phí model" value={burn ? usd(last7) : '…'} sub={burn ? `7 ngày · hôm nay ${usd(today)}` : ''}
          onClick={() => onTab('tokens')} />
      </div>

      <div className="grid grid-cols-1 xl:grid-cols-2 gap-4">
        <section className={cx(card, 'p-4 space-y-2')}>
          <div className="flex items-center">
            <h3 className={sectionTitle}>Đang cần chú ý</h3>
            <button onClick={() => onTab('alerts')} className="ml-auto text-[12px] text-indigo-300 hover:underline">tất cả cảnh báo ▸</button>
          </div>
          {!alerts ? <p className="text-sm text-gray-500">Đang tải…</p>
            : open.length === 0 ? <p className="text-sm text-emerald-300">Không có cảnh báo nào. Mọi nguồn được kiểm tra mỗi 2 phút.</p>
              : <ul className="divide-y divide-gray-800/70">{open.slice(0, 6).map(a => <AlertRow key={a.id} a={a} compact />)}</ul>}
        </section>

        <section className={cx(card, 'p-4 space-y-3')}>
          <div className="flex items-center">
            <h3 className={sectionTitle}>Chi phí model · 14 ngày</h3>
            <button onClick={() => onTab('tokens')} className="ml-auto text-[12px] text-indigo-300 hover:underline">chi tiết ▸</button>
          </div>
          <SpendBars days={days} />
        </section>

        <section className={cx(card, 'p-4 space-y-2')}>
          <div className="flex items-center">
            <h3 className={sectionTitle}>Credit AI · tháng này</h3>
            <button onClick={() => onTab('credit')} className="ml-auto text-[12px] text-indigo-300 hover:underline">mọi workspace ▸</button>
          </div>
          {!credits ? <p className="text-sm text-gray-500">Đang tải…</p> : metered.length === 0
            ? <p className="text-sm text-gray-500">Mọi workspace đang không giới hạn credit.</p>
            : (
              <>
                <p className="text-xs text-gray-500">{metered.length} workspace có hạn mức · {low.length} sắp hết</p>
                <ul className="space-y-2">
                  {[...metered].sort((a, b) => share(a.balance) - share(b.balance)).slice(0, 5).map(c => <CreditLine key={c.id} c={c} />)}
                </ul>
              </>
            )}
        </section>

        <section className={cx(card, 'p-4 space-y-2')}>
          <div className="flex items-center">
            <h3 className={sectionTitle}>Cloud</h3>
            <button onClick={() => onTab('cloud')} className="ml-auto text-[12px] text-indigo-300 hover:underline">tài khoản & khoá ▸</button>
          </div>
          {!cloud ? <p className="text-sm text-gray-500">Đang hỏi các nhà cung cấp…</p> : (
            <ul className="divide-y divide-gray-800/70">
              {cloud.providers.filter(p => p.built).map(p => {
                const m = p.metrics
                const rate = m && m.requests ? m.errors / m.requests : 0
                return (
                  <li key={p.name} className="flex items-center gap-3 py-2 text-sm">
                    <span className={cx('h-2 w-2 rounded-full shrink-0', !p.connected ? 'bg-gray-600' : rate > 0.05 ? 'bg-amber-400' : 'bg-emerald-400')} />
                    <span className="text-gray-200 w-24 shrink-0">{p.title}</span>
                    {p.connected
                      ? <span className="text-xs text-gray-500 tabular-nums">{m ? `${num(m.requests)} request · ${(rate * 100).toFixed(1)}% lỗi` : 'chưa có số liệu'}</span>
                      : <button onClick={() => onTab('cloud')} className="text-xs text-amber-300 hover:underline">chưa kết nối — thêm khoá ▸</button>}
                  </li>
                )
              })}
            </ul>
          )}
        </section>
      </div>

      <div className="-mx-4 sm:-mx-6">
        <Overview data={overview} />
        <StatusBar />
      </div>
    </div>
  )
}

function SpendBars({ days }: { days: { day: string; cost_usd: number }[] }) {
  const max = Math.max(0.01, ...days.map(d => d.cost_usd))
  if (!days.length) return <p className="text-sm text-gray-500">Chưa có lượt nào trong khoảng này.</p>
  return (
    <div>
      <div className="flex items-end gap-1 h-28" role="img" aria-label="chi phí model theo ngày">
        {days.map(d => (
          <div key={d.day} className="flex-1 min-w-0 h-full flex items-end" title={`${d.day}: ${usd(d.cost_usd)}`}>
            <div className="w-full rounded-t bg-indigo-500/70 hover:bg-indigo-400" style={{ height: `${Math.max(2, (100 * d.cost_usd) / max)}%` }} />
          </div>
        ))}
      </div>
      <div className="mt-1 flex justify-between text-[11px] text-gray-500 tabular-nums">
        <span>{days[0].day.slice(5)}</span><span>cao nhất {usd(max)}</span><span>{days[days.length - 1].day.slice(5)}</span>
      </div>
    </div>
  )
}

// --- Cảnh báo ----------------------------------------------------------------

function AlertRow({ a, compact, onAck, busy }: { a: Alert; compact?: boolean; onAck?: () => void; busy?: boolean }) {
  const go = () => { if (a.link) navigate(a.link) }
  return (
    <li className={cx('flex items-start gap-3', compact ? 'py-2' : 'py-3')}>
      <span className={cx('mt-1.5 h-2 w-2 rounded-full shrink-0', a.resolved_at ? 'bg-emerald-400' : a.severity === 'bad' ? 'bg-red-400' : 'bg-amber-400')} />
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-2 flex-wrap">
          <Chip tone="neutral">{SOURCE[a.source] ?? a.source}</Chip>
          {a.link
            ? <button onClick={go} className="text-sm text-gray-100 hover:text-indigo-300 text-left">{a.title}</button>
            : <span className="text-sm text-gray-100">{a.title}</span>}
        </div>
        {!compact && a.detail && <div className="mt-1 text-xs text-gray-400 whitespace-pre-wrap break-words">{a.detail}</div>}
        <div className="mt-0.5 text-[12px] text-gray-500">
          {a.resolved_at ? <>đã ổn {ago(a.resolved_at)} · bắt đầu {ago(a.first_seen)}</> : <>từ {ago(a.first_seen)}</>}
          {!a.resolved_at && a.notified_at && <> · đã báo Telegram</>}
          {a.acked_at && <> · {a.acked_by || 'ai đó'} đã xem</>}
        </div>
      </div>
      {onAck && !a.acked_at && !a.resolved_at && (
        <button disabled={busy} onClick={onAck} className={cx(btn.ghost, 'shrink-0')}>Đã xem</button>
      )}
    </li>
  )
}

function AlertsTab({ call, alerts }: { call: Call; alerts: ReturnType<typeof useAlerts> }) {
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  const act = async (fn: () => Promise<any>) => {
    setBusy(true)
    try { await fn(); setErr(null) } catch (e: any) { setErr(String(e?.message ?? e)) } finally { setBusy(false) }
  }
  const open = alerts.data?.open ?? []
  const resolved = alerts.data?.resolved ?? []
  return (
    <div className="h-full overflow-y-auto p-4 sm:p-6 space-y-5 max-w-4xl">
      <div className="flex items-start gap-3 flex-wrap">
        <p className="text-xs text-gray-500 max-w-2xl">
          Mọi nguồn được kiểm tra mỗi 2 phút: PROD của dự án, lịch chạy, máy này, agent, cloud, credit của workspace, khoá model.
          Cảnh báo đỏ còn mở quá 3 phút được gửi qua Telegram một lần, và báo lại khi đã ổn.
        </p>
        <button disabled={busy} onClick={() => act(() => alerts.reload(true))} className={cx(btn.secondary, 'ml-auto')}>
          {busy ? 'Đang kiểm tra…' : 'Kiểm tra ngay'}
        </button>
      </div>
      {(err || alerts.err) && <div className="text-xs text-red-300">{err || alerts.err}</div>}

      <section className="space-y-1">
        <h3 className={sectionTitle}>Đang mở · {open.length}</h3>
        {!alerts.data ? <p className="text-sm text-gray-500">Đang tải…</p>
          : open.length === 0 ? <p className="text-sm text-emerald-300 py-2">Không có gì đang hỏng.</p>
            : <ul className="divide-y divide-gray-800/70">{open.map(a => (
              <AlertRow key={a.id} a={a} busy={busy}
                onAck={() => act(async () => { await call('infra.alert_ack', { id: a.id }); await alerts.reload() })} />
            ))}</ul>}
      </section>

      {resolved.length > 0 && (
        <section className="space-y-1">
          <h3 className={sectionTitle}>Đã ổn · 7 ngày qua</h3>
          <ul className="divide-y divide-gray-800/70 opacity-80">{resolved.map(a => <AlertRow key={a.id + a.resolved_at} a={a} />)}</ul>
        </section>
      )}
    </div>
  )
}

// --- Credit ------------------------------------------------------------------

/** creditFloor is the balance under which a workspace is warned — the same
 *  rule as the credit alert (gateway/alerts.go). */
function creditFloor(b: CreditBalance): number {
  return b.included > 0 ? b.included * 0.1 : 5
}

/** share is how much of the month's credit is left, 0–1 (unlimited is 1). */
function share(b: CreditBalance): number {
  if (b.unlimited) return 1
  const whole = b.included + b.purchased_left
  return whole > 0 ? Math.max(0, Math.min(1, b.total / whole)) : 0
}

function CreditLine({ c }: { c: CreditRow }) {
  const b = c.balance
  const s = share(b)
  return (
    <li className="space-y-1">
      <div className="flex items-baseline gap-2 text-sm">
        <span className="text-gray-200 truncate">{c.name}</span>
        <span className="text-[12px] text-gray-500">{c.plan}</span>
        <span className={cx('ml-auto tabular-nums text-xs', s < 0.1 ? 'text-red-300' : s < 0.25 ? 'text-amber-300' : 'text-gray-400')}>
          {b.unlimited ? 'không giới hạn' : `còn ${num(b.total)}`}
        </span>
      </div>
      {!b.unlimited && (
        <div className="h-1.5 rounded-full bg-gray-800 overflow-hidden">
          <div className={cx('h-full rounded-full', s < 0.1 ? 'bg-red-400' : s < 0.25 ? 'bg-amber-400' : 'bg-emerald-400')} style={{ width: `${s * 100}%` }} />
        </div>
      )}
    </li>
  )
}

function CreditTab({ call }: { call: Call }) {
  const [rows, setRows] = useState<CreditRow[] | null>(null)
  const [vnd, setVnd] = useState(0)
  const [err, setErr] = useState<string | null>(null)
  const [grant, setGrant] = useState<{ ws: string; n: string } | null>(null)
  const [busy, setBusy] = useState(false)
  const load = useCallback(async () => {
    try {
      const r = await call('infra.credits')
      setRows(r?.workspaces ?? []); setVnd(r?.credit_vnd ?? 0); setErr(null)
    } catch (e: any) { setErr(String(e?.message ?? e)) }
  }, [call])
  useEffect(() => { void load() }, [load])
  const sorted = useMemo(() => [...(rows ?? [])].sort((a, b) => share(a.balance) - share(b.balance)), [rows])
  const spent = (rows ?? []).reduce((s, r) => s + (r.balance.spent_this_month || 0), 0)

  const doGrant = async () => {
    if (!grant) return
    const n = Number(grant.n)
    if (!n) return
    setBusy(true)
    try {
      await call('admin.grant_credits', { workspace_id: grant.ws, credits: n, kind: n > 0 ? 'purchase' : 'adjust' })
      setGrant(null); await load()
    } catch (e: any) { setErr(String(e?.message ?? e)) } finally { setBusy(false) }
  }

  return (
    <div className="h-full overflow-y-auto p-4 sm:p-6 space-y-4">
      <div className="flex items-baseline gap-3 flex-wrap">
        <p className="text-xs text-gray-500 max-w-2xl">
          Credit AI của mọi workspace trong tháng: phần gói tặng, phần mua thêm (gồm credit dùng thử), đã dùng. Còn dưới 10% gói (hoặc dưới 5 credit) thì cảnh báo, hết thì cảnh báo đỏ.
        </p>
        <span className="ml-auto text-xs text-gray-400 tabular-nums">
          đã dùng tháng này: {num(spent)} credit{vnd ? ` ≈ ${num(spent * vnd)}đ` : ''}
        </span>
      </div>
      {err && <div className="text-xs text-red-300">{err}</div>}
      {!rows ? <p className="text-sm text-gray-500">Đang tải…</p> : (
        <div className="overflow-x-auto">
          <table className="w-full text-sm">
            <thead>
              <tr className="text-left text-[12px] text-gray-500">
                <th className="py-2 pr-3 font-medium">Workspace</th>
                <th className="py-2 pr-3 font-medium">Gói</th>
                <th className="py-2 pr-3 font-medium text-right">Gói tặng còn</th>
                <th className="py-2 pr-3 font-medium text-right">Mua thêm còn</th>
                <th className="py-2 pr-3 font-medium text-right">Đã dùng</th>
                <th className="py-2 pr-3 font-medium w-40">Còn lại</th>
                <th className="py-2 font-medium" />
              </tr>
            </thead>
            <tbody>
              {sorted.map(r => {
                const b = r.balance
                const s = share(b)
                return (
                  <tr key={r.id} className="border-t border-gray-800/60 align-middle">
                    <td className="py-2 pr-3"><div className="text-gray-200">{r.name}</div><div className="text-[12px] text-gray-500 font-mono">{r.slug}</div></td>
                    <td className="py-2 pr-3 text-gray-400">{r.plan}</td>
                    <td className="py-2 pr-3 text-right tabular-nums text-gray-300">{b.unlimited ? '∞' : `${num(b.included_left)}/${num(b.included)}`}</td>
                    <td className="py-2 pr-3 text-right tabular-nums text-gray-300">{b.unlimited ? '—' : num(b.purchased_left)}</td>
                    <td className="py-2 pr-3 text-right tabular-nums text-gray-300">{num(b.spent_this_month)}</td>
                    <td className="py-2 pr-3">
                      {b.unlimited ? <span className="text-xs text-gray-500">không giới hạn</span> : (
                        <div className="flex items-center gap-2">
                          <div className="h-1.5 flex-1 rounded-full bg-gray-800 overflow-hidden">
                            <div className={cx('h-full rounded-full', s < 0.1 ? 'bg-red-400' : s < 0.25 ? 'bg-amber-400' : 'bg-emerald-400')} style={{ width: `${s * 100}%` }} />
                          </div>
                          <span className="text-xs tabular-nums text-gray-400 w-10 text-right">{Math.round(s * 100)}%</span>
                        </div>
                      )}
                    </td>
                    <td className="py-2 text-right whitespace-nowrap">
                      {!b.unlimited && (grant?.ws === r.id ? (
                        <span className="inline-flex items-center gap-1">
                          <input autoFocus value={grant.n} onChange={e => setGrant({ ws: r.id, n: e.target.value })}
                            onKeyDown={e => { if (e.key === 'Enter') void doGrant(); if (e.key === 'Escape') setGrant(null) }}
                            placeholder="+500" inputMode="numeric"
                            className="w-20 h-7 px-2 rounded bg-gray-950 ring-1 ring-gray-700 text-sm text-gray-100 outline-none focus:ring-indigo-500/60" />
                          <button disabled={busy || !Number(grant.n)} onClick={doGrant} className={btn.secondary}>Cộng</button>
                          <button onClick={() => setGrant(null)} className={btn.ghost}>Huỷ</button>
                        </span>
                      ) : <button onClick={() => setGrant({ ws: r.id, n: '' })} className={btn.ghost}>Cộng credit</button>)}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}
