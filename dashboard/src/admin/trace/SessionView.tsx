import { useEffect, useState } from 'react'
import { ago, clock } from '../format'
import { dur, minutes, usd } from './lib/fmt'
import { FOCUS, STATUS_DOT } from './lib/style'
import type { TraceSummary, TracesSessionResult } from './types'

type Call = (method: string, params?: any) => Promise<any>
const GAP_MS = 5 * 60_000

/** The turns of one session (or, without a session id, one room), oldest
 *  first and numbered. A long quiet stretch between two turns gets a hatched
 *  divider so "the user came back an hour later" reads as such. */
export default function SessionView({ call, root, onOpen, onClose }: {
  call: Call; root: TraceSummary; onOpen: (traceId: string) => void; onClose: () => void
}) {
  const [turns, setTurns] = useState<TraceSummary[] | null>(null)
  const [err, setErr] = useState('')

  useEffect(() => {
    let off = false
    setTurns(null); setErr('')
    const params = root.session_id ? { session_id: root.session_id, limit: 200 } : { channel_id: root.channel_id, limit: 200 }
    call('traces.session', params)
      .then((r: TracesSessionResult) => { if (!off) setTurns(r?.turns ?? []) })
      .catch((e: any) => { if (!off) setErr(String(e?.message ?? e)) })
    return () => { off = true }
  }, [call, root.session_id, root.channel_id])

  const totalCost = (turns ?? []).reduce((a, t) => a + (t.cost_usd || 0), 0)

  return (
    <div className="h-full overflow-y-auto">
      <div className="p-4 max-w-3xl">
        <div className="flex items-center gap-3 mb-3">
          <h2 className="text-sm font-medium text-gray-100">Session</h2>
          <span className="text-[12px] font-mono text-gray-500 truncate">{root.session_id || root.channel_id || '—'}</span>
          {turns && <span className="text-[12px] text-gray-500">{turns.length} turn · {usd(totalCost)}</span>}
          <button type="button" onClick={onClose} className={`ml-auto text-xs px-2 py-1 rounded ring-1 ring-gray-700 text-gray-300 hover:bg-gray-800 ${FOCUS}`}>Đóng</button>
        </div>
        {err && <div className="text-xs text-red-300">{err}</div>}
        {!turns && !err && <div className="text-sm text-gray-500">Đang tải…</div>}
        {turns?.length === 0 && <div className="text-sm text-gray-500">Chưa có turn nào.</div>}
        <ol>
          {turns?.map((t, i) => {
            const prev = turns[i - 1]
            const prevEnd = prev ? new Date(prev.ended_at || prev.started_at).getTime() + (prev.ended_at ? 0 : prev.duration_ms) : 0
            const gap = prev ? new Date(t.started_at).getTime() - prevEnd : 0
            const here = t.trace_id === root.trace_id
            return (
              <li key={t.trace_id}>
                {gap >= GAP_MS && (
                  <div className="my-1.5 py-1 text-center text-[12px] text-gray-500 rounded"
                    style={{ backgroundImage: 'repeating-linear-gradient(135deg, rgba(75,85,99,.25) 0 6px, transparent 6px 12px)' }}>
                    +{minutes(gap)} nghỉ
                  </div>
                )}
                <button type="button" onClick={() => onOpen(t.trace_id)}
                  className={`w-full text-left flex items-start gap-3 px-3 py-2 rounded border mb-1 ${FOCUS} ${here ? 'border-indigo-500/50 bg-indigo-500/10' : 'border-gray-800 hover:bg-gray-900'}`}>
                  <span className="text-xs font-mono text-gray-500 w-6 shrink-0 text-right pt-0.5">{i + 1}</span>
                  <span className="min-w-0 flex-1">
                    <span className="flex items-center gap-2">
                      <span className={`h-2 w-2 rounded-full shrink-0 ${STATUS_DOT[t.status] ?? ''}`} />
                      <span className="text-sm text-gray-200 truncate">{t.name}</span>
                      <span className="text-[12px] text-gray-600 ml-auto shrink-0" title={t.started_at}>{clock(t.started_at)} · {ago(t.started_at)}</span>
                    </span>
                    {t.input_preview && <span className="block text-xs text-gray-500 truncate">{t.input_preview}</span>}
                    <span className="flex gap-3 text-[12px] font-mono text-gray-500 mt-0.5">
                      <span>{dur(t.duration_ms)}</span><span>{usd(t.cost_usd)}</span><span>{t.tools} tools</span>
                      {t.errors > 0 && <span className="text-red-400">{t.errors} lỗi</span>}
                    </span>
                  </span>
                </button>
              </li>
            )
          })}
        </ol>
      </div>
    </div>
  )
}
