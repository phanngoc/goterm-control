import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { FollowUp, Task, TaskLogEntry, TaskSession as Session } from './types'
import MessageMarkdown from '../components/MessageMarkdown'
import { PILL_BASE, PILL_TONE } from './pills'
import { howItEnded } from './board'

type Call = (method: string, params?: any) => Promise<any>

// The task's session, the way a coding-agent board shows an attempt: what the
// agent was told, what it said, each tool it ran, and a box at the bottom to
// talk to it. Modelled on vibe-kanban's attempt view.
//
// Everything here comes from the shared database (tasks.log), so it reads the
// same whichever agent ran the task and whatever its CLI.

const TERMINAL = ['completed', 'failed', 'canceled', 'rejected']

const clock = (iso: string) => {
  const d = new Date(iso)
  return isNaN(d.getTime()) ? '' : d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
}

const END_LABEL: Record<string, { text: string; cls: string }> = {
  completed: { text: 'xong', cls: PILL_TONE.ok },
  answered: { text: 'đã trả lời', cls: PILL_TONE.ok },
  advanced: { text: 'chạy tiếp lượt sau', cls: PILL_TONE.accent },
  steered: { text: 'bạn đã dừng để chỉ hướng', cls: PILL_TONE.warn },
  plan_only: { text: 'mới lên kế hoạch', cls: PILL_TONE.accent },
  blocked: { text: 'chờ', cls: PILL_TONE.accent },
  empty: { text: 'không ra gì', cls: PILL_TONE.warn },
  timed_out: { text: 'hết giờ', cls: PILL_TONE.warn },
  canceled: { text: 'đã huỷ', cls: PILL_TONE.neutral },
  failed: { text: 'lỗi', cls: PILL_TONE.danger },
  lost: { text: 'mất kết nối', cls: PILL_TONE.neutral },
}

const FOLLOWUP_LABEL: Record<FollowUp['state'], { text: string; cls: string }> = {
  queued: { text: 'đang chờ agent', cls: 'text-warn' },
  delivered: { text: 'đã đưa vào lượt chạy', cls: 'text-accent-fg' },
  running: { text: 'agent đang trả lời…', cls: 'text-warn' },
  answered: { text: 'đã trả lời', cls: 'text-ok' },
  failed: { text: 'lỗi khi trả lời', cls: 'text-danger' },
}

// ── Rendering, the way Claude Code prints a session ────────────────────────
//
//   ⏺ Bash(cd games/tank-battle && npm test)
//     ⎿  1 failing: laser should not break bricks
//   ⏺ Chạy 6 lệnh, đọc 2 file, ghi 1 file  ▸
//   ✻ Suy nghĩ  cần đọc file thiết kế trước…
//
// One line per step, its argument right there, output indented under it.
// A burst of tool calls folds into one summary line: a glance says what was
// called, a click says how.

/** A tool call and, when the CLI reported one, its output. */
type ToolItem = { e: TaskLogEntry; result?: TaskLogEntry }
type Row =
  | { type: 'entry'; e: TaskLogEntry }
  | { type: 'tools'; key: number; items: ToolItem[] }

/** Consecutive tool calls fold into one group once there are this many. */
const GROUP_AT = 3

function rows(entries: TaskLogEntry[]): Row[] {
  const out: Row[] = []
  const tools = (): ToolItem[] | null => {
    const last = out[out.length - 1]
    return last && last.type === 'tools' ? last.items : null
  }
  for (const e of entries) {
    if (e.kind === 'tool_result') {
      // Calls made in one go come back in order: the oldest call still
      // waiting, of that tool when the result names it, is the one answered.
      const open = (tools() ?? []).filter(it => !it.result)
      const match = open.find(it => toolHead(it.e).name === e.label) ?? open[0]
      if (match) { match.result = e; continue }
      out.push({ type: 'tools', key: e.id, items: [{ e: { ...e, kind: 'tool', label: e.label || 'kết quả', content: '' }, result: e }] })
      continue
    }
    if (e.kind === 'tool') {
      const items = tools()
      if (items) items.push({ e })
      else out.push({ type: 'tools', key: e.id, items: [{ e }] })
      continue
    }
    out.push({ type: 'entry', e })
  }
  return out
}

// The argument worth showing for a call, read from its input: the whole
// command, the path, the URL — every line of it, the way Claude Code prints
// a call. The stored label is shortened to fit a status line; a row has the
// room for the real thing and wraps it.
const ARG_KEYS = ['command', 'file_path', 'path', 'url', 'query', 'pattern', 'description', 'prompt', 'script', 'expression', 'name', 'ref', 'text', 'glob', 'regex']

/** A call's input as an object. An input over the log's 16k cap is cut and no
 *  longer parses; its leading fields (the command, the path) are read from
 *  the text that is left. */
function inputOf(raw: string | undefined): Record<string, unknown> | null {
  if (!raw) return null
  try {
    const v = JSON.parse(raw)
    return v && typeof v === 'object' && !Array.isArray(v) ? v : null
  } catch { /* clipped, or not JSON */ }
  if (!raw.trimStart().startsWith('{')) return null
  raw = raw.replace(/\n… \(\d+ bytes more\)$/, '') // what the cap appends (coord.clip)
  const out: Record<string, unknown> = {}
  if (/"run_in_background"\s*:\s*true/.test(raw)) out.run_in_background = true
  for (const k of ARG_KEYS) {
    const m = raw.match(new RegExp(`"${k}"\\s*:\\s*"((?:[^"\\\\]|\\\\.)*)("?)`))
    if (!m) continue
    let body = m[1]
    if (!m[2]) body = body.replace(/\\+$/, s => s.length % 2 ? s.slice(0, -1) : s) // cut mid-escape
    try { out[k] = JSON.parse(`"${body}"`) + (m[2] ? '' : ' …') } catch { /* leave it out */ }
  }
  return Object.keys(out).length ? out : null
}

function toolHead(e: TaskLogEntry): { name: string; arg: string } {
  const label = e.label ?? ''
  const paren = label.indexOf('(')
  const name = (paren > 0 ? label.slice(0, paren) : label) || 'Tool'
  let arg = paren > 0 && label.endsWith(')') ? label.slice(paren + 1, -1) : ''
  const v = inputOf(e.content)
  if (v) {
    for (const k of ARG_KEYS) {
      const s = v[k]
      if (typeof s === 'string' && s.trim()) {
        arg = s.trim()
        if (k === 'file_path' || k === 'path') arg = arg.replace(/^\/Users\/[^/]+\//, '~/')
        break
      }
    }
  }
  return { name, arg }
}

/** What a call says it is for, and how it runs — read from its input. The
 *  CLI's Bash tool carries a one-line description of every command, which is
 *  what a person can read at a glance; the command itself is the proof. */
function toolMeta(e: TaskLogEntry): { desc: string; command: string; background: boolean } {
  const v = inputOf(e.content)
  if (!v) return { desc: '', command: '', background: false }
  return {
    desc: typeof v.description === 'string' ? v.description.trim() : '',
    command: typeof v.command === 'string' ? v.command.trim() : '',
    background: v.run_in_background === true || v.run_in_background === 'true',
  }
}

/** "2m05s" since iso, ticking while mounted. */
function useElapsed(iso: string | undefined, on: boolean): string {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!on) return
    const t = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(t)
  }, [on])
  const start = iso ? new Date(iso).getTime() : NaN
  if (!on || isNaN(start)) return ''
  const s = Math.max(0, Math.floor((now - start) / 1000))
  return s < 60 ? `${s}s` : `${Math.floor(s / 60)}m${String(s % 60).padStart(2, '0')}s`
}

// Tool inputs are JSON; one field is usually the whole story.
function prettyInput(raw: string): string {
  if (!raw) return ''
  try {
    const v = JSON.parse(raw)
    if (v && typeof v === 'object') {
      if (typeof v.command === 'string' && Object.keys(v).length <= 3) return v.command
      return JSON.stringify(v, null, 2)
    }
  } catch { /* not JSON: show as is */ }
  return raw
}

const VERBS: Record<string, [string, string]> = {
  Bash: ['Chạy', 'lệnh'], shell: ['Chạy', 'lệnh'], exec_command: ['Chạy', 'lệnh'],
  Read: ['Đọc', 'file'], Write: ['Ghi', 'file'], Edit: ['Sửa', 'file'], MultiEdit: ['Sửa', 'file'],
  NotebookEdit: ['Sửa', 'notebook'], Grep: ['Tìm', 'lần'], Glob: ['Tìm', 'lần'],
  WebFetch: ['Mở', 'trang web'], WebSearch: ['Tra', 'lần web'], Task: ['Giao', 'sub-agent'],
  Agent: ['Giao', 'sub-agent'], TodoWrite: ['Cập nhật kế hoạch', ''],
}

/** "Chạy 6 lệnh, đọc 2 file, ghi 1 file" — in the order they were first used. */
function summarize(items: ToolItem[]): string {
  const counts = new Map<string, number>()
  for (const it of items) {
    const n = toolHead(it.e).name
    counts.set(n, (counts.get(n) ?? 0) + 1)
  }
  const parts: string[] = []
  // Same verb across tools (Edit + MultiEdit) adds up.
  const byVerb = new Map<string, number>()
  const order: string[] = []
  for (const [name, n] of counts) {
    const v = VERBS[name]
    const key = v ? `${v[0]}|${v[1]}` : `|${name}`
    if (!byVerb.has(key)) order.push(key)
    byVerb.set(key, (byVerb.get(key) ?? 0) + n)
  }
  for (const key of order) {
    const [verb, noun] = key.split('|')
    const n = byVerb.get(key)!
    if (!verb) parts.push(n > 1 ? `${noun} ×${n}` : noun)
    else if (!noun) parts.push(n > 1 ? `${verb} ×${n}` : verb)
    else parts.push(`${verb} ${n} ${noun}`)
  }
  const s = parts.join(', ')
  return s.charAt(0).toUpperCase() + s.slice(1).replace(/, ([A-ZĐ])/g, (_, c) => ', ' + c.toLowerCase())
}

const Dot = ({ cls }: { cls: string }) => <span className={`w-3 shrink-0 text-center text-[11px] leading-5 ${cls}`}>●</span>

/** A command longer than this many lines shows its head; a click shows it all. */
const HEAD_LINES = 24
/** Output lines shown under a call before "… +N dòng", as Claude Code does. */
const OUT_LINES = 3

/** Toggle on click, but not when the click ended a text selection: a
 *  developer copies the command out of the row it is shown in. */
function toggleUnlessSelecting(set: (f: (o: boolean) => boolean) => void) {
  return () => {
    if (window.getSelection()?.toString()) return
    set(o => !o)
  }
}

function ToolLine({ item, live }: { item: ToolItem; live?: boolean }) {
  const [open, setOpen] = useState(false)
  const { e, result } = item
  const { name, arg } = toolHead(e)
  const meta = toolMeta(e)
  const running = !!live && !result
  const elapsed = useElapsed(e.created_at, running)
  const failed = result?.label === 'error'
  const input = prettyInput(e.content ?? '')
  const out = (result?.content ?? '').trim()
  const outLines = out ? out.split('\n') : []
  const argLines = arg ? arg.split('\n') : []
  const capped = !open && argLines.length > HEAD_LINES
  const shownArg = capped ? argLines.slice(0, HEAD_LINES).join('\n') : arg
  // The head already prints the command whole; the details need not repeat it.
  const inputShown = !!input && input.trim() !== arg
  const toggle = toggleUnlessSelecting(setOpen)
  return (
    // No ligatures: a command reads as typed, `!=` and not `≠`.
    <div className="font-mono text-[12px] leading-5 [font-variant-ligatures:none]">
      <div
        role="button"
        tabIndex={0}
        onClick={toggle}
        onKeyDown={ev => { if (ev.key === 'Enter' || ev.key === ' ') { ev.preventDefault(); setOpen(o => !o) } }}
        title={`${clock(e.created_at)} — bấm để xem đầy đủ`}
        className="w-full flex items-start gap-1.5 text-left cursor-pointer select-text hover:bg-gray-900/70 rounded px-1 -mx-1"
      >
        <Dot cls={live ? 'text-amber-400 animate-pulse' : failed ? 'text-red-400' : result ? 'text-emerald-500' : 'text-gray-500'} />
        <span className="min-w-0 flex-1 whitespace-pre-wrap break-words [overflow-wrap:anywhere]">
          <span className="font-semibold text-gray-100">{name}</span>
          {arg && (
            <span className="text-gray-300">
              ({shownArg}
              {capped && <span className="font-sans text-gray-500">{`\n… +${argLines.length - HEAD_LINES} dòng, bấm để xem hết`}</span>})
            </span>
          )}
          {meta.desc && meta.desc !== arg && <span className="font-sans text-gray-500"> — {meta.desc}</span>}
        </span>
        {meta.background && <span className="shrink-0 rounded px-1 text-[11px] font-sans bg-amber-500/10 text-amber-300 ring-1 ring-amber-500/20" title="Chạy nền: chết theo lượt khi lượt kết thúc">nền</span>}
        {running && elapsed && <span className="shrink-0 pl-2 font-sans text-[12px] text-amber-300/90 tabular-nums">{elapsed}</span>}
      </div>
      {!open && outLines.length > 0 && (
        <div className="flex gap-1.5 pl-[18px] text-gray-500">
          <span className="shrink-0">⎿</span>
          <span className={`min-w-0 whitespace-pre-wrap break-words [overflow-wrap:anywhere] ${failed ? 'text-red-300/80' : ''}`}>
            {outLines.slice(0, OUT_LINES).join('\n')}
            {outLines.length > OUT_LINES && <span className="font-sans text-gray-600">{`\n… +${outLines.length - OUT_LINES} dòng`}</span>}
          </span>
        </div>
      )}
      {open && (
        <div className="pl-[18px] mt-0.5 mb-1 space-y-1">
          {inputShown && <pre className="text-[12px] text-gray-400 bg-gray-900 rounded p-2 ring-1 ring-gray-800 whitespace-pre-wrap break-words max-h-64 overflow-auto">{input}</pre>}
          {out && (
            <div className="flex gap-1.5">
              <span className="shrink-0 text-gray-500">⎿</span>
              <pre className={`flex-1 min-w-0 text-[12px] rounded p-2 ring-1 whitespace-pre-wrap break-words max-h-64 overflow-auto ${failed ? 'text-red-300 bg-red-500/5 ring-red-500/20' : 'text-gray-300 bg-black/40 ring-gray-800'}`}>{out}</pre>
            </div>
          )}
          {!inputShown && !out && <div className="font-sans text-[12px] text-gray-600">{running ? 'chưa có output' : result ? 'không có output' : 'không có chi tiết'}</div>}
        </div>
      )}
    </div>
  )
}

/** A burst of calls: one summary line, the calls themselves a click away.
 *  The newest call stays visible while the run is still on it. */
function ToolGroup({ items, live }: { items: ToolItem[]; live: boolean }) {
  const [open, setOpen] = useState(false)
  if (items.length < GROUP_AT) {
    return <div>{items.map((it, i) => <ToolLine key={it.e.id} item={it} live={live && i === items.length - 1} />)}</div>
  }
  const failed = items.filter(it => it.result?.label === 'error').length
  const last = items[items.length - 1]
  return (
    <div>
      <button
        onClick={() => setOpen(o => !o)}
        className="w-full flex items-start gap-1.5 text-left font-mono text-[12px] leading-5 hover:bg-gray-900/70 rounded px-1 -mx-1"
      >
        <Dot cls={live ? 'text-amber-400 animate-pulse' : failed ? 'text-red-400' : 'text-gray-500'} />
        <span className="min-w-0 truncate text-gray-300">
          {summarize(items)}
          {failed > 0 && <span className="text-red-300"> · {failed} lỗi</span>}
        </span>
        <span className="ml-auto shrink-0 text-gray-600 pl-2">{open ? '▾' : `▸ ${items.length}`}</span>
      </button>
      {open ? (
        <div className="ml-[7px] pl-2.5 border-l border-gray-800">
          {items.map((it, i) => <ToolLine key={it.e.id} item={it} live={live && i === items.length - 1} />)}
        </div>
      ) : live ? (
        <div className="ml-[7px] pl-2.5 border-l border-gray-800"><ToolLine item={last} live /></div>
      ) : null}
    </div>
  )
}

function Entry({ e, followUp }: { e: TaskLogEntry; followUp?: FollowUp }) {
  const [open, setOpen] = useState(false)
  switch (e.kind) {
    case 'status': {
      if (e.label === 'start') {
        return (
          <div className="flex items-center gap-2 pt-2 text-[12px] text-gray-500">
            <span className="h-px flex-1 bg-gray-800" />
            <span>{e.content}</span>
            <span className="text-gray-600">{clock(e.created_at)}</span>
            <span className="h-px flex-1 bg-gray-800" />
          </div>
        )
      }
      const how = (e.label ?? '').replace(/^end:/, '')
      const l = END_LABEL[how] ?? { text: how, cls: PILL_TONE.neutral }
      return (
        <div className="flex items-baseline gap-2 text-[12px]">
          <span className={`${PILL_BASE} ${l.cls}`}>■ {l.text}</span>
          {e.content && <span className="text-gray-500 truncate" title={e.content}>{e.content}</span>}
        </div>
      )
    }
    case 'prompt':
      return (
        <div className="font-mono text-[12px] leading-5">
          <button onClick={() => setOpen(o => !o)} className="w-full flex items-start gap-1.5 text-left hover:bg-gray-900/70 rounded px-1 -mx-1">
            <span className="w-3 shrink-0 text-center text-indigo-400">›</span>
            <span className="min-w-0 truncate">
              <span className="text-indigo-300">Brief gửi agent</span>
              <span className="text-gray-500"> · {((e.content ?? '').length / 1000).toFixed(1)}k ký tự · bấm để xem</span>
            </span>
          </button>
          {open && <pre className="ml-[18px] mt-1 text-[12px] text-gray-300 bg-gray-900 rounded p-2 ring-1 ring-indigo-500/20 whitespace-pre-wrap break-words max-h-96 overflow-auto">{e.content}</pre>}
        </div>
      )
    case 'thinking':
      return (
        <div className="text-[12px] leading-5">
          <button onClick={() => setOpen(o => !o)} className="w-full flex items-start gap-1.5 text-left hover:bg-gray-900/70 rounded px-1 -mx-1">
            <span className="w-3 shrink-0 text-center text-violet-400/80">✻</span>
            <span className="min-w-0 truncate italic text-gray-500">
              Suy nghĩ{!open && <span className="text-gray-600"> · {(e.content ?? '').trim().replace(/\s+/g, ' ')}</span>}
            </span>
          </button>
          {open && <div className="ml-[18px] text-xs text-gray-400 italic whitespace-pre-wrap">{e.content}</div>}
        </div>
      )
    case 'user': {
      const st = followUp ? FOLLOWUP_LABEL[followUp.state] : undefined
      return (
        <div className="flex justify-end pt-1">
          <div className="max-w-[85%]">
            <div className="rounded-lg rounded-br-sm bg-indigo-600/20 ring-1 ring-indigo-500/30 px-3 py-1.5 text-sm text-gray-100 whitespace-pre-wrap break-words">
              {e.content}
            </div>
            <div className="mt-0.5 text-right text-[11px] text-gray-600">
              bạn · {clock(e.created_at)}
              {followUp?.mode === 'interrupt' && <span className="ml-1 text-amber-300">· ■ chỉ hướng</span>}
              {st && <span className={`ml-1 ${st.cls}`}>· {st.text}</span>}
            </div>
          </div>
        </div>
      )
    }
    case 'text':
    default:
      return (
        <div className="flex items-start gap-1.5">
          <Dot cls="text-gray-200" />
          <div className="min-w-0 flex-1 text-sm text-fg break-words [overflow-wrap:anywhere]">
            <MessageMarkdown>{e.content ?? ''}</MessageMarkdown>
          </div>
        </div>
      )
  }
}

/** A session as Claude Code prints it: the steps, the words, a live marker. */
export function LogView({ entries, followUps = [], running, showThinking = true }: {
  entries: TaskLogEntry[]; followUps?: FollowUp[]; running: boolean; showThinking?: boolean
}) {
  const byID = useMemo(() => new Map(followUps.map(f => [f.id, f])), [followUps])
  const shown = useMemo(
    () => rows(showThinking ? entries : entries.filter(e => e.kind !== 'thinking')),
    [entries, showThinking],
  )
  const tools = entries.filter(e => e.kind === 'tool').length
  return (
    <>
      {shown.map((r, i) => r.type === 'tools'
        ? <ToolGroup key={`g${r.key}`} items={r.items} live={running && i === shown.length - 1} />
        : <Entry key={r.e.id} e={r.e} followUp={r.e.kind === 'user' && r.e.run_id ? byID.get(r.e.run_id) : undefined} />)}
      {running && <RunningNow entries={entries} tools={tools} />}
    </>
  )
}

/** What the box at the bottom does, given where the task is. */
function composerMode(task: Task, running: boolean): { label: string; hint: string; disabled?: boolean } {
  if (task.state === 'blocked' && task.blocked_on === 'human') {
    return { label: 'Trả lời & chạy tiếp', hint: 'Agent đang chờ bạn — câu trả lời mở khoá task và nó chạy tiếp.' }
  }
  if (TERMINAL.includes(task.state)) {
    if (!task.claimed_by) {
      const ended = howItEnded(task)
      const hint = ended?.kind === 'closed'
        ? `${ended.by} đóng task này mà không chạy nó — xem lý do bên trái. Không có phiên để nói tiếp.`
        : 'Task kết thúc trước khi có agent nào chạy — không có phiên để nói tiếp.'
      return { label: 'Gửi', hint, disabled: true }
    }
    return { label: 'Hỏi tiếp', hint: `Task đã ${task.state}. ${task.claimed_by} mở lại đúng phiên này, trả lời một lượt; task giữ nguyên trạng thái.` }
  }
  if (running) {
    return { label: 'Gửi vào lượt', hint: 'Agent đang chạy. Enter: tin vào thẳng lượt này, agent đọc ở bước kế tiếp mà không mất bước đang làm (backend chưa hỗ trợ thì tin chờ lượt kế) · ■ Dừng & chỉ hướng: cắt lượt này, agent làm lại từ tin của bạn.' }
  }
  if (task.state === 'blocked') {
    return { label: 'Gửi', hint: 'Task đang chờ việc con. Tin được đưa vào lượt chạy kế tiếp.' }
  }
  return { label: 'Gửi', hint: 'Agent đọc tin này ở lượt chạy kế tiếp.' }
}

export default function TaskSession({ call, task, onChanged, threadRoot, onOpenThread }: {
  call: Call
  task: Task
  onChanged: () => void
  threadRoot?: string
  onOpenThread?: (rootID: string) => void
}) {
  const [entries, setEntries] = useState<TaskLogEntry[]>([])
  const [followUps, setFollowUps] = useState<FollowUp[]>([])
  const [running, setRunning] = useState(false)
  const [legacy, setLegacy] = useState(false)
  const [loaded, setLoaded] = useState(false)
  const [draft, setDraft] = useState('')
  const [sending, setSending] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  const [showThinking, setShowThinking] = useState(true)
  const scroller = useRef<HTMLDivElement>(null)
  const stick = useRef(true) // follow the bottom unless the reader scrolled up
  const lastID = useRef(0)
  const legacyRef = useRef(false)

  // Reset when another task is opened in the same drawer.
  useEffect(() => {
    setEntries([]); setFollowUps([]); setLoaded(false); setErr(null)
    lastID.current = 0; legacyRef.current = false; stick.current = true
  }, [task.id])

  const load = useCallback(async () => {
    try {
      // A rebuilt (legacy) session has no cursor to continue from: read it whole.
      const after = legacyRef.current ? 0 : lastID.current
      const s: Session = await call('tasks.log', { id: task.id, after })
      const fresh = s.entries ?? []
      if (s.legacy || legacyRef.current || after === 0) {
        setEntries(fresh)
      } else if (fresh.length) {
        setEntries(prev => [...prev, ...fresh])
      }
      for (const e of fresh) if (e.id > lastID.current) lastID.current = e.id
      legacyRef.current = !!s.legacy
      setLegacy(!!s.legacy)
      setFollowUps(s.followups ?? [])
      setRunning(s.running)
      setLoaded(true)
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
  }, [call, task.id])

  useEffect(() => { void load() }, [load])

  // Poll fast while something is moving — a run, a turn, a line waiting for
  // an agent — and slowly otherwise, so a run that starts is noticed.
  const pending = followUps.some(f => f.state === 'queued' || f.state === 'running')
  const open = !TERMINAL.includes(task.state)
  const interval = running || pending ? 1500 : open ? 5000 : 0
  useEffect(() => {
    if (!interval) return
    const t = setInterval(() => { void load() }, interval)
    return () => clearInterval(t)
  }, [interval, load])

  // The board's own copy of the task (state, live) trails the log; nudge it
  // when a run starts or stops so the left column agrees with this one.
  const wasRunning = useRef(running)
  useEffect(() => {
    if (wasRunning.current !== running) onChanged()
    wasRunning.current = running
  }, [running, onChanged])

  useEffect(() => {
    const el = scroller.current
    if (el && stick.current) el.scrollTop = el.scrollHeight
  }, [entries, followUps])

  const mode = composerMode(task, running)
  // A mention lives in its room thread: that is where it was asked and where
  // a reply reaches the agent. There is no separate session to type into.
  const inThread = false && !!threadRoot

  const send = async (interrupt = false) => {
    const text = draft.trim()
    if (!text || sending || mode.disabled) return
    setSending(true)
    setErr(null)
    try {
      await call('tasks.followup', { id: task.id, message: text, interrupt })
      setDraft('')
      stick.current = true
      await load()
      onChanged()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setSending(false)
    }
  }

  return (
    <div className="flex flex-col h-full min-h-0 min-w-0">
      <div className="px-4 py-2 border-b border-gray-800 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs min-w-0">
        <span className="font-medium text-gray-200">Phiên làm việc</span>
        {running
          ? <span className="flex items-center gap-1 text-amber-300"><span className="w-1.5 h-1.5 rounded-full bg-amber-400 animate-pulse" />đang chạy</span>
          : <span className="text-gray-600">{open ? 'đang chờ lượt chạy' : 'đã dừng'}</span>}
        {legacy && <span className="text-gray-600" title="Lượt chạy trước khi có log phiên: chỉ có tool call và câu trả lời cuối, không có lời ở giữa.">· dựng lại từ trace</span>}
        <label className="ml-auto shrink-0 flex items-center gap-1 text-gray-500 cursor-pointer select-none">
          <input type="checkbox" checked={showThinking} onChange={e => setShowThinking(e.target.checked)} className="accent-indigo-500" />
          suy nghĩ
        </label>
      </div>

      <div
        ref={scroller}
        onScroll={e => {
          const el = e.currentTarget
          stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80
        }}
        className="flex-1 min-h-0 min-w-0 overflow-y-auto overflow-x-hidden px-4 py-3 space-y-1.5"
      >
        {!loaded && !err && <div className="text-sm text-gray-500">Đang tải phiên…</div>}
        {loaded && entries.length === 0 && (
          <div className="text-sm text-gray-500 py-8 text-center">
            {task.state === 'submitted'
              ? 'Chưa có agent nào nhận task này. Khi nó chạy, mọi bước sẽ hiện ở đây.'
              : 'Chưa có gì được ghi lại cho task này.'}
          </div>
        )}
        <LogView entries={entries} followUps={followUps} running={running} showThinking={showThinking} />
      </div>

      <div className="border-t border-gray-800 p-3 min-w-0">
        {err && <div className="mb-2 text-xs text-red-300 bg-red-500/10 ring-1 ring-red-500/30 rounded p-2">{err}</div>}
        {inThread ? (
          <button
            onClick={() => onOpenThread?.(threadRoot!)}
            className="w-full px-3 py-2 text-sm rounded ring-1 ring-indigo-500/40 bg-indigo-500/10 text-indigo-200 hover:bg-indigo-500/20"
          >
            Việc này nằm trong thread của phòng — mở thread để nhắn tiếp →
          </button>
        ) : (
          <>
            <div className={`rounded-lg ring-1 bg-gray-900 ${mode.disabled ? 'ring-gray-800 opacity-60' : 'ring-gray-700 focus-within:ring-indigo-500/60'}`}>
              <textarea
                value={draft}
                onChange={e => setDraft(e.target.value)}
                onKeyDown={e => {
                  // Enter sends, Shift+Enter is a new line; IME composition
                  // (Vietnamese Telex) must not send half a word.
                  if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
                    e.preventDefault()
                    void send(false)
                  }
                }}
                disabled={mode.disabled || sending}
                rows={2}
                placeholder={mode.disabled ? '' : 'Nhắn cho agent trong phiên này…  (Enter gửi · Shift+Enter xuống dòng)'}
                className="w-full bg-transparent px-3 pt-2 text-sm text-gray-100 placeholder-gray-600 outline-none resize-none max-h-48"
              />
              <div className="flex flex-wrap items-center gap-x-2 gap-y-1.5 px-2 pb-2 min-w-0">
                <span className="text-[12px] text-gray-500 leading-snug flex-1 min-w-[8rem]">{mode.hint}</span>
                {running && task.state === 'working' && (
                  <button
                    onClick={() => send(true)}
                    disabled={sending || !draft.trim()}
                    title="Cắt lượt đang chạy; agent làm tiếp ngay trong cùng phiên, bắt đầu từ tin của bạn (như Esc rồi gõ trong Claude Code)"
                    className="shrink-0 px-3 py-1.5 text-xs rounded-md ring-1 ring-amber-500/50 bg-amber-500/10 text-amber-200 font-medium hover:bg-amber-500/20 disabled:opacity-40 disabled:cursor-not-allowed"
                  >
                    ■ Dừng & chỉ hướng
                  </button>
                )}
                <button
                  onClick={() => send(false)}
                  disabled={mode.disabled || sending || !draft.trim()}
                  className="shrink-0 px-3 py-1.5 text-xs rounded-md bg-brand text-white font-medium hover:bg-brand-hover disabled:opacity-40 disabled:cursor-not-allowed"
                >
                  {sending ? 'Đang gửi…' : mode.label}
                </button>
              </div>
            </div>
          </>
        )}
      </div>
    </div>
  )
}

// The session behind a conversation thread — a mention in a project room, a
// line in a Direct room, a message to the agent's Telegram bot. Each turn the
// agent took there that turned into work is a task with its own log; this is
// all of them as one session, oldest first, with a box to keep talking.
//
// The box posts into the thread, addressed to the agent: that is how a thread
// is continued, and the next turn — same session — answers it. While a turn
// is running, "■ Dừng & chỉ hướng" stops it so the line is answered now.
export function ThreadSession({ call, rootID, channelID, agent, onPosted }: {
  call: Call; rootID: string; channelID: string; agent: string; onPosted?: () => void
}) {
  const [entries, setEntries] = useState<TaskLogEntry[]>([])
  const [running, setRunning] = useState('')
  const [live, setLive] = useState(false) // a turn is streaming, task or not yet
  const [turns, setTurns] = useState(0)
  // Right after a send, poll fast until the turn shows: the agent picks the
  // line up within a second or two and the reader is watching for it.
  const [burst, setBurst] = useState(false)
  const [loaded, setLoaded] = useState(false)
  const [draft, setDraft] = useState('')
  const [sending, setSending] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  const [showThinking, setShowThinking] = useState(true)
  const scroller = useRef<HTMLDivElement>(null)
  const stick = useRef(true)
  const lastID = useRef(0)

  useEffect(() => {
    setEntries([]); setLoaded(false); setErr(null); lastID.current = 0; stick.current = true
  }, [rootID])

  const load = useCallback(async () => {
    try {
      const after = lastID.current
      const s: { entries: TaskLogEntry[]; tasks: Task[]; running?: string; live?: boolean } =
        await call('threads.log', { root_id: rootID, after })
      const fresh = s.entries ?? []
      if (after === 0) setEntries(fresh)
      else if (fresh.length) setEntries(prev => [...prev, ...fresh])
      for (const e of fresh) if (e.id > lastID.current) lastID.current = e.id
      setRunning(s.running ?? '')
      setLive(!!s.live || !!s.running)
      if (s.live || s.running) setBurst(false)
      setTurns((s.tasks ?? []).length)
      setLoaded(true)
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
  }, [call, rootID])

  useEffect(() => { void load() }, [load])
  useEffect(() => {
    const t = setInterval(() => { void load() }, burst ? 700 : live ? 1000 : 4000)
    return () => clearInterval(t)
  }, [burst, live, load])
  useEffect(() => {
    if (!burst) return
    const t = setTimeout(() => setBurst(false), 20000)
    return () => clearTimeout(t)
  }, [burst])
  useEffect(() => {
    const el = scroller.current
    if (el && stick.current) el.scrollTop = el.scrollHeight
  }, [entries])

  const [stopping, setStopping] = useState(false)
  const stop = async () => {
    setStopping(true)
    setErr(null)
    try {
      await call('threads.stop', { root_id: rootID })
      onPosted?.()
      await load()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setStopping(false)
    }
  }

  const send = async (interrupt = false) => {
    const text = draft.trim()
    if (!text || sending) return
    setSending(true)
    setErr(null)
    try {
      if (interrupt && running) {
        await call('tasks.followup', { id: running, message: text, interrupt: true })
      } else {
        await call('channels.post', { channel_id: channelID, thread_root: rootID, body: text, notify: [agent] })
      }
      setDraft('')
      stick.current = true
      setBurst(true)
      onPosted?.()
      await load()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setSending(false)
    }
  }

  return (
    <div className="flex flex-col h-full min-h-0 min-w-0">
      <div className="px-4 py-2 border-b border-gray-800 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs min-w-0">
        <span className="font-medium text-gray-200">Phiên của agent</span>
        {live
          ? <span className="flex items-center gap-1 text-amber-300"><span className="w-1.5 h-1.5 rounded-full bg-amber-400 animate-pulse" />đang chạy</span>
          : <span className="text-gray-600">{turns ? `${turns} lượt làm việc` : 'chưa có lượt làm việc'}</span>}
        {live && (
          <button onClick={stop} disabled={stopping} title="Dừng lượt này — agent ngừng ngay, không trả lời thêm"
            className="inline-flex h-6 items-center gap-1 rounded-md px-2 text-[12px] font-medium text-red-300 ring-1 ring-red-500/30 hover:bg-red-500/10 disabled:opacity-60">
            <span className="inline-block h-2 w-2 rounded-[2px] bg-current" />{stopping ? 'Đang dừng…' : 'Dừng'}
          </button>
        )}
        <label className="ml-auto shrink-0 flex items-center gap-1 text-gray-500 cursor-pointer select-none">
          <input type="checkbox" checked={showThinking} onChange={e => setShowThinking(e.target.checked)} className="accent-indigo-500" />
          suy nghĩ
        </label>
      </div>
      <div
        ref={scroller}
        onScroll={e => {
          const el = e.currentTarget
          stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80
        }}
        className="flex-1 min-h-0 min-w-0 overflow-y-auto overflow-x-hidden px-4 py-3 space-y-1.5"
      >
        {!loaded && !err && <div className="text-sm text-gray-500">Đang tải phiên…</div>}
        {loaded && entries.length === 0 && (
          <div className="text-sm text-gray-500 py-8 text-center leading-relaxed">
            Chưa có lượt trả lời nào được ghi trong thread này.<br />
            Nhắn agent ở ô dưới — nó trả lời ở đây, từng bước khi đang làm.
          </div>
        )}
        <LogView entries={entries} running={live} showThinking={showThinking} />
      </div>
      <div className="border-t border-gray-800 p-3 min-w-0">
        {err && <div className="mb-2 text-xs text-red-300 bg-red-500/10 ring-1 ring-red-500/30 rounded p-2">{err}</div>}
        <div className="rounded-lg ring-1 bg-gray-900 ring-gray-700 focus-within:ring-indigo-500/60">
          <textarea
            value={draft}
            onChange={e => setDraft(e.target.value)}
            onKeyDown={e => {
              if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
                e.preventDefault()
                void send(false)
              }
            }}
            disabled={sending}
            rows={2}
            placeholder={`Nhắn ${agent} trong thread này…  (Enter gửi · Shift+Enter xuống dòng)`}
            className="w-full bg-transparent px-3 pt-2 text-sm text-gray-100 placeholder-gray-600 outline-none resize-none max-h-48"
          />
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1.5 px-2 pb-2 min-w-0">
            <span className="text-[12px] text-gray-500 leading-snug flex-1 min-w-[8rem]">
              {live
                ? 'Enter: tin vào thẳng lượt đang chạy, agent đọc ở bước kế tiếp (backend chưa hỗ trợ thì chờ lượt này xong) · ■ Dừng & chỉ hướng: cắt lượt này, trả lời tin của bạn ngay.'
                : 'Tin vào thread, gửi cho agent — lượt sau tiếp tục cùng phiên.'}
            </span>
            {running && (
              <button
                onClick={() => send(true)}
                disabled={sending || !draft.trim()}
                className="shrink-0 px-3 py-1.5 text-xs rounded-md ring-1 ring-amber-500/50 bg-amber-500/10 text-amber-200 font-medium hover:bg-amber-500/20 disabled:opacity-40 disabled:cursor-not-allowed"
              >
                ■ Dừng & chỉ hướng
              </button>
            )}
            <button
              onClick={() => send(false)}
              disabled={sending || !draft.trim()}
              className="shrink-0 px-3 py-1.5 text-xs rounded-md bg-brand text-white font-medium hover:bg-brand-hover disabled:opacity-40 disabled:cursor-not-allowed"
            >
              {sending ? 'Đang gửi…' : live ? 'Gửi vào lượt' : 'Gửi'}
            </button>
          </div>
        </div>
      </div>
    </div>
  )
}

/** The line under a live session: what the agent is doing this second — what
 *  the call in flight is for and how long it has run, so a three-minute wait
 *  loop reads as a wait loop, not as an agent that went quiet. The call itself
 *  is the live row just above, printed whole. */
function RunningNow({ entries, tools }: { entries: TaskLogEntry[]; tools: number }) {
  // The newest call with no result after it is the one in flight.
  let pending: TaskLogEntry | undefined
  for (let i = entries.length - 1; i >= 0; i--) {
    const k = entries[i].kind
    if (k === 'tool_result') break
    if (k === 'tool') { pending = entries[i]; break }
    if (k === 'text' || k === 'user') break
  }
  const elapsed = useElapsed(pending?.created_at, !!pending)
  const head = pending ? toolHead(pending) : null
  const meta = pending ? toolMeta(pending) : null
  return (
    <div className="pt-1 text-[12px]">
      <div className="flex items-start gap-1.5 text-amber-300/90">
        <span className="w-3 shrink-0 text-center animate-spin [animation-duration:2.5s]">✻</span>
        {pending && head ? (
          <span className="min-w-0 break-words">
            {meta?.command ? 'Đang chạy lệnh' : `Đang chạy ${head.name}`}
            {meta?.desc && <span className="text-gray-300">: {meta.desc}</span>}
            {elapsed && <span className="text-gray-500 tabular-nums"> · {elapsed}</span>}
          </span>
        ) : (
          <span>Đang làm…</span>
        )}
        {tools > 0 && <span className="text-gray-600 shrink-0">· {tools} tool call</span>}
      </div>
    </div>
  )
}
