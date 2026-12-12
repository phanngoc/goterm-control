import { Fragment, useCallback, useEffect, useMemo, useState } from 'react'
import { tokens } from './format'

type Call = (method: string, params?: any) => Promise<any>

// Where the money goes: every model call the trace store still holds, put down
// to the room it was for and the person who asked for it (coord/burn.go).
// The superadmin's page — it shows every workspace's spending.

interface Usage {
  calls: number
  input_tokens: number
  output_tokens: number
  cache_read_tokens: number
  cache_write_tokens: number
  cost_usd: number
}
interface Share extends Usage { key: string; label: string }
interface Bucket extends Usage {
  key: string
  kind: 'room' | 'dm' | 'chat' | 'schedule' | 'other'
  label: string
  workspace_id?: string
  archived?: boolean
  by_requester: Share[]
  by_agent: Share[]
}
interface Requester extends Usage { key: string; label: string; by_channel: Share[] }
interface Day extends Usage { day: string }
interface Burn {
  since: string
  oldest?: string
  total: Usage
  channels: Bucket[]
  requesters: Requester[]
  days: Day[]
}

const usd = (n: number) => (n >= 100 ? `$${n.toFixed(0)}` : `$${n.toFixed(2)}`)
const tok = (u: Usage) => u.input_tokens + u.output_tokens + u.cache_read_tokens + u.cache_write_tokens
const KIND: Record<Bucket['kind'], string> = { room: 'phòng', dm: 'DM', chat: 'chat', schedule: 'lịch', other: 'khác' }

export default function BurnPane({ call }: { call: Call }) {
  const [days, setDays] = useState(7)
  const [data, setData] = useState<Burn | null>(null)
  const [err, setErr] = useState<string | null>(null)
  const [open, setOpen] = useState<string>('')
  const [view, setView] = useState<'channels' | 'people'>('channels')

  const load = useCallback(async () => {
    try {
      setData(await call('burn.get', { days }))
      setErr(null)
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
  }, [call, days])
  useEffect(() => { load() }, [load])
  useEffect(() => {
    const t = setInterval(load, 30000)
    return () => clearInterval(t)
  }, [load])

  const total = data?.total
  const top = data?.channels[0]
  const topPerson = data?.requesters[0]
  const perDay = total && data ? total.cost_usd / Math.max(1, data.days.length) : 0
  const maxDay = useMemo(() => Math.max(0.01, ...(data?.days ?? []).map(d => d.cost_usd)), [data])
  const shortWindow = data?.oldest && new Date(data.oldest) > new Date(data.since)

  return (
    <div className="h-full overflow-y-auto p-4 sm:p-6 space-y-6">
      <div className="flex flex-wrap items-center gap-3">
        <h2 className="text-lg font-semibold text-gray-100">Token burn</h2>
        <div className="flex rounded-md ring-1 ring-gray-700 overflow-hidden text-xs">
          {[1, 7, 30].map(d => (
            <button key={d} onClick={() => setDays(d)}
              className={`px-3 py-1 ${days === d ? 'bg-gray-100 text-gray-900' : 'text-gray-300 hover:bg-gray-800'}`}>
              {d === 1 ? '24h' : `${d} ngày`}
            </button>
          ))}
        </div>
        <span className="text-xs text-gray-500">Mọi lượt gọi model, quy về phòng và người yêu cầu. Giá API niêm yết theo CLI.</span>
      </div>

      {err && <div className="rounded bg-red-950/60 px-3 py-2 text-sm text-red-200">{err}</div>}
      {shortWindow && (
        <div className="rounded bg-amber-500/10 px-3 py-2 text-xs text-amber-200 ring-1 ring-amber-500/20">
          Trace chỉ còn từ {new Date(data!.oldest!).toLocaleString()} (giới hạn lưu trace); chi phí trước đó không còn để tính.
        </div>
      )}

      <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
        <Tile label="Đã burn" value={total ? usd(total.cost_usd) : '—'} hint={total ? `${total.calls} lượt gọi model` : ''} />
        <Tile label="Token" value={total ? tokens(tok(total)) : '—'} hint="input + output + cache" />
        <Tile label="Nhiều nhất" value={top ? top.label : '—'} hint={top && total ? `${usd(top.cost_usd)} · ${Math.round(100 * top.cost_usd / Math.max(total.cost_usd, 1e-9))}%` : ''} />
        <Tile label="Người yêu cầu nhiều nhất" value={topPerson ? topPerson.label : '—'} hint={topPerson ? `${usd(topPerson.cost_usd)} · trung bình ${usd(perDay)}/ngày toàn hệ thống` : ''} />
      </div>

      {data && data.days.length > 0 && (
        <section>
          <h3 className="mb-2 text-xs uppercase tracking-wider text-gray-500">Theo ngày</h3>
          <div className="flex items-end gap-1 h-28 rounded-lg ring-1 ring-gray-800 bg-gray-900/40 px-3 pt-3 pb-6 overflow-x-auto">
            {data.days.map(d => (
              <div key={d.day} className="relative flex flex-col items-center justify-end h-full min-w-[22px] flex-1" title={`${d.day}: ${usd(d.cost_usd)} · ${d.calls} lượt`}>
                <div className="w-full max-w-[28px] rounded-t bg-amber-400/80" style={{ height: `${Math.max(2, 100 * d.cost_usd / maxDay)}%` }} />
                <span className="absolute -bottom-5 text-[11px] text-gray-500 tabular-nums">{d.day.slice(5)}</span>
              </div>
            ))}
          </div>
        </section>
      )}

      <section>
        <div className="mb-2 flex items-center gap-3">
          <div className="flex rounded-md ring-1 ring-gray-700 overflow-hidden text-xs">
            <button onClick={() => setView('channels')} className={`px-3 py-1 ${view === 'channels' ? 'bg-gray-100 text-gray-900' : 'text-gray-300 hover:bg-gray-800'}`}>Theo phòng</button>
            <button onClick={() => setView('people')} className={`px-3 py-1 ${view === 'people' ? 'bg-gray-100 text-gray-900' : 'text-gray-300 hover:bg-gray-800'}`}>Theo người yêu cầu</button>
          </div>
          <span className="text-xs text-gray-500">Bấm một dòng để xem chia nhỏ.</span>
        </div>
        <div className="overflow-x-auto rounded-lg ring-1 ring-gray-800">
          <table className="min-w-full text-sm tabular-nums">
            <thead className="bg-gray-900/80 text-[12px] uppercase tracking-wide text-gray-400">
              <tr>
                {[view === 'channels' ? 'Phòng' : 'Người yêu cầu', 'Chi phí', 'Tỉ lệ', 'Lượt', 'Token', 'Cache hit'].map(h => (
                  <th key={h} className="px-3 py-2 text-right first:text-left whitespace-nowrap">{h}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {(view === 'channels' ? data?.channels ?? [] : data?.requesters ?? []).map((row: Bucket | Requester) => {
                const parts: Share[] = 'by_requester' in row ? row.by_requester : row.by_channel
                const agents: Share[] = 'by_agent' in row ? row.by_agent : []
                const isOpen = open === row.key
                return (
                  <Fragment key={row.key}>
                    <tr onClick={() => setOpen(isOpen ? '' : row.key)} className="cursor-pointer border-t border-gray-800 hover:bg-gray-900/60">
                      <td className="px-3 py-2 text-left">
                        <span className="mr-1 text-gray-500">{isOpen ? '▾' : '▸'}</span>
                        <span className="text-gray-100">{row.label}</span>
                        {'kind' in row && <span className="ml-2 rounded px-1 text-[11px] text-gray-400 ring-1 ring-gray-700">{KIND[row.kind]}</span>}
                        {'archived' in row && row.archived && <span className="ml-1 text-[11px] text-gray-500">đã archive</span>}
                      </td>
                      <td className="px-3 py-2 text-right text-amber-200">{usd(row.cost_usd)}</td>
                      <td className="px-3 py-2 text-right"><Bar part={row.cost_usd} whole={total?.cost_usd ?? 0} /></td>
                      <td className="px-3 py-2 text-right text-gray-300">{row.calls}</td>
                      <td className="px-3 py-2 text-right text-gray-300">{tokens(tok(row))}</td>
                      <td className="px-3 py-2 text-right text-gray-400">{cacheHit(row)}</td>
                    </tr>
                    {isOpen && (
                      <tr className="bg-gray-950/60">
                        <td colSpan={6} className="px-3 py-3">
                          <div className="grid gap-4 md:grid-cols-2">
                            <Breakdown title={'by_requester' in row ? 'Theo người yêu cầu' : 'Theo phòng'} rows={parts} whole={row.cost_usd} />
                            {agents.length > 0 && <Breakdown title="Theo agent làm" rows={agents} whole={row.cost_usd} />}
                          </div>
                        </td>
                      </tr>
                    )}
                  </Fragment>
                )
              })}
              {data && data.channels.length === 0 && (
                <tr><td colSpan={6} className="px-3 py-6 text-center text-gray-500">Chưa có lượt gọi model nào trong khoảng này.</td></tr>
              )}
            </tbody>
          </table>
        </div>
        <p className="mt-2 text-[12px] text-gray-500">
          Người yêu cầu là người viết dòng gọi agent trong phòng, người (hoặc agent) tạo task, hoặc lịch tự động. Chat Telegram và chat dashboard với agent tính cho superadmin.
        </p>
      </section>
    </div>
  )
}

function cacheHit(u: Usage): string {
  const prompt = u.input_tokens + u.cache_read_tokens + u.cache_write_tokens
  return prompt > 0 ? `${Math.round(100 * u.cache_read_tokens / prompt)}%` : '—'
}

function Bar({ part, whole }: { part: number; whole: number }) {
  const p = whole > 0 ? (100 * part) / whole : 0
  return (
    <span className="inline-flex items-center gap-2 justify-end">
      <span className="hidden sm:inline-block h-1.5 w-20 rounded bg-gray-800 overflow-hidden"><span className="block h-full bg-amber-400/80" style={{ width: `${p}%` }} /></span>
      <span className="text-gray-400 w-9 text-right">{p >= 1 ? Math.round(p) : p > 0 ? '<1' : 0}%</span>
    </span>
  )
}

function Breakdown({ title, rows, whole }: { title: string; rows: Share[]; whole: number }) {
  return (
    <div>
      <div className="mb-1 text-[12px] uppercase tracking-wider text-gray-500">{title}</div>
      <ul className="space-y-1">
        {rows.map(r => (
          <li key={r.key} className="flex items-center gap-2 text-xs">
            <span className="min-w-0 flex-1 truncate text-gray-200" title={r.key}>{r.label}</span>
            <span className="text-amber-200 tabular-nums">{usd(r.cost_usd)}</span>
            <Bar part={r.cost_usd} whole={whole} />
            <span className="w-12 text-right text-gray-500 tabular-nums">{r.calls} lượt</span>
          </li>
        ))}
      </ul>
    </div>
  )
}

function Tile({ label, value, hint }: { label: string; value: string; hint?: string }) {
  return (
    <div className="rounded-lg bg-gray-900/60 ring-1 ring-gray-800 px-4 py-3 min-w-0">
      <div className="text-[12px] uppercase tracking-wider text-gray-500">{label}</div>
      <div className="mt-1 truncate text-xl font-semibold text-gray-100 tabular-nums" title={value}>{value}</div>
      {hint && <div className="mt-0.5 truncate text-[12px] text-gray-500" title={hint}>{hint}</div>}
    </div>
  )
}
