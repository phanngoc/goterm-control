import { useCallback, useEffect, useState } from 'react'
import type { Approval, Waiting } from './types'
import { ago } from './format'

type Call = (method: string, params?: any) => Promise<any>

// "What is waiting for me?" — every task that cannot go on until a person
// answers, across every room and agent, longest-waiting first. Each one was
// announced once, on Telegram and in its thread; after that it lived on a card
// on one room's board. This is the one place to look, and to answer from.
export default function InboxPane({ call, onOpenTask, onOpenThread }: {
  call: Call
  onOpenTask?: (id: string) => void
  onOpenThread: (rootID: string) => void
}) {
  const [items, setItems] = useState<Waiting[] | null>(null)
  // Commands waiting for a yes. Only the operator may decide those; for a
  // member the call is refused and the section simply does not appear.
  const [approvals, setApprovals] = useState<Approval[]>([])
  const [err, setErr] = useState<string | null>(null)
  // Drafts keyed by task, so a reload under the reader does not clear what
  // they were typing into another card.
  const [drafts, setDrafts] = useState<Record<string, string>>({})
  const [sending, setSending] = useState<string>('')
  const [note, setNote] = useState<string>('')

  const load = useCallback(async () => {
    try {
      setItems((await call('inbox.list')) || [])
      setErr(null)
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
    try {
      setApprovals((await call('approvals.list')) || [])
    } catch {
      setApprovals([])
    }
  }, [call])

  const decide = async (id: string, approve: boolean) => {
    if (sending) return
    setSending(id)
    try {
      const res = await call('approvals.decide', { id, approve, reason: approve ? undefined : (drafts[id] || '').trim() || undefined })
      setDrafts(d => { const next = { ...d }; delete next[id]; return next })
      setApprovals(list => list.filter(a => a.id !== id))
      // The answer is carried to the task or thread that asked. An ask made
      // from the person's own chat with the agent has neither: say so.
      setNote(approve && res && res.carried === false
        ? `Đã duyệt ${id}. Agent hỏi từ chat riêng với bạn — nhắn nó ở đó để chạy lại lệnh.`
        : '')
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setSending('')
    }
  }

  useEffect(() => {
    load()
    const id = setInterval(load, 8000)
    return () => clearInterval(id)
  }, [load])

  const answer = async (taskID: string) => {
    const note = (drafts[taskID] || '').trim()
    if (!note || sending) return
    setSending(taskID)
    try {
      await call('tasks.unblock', { id: taskID, note })
      setDrafts(d => { const next = { ...d }; delete next[taskID]; return next })
      setItems(list => (list || []).filter(w => w.task.id !== taskID))
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setSending('')
    }
  }

  return (
    <div className="h-full overflow-y-auto">
      <div className="max-w-3xl mx-auto p-4 space-y-3">
        <div>
          <h2 className="text-sm font-semibold text-gray-100 max-md:hidden">Chờ bạn</h2>
          <p className="text-xs text-gray-500 mt-0.5">
            Những task đã dừng vì cần một quyết định của người. Trả lời ở đây, hoặc reply tin của bot trên Telegram — task chạy tiếp từ chỗ đang dừng.
          </p>
        </div>

        {err && (
          <div className="rounded-md bg-red-500/10 ring-1 ring-red-500/30 px-3 py-2 text-xs text-red-300">{err}</div>
        )}

        {note && (
          <div className="rounded-md bg-amber-500/10 ring-1 ring-amber-500/30 px-3 py-2 text-xs text-amber-200">{note}</div>
        )}

        {approvals.map(a => (
          <div key={a.id} className="rounded-lg ring-1 ring-amber-500/40 bg-amber-500/5 p-3 space-y-2">
            <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1 text-xs text-gray-500">
              <span className="text-amber-300 font-medium">{a.agent_id} xin duyệt</span>
              <span>· {a.rule}</span>
              <span title={a.created_at}>· chờ {ago(a.created_at).replace(' ago', '')}</span>
            </div>
            <pre className="text-sm text-gray-100 font-mono whitespace-pre-wrap break-all bg-gray-900 ring-1 ring-gray-800 rounded-md px-3 py-2">{a.command}</pre>
            <div className="flex flex-wrap gap-2 items-center">
              <input
                id={`inbox-deny-${a.id}`}
                value={drafts[a.id] || ''}
                onChange={e => setDrafts(d => ({ ...d, [a.id]: e.target.value }))}
                placeholder="Lý do nếu từ chối (agent sẽ đọc)"
                className="flex-1 min-w-[12rem] rounded-md bg-gray-900 ring-1 ring-gray-700 focus:ring-amber-500 px-3 py-1.5 text-sm text-gray-100 placeholder-gray-600 outline-none"
              />
              <button
                onClick={() => decide(a.id, false)}
                disabled={sending === a.id}
                className="shrink-0 px-3 py-1.5 text-xs rounded-md ring-1 ring-gray-600 text-gray-200 hover:bg-gray-800 disabled:opacity-40"
              >
                Từ chối
              </button>
              <button
                onClick={() => decide(a.id, true)}
                disabled={sending === a.id}
                className="shrink-0 px-3 py-1.5 text-xs rounded-md bg-amber-500 text-black font-medium hover:bg-amber-400 disabled:opacity-40"
              >
                Cho chạy một lần
              </button>
            </div>
          </div>
        ))}

        {items && items.length === 0 && approvals.length === 0 && (
          <div className="rounded-lg ring-1 ring-gray-800 px-4 py-8 text-center text-sm text-gray-500">
            Không có task nào đang chờ bạn.
          </div>
        )}

        {(items || []).map(w => {
          const id = w.task.id
          const draft = drafts[id] || ''
          return (
            <div key={id} className="rounded-lg ring-1 ring-violet-500/30 bg-violet-500/5 p-3 space-y-2">
              <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1 text-xs text-gray-500">
                <span className="text-violet-300 font-medium">{w.agent || 'chưa ai nhận'}</span>
                {w.channel_name && <span>· #{w.channel_name}</span>}
                <span title={w.since}>· chờ {ago(w.since).replace(' ago', '')}</span>
                <span className="flex-1" />
                {w.thread_root && (
                  <button onClick={() => onOpenThread(w.thread_root!)} className="text-gray-400 hover:text-gray-200 underline underline-offset-2">
                    thread
                  </button>
                )}
                {onOpenTask && (
                  <button onClick={() => onOpenTask(id)} className="text-gray-400 hover:text-gray-200 underline underline-offset-2">
                    task
                  </button>
                )}
              </div>
              <div className="text-xs text-gray-400 truncate" title={w.task.title}>{w.task.title}</div>
              <div className="text-sm text-gray-100 whitespace-pre-wrap break-words">{w.question || '(agent không ghi câu hỏi — mở task để xem nó dừng ở đâu)'}</div>
              <div className="flex gap-2 items-end">
                <textarea
                  id={`inbox-answer-${id}`}
                  value={draft}
                  onChange={e => setDrafts(d => ({ ...d, [id]: e.target.value }))}
                  onKeyDown={e => { if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); answer(id) } }}
                  rows={1}
                  placeholder="Câu trả lời của bạn…  (Enter gửi · Shift+Enter xuống dòng)"
                  className="flex-1 min-w-0 rounded-md bg-gray-900 ring-1 ring-gray-700 focus:ring-violet-500 px-3 py-2 text-sm text-gray-100 placeholder-gray-600 outline-none resize-y max-h-48"
                />
                <button
                  onClick={() => answer(id)}
                  disabled={!draft.trim() || sending === id}
                  className="shrink-0 px-3 py-2 text-xs rounded-md bg-violet-500 text-white font-medium hover:bg-violet-400 disabled:opacity-40 disabled:cursor-not-allowed"
                >
                  {sending === id ? 'Đang gửi…' : 'Trả lời'}
                </button>
              </div>
            </div>
          )
        })}
      </div>
    </div>
  )
}
