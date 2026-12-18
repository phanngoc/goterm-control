import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { AgentMessage, Channel, Task, TaskDetail, TasksPause } from './types'
import { ago, runLivenessStyle, taskStateStyle, truncate } from './format'
import { useArtifactOpener } from './ArtifactView'
import MessageMarkdown from '../components/MessageMarkdown'
import TaskSession from './TaskSession'
import { useStore } from '../stores/store'
import { goHome, isDenied } from '../lib/route'
import {
  DONE_WINDOWS, LANES, LANE_LABEL, LANE_STYLE, LEVEL_LABEL, LEVEL_STYLE,
  END_HINT, END_LABEL, howItEnded,
  buildTree, childrenIndex, finishedWithin, laneOf, prOf, progressOf, stripLevel, waitingFor,
  type DoneWindow, type LaneKey, type Progress, type TreeNode,
} from './board'

type Call = (method: string, params?: any) => Promise<any>

// FAIL_REASON says why the SYSTEM gave up, in words a person acts on.
const FAIL_REASON: Record<string, string> = {
  'exhausted': 'every attempt ended without a result',
  'continuations-exhausted': 'ran out of continuations — `bomclaw task resume` to grant more',
  'empty-exhausted': 'kept returning nothing',
}

function LevelBadge({ level }: { level?: Task['level'] }) {
  if (!level) return null
  return (
    <span className={`text-[11px] font-medium px-1.5 py-0.5 rounded ring-1 shrink-0 ${LEVEL_STYLE[level]}`}>
      {LEVEL_LABEL[level]}
    </span>
  )
}

// PRLink opens the PR, not the card: it sits inside a clickable card, so the
// click stops here.
function PRLink({ task }: { task: Task }) {
  const pr = prOf(task)
  if (!pr) return null
  const cls = 'text-[12px] font-mono shrink-0'
  return pr.url ? (
    <a
      href={pr.url} target="_blank" rel="noopener noreferrer"
      onClick={e => e.stopPropagation()}
      title={pr.url}
      className={`${cls} text-indigo-300 hover:underline`}
    >
      {pr.label} ↗
    </a>
  ) : (
    <span className={`${cls} text-gray-500`} title="số PR, không có link">{pr.label}</span>
  )
}

// ProgressBar is a parent's children at a glance: done, in flight, failed.
// The count says "n/m xong", m leaving out what was decided against.
function ProgressBar({ p, unit = 'con', className = '' }: { p: Progress; unit?: string; className?: string }) {
  const pct = (n: number) => (p.total ? (n / p.total) * 100 : 0)
  const full = p.total > 0 && p.done === p.total
  return (
    <div className={`flex items-center gap-2 ${className}`} title={
      `${p.done} xong · ${p.active} đang chạy · ${p.failed} thất bại · ${p.total - p.done - p.active - p.failed} chưa bắt đầu`
      + (p.dropped ? ` · ${p.dropped} không làm (không tính)` : '')
    }>
      <div className="flex-1 h-1.5 rounded-full bg-gray-800 overflow-hidden flex min-w-[48px]">
        <div className="h-full bg-emerald-500" style={{ width: `${pct(p.done)}%` }} />
        <div className="h-full bg-amber-500/70" style={{ width: `${pct(p.active)}%` }} />
        <div className="h-full bg-red-500/80" style={{ width: `${pct(p.failed)}%` }} />
      </div>
      <span className={`text-[12px] tabular-nums shrink-0 ${full ? 'text-emerald-300' : 'text-gray-400'}`}>
        {p.done}/{p.total} {unit} xong
      </span>
    </div>
  )
}

function TaskCard({ task, lane, parent, kids, onOpen }: {
  task: Task; lane: LaneKey; parent?: Task; kids: Progress | null; onOpen: () => void
}) {
  // A lapsed lease on a task that still has attempts WILL be reclaimed. One
  // that has none is failed by the reaper and shows up as failed — the old
  // "will be reclaimed" on an exhausted task was a lie.
  const leaseExpired = task.state === 'working' && new Date(task.lease_until).getTime() < Date.now()
  const waiting = lane === 'waiting' ? waitingFor(task, kids) : null
  const ended = lane === 'dropped' ? howItEnded(task) : null
  return (
    // A div, not a button: the PR link inside it is an <a>, and an <a> inside
    // a <button> is not allowed.
    <div
      role="button" tabIndex={0} data-task={task.id}
      onClick={onOpen}
      // Only the card's own keys: Enter on the PR link inside it bubbles here
      // too, and must open the PR, not the drawer.
      onKeyDown={e => {
        if (e.target !== e.currentTarget) return
        if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); onOpen() }
      }}
      className="w-full text-left rounded-lg bg-gray-900 ring-1 ring-gray-800 hover:ring-gray-700 focus:outline-none focus-visible:ring-indigo-500/60 p-3 transition-colors cursor-pointer"
    >
      <div className="flex items-center gap-1.5 flex-wrap">
        <LevelBadge level={task.level} />
        {/* The column already says where it stands; the state is only news
            where one column holds several. */}
        {lane === 'dropped' && (
          <span title={task.state} className={`text-[11px] px-1.5 py-0.5 rounded ring-1 shrink-0 ${taskStateStyle(task.state)}`}>
            {ended ? END_LABEL[ended.kind] : task.state}
          </span>
        )}
        {task.priority > 0 && (
          <span className="text-[11px] px-1.5 py-0.5 rounded ring-1 ring-amber-500/30 bg-amber-500/10 text-amber-300 shrink-0">
            P{task.priority}
          </span>
        )}
        <span className="ml-auto" />
        <PRLink task={task} />
      </div>
      <div className="mt-2 text-sm text-gray-100 leading-snug break-words">
        {truncate(task.level ? stripLevel(task.title) : task.title, 110)}
      </div>
      {task.parent_id && (
        <div className="mt-1 text-[12px] text-gray-500 truncate" title={parent ? parent.title : `sub-task of ${task.parent_id}`}>
          ↳ {parent ? truncate(stripLevel(parent.title), 60) : 'ticket con'}
        </div>
      )}
      {kids && <ProgressBar p={kids} className="mt-2" />}
      {waiting && (
        <div className="mt-1.5 text-[12px] text-violet-300 break-words">
          {task.blocked_on === 'human' ? <>{truncate(waiting, 120)} — bấm để trả lời</> : waiting}
        </div>
      )}
      <div className="mt-2 flex items-center gap-2 text-[12px] text-gray-500 min-w-0">
        <span className="font-mono truncate">{task.claimed_by || task.assigned_to || 'any'}</span>
        <span className="ml-auto shrink-0" title={lane === 'done' ? `xong ${task.updated_at}` : `tạo ${task.created_at}`}>
          {lane === 'done' ? `xong ${ago(task.updated_at)}` : ago(task.created_at)}
        </span>
      </div>
      {ended && ended.kind !== 'failed' && (ended.by || ended.reason) && (
        <div className="mt-1.5 text-[12px] text-gray-400 break-words">
          {ended.by && <>{ended.kind === 'closed' ? 'đóng bởi' : 'bởi'} {ended.by}</>}
          {ended.by && ended.reason && ': '}
          {ended.reason && truncate(ended.reason, 90)}
        </div>
      )}
      {task.state === 'failed' && task.fail_reason && (
        <div className="mt-1.5 text-[12px] text-red-400">{FAIL_REASON[task.fail_reason] ?? task.fail_reason}</div>
      )}
      {task.state !== 'failed' && (task.attempts > 1 || task.continuations > 0 || leaseExpired) && (
        <div className="mt-1.5 text-[12px] text-amber-400">
          {leaseExpired
            ? 'lease lapsed — will be reclaimed'
            : [
                task.continuations > 0 ? `run ${task.continuations + 1}` : null,
                task.attempts > 1 ? `attempt ${task.attempts}/${task.max_attempts}` : null,
              ].filter(Boolean).join(' · ')}
        </div>
      )}
    </div>
  )
}

// canceledByPerson is a task a person cancelled itself — the one to restart;
// what went down with it comes back with it.
const canceledByPerson = (t: Task) => t.state === 'canceled' && !!t.canceled_by && !t.canceled_with

// Columns is the workflow, left to right. On a phone the columns scroll
// sideways one at a time; on a wide screen they share the width.
function Columns({ tasks, onOpenTask }: { tasks: Task[]; onOpenTask: (id: string) => void }) {
  const [doneWindow, setDoneWindow] = useState<DoneWindow>(() => {
    const v = localStorage.getItem('bomclaw.board.done') as DoneWindow | null
    return v && DONE_WINDOWS.some(w => w.key === v) ? v : '7d'
  })
  const [droppedOpen, setDroppedOpen] = useState(false)
  // Within Không làm: only what a person cancelled — the work a pause of
  // judgement may want back (tasks.restart).
  const [byPerson, setByPerson] = useState(false)
  const byID = useMemo(() => new Map(tasks.map(t => [t.id, t])), [tasks])
  const kids = useMemo(() => childrenIndex(tasks), [tasks])
  const lanes = useMemo(() => {
    const m = new Map<LaneKey, Task[]>(LANES.map(l => [l.key, []]))
    for (const t of tasks) m.get(laneOf(t))!.push(t)
    return m
  }, [tasks])

  const pickWindow = (w: DoneWindow) => {
    setDoneWindow(w)
    try { localStorage.setItem('bomclaw.board.done', w) } catch { /* not remembered */ }
  }

  return (
    <div className="h-full flex gap-3 overflow-x-auto snap-x snap-mandatory scroll-px-4 lg:snap-none px-4 py-4">
      {LANES.map(lane => {
        const all = lanes.get(lane.key) ?? []
        const rows = lane.key === 'done' ? all.filter(t => finishedWithin(t, doneWindow))
          : lane.key === 'dropped' && byPerson ? all.filter(canceledByPerson) : all
        if (lane.key === 'dropped' && !droppedOpen) {
          // Folded: a strip on a wide screen, a line on a phone — what was
          // dropped is worth a count, not a column's width.
          return (
            <section key={lane.key} data-lane={lane.key} className="snap-start shrink-0 w-[70vw] sm:w-48 lg:w-9">
              <button
                onClick={() => setDroppedOpen(true)}
                title="Mở cột Không làm: thất bại, huỷ, từ chối"
                className="w-full flex lg:flex-col items-center gap-2 rounded-lg ring-1 ring-dashed ring-gray-800 px-3 py-2 lg:px-0 lg:py-3 text-xs text-gray-500 hover:text-gray-300"
              >
                <span>▸</span>
                <span className="uppercase tracking-wider lg:[writing-mode:vertical-rl]">{lane.label}</span>
                <span className="tabular-nums text-gray-600">{all.length}</span>
              </button>
            </section>
          )
        }
        return (
          <section
            key={lane.key}
            data-lane={lane.key}
            className="snap-start shrink-0 flex flex-col min-h-0 w-[85vw] sm:w-72 lg:w-auto lg:flex-1 lg:min-w-[170px]"
          >
            <div className="flex items-center gap-2 mb-2 min-h-[26px]">
              {lane.key === 'dropped' ? (
                <button
                  onClick={() => setDroppedOpen(false)}
                  className="flex items-center gap-2 text-xs uppercase tracking-wider text-gray-500 hover:text-gray-300"
                  title="Thu gọn"
                >
                  <span>▾</span>
                  <span>{lane.label}</span>
                  <span className="text-gray-600 tabular-nums normal-case">{all.length}</span>
                </button>
              ) : (
                <>
                  <h3 className="text-xs uppercase tracking-wider text-gray-500" title={lane.hint}>{lane.label}</h3>
                  <span className="text-xs text-gray-600 tabular-nums">
                    {rows.length}{rows.length !== all.length && <span title="trong cửa sổ đang chọn / tất cả">/{all.length}</span>}
                  </span>
                </>
              )}
              {lane.key === 'dropped' && (
                <button
                  onClick={() => setByPerson(v => !v)}
                  aria-pressed={byPerson}
                  title="Chỉ hiện task một người đã huỷ — mở ra để chạy lại"
                  className={`ml-auto px-1.5 py-0.5 text-[12px] rounded ring-1 ${byPerson ? 'ring-indigo-500/50 bg-indigo-500/10 text-indigo-300' : 'ring-gray-800 text-gray-400 hover:text-gray-200'}`}
                >
                  Đã huỷ ({all.filter(canceledByPerson).length})
                </button>
              )}
              {lane.key === 'done' && (
                <select
                  value={doneWindow}
                  onChange={e => pickWindow(e.target.value as DoneWindow)}
                  aria-label="Xong trong khoảng"
                  className="ml-auto px-1.5 py-0.5 text-[12px] bg-gray-950 rounded ring-1 ring-gray-800 text-gray-300 outline-none"
                >
                  {DONE_WINDOWS.map(w => <option key={w.key} value={w.key}>{w.label}</option>)}
                </select>
              )}
            </div>
            <div className="flex-1 min-h-0 overflow-y-auto space-y-2 pr-0.5 pb-2">
              {rows.length === 0 && (
                <div className="rounded-lg ring-1 ring-dashed ring-gray-800 p-4 text-xs text-gray-600">trống</div>
              )}
              {rows.map(t => {
                const children = kids.get(t.id)
                return (
                  <TaskCard
                    key={t.id} task={t} lane={lane.key}
                    parent={t.parent_id ? byID.get(t.parent_id) : undefined}
                    kids={children?.length ? progressOf(children) : null}
                    onOpen={() => onOpenTask(t.id)}
                  />
                )
              })}
            </div>
          </section>
        )
      })}
    </div>
  )
}

// TreeRow is one ticket in the epic view, with its children under it.
function TreeRow({ node, depth, open, toggle, onOpenTask }: {
  node: TreeNode; depth: number
  open: Set<string>; toggle: (id: string) => void
  onOpenTask: (id: string) => void
}) {
  const t = node.task
  const lane = laneOf(t)
  const expanded = open.has(t.id)
  const hasKids = node.children.length > 0
  return (
    <li data-node={t.id}>
      <div className={`flex items-start gap-2 py-2 pr-2 ${depth === 0 ? 'pl-2' : ''} rounded hover:bg-gray-900/60`}>
        <button
          onClick={() => hasKids && toggle(t.id)}
          disabled={!hasKids}
          aria-label={expanded ? 'Thu gọn' : 'Mở'}
          className={`w-5 shrink-0 text-gray-500 ${hasKids ? 'hover:text-gray-200' : 'opacity-0 cursor-default'}`}
        >
          {expanded ? '▾' : '▸'}
        </button>
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5 flex-wrap">
            <LevelBadge level={t.level} />
            <span className={`text-[11px] px-1.5 py-0.5 rounded ring-1 shrink-0 ${LANE_STYLE[lane]}`}>{LANE_LABEL[lane]}</span>
            <button
              onClick={() => onOpenTask(t.id)}
              className="min-w-0 text-left text-sm text-gray-100 hover:underline break-words"
            >
              {t.level ? stripLevel(t.title) : t.title}
            </button>
          </div>
          <div className="mt-1 flex items-center gap-x-3 gap-y-1 flex-wrap text-[12px] text-gray-500">
            {node.progress && (
              <ProgressBar
                p={node.progress}
                // "story" only when that is all it holds: an epic can file a
                // [Task] straight under it too.
                unit={t.level === 'epic' && node.children.every(c => c.task.level === 'story') ? 'story' : 'con'}
                className="w-full sm:w-64"
              />
            )}
            {node.leaves && (
              <span className="tabular-nums" title="các task lá dưới mọi story">
                {node.leaves.done}/{node.leaves.total} task xong
              </span>
            )}
            {lane === 'waiting' && <span className="text-violet-300">{waitingFor(t, node.progress)}</span>}
            <PRLink task={t} />
            <span className="font-mono">{t.claimed_by || t.assigned_to || 'any'}</span>
            {node.orphan && <span className="text-amber-400/80" title={t.parent_id}>cha không có trong danh sách</span>}
          </div>
        </div>
      </div>
      {hasKids && expanded && (
        <ol className="ml-4 sm:ml-6 pl-2 border-l border-gray-800">
          {node.children.map(c => (
            <TreeRow key={c.task.id} node={c} depth={depth + 1} open={open} toggle={toggle} onOpenTask={onOpenTask} />
          ))}
        </ol>
      )}
    </li>
  )
}

// EpicTree is the board read top-down: each epic with its stories and their
// tasks, and how far each parent has got.
function EpicTree({ tasks, onOpenTask }: { tasks: Task[]; onOpenTask: (id: string) => void }) {
  const { roots, loose } = useMemo(() => buildTree(tasks), [tasks])
  // Open trees start expanded, finished ones folded; a person's own toggles
  // win from then on.
  const [toggled, setToggled] = useState<Map<string, boolean>>(new Map())
  const open = useMemo(() => {
    const s = new Set<string>()
    const walk = (n: TreeNode) => {
      const def = !['completed', 'failed', 'canceled', 'rejected'].includes(n.task.state)
      if (toggled.get(n.task.id) ?? def) s.add(n.task.id)
      n.children.forEach(walk)
    }
    roots.forEach(walk)
    return s
  }, [roots, toggled])
  const toggle = (id: string) => setToggled(m => new Map(m).set(id, !open.has(id)))
  const [looseOpen, setLooseOpen] = useState(false)

  if (roots.length === 0 && loose.length === 0) {
    return (
      <div className="p-6 text-sm text-gray-500">
        Chưa có epic hay story nào ở đây. Ticket có cấp được tạo bằng <code className="font-mono">bomclaw task new --level epic|story|task</code>.
      </div>
    )
  }
  return (
    <div className="p-4 max-w-5xl space-y-3">
      <ol className="space-y-3">
        {roots.map(n => (
          <li key={n.task.id} className="rounded-lg bg-gray-900/40 ring-1 ring-gray-800">
            <ol><TreeRow node={n} depth={0} open={open} toggle={toggle} onOpenTask={onOpenTask} /></ol>
          </li>
        ))}
      </ol>
      {loose.length > 0 && (
        <div className="rounded-lg ring-1 ring-gray-800">
          <button
            onClick={() => setLooseOpen(o => !o)}
            className="w-full text-left px-3 py-2 text-xs uppercase tracking-wider text-gray-500 hover:text-gray-300"
          >
            {looseOpen ? '▾' : '▸'} Task lẻ — không thuộc epic hay story nào · {loose.length}
          </button>
          {looseOpen && (
            <ol className="px-1 pb-1">
              {loose.map(t => (
                <TreeRow key={t.id} node={{ task: t, children: [], progress: null, leaves: null, orphan: !!t.parent_id }}
                  depth={0} open={open} toggle={toggle} onOpenTask={onOpenTask} />
              ))}
            </ol>
          )}
        </div>
      )}
    </div>
  )
}

// Exchange is what the agents said to each other about this work.
//
// Two lists, not one. `mail` is what an agent deliberately filed against this
// task; `side_talk` is what they said in their own rooms while it ran, which
// the server infers from who is on the task and when. Mixing them would let a
// coincidence read as a record, so the screen keeps the difference visible.
function Exchange({ mail, sideTalk, self }: { mail: AgentMessage[]; sideTalk: AgentMessage[]; self?: string }) {
  const [open, setOpen] = useState<string | null>(null)
  if (mail.length === 0 && sideTalk.length === 0) return null

  const line = (m: AgentMessage, loose: boolean) => {
    const expanded = open === m.id
    const oneLine = m.body.replace(/\s+/g, ' ').trim()
    return (
      <li key={m.id} className="text-xs">
        <button
          onClick={() => setOpen(expanded ? null : m.id)}
          className="w-full text-left flex items-baseline gap-2 hover:bg-gray-900/60 rounded px-1 -mx-1 py-0.5"
        >
          <span className={`font-mono shrink-0 ${m.from_agent === self ? 'text-indigo-300' : 'text-gray-300'}`}>
            {m.from_agent}
          </span>
          {m.to_agent && <span className="text-gray-600 shrink-0">→ {m.to_agent}</span>}
          <span className="text-gray-500 truncate">{expanded ? '' : truncate(oneLine, 80)}</span>
          <span className="ml-auto text-gray-600 shrink-0">{ago(m.created_at)}</span>
        </button>
        {expanded && (
          <div className={`mt-1 ml-1 pl-2 border-l ${loose ? 'border-gray-800' : 'border-indigo-500/30'}`}>
            <MessageMarkdown>{m.body}</MessageMarkdown>
          </div>
        )}
      </li>
    )
  }

  return (
    <div className="space-y-3">
      {mail.length > 0 && (
        <div>
          <div className="text-[12px] uppercase tracking-wider text-gray-600 mb-2">
            Trao đổi về task này · {mail.length}
          </div>
          <ol className="space-y-0.5">{mail.map(m => line(m, false))}</ol>
        </div>
      )}
      {sideTalk.length > 0 && (
        <div>
          <div className="text-[12px] uppercase tracking-wider text-gray-600 mb-1">
            Cùng lúc, giữa các agent này · {sideTalk.length}
          </div>
          <p className="text-[12px] text-gray-600 mb-2">
            Suy ra từ ai đang làm task và khoảng thời gian nó chạy — không phải agent chủ động gắn vào task.
            Gắn đúng bằng <code className="font-mono">bomclaw msg --task</code>.
          </p>
          <ol className="space-y-0.5">{sideTalk.map(m => line(m, true))}</ol>
        </div>
      )}
    </div>
  )
}

// Output is what the work produced. A parent that only delegated has none of
// its own, so this is the whole tree's — otherwise the task that organised
// three agents shows an empty panel and the outputs hide under children
// nobody thought to open.
function Output({ call, artifacts, taskID, channelID }: { call: Call; artifacts: NonNullable<TaskDetail['artifacts']>; taskID: string; channelID?: string }) {
  // A task of a room can keep what it produced in that room's wiki.
  const { open, modal, busy } = useArtifactOpener(call, channelID || undefined)
  if (artifacts.length === 0) return null
  return (
    <div>
      <div className="text-[12px] uppercase tracking-wider text-gray-600 mb-2">
        Output · {artifacts.length}
      </div>
      {modal}
      <ol className="space-y-1">
        {artifacts.map(a => (
          <li key={a.id + a.role} className="flex items-center gap-2 text-xs">
            <button
              onClick={() => open(a)}
              disabled={busy}
              className="min-w-0 flex-1 text-left truncate text-indigo-300 hover:underline"
            >
              {a.title}
            </button>
            <span className="text-gray-600 shrink-0">{a.kind}</span>
            {/* Whose output it is, when it is not this task's own. On a parent
                that split the work, that is the useful half of the row. */}
            {a.task_id !== taskID && (
              <span className="font-mono text-gray-600 shrink-0" title={a.task_id}>
                {a.created_by}
              </span>
            )}
          </li>
        ))}
      </ol>
    </div>
  )
}

// Project is where this task's next run happens: the runner opens the
// project's folder as its working directory. A task filed under none runs in
// the agent's own directory, which is why that case says so out loud rather
// than showing an empty field — it is the reason the output is not where
// someone went looking for it.
function Project({ call, detail, projects, onChanged, onOpenFiles, readOnly }: {
  call: Call; detail: TaskDetail; projects: Channel[]; onChanged: () => void
  onOpenFiles?: (channelID: string) => void
  /** readOnly: a workspace member sees where the work is filed; moving it
   *  between projects is the operator's. */
  readOnly?: boolean
}) {
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  // Naming a project that does not exist yet. The dropdown is where someone
  // discovers the task is filed nowhere, so it is also where the right project
  // turns out not to have been made — sending them to another tab to make it
  // and back again to pick it is two navigations for one thought.
  const [naming, setNaming] = useState(false)
  const [name, setName] = useState('')
  const t = detail.task
  const finished = readOnly || ['completed', 'failed', 'canceled', 'rejected'].includes(t.state)

  const file = async (channelID: string) => {
    setBusy(true)
    try {
      await call('tasks.project', { id: t.id, channel_id: channelID })
      setErr(null)
      onChanged()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  // A new project is a room with a folder behind it, made the same way the
  // rooms pane makes one — then this task is filed under it straight away,
  // which is the only reason anyone is making it from here.
  const createAndFile = async () => {
    if (!name.trim() || busy) return
    setBusy(true)
    try {
      const c: Channel = await call('channels.create', { name: name.trim() })
      await call('tasks.project', { id: t.id, channel_id: c.id })
      setName(''); setNaming(false); setErr(null)
      onChanged()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="rounded ring-1 ring-gray-800 bg-gray-900/40 p-2 space-y-1.5">
      <div className="flex items-center gap-2 text-xs">
        <span className="text-gray-600 shrink-0">dự án</span>
        {finished ? (
          <span className="text-gray-300">{detail.project?.name ?? 'không thuộc dự án nào'}</span>
        ) : (
          <select
            value={t.channel_id ?? ''}
            disabled={busy}
            onChange={e => {
              if (e.target.value === '+') { setNaming(true); return }
              void file(e.target.value)
            }}
            className="px-2 py-1 bg-gray-950 rounded ring-1 ring-gray-800 text-gray-200 outline-none"
          >
            <option value="">— không thuộc dự án nào —</option>
            {projects.map(c => <option key={c.id} value={c.id}>{c.name}</option>)}
            <option value="+">+ dự án mới…</option>
          </select>
        )}
      </div>

      {naming && (
        <div className="flex gap-2">
          <input
            autoFocus
            value={name}
            onChange={e => setName(e.target.value)}
            onKeyDown={e => {
              if (e.key === 'Enter') void createAndFile()
              if (e.key === 'Escape') { setNaming(false); setName('') }
            }}
            placeholder="tên dự án — một thư mục và một AGENTS.md sẽ được tạo"
            className="flex-1 px-2 py-1 text-xs bg-gray-950 rounded ring-1 ring-gray-800 focus:ring-gray-600 outline-none text-gray-200 placeholder:text-gray-600"
          />
          <button
            onClick={createAndFile}
            disabled={busy || !name.trim()}
            className="px-2.5 py-1 text-xs rounded bg-gray-100 text-gray-900 font-medium hover:bg-white disabled:opacity-40"
          >
            Tạo &amp; xếp vào
          </button>
          <button
            onClick={() => { setNaming(false); setName('') }}
            className="px-2 py-1 text-xs text-gray-500 hover:text-gray-300"
          >
            huỷ
          </button>
        </div>
      )}

      {detail.project?.workspace ? (
        <div className="flex items-baseline gap-2">
          <span className="font-mono text-[12px] text-gray-500 break-all min-w-0" title="thư mục các run chạy trong đó">
            {detail.project.workspace}
          </span>
          {onOpenFiles && (
            <button
              onClick={() => onOpenFiles(detail.project!.id)}
              className="shrink-0 text-[12px] text-indigo-300 hover:underline"
            >
              Preview ▸
            </button>
          )}
        </div>
      ) : (
        <div className="text-[12px] text-amber-400/80">
          Chưa thuộc dự án nào — run chạy trong thư mục riêng của agent, không phải folder dự án.
        </div>
      )}
      {err && <div className="text-[12px] text-red-300">{err}</div>}
    </div>
  )
}

function TaskDrawer({ call, id, agents, projects, operator, onClose, onChanged, onOpenTask, onOpenThread, onOpenChannel, onOpenFiles }: {
  call: Call; id: string; agents: string[]; projects: Channel[]; operator: boolean
  onClose: () => void; onChanged: () => void
  onOpenTask: (id: string) => void; onOpenThread?: (rootID: string) => void
  onOpenChannel?: (channelID: string) => void
  onOpenFiles?: (channelID: string) => void
}) {
  const [detail, setDetail] = useState<TaskDetail | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  const [childTitle, setChildTitle] = useState('')
  const [childBody, setChildBody] = useState('')
  const [childTo, setChildTo] = useState('')
  const [childOpen, setChildOpen] = useState(false)
  // On a phone the two columns do not fit side by side: one at a time.
  const [pane, setPane] = useState<'session' | 'detail'>('session')

  const load = useCallback(() => {
    call('tasks.get', { id })
      .then((d: TaskDetail) => setDetail(d))
      .catch((e: any) => { if (isDenied(e)) goHome(); else setErr(String(e?.message ?? e)) })
  }, [call, id])

  useEffect(() => { load() }, [load])

  // While something is running, the drawer is a live view and has to behave
  // like one; opened on a finished task it stays still.
  useEffect(() => {
    if (!detail?.live) return
    const t = setInterval(load, 3000)
    return () => clearInterval(t)
  }, [detail?.live, load])

  // Cancelling a parent cancels its unfinished children too — say so before
  // doing it, since those may be running on another agent right now.
  const openChildren = detail?.children?.filter(c => !['completed', 'failed', 'canceled', 'rejected'].includes(c.state)).length ?? 0
  const cancel = async () => {
    if (openChildren > 0 && !confirm(`Cancel this task and its ${openChildren} unfinished child task${openChildren > 1 ? 's' : ''}?`)) return
    setBusy(true)
    try {
      await call('tasks.cancel', { id })
      onChanged()
      onClose()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  // A person splitting a piece off a task in flight: same path as the agent's
  // `bomclaw task sub`, so the same rules apply — the cap, the depth, and a
  // brief of its own, because whoever claims it has none of this conversation.
  const addChild = async () => {
    if (!childTitle.trim()) return
    setBusy(true)
    try {
      await call('tasks.create', { title: childTitle.trim(), body: childBody.trim(), parent_id: id, assigned_to: childTo || undefined })
      setChildTitle(''); setChildBody('')
      setErr(null)
      load()
      onChanged()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  const resume = async () => {
    setBusy(true)
    try {
      await call('tasks.resume', { id, more: 5 })
      onChanged()
      onClose()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  const [reopened, setReopened] = useState<number | null>(null)
  const restart = async () => {
    setBusy(true)
    try {
      const r = await call('tasks.restart', { id })
      setReopened(r?.reopened ?? 1)
      setErr(null)
      load()
      onChanged()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  const t = detail?.task
  const open = t && !['completed', 'failed', 'canceled', 'rejected'].includes(t.state)
  // A person's cancel can be undone: the task and what went down with it.
  const restartable = operator && t && canceledByPerson(t)
  const ended = t ? howItEnded(t, detail?.events) : null
  // Granting a task more runs spends more: the operator's call.
  const resumable = operator && t && t.state === 'failed' && !!t.fail_reason
  const awaitingPerson = t?.state === 'blocked' && t.blocked_on === 'human'
  // Blocked on its children is the system's business, not the operator's —
  // offering an answer box there would invite unblocking work that is not done.
  const blockedOnChildren = t?.state === 'blocked' && t.blocked_on === 'children'

  return (
    <div className="fixed inset-0 z-40 flex justify-end bg-black/50" onClick={onClose}>
      <div
        className="w-[1200px] max-w-full h-full bg-gray-950 ring-1 ring-gray-800 flex flex-col"
        onClick={e => e.stopPropagation()}
      >
        <div className="px-4 py-3 border-b border-gray-800 flex items-center gap-2">
          <span className="text-sm font-medium text-gray-100">Task</span>
          <span className="font-mono text-xs text-gray-500 truncate">{id}</span>
          {/* The address bar already holds this task, so the link is just the
              current one — the button exists because nobody thinks to look up
              there, and "send me that task" should cost one click. */}
          <button
            onClick={() => { void navigator.clipboard?.writeText(location.href) }}
            title="Chép link tới task này"
            className="shrink-0 px-1.5 py-0.5 rounded ring-1 ring-gray-800 text-[12px] text-gray-500 hover:text-indigo-300 hover:ring-indigo-500/40"
          >
            link
          </button>
          <button onClick={onClose} className="ml-auto text-gray-500 hover:text-gray-300 text-sm">✕</button>
        </div>

        <div className="md:hidden flex border-b border-gray-800 text-xs">
          {(['session', 'detail'] as const).map(k => (
            <button key={k} onClick={() => setPane(k)}
              className={`flex-1 py-2 ${pane === k ? 'text-gray-100 border-b-2 border-indigo-500' : 'text-gray-500'}`}>
              {k === 'session' ? 'Phiên' : 'Chi tiết'}
            </button>
          ))}
        </div>

        <div className="flex-1 min-h-0 flex">
        <div className={`${pane === 'detail' ? 'flex' : 'hidden'} md:flex flex-col w-full md:w-[440px] md:shrink-0 md:border-r border-gray-800 min-h-0`}>
        <div className="flex-1 overflow-y-auto p-4 space-y-4">
          {err && <div className="text-xs text-red-300 bg-red-500/10 ring-1 ring-red-500/30 rounded p-2">{err}</div>}
          {!detail && !err && <div className="text-sm text-gray-500">Loading…</div>}

          {t && (
            <>
              <div>
                <div className="flex items-center gap-2">
                  <span title={t.state} className={`text-[11px] px-1.5 py-0.5 rounded ring-1 ${taskStateStyle(t.state)}`}>
                    {ended ? END_LABEL[ended.kind] : t.state}
                  </span>
                  <span className="text-[12px] text-gray-500">
                    attempt {t.attempts}/{t.max_attempts} · run {t.continuations + 1}/{t.max_continuations} · depth {t.depth}
                    {t.kind !== 'manual' && <> · {t.kind}</>}
                  </span>
                </div>
                {ended && ended.kind !== 'failed' && (
                  <div className="mt-2 rounded ring-1 ring-gray-800 bg-gray-900 p-3 text-xs space-y-1">
                    <div className="text-gray-200">
                      <b>{END_LABEL[ended.kind][0].toUpperCase() + END_LABEL[ended.kind].slice(1)}</b>
                      {ended.by
                        ? <> bởi <span className="font-mono">{ended.by}</span></>
                        : ended.kind === 'canceled' && <> bởi một người (từ trước khi bảng ghi tên)</>}
                      {ended.at && <span className="text-gray-500"> · {ago(ended.at)}</span>}
                    </div>
                    {ended.reason && <div className="text-gray-300 whitespace-pre-wrap break-words">Lý do: {ended.reason}</div>}
                    {ended.parent && (
                      <div className="text-gray-300">
                        Task cha: <button className="underline hover:text-gray-100 font-mono" onClick={() => onOpenTask(ended.parent!)}>{ended.parent}</button>
                      </div>
                    )}
                    <div className="text-gray-500 italic">{END_HINT[ended.kind]}</div>
                  </div>
                )}
                {t.fail_reason && (
                  <div className="mt-1 text-xs text-red-300">{FAIL_REASON[t.fail_reason] ?? t.fail_reason}</div>
                )}
                {t.state === 'blocked' && (
                  <div className="mt-1 text-xs text-violet-300">
                    waiting on {t.blocked_on || 'a person'}
                    {blockedOnChildren && <> — it resumes when its child tasks finish</>}
                  </div>
                )}
                <h3 className="mt-2 text-base text-gray-100">{t.title}</h3>
                {t.body && (
                  <pre className="mt-2 text-xs text-gray-300 bg-gray-900 rounded p-3 ring-1 ring-gray-800 whitespace-pre-wrap break-words">
                    {t.body}
                  </pre>
                )}
              </div>

              {t.checkpoint && (
                <div>
                  <div className="text-[12px] uppercase tracking-wider text-gray-600 mb-1">Checkpoint · fed to the next run</div>
                  <pre className="text-xs text-gray-300 bg-gray-900 rounded p-3 ring-1 ring-indigo-500/20 whitespace-pre-wrap break-words">
                    {t.checkpoint}
                  </pre>
                </div>
              )}

              {t.result && (
                <div>
                  <div className="text-[12px] uppercase tracking-wider text-gray-600 mb-1">Result</div>
                  <pre className="text-xs text-gray-300 bg-gray-900 rounded p-3 ring-1 ring-gray-800 whitespace-pre-wrap break-words">
                    {t.result}
                  </pre>
                </div>
              )}

              <dl className="grid grid-cols-2 gap-2 text-xs">
                <div><dt className="text-gray-600">created by</dt><dd className="font-mono text-gray-300">{t.created_by}</dd></div>
                <div><dt className="text-gray-600">claimed by</dt><dd className="font-mono text-gray-300">{t.claimed_by || '—'}</dd></div>
                <div><dt className="text-gray-600">assigned to</dt><dd className="font-mono text-gray-300">{t.assigned_to || 'any'}</dd></div>
                <div>
                  <dt className="text-gray-600">context</dt>
                  <dd className="font-mono text-gray-300 truncate">
                    {t.context_id}
                    {!!detail.context_cap && (
                      <span className={detail.context_count! >= detail.context_cap ? 'ml-1 text-amber-400' : 'ml-1 text-gray-500'}>
                        {detail.context_count}/{detail.context_cap}
                      </span>
                    )}
                  </dd>
                </div>
                <div>
                  <dt className="text-gray-600">goal</dt>
                  <dd className="text-gray-300">
                    {detail.context_open
                      ? <span className="text-indigo-300">{detail.context_open} still open</span>
                      : <span className="text-emerald-300">nothing open</span>}
                    {!!detail.context_budget && (
                      // Amber as the budget runs out: past it the goal stops
                      // and waits for a person, so the warning is worth having
                      // before that happens rather than after.
                      <span className={(detail.context_runs ?? 0) >= detail.context_budget * 3 / 4
                        ? 'ml-1 text-amber-400' : 'ml-1 text-gray-500'}>
                        · {detail.context_runs}/{detail.context_budget} runs
                      </span>
                    )}
                  </dd>
                </div>
              </dl>

              <Project
                call={call} detail={detail} projects={projects}
                onChanged={() => { load(); onChanged() }} onOpenFiles={onOpenFiles}
                readOnly={!operator}
              />

              {/* Where the team talked about it, when it came out of a room.
                  The task's own session — what the agent did and the box to
                  talk to it — is the right-hand column now. */}
              {detail.thread_root && onOpenThread ? (
                <button
                  onClick={() => onOpenThread(detail.thread_root!)}
                  className="block text-left text-xs text-indigo-300 hover:underline"
                >
                  → thread trong phòng{detail.project ? ` #${detail.project.name}` : ''} (nơi việc này được giao)
                </button>
              ) : detail.project && onOpenChannel ? (
                <button
                  onClick={() => onOpenChannel(detail.project!.id)}
                  className="block text-left text-xs text-indigo-300 hover:underline"
                >
                  → mở phòng #{detail.project.name}
                </button>
              ) : null}

              {t.parent_id && (
                <div className="text-xs text-gray-500">
                  ↳ sub-task of{' '}
                  <button onClick={() => onOpenTask(t.parent_id!)} className="font-mono text-gray-300 hover:underline">{t.parent_id}</button>
                </div>
              )}

              {detail!.children?.length > 0 && (
                <div>
                  <div className="text-[12px] uppercase tracking-wider text-gray-600 mb-2">
                    Children · {detail!.children.filter(c => ['completed', 'failed', 'canceled', 'rejected'].includes(c.state)).length}/{detail!.children.length} finished
                  </div>
                  <ol className="space-y-1.5">
                    {detail!.children.map(c => (
                      <li key={c.id} className="flex items-baseline gap-2 text-xs">
                        <span className="text-gray-600 shrink-0">↳</span>
                        <span className={`px-1.5 rounded ring-1 shrink-0 ${taskStateStyle(c.state)}`}>{c.state}</span>
                        <button onClick={() => onOpenTask(c.id)} className="text-left text-gray-200 hover:underline truncate">{c.title}</button>
                        <span className="ml-auto font-mono text-gray-500 shrink-0">{c.claimed_by || c.assigned_to || 'any'}</span>
                      </li>
                    ))}
                  </ol>
                  {t.state === 'blocked' && t.blocked_on === 'children' && (
                    <div className="mt-1.5 text-[12px] text-violet-300">it resumes, with their results, when the last one finishes</div>
                  )}
                </div>
              )}

              {open && !childOpen && (
                <button
                  onClick={() => setChildOpen(true)}
                  className="text-xs text-gray-500 hover:text-gray-300"
                  title="Tách một phần việc thành task con — một agent khác có thể làm song song"
                >
                  ↳ tách việc con…
                </button>
              )}

              {open && childOpen && (
                <div className="rounded ring-1 ring-gray-800 bg-gray-900/40 p-2 space-y-1.5">
                  <div className="flex gap-2 items-center">
                    <span className="text-gray-600 text-xs shrink-0">↳ việc con</span>
                    <input
                      value={childTitle}
                      onChange={e => setChildTitle(e.target.value)}
                      placeholder="tiêu đề — phần việc agent khác làm song song…"
                      className="flex-1 px-2 py-1 text-xs bg-gray-900 rounded ring-1 ring-gray-800 focus:ring-gray-600 outline-none text-gray-200 placeholder:text-gray-600"
                    />
                    <select value={childTo} onChange={e => setChildTo(e.target.value)}
                      className="px-2 py-1 text-xs bg-gray-900 rounded ring-1 ring-gray-800 text-gray-300 outline-none">
                      <option value="">any agent</option>
                      {agents.map(a => <option key={a} value={a}>{a}</option>)}
                    </select>
                    <button onClick={addChild} disabled={busy || !childTitle.trim()}
                      className="px-2.5 py-1 text-xs rounded bg-gray-100 text-gray-900 font-medium hover:bg-white disabled:opacity-40 disabled:cursor-not-allowed">
                      Tạo
                    </button>
                    <button onClick={() => setChildOpen(false)} className="text-xs text-gray-600 hover:text-gray-300" title="Đóng">✕</button>
                  </div>
                  <textarea
                    value={childBody}
                    onChange={e => setChildBody(e.target.value)}
                    rows={2}
                    placeholder="brief của việc con — làm gì, ở đâu, thế nào là xong (agent nhận nó không thấy phiên của task này)"
                    className="w-full px-2 py-1 text-xs bg-gray-900 rounded ring-1 ring-gray-800 focus:ring-gray-600 outline-none text-gray-200 placeholder:text-gray-600 resize-none"
                  />
                </div>
              )}

              <Output call={call} artifacts={detail.artifacts ?? []} taskID={id} channelID={detail.task.channel_id} />

              <Exchange
                mail={detail.mail ?? []}
                sideTalk={detail.side_talk ?? []}
                self={t.claimed_by || t.assigned_to}
              />

              {detail!.runs?.length > 0 && (
                <div>
                  <div className="text-[12px] uppercase tracking-wider text-gray-600 mb-2">Runs</div>
                  <ol className="space-y-1.5">
                    {detail!.runs.map((r, i) => {
                      const ended = r.ended_at ? new Date(r.ended_at).getTime() : Date.now()
                      const secs = Math.max(0, Math.round((ended - new Date(r.started_at).getTime()) / 1000))
                      const dur = secs >= 60 ? `${Math.round(secs / 60)}m` : `${secs}s`
                      return (
                        <li key={r.id} className="flex items-baseline gap-2 text-xs">
                          <span className="text-gray-600 font-mono shrink-0 w-4">{i + 1}.</span>
                          <span className={`px-1.5 rounded ring-1 shrink-0 ${runLivenessStyle(r.liveness)}`}>{r.liveness}</span>
                          <span className="text-gray-500 shrink-0">{dur}</span>
                          <span className="font-mono text-gray-400 shrink-0">{r.agent_id}</span>
                          {r.note && <span className="text-gray-500 truncate">{r.note}</span>}
                        </li>
                      )
                    })}
                  </ol>
                </div>
              )}

              {awaitingPerson && (
                <div className="rounded ring-1 ring-violet-500/40 bg-violet-500/5 p-3">
                  <div className="text-[12px] uppercase tracking-wider text-violet-300/80 mb-2">
                    Agent đang chờ bạn
                  </div>
                  {t.checkpoint ? (
                    <pre className="text-xs text-gray-300 whitespace-pre-wrap font-sans mb-3">{t.checkpoint}</pre>
                  ) : (
                    <div className="text-xs text-gray-500 mb-3">
                      Nó dừng mà không ghi lại cần gì. Hãy nói bước tiếp theo.
                    </div>
                  )}
                  <div className="text-xs text-violet-200">
                    → Trả lời ở khung <b>Phiên làm việc</b>: tin của bạn mở khoá task và agent chạy tiếp.
                  </div>
                </div>
              )}

              {detail!.events.length > 0 && (
                <div>
                  <div className="text-[12px] uppercase tracking-wider text-gray-600 mb-2">History</div>
                  <ol className="space-y-1.5">
                    {detail!.events.map(e => (
                      <li key={e.id} className="flex items-baseline gap-2 text-xs">
                        <span className="text-gray-600 font-mono shrink-0">{ago(e.created_at)}</span>
                        <span className={`px-1.5 rounded ring-1 shrink-0 ${taskStateStyle(e.to_state)}`}>{e.to_state}</span>
                        <span className="font-mono text-gray-400 shrink-0">{e.agent_id}</span>
                        <span className="text-gray-500">{e.note}</span>
                      </li>
                    ))}
                  </ol>
                </div>
              )}
            </>
          )}
        </div>

        {(open || resumable || restartable || reopened !== null) && (
          <div className="px-4 py-3 border-t border-gray-800 flex gap-2">
            {open && (
              <button
                onClick={cancel}
                disabled={busy}
                className="px-3 py-1.5 text-sm rounded ring-1 ring-red-500/40 bg-red-500/10 text-red-300 hover:bg-red-500/20 disabled:opacity-50"
                title={openChildren > 0 ? 'Its unfinished children are canceled with it' : undefined}
              >
                {openChildren > 0 ? `Cancel task + ${openChildren} child${openChildren > 1 ? 'ren' : ''}` : 'Cancel task'}
              </button>
            )}
            {resumable && (
              <button
                onClick={resume}
                disabled={busy}
                className="px-3 py-1.5 text-sm rounded ring-1 ring-indigo-500/40 bg-indigo-500/10 text-indigo-300 hover:bg-indigo-500/20 disabled:opacity-50"
                title="Grant 5 more attempts/continuations and put it back in the queue"
              >
                Resume (+5)
              </button>
            )}
            {restartable && (
              <button
                onClick={restart}
                disabled={busy}
                className="px-3 py-1.5 text-sm rounded ring-1 ring-indigo-500/40 bg-indigo-500/10 text-indigo-300 hover:bg-indigo-500/20 disabled:opacity-50"
                title="Mở lại task này cùng các task con đã bị huỷ theo nó"
              >
                ↻ Chạy lại
              </button>
            )}
            {reopened !== null && (
              <span className="self-center text-xs text-emerald-300">đã mở lại {reopened} task</span>
            )}
          </div>
        )}
        </div>

        <div className={`${pane === 'session' ? 'flex' : 'hidden'} md:flex flex-col flex-1 min-w-0 min-h-0`}>
          {t ? (
            <TaskSession
              call={call} task={t}
              onChanged={() => { load(); onChanged() }}
              threadRoot={detail?.thread_root}
              onOpenThread={onOpenThread}
            />
          ) : (
            <div className="p-4 text-sm text-gray-500">Loading…</div>
          )}
        </div>
        </div>
      </div>
    </div>
  )
}

export default function TaskBoard({ call, agents, operator = true, openTaskID, onOpenTask, onOpenThread, onOpenChannel, onOpenFiles }: {
  call: Call; agents: string[]
  /** operator false is a workspace member: the board of the rooms they can
   *  read, work handed out in one of them, nothing filed under no room. */
  operator?: boolean
  /** openTaskID is which task's detail is showing; it lives in the URL, so a
   *  task can be linked to instead of described. */
  openTaskID?: string; onOpenTask: (id: string) => void
  onOpenThread?: (rootID: string) => void
  onOpenChannel?: (channelID: string) => void
  /** onOpenFiles takes you to a project's folder — where a task's work lands. */
  onOpenFiles?: (channelID: string) => void
}) {
  const [tasks, setTasks] = useState<Task[]>([])
  const openID = openTaskID || null
  const [title, setTitle] = useState('')
  const [body, setBody] = useState('')
  const [to, setTo] = useState('')
  const [err, setErr] = useState<string | null>(null)

  // Which project's board this is. "" is every project, which is what the
  // board was before projects existed; "-" is the work that belongs to none,
  // and it needs its own entry or it disappears the day scoping arrives.
  const [project, setProject] = useState('')
  const [projects, setProjects] = useState<Channel[]>([])

  // Columns read where each ticket stands; the epic view reads how far each
  // epic has got. Remembered, since a person usually wants one of the two.
  const [view, setView] = useState<'columns' | 'epics'>(() =>
    localStorage.getItem('bomclaw.board.view') === 'epics' ? 'epics' : 'columns')
  const pickView = (v: 'columns' | 'epics') => {
    setView(v)
    try { localStorage.setItem('bomclaw.board.view', v) } catch { /* not remembered */ }
  }

  const loadProjects = useCallback(() => {
    call('channels.list')
      // The operator's board files work under projects (rooms with a
      // folder); a member's under any room of theirs that is not a DM.
      .then((cs: Channel[]) => setProjects((cs || []).filter(c => operator ? c.workspace : c.kind !== 'dm')))
      .catch(() => {})
  }, [call, operator])
  useEffect(() => { loadProjects() }, [loadProjects])

  // Only the newest load may write the board: switching project starts a new
  // one while the old (a bigger list, for every project) may still be on its
  // way, and it used to land last and show the wrong project's tasks.
  const loadSeq = useRef(0)
  const load = useCallback(async () => {
    const seq = ++loadSeq.current
    try {
      const list = await call('tasks.list', { limit: 200, ...(project ? { channel_id: project } : {}) })
      if (seq !== loadSeq.current) return
      setTasks(list || [])
      setErr(null)
    } catch (e: any) {
      if (seq === loadSeq.current) setErr(String(e?.message ?? e))
    }
  }, [call, project])

  useEffect(() => {
    load()
    const id = setInterval(load, 5000)
    return () => clearInterval(id)
  }, [load])

  // A task run starting or finishing anywhere is pushed as session.turn with
  // kind "task"; reload at once instead of waiting for the poll.
  const externalTurn = useStore(s => s.externalTurn)
  useEffect(() => {
    if (externalTurn?.kind === 'task') load()
  }, [externalTurn, load])

  // The queue's pause switch. Operator only: it holds every workspace's work.
  const [pause, setPause] = useState<TasksPause>({ paused: false })
  const [pausing, setPausing] = useState(false)
  const loadPause = useCallback(() => {
    if (!operator) return
    call('tasks.paused').then((p: TasksPause) => setPause(p || { paused: false })).catch(() => {})
  }, [call, operator])
  useEffect(() => {
    loadPause()
    const id = setInterval(loadPause, 5000)
    return () => clearInterval(id)
  }, [loadPause])
  const setPaused = async (on: boolean) => {
    if (on) {
      const running = tasks.filter(t => t.state === 'working' && !(t.kind === 'mention' && t.continuations === 0)).length
      if (!confirm(`Tạm dừng hàng đợi? ${running} task đang chạy sẽ dừng và quay lại hàng đợi; không task nào được nhận cho tới khi bấm Chạy tiếp.`)) return
    }
    setPausing(true)
    try {
      const p = await call('tasks.pause', { on })
      setPause(p)
      load()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setPausing(false)
    }
  }

  // A member's task goes in one of their rooms: the board has to know which.
  const needsRoom = !operator && (!project || project === '-')
  const create = async () => {
    if (!title.trim() || needsRoom) return
    try {
      await call('tasks.create', {
        title, body, assigned_to: to || undefined,
        // Created on a project's board, it belongs to that project. Filing it
        // anywhere else would put it somewhere the person cannot see it.
        ...(project && project !== '-' ? { channel_id: project } : {}),
      })
      setTitle(''); setBody(''); setTo('')
      load()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
  }

  return (
    <div className="h-full flex flex-col">
      <div className="p-4 border-b border-gray-800 bg-gray-900/40 space-y-2">
        {/* pl-8: on a phone the menu button floats over this corner. */}
        <div className="flex items-center gap-2 text-xs flex-wrap pl-8 md:pl-0">
          {projects.length > 0 && (
            <>
              <span className="text-gray-500">dự án</span>
              <select
                value={project}
                onChange={e => setProject(e.target.value)}
                className="px-2 py-1 bg-gray-950 rounded ring-1 ring-gray-800 text-gray-200 outline-none max-w-[55vw]"
              >
                <option value="">tất cả</option>
                {projects.map(c => <option key={c.id} value={c.id}>{c.name}</option>)}
                {operator && <option value="-">việc lẻ (không thuộc dự án nào)</option>}
              </select>
            </>
          )}
          {operator && !pause.paused && (
            <button
              onClick={() => setPaused(true)}
              disabled={pausing}
              title="Dừng mọi task đang chạy (chúng quay lại hàng đợi) và không nhận task mới"
              className="ml-auto px-2.5 py-1 rounded ring-1 ring-amber-500/40 bg-amber-500/10 text-amber-300 hover:bg-amber-500/20 disabled:opacity-50"
            >
              ⏸ Tạm dừng tất cả
            </button>
          )}
          <div className={`${operator && !pause.paused ? '' : 'ml-auto '}flex rounded ring-1 ring-gray-800 overflow-hidden`} role="tablist" aria-label="Cách xem">
            {([['columns', 'Theo cột'], ['epics', 'Theo epic']] as const).map(([k, label]) => (
              <button
                key={k} role="tab" aria-selected={view === k}
                onClick={() => pickView(k)}
                className={`px-2.5 py-1 ${view === k ? 'bg-gray-800 text-gray-100' : 'text-gray-500 hover:text-gray-300'}`}
              >
                {label}
              </button>
            ))}
          </div>
        </div>
        <div className="flex gap-2">
          <input
            value={title}
            onChange={e => setTitle(e.target.value)}
            onKeyDown={e => { if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) create() }}
            placeholder={needsRoom ? 'Chọn một phòng ở trên để giao việc trong đó…' : 'Give an agent something to do…'}
            className="flex-1 min-w-0 px-3 py-2 text-sm bg-gray-950 rounded ring-1 ring-gray-800 focus:ring-gray-600 outline-none text-gray-200 placeholder:text-gray-600"
          />
          <select
            value={to}
            onChange={e => setTo(e.target.value)}
            className="px-2 py-2 text-sm bg-gray-950 rounded ring-1 ring-gray-800 text-gray-300 outline-none"
          >
            <option value="">any agent</option>
            {agents.map(a => <option key={a} value={a}>{a}</option>)}
          </select>
          <button
            onClick={create}
            disabled={!title.trim() || needsRoom}
            title={needsRoom ? 'Chọn phòng trước' : undefined}
            className="px-4 py-2 text-sm rounded bg-gray-100 text-gray-900 font-medium hover:bg-white disabled:opacity-40 disabled:cursor-not-allowed"
          >
            Create
          </button>
        </div>
        <textarea
          value={body}
          onChange={e => setBody(e.target.value)}
          placeholder="Details (optional)"
          rows={2}
          // On a phone the box costs a third of the board; it shows once
          // there is a title to give details for.
          className={`w-full px-3 py-2 text-sm bg-gray-950 rounded ring-1 ring-gray-800 focus:ring-gray-600 outline-none text-gray-200 placeholder:text-gray-600 resize-none ${title || body ? '' : 'hidden sm:block'}`}
        />
        {err && <div className="text-xs text-red-300">{err}</div>}
      </div>

      {operator && pause.paused && (
        <div className="px-4 py-2 flex items-center gap-3 text-sm bg-amber-500/10 border-b border-amber-500/30 text-amber-200">
          <span>
            ⏸ Hàng đợi đang tạm dừng{pause.by && <> bởi {pause.by}</>}{pause.at && <> · {ago(pause.at)}</>} — không task nào được nhận; chat trong phòng vẫn trả lời.
          </span>
          <button
            onClick={() => setPaused(false)}
            disabled={pausing}
            className="ml-auto px-3 py-1 rounded bg-amber-400 text-gray-900 font-medium hover:bg-amber-300 disabled:opacity-50"
          >
            ▶ Chạy tiếp
          </button>
        </div>
      )}

      <div className={`flex-1 min-h-0 ${view === 'epics' ? 'overflow-y-auto' : ''}`}>
        {view === 'columns'
          ? <Columns tasks={tasks} onOpenTask={onOpenTask} />
          : <EpicTree tasks={tasks} onOpenTask={onOpenTask} />}
      </div>

      {openID && (
        <TaskDrawer call={call} id={openID} agents={agents} projects={projects} operator={operator} onClose={() => onOpenTask('')} onChanged={() => { load(); loadProjects() }} onOpenTask={onOpenTask} onOpenThread={onOpenThread} onOpenChannel={onOpenChannel} onOpenFiles={onOpenFiles} />
      )}
    </div>
  )
}
