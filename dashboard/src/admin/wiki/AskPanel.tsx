import { useMemo, useState } from 'react'
import MessageMarkdown from '../../components/MessageMarkdown'
import { navigate, wikiHref } from '../../lib/route'
import { type Call, type WikiAskSource, headingSlug } from './lib'

// "Hỏi wiki": a question answered from this room's pages only, each claim
// marked [n] and n a page (and the section in it) the answer came from.

export function sourceHref(channelID: string, s: WikiAskSource): string {
  return wikiHref(channelID, s.path) + (s.heading ? '#' + headingSlug(s.heading) : '')
}

export default function AskPanel({ call, channelID, onClose }: { call: Call; channelID: string; onClose: () => void }) {
  const [q, setQ] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [res, setRes] = useState<{ q: string; answer: string; sources: WikiAskSource[]; credits: number } | null>(null)

  const ask = async () => {
    const question = q.trim()
    if (!question || busy) return
    setBusy(true); setErr('')
    try {
      const r = await call('channels.wiki', { channel_id: channelID, op: 'ask', q: question })
      setRes({ q: question, answer: r.answer ?? '', sources: r.sources ?? [], credits: r.credits ?? 0 })
    } catch (e: any) {
      const msg = String(e?.message ?? e)
      setErr(/no model/i.test(msg) ? 'Máy này chưa có model để trả lời (Hỏi wiki cần một model). Tìm kiếm vẫn dùng được.' : msg)
    } finally { setBusy(false) }
  }

  // [n] in the answer becomes a link to its source; [n] with no source stays text.
  const answer = useMemo(() => {
    if (!res) return ''
    const byN = new Map(res.sources.map(s => [s.n, s]))
    return res.answer.replace(/\[(\d{1,2})\](?!\()/g, (m, d) => {
      const s = byN.get(Number(d))
      return s ? `[[${d}]](${sourceHref(channelID, s)})` : m
    })
  }, [res, channelID])

  const urlTransform = (url: string) => url

  return (
    <div className="border-b border-line bg-surface-raised px-3 py-3 text-xs">
      <div className="flex items-center gap-2">
        <span className="font-medium text-fg">💬 Hỏi wiki</span>
        <span className="text-fg-subtle">trả lời từ các trang của phòng, có trích nguồn</span>
        <button onClick={onClose} className="ml-auto text-fg-subtle hover:text-fg" aria-label="Đóng">✕</button>
      </div>
      <form onSubmit={e => { e.preventDefault(); ask() }} className="mt-2 flex gap-2">
        <input value={q} onChange={e => setQ(e.target.value)} autoFocus placeholder="Ví dụ: deploy lên PROD gồm những bước nào?"
          className="min-w-0 flex-1 rounded bg-surface px-2 py-1 text-xs text-fg ring-1 ring-line outline-none focus:ring-line-strong" />
        <button type="submit" disabled={busy || !q.trim()} className="shrink-0 rounded bg-accent px-3 py-1 font-medium text-white disabled:bg-surface-hover disabled:text-fg-subtle">
          {busy ? 'Đang trả lời…' : 'Hỏi'}
        </button>
      </form>
      {err && <p className="mt-2 text-red-300">{err}</p>}
      {res && (
        <div className="mt-3 max-h-[50vh] overflow-y-auto rounded-lg bg-surface p-3 ring-1 ring-line chat-scroll">
          <div className="mb-1 flex gap-2 text-[12px] text-fg-subtle">
            <span className="min-w-0 truncate">“{res.q}”</span>
            {res.credits > 0 && <span className="ml-auto shrink-0 tabular-nums">−{res.credits.toLocaleString('vi-VN', { maximumFractionDigits: 2 })} credit</span>}
          </div>
          <MessageMarkdown urlTransform={urlTransform}>{answer || '_(không có câu trả lời)_'}</MessageMarkdown>
          {res.sources.length > 0 && (
            <ol className="mt-3 space-y-0.5 border-t border-line pt-2">
              {res.sources.map(s => {
                const href = sourceHref(channelID, s)
                return (
                  <li key={s.n} className="flex gap-1.5 text-[12px]">
                    <span className="shrink-0 font-mono text-fg-subtle">[{s.n}]</span>
                    <a href={href} onClick={e => { e.preventDefault(); navigate(href) }} className="min-w-0 truncate text-indigo-300 hover:underline">
                      {s.title}{s.heading ? ` › ${s.heading}` : ''}
                    </a>
                    <span className="ml-auto shrink-0 font-mono text-fg-subtle">{s.path}</span>
                  </li>
                )
              })}
            </ol>
          )}
        </div>
      )}
    </div>
  )
}
