import { useEffect, useState } from 'react'
import { personName, usePeople } from '../../lib/session'
import { Chip, ago, btn, btnPrimary, field } from './fields'
import type { Call, Context, LinkT, Room } from './types'

// Where a record meets the workspace: the rooms it is discussed in, the tasks
// agents were handed about it (with their live state), the messages that name
// it. The same links an agent reads through bop_context — here they are
// clickable, and a person can make them: link a room, say something in one,
// hand work to an agent. Posting and handing work are the post and task
// runners a rule uses, run as the person.

const taskTone: Record<string, string> = {
  completed: 'green', failed: 'red', rejected: 'red', working: 'blue', submitted: 'yellow', blocked: 'orange',
}
const taskLabel: Record<string, string> = {
  submitted: 'chờ nhận', working: 'đang làm', completed: 'xong', failed: 'lỗi', canceled: 'huỷ',
  rejected: 'từ chối', blocked: 'đang chờ', 'input-required': 'cần trả lời',
}

type Mode = '' | 'room' | 'post' | 'task'

export default function Connections({ call, ctx, links, onAct, onOpenRoom, onOpenTask }: {
  call: Call; ctx: Context; links: LinkT[]
  onAct: (fn: () => Promise<any>) => Promise<void>
  onOpenRoom?: (id: string) => void; onOpenTask?: (id: string) => void
}) {
  const [mode, setMode] = useState<Mode>('')
  const [rooms, setRooms] = useState<Room[]>([])
  const people = usePeople(s => s.people)
  const meID = usePeople(s => s.meID)
  const agents = Object.values(people).filter(p => p.kind === 'agent')
  useEffect(() => {
    if (!mode) return
    call('channels.list').then((cs: Room[]) =>
      setRooms((cs ?? []).filter(c => c.kind !== 'dm' && !(c.archived_at && !c.archived_at.startsWith('0001'))))).catch(() => setRooms([]))
  }, [call, mode])

  const roomLinks = links.filter(l => l.kind === 'room')
  const tasks = links.filter(l => l.kind === 'task')
  const messages = links.filter(l => l.kind === 'message')
  const who = (id?: string) => !id ? '' : people[id]?.kind === 'agent' || !people[id] ? `🤖 ${id}` : personName(id, people, meID)
  const unlink = (l: LinkT) => onAct(() => call('bop.links.remove', { record: ctx.record.id, kind: l.kind, ref: l.ref }))
  const defaultRoom = roomLinks[0]?.ref ?? ''

  return (
    <section className="space-y-3" aria-label="Kết nối">
      <div className="flex flex-wrap items-center gap-2">
        <h3 className="text-sm font-semibold text-gray-300 mr-auto">Kết nối</h3>
        <button type="button" className={btn} onClick={() => setMode(m => m === 'room' ? '' : 'room')}>Gắn room</button>
        <button type="button" className={btn} onClick={() => setMode(m => m === 'post' ? '' : 'post')}>Gửi vào room</button>
        <button type="button" className={btn} onClick={() => setMode(m => m === 'task' ? '' : 'task')}>Giao cho agent</button>
      </div>

      {mode === 'room' && <LinkRoom rooms={rooms} linked={roomLinks.map(l => l.ref)} onCancel={() => setMode('')}
        onLink={id => onAct(async () => { await call('bop.links.add', { record: ctx.record.id, kind: 'room', ref: id }); setMode('') })} />}
      {mode === 'post' && <PostForm rooms={rooms} initial={defaultRoom} onCancel={() => setMode('')}
        onPost={(channel, text) => onAct(async () => { await call('bop.records.post', { record: ctx.record.id, with: { channel, text } }); setMode('') })} />}
      {mode === 'task' && <TaskForm rooms={rooms} agents={agents.map(a => ({ id: a.id, name: a.display_name || a.id }))} initial={defaultRoom}
        record={ctx.record.title} onCancel={() => setMode('')}
        onTask={w => onAct(async () => { await call('bop.records.task', { record: ctx.record.id, with: w }); setMode('') })} />}

      {links.length === 0 && !mode && (
        <p className="text-xs text-gray-500">Chưa gắn với room, task hay tin nhắn nào. Gắn một project room để mọi người (và agent trong room) thấy record này là việc của room đó.</p>
      )}

      {roomLinks.length > 0 && (
        <div className="flex flex-wrap gap-1.5">
          {roomLinks.map(l => (
            <span key={l.ref} className="inline-flex items-center gap-1 rounded-full bg-gray-800/80 ring-1 ring-gray-700 pl-2.5 pr-1 py-0.5 text-sm">
              <button type="button" className="text-indigo-300 hover:underline" disabled={l.missing} onClick={() => onOpenRoom?.(l.ref)}>
                #{l.name ?? l.title?.replace(/^#/, '') ?? l.ref}
              </button>
              <button type="button" aria-label={`Bỏ gắn ${l.name ?? l.ref}`} className="px-1 text-gray-500 hover:text-gray-200" onClick={() => unlink(l)}>×</button>
            </span>
          ))}
        </div>
      )}

      {tasks.length > 0 && (
        <ul className="space-y-1.5">
          {tasks.map(l => {
            const st = l.status || l.state || 'submitted'
            return (
              <li key={l.ref} className="rounded-lg ring-1 ring-gray-800 px-3 py-2">
                <div className="flex items-center gap-2">
                  <Chip text={taskLabel[st] ?? st} color={taskTone[st]} />
                  <button type="button" className="flex-1 min-w-0 truncate text-left text-sm text-gray-100 hover:underline" disabled={l.missing}
                    onClick={() => onOpenTask?.(l.ref)}>{l.name || l.title || l.ref}</button>
                  {l.who && <span className="shrink-0 text-xs text-gray-400">{who(l.who)}</span>}
                </div>
                {l.text && <p className="mt-1 text-xs text-gray-400 line-clamp-3 whitespace-pre-wrap">{plainText(l.text)}</p>}
                {l.missing && <p className="mt-1 text-xs text-gray-500">Task không còn tồn tại.</p>}
              </li>
            )
          })}
        </ul>
      )}

      {messages.length > 0 && (
        <ul className="space-y-1.5">
          {messages.slice(0, 5).map(l => (
            <li key={l.ref}>
              <button type="button" className="w-full text-left rounded-lg px-3 py-2 hover:bg-gray-900 ring-1 ring-gray-800/60" disabled={l.missing || !l.channel}
                onClick={() => l.channel && onOpenRoom?.(l.channel)}>
                <div className="flex items-baseline gap-2 text-xs">
                  <span className="text-gray-200">{who(l.who) || 'tin nhắn'}</span>
                  {l.channel && <span className="text-gray-500">trong #{roomName(l.channel, roomLinks)}</span>}
                  <span className="ml-auto text-gray-600">{ago(l.created_at)}</span>
                </div>
                <p className="text-sm text-gray-300 line-clamp-2">{plainText(l.text ?? l.title ?? '')}</p>
              </button>
            </li>
          ))}
          {messages.length > 5 && <li className="text-xs text-gray-500 px-3">… và {messages.length - 5} tin nhắn khác</li>}
        </ul>
      )}
    </section>
  )
}

/** plainText reads a message the way a person skims it: links as their
 *  words, no emphasis marks, no record card (the record is this one). */
export function plainText(md: string): string {
  return md
    .replace(/📇\s*\[[^\]]*\]\([^)]*\)\s*·?\s*`rec_[0-9a-f]+`/g, '')
    .replace(/\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/`rec_[0-9a-f]+`/g, '')
    .replace(/(\*\*|__|~~|`)/g, '')
    .replace(/\s+/g, ' ')
    .trim()
}

function roomName(id: string, rooms: LinkT[]): string {
  const r = rooms.find(l => l.ref === id)
  return r?.name ?? r?.title?.replace(/^#/, '') ?? id.replace(/^ch_/, '')
}

function RoomSelect({ id, rooms, value, onChange, optional }: { id: string; rooms: Room[]; value: string; onChange: (v: string) => void; optional?: boolean }) {
  return (
    <select id={id} className={field} value={value} onChange={e => onChange(e.target.value)}>
      <option value="">{optional ? '— không gắn room —' : 'Chọn room…'}</option>
      {rooms.map(r => <option key={r.id} value={r.id}>#{r.name}{r.workspace ? '' : ' (không có thư mục)'}</option>)}
    </select>
  )
}

function LinkRoom({ rooms, linked, onLink, onCancel }: { rooms: Room[]; linked: string[]; onLink: (id: string) => void; onCancel: () => void }) {
  const [room, setRoom] = useState('')
  return (
    <form className="rounded-lg ring-1 ring-gray-800 p-3 space-y-2" onSubmit={e => { e.preventDefault(); if (room) onLink(room) }}>
      <RoomSelect id="bop-link-room" rooms={rooms.filter(r => !linked.includes(r.id))} value={room} onChange={setRoom} />
      <div className="flex gap-2"><button type="submit" className={btnPrimary} disabled={!room}>Gắn</button><button type="button" className={btn} onClick={onCancel}>Huỷ</button></div>
    </form>
  )
}

function PostForm({ rooms, initial, onPost, onCancel }: { rooms: Room[]; initial: string; onPost: (room: string, text: string) => void; onCancel: () => void }) {
  const [room, setRoom] = useState(initial)
  const [text, setText] = useState('')
  return (
    <form className="rounded-lg ring-1 ring-gray-800 p-3 space-y-2" onSubmit={e => { e.preventDefault(); if (room && text.trim()) onPost(room, text) }}>
      <RoomSelect id="bop-post-room" rooms={rooms} value={room} onChange={setRoom} />
      <textarea id="bop-post-text" className={field + ' min-h-20'} value={text} onChange={e => setText(e.target.value)}
        placeholder="Nội dung (markdown). @tên-agent để gọi agent. Tin nhắn tự kèm thẻ record." />
      <div className="flex gap-2"><button type="submit" className={btnPrimary} disabled={!room || !text.trim()}>Gửi</button><button type="button" className={btn} onClick={onCancel}>Huỷ</button></div>
    </form>
  )
}

function TaskForm({ rooms, agents, initial, record, onTask, onCancel }: {
  rooms: Room[]; agents: { id: string; name: string }[]; initial: string; record: string
  onTask: (with_: Record<string, any>) => void; onCancel: () => void
}) {
  const [agent, setAgent] = useState(agents[0]?.id ?? '')
  const [room, setRoom] = useState(initial)
  const [title, setTitle] = useState('')
  const [body, setBody] = useState('')
  const [err, setErr] = useState('')
  return (
    <form className="rounded-lg ring-1 ring-gray-800 p-3 space-y-2" onSubmit={e => {
      e.preventDefault()
      if (!agent) { setErr('Workspace chưa có agent nào.'); return }
      onTask({ assign: agent, project: room || undefined, title: title || `Xử lý ${record}`, body })
    }}>
      <select id="bop-task-agent" className={field} value={agent} onChange={e => setAgent(e.target.value)}>
        {agents.length === 0 && <option value="">Không có agent</option>}
        {agents.map(a => <option key={a.id} value={a.id}>🤖 {a.name}</option>)}
      </select>
      <RoomSelect id="bop-task-room" rooms={rooms} value={room} onChange={setRoom} optional />
      <input id="bop-task-title" className={field} value={title} onChange={e => setTitle(e.target.value)} placeholder={`Xử lý ${record}`} />
      <textarea id="bop-task-body" className={field + ' min-h-20'} value={body} onChange={e => setBody(e.target.value)}
        placeholder="Cần làm gì, xong là thế nào. Agent nhận kèm id record và cách đọc/cập nhật nó." />
      {err && <p className="text-xs text-red-300">{err}</p>}
      <div className="flex gap-2"><button type="submit" className={btnPrimary}>Giao việc</button><button type="button" className={btn} onClick={onCancel}>Huỷ</button></div>
    </form>
  )
}

