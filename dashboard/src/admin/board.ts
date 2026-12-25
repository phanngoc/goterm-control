// The board's reading of a task: which workflow column it sits in, what it is
// waiting on, which PR it went out as, and the epic > story > task tree with
// how far each parent has got. Pure functions over the flat `tasks.list`, so
// the board needs no extra call and scripts/board.ts can check them.
import type { Task, TaskEvent } from './types'

// The columns, left to right. A task's state
// alone does not place it: "working" splits into doing and review, and
// "blocked" on a person is a different thing to look at than blocked on
// children.
export type LaneKey = 'backlog' | 'ready' | 'doing' | 'review' | 'waiting' | 'done' | 'dropped'

export const LANES: { key: LaneKey; label: string; hint: string }[] = [
  { key: 'backlog', label: 'Backlog', hint: 'ticket cũ chưa bắt đầu' },
  { key: 'ready', label: 'Sẵn sàng', hint: 'chờ một agent nhận' },
  { key: 'doing', label: 'Đang làm', hint: 'một agent đang làm' },
  { key: 'review', label: 'Review', hint: 'PR đang chờ review' },
  { key: 'waiting', label: 'Chờ', hint: 'chờ ticket con, hoặc chờ một người' },
  { key: 'done', label: 'Xong', hint: 'đã xong' },
  { key: 'dropped', label: 'Không làm', hint: 'thất bại, huỷ hoặc từ chối' },
]

export const LANE_LABEL: Record<LaneKey, string> = Object.fromEntries(LANES.map(l => [l.key, l.label])) as Record<LaneKey, string>

// Lane colours, for the pill a tree row shows instead of a column. The light
// theme flips the palette, so one set reads on both.
export const LANE_STYLE: Record<LaneKey, string> = {
  backlog: 'bg-slate-500/15 text-slate-300 ring-slate-500/30',
  ready: 'bg-indigo-500/15 text-indigo-300 ring-indigo-500/30',
  doing: 'bg-amber-500/15 text-amber-300 ring-amber-500/30',
  review: 'bg-sky-500/15 text-sky-300 ring-sky-500/30',
  waiting: 'bg-violet-500/15 text-violet-300 ring-violet-500/30',
  done: 'bg-emerald-500/15 text-emerald-300 ring-emerald-500/30',
  dropped: 'bg-gray-500/15 text-gray-400 ring-gray-500/30',
}

// Ticket levels: Jira's colours, so a person who has used a board reads them
// without a legend.
export const LEVEL_LABEL: Record<NonNullable<Task['level']>, string> = { epic: 'Epic', story: 'Story', task: 'Task' }
export const LEVEL_STYLE: Record<NonNullable<Task['level']>, string> = {
  epic: 'bg-violet-500/15 text-violet-300 ring-violet-500/40',
  story: 'bg-emerald-500/15 text-emerald-300 ring-emerald-500/40',
  task: 'bg-sky-500/15 text-sky-300 ring-sky-500/40',
}

const FINISHED = new Set(['completed', 'failed', 'canceled', 'rejected'])
export const isFinished = (state: string) => FINISHED.has(state)

// Decided not to do: does not count against a parent's progress.
const NOT_DOING = new Set(['canceled', 'rejected'])

// The review checkpoint the task-flow plugin asked for before `stage`
// existed. Its step 4 writes "review: PR #392" with `task progress`, then
// `task block --note` replaces the checkpoint with "chờ review PR #392; khi
// thức: …"; a second round reads "review vòng 2: … PR #392". So: a checkpoint
// that STARTS as one of those, and names its PR (PR #n, #n or a pull URL)
// soon after. Strict on purpose — a task whose job IS reviewing writes
// "Review PR #389 …" and is not waiting on anyone.
const REVIEW_CHECKPOINT = /^\s*(?:chờ\s+review\b|review(?:\s+vòng\s*\d+)?\s*:)[^\n]{0,80}?(?:PR\s*#?(\d+)|#(\d+)|(https?:\/\/\S+\/pull\/(\d+)))/i

const PULL_URL = /https?:\/\/github\.com\/[\w.-]+\/[\w.-]+\/pull\/(\d+)/

/** inReview: a PR of this ticket is waiting on a reviewer. */
export function inReview(t: Task): boolean {
  if (t.stage === 'review') return true
  // A server that keeps the stage also keeps the PR it was given: once a
  // ticket has pr_url, an empty stage is an answer (its review ended), not a
  // field this server lacks.
  if (t.stage || t.pr_url) return false
  return REVIEW_CHECKPOINT.test(t.checkpoint ?? '')
}

/** laneOf places a task in a column. Order matters: a person being asked
 *  something outranks a PR in review, because only one of the two needs them. */
export function laneOf(t: Task): LaneKey {
  if (t.state === 'completed') return 'done'
  if (FINISHED.has(t.state)) return 'dropped'
  if (t.state === 'backlog') return 'backlog'
  if (t.state === 'blocked' && t.blocked_on === 'human') return 'waiting'
  // An agent running it right now is doing it, whatever its PR waits on: a
  // ticket woken from review is working on what the review said, and the
  // board used to show it under Review with Đang làm empty. Its PR link
  // stays on the card.
  if (t.state === 'working') return 'doing'
  if (inReview(t)) return 'review'
  if (t.state === 'blocked' || t.state === 'input-required') return 'waiting'
  if (t.state === 'submitted') return 'ready'
  return 'doing'
}

/** prOf is the PR a card links to: pr_url first, else a pull URL in what the
 *  agent wrote last (checkpoint, then result). A bare number is shown without
 *  a link — the SPA does not know which repo it belongs to. */
export function prOf(t: Task): { label: string; url?: string } | null {
  const raw = (t.pr_url ?? '').trim()
  if (raw) {
    if (/^https?:\/\//i.test(raw)) {
      const n = raw.match(/\/pull\/(\d+)/)
      return { label: n ? `PR #${n[1]}` : 'PR', url: raw }
    }
    const n = raw.match(/^#?(\d+)$/)
    if (n) return { label: `PR #${n[1]}` }
  }
  for (const s of [t.checkpoint, t.result]) {
    const m = s?.match(PULL_URL)
    if (m) return { label: `PR #${m[1]}`, url: m[0] }
  }
  const r = t.checkpoint?.match(REVIEW_CHECKPOINT)
  if (r) {
    // A github link was found above; any other host is shown, not linked —
    // the label says "PR", so it must not open somewhere else (#394 keeps
    // pr_url to github.com for the same reason).
    return { label: `PR #${r[1] ?? r[2] ?? r[4]}` }
  }
  return null
}

/** waitingFor says what a task in the Chờ column waits on, in words. */
export function waitingFor(t: Task, kids?: Progress | null): string | null {
  if (t.state === 'input-required') return 'chờ input'
  if (t.state !== 'blocked') return null
  if (t.blocked_on === 'human') return t.question ? `chờ bạn: ${t.question}` : 'chờ bạn trả lời'
  if (t.blocked_on === 'children') {
    if (kids && kids.total > 0) {
      const open = kids.total - kids.done - kids.failed
      return open > 0 ? `chờ ${open} ticket con` : 'chờ ticket con'
    }
    return 'chờ ticket con'
  }
  if (t.blocked_on === 'ci') return 'chờ CI — tự chạy tiếp khi có kết quả'
  return `chờ ${t.blocked_on || 'một người'}`
}

// ── how a task ended ────────────────────────────────────────────────────

export type EndKind = 'closed' | 'canceled' | 'canceled-with' | 'agent' | 'failed' | 'rejected'

/** Ended is how a finished-without-success task ended, in a person's words. */
export interface Ended {
  kind: EndKind
  /** who: an agent id, a username, or "" when nobody is on record */
  by: string
  /** why, as written; "" when nobody said */
  reason: string
  /** canceled-with: the task whose cancel took this one down */
  parent?: string
  at?: string
}

/** END_LABEL is the badge for each way of ending — never the raw state. */
export const END_LABEL: Record<EndKind, string> = {
  'closed': 'đã đóng',
  'canceled': 'đã huỷ',
  'canceled-with': 'huỷ theo task cha',
  'agent': 'agent tự dừng',
  'failed': 'thất bại',
  'rejected': 'bị từ chối',
}

/** END_HINT says what that way of ending means, so "canceled" stops
 *  reading as "something broke". */
export const END_HINT: Record<EndKind, string> = {
  'closed': 'Đóng = agent thấy task này không cần chạy nữa (trùng, đã làm ở chỗ khác, hết cần). Không phải lỗi — lý do ở trên.',
  'canceled': 'Một người đã huỷ task này. Bấm Chạy lại nếu muốn làm tiếp.',
  'canceled-with': 'Task cha bị huỷ nên task này dừng theo. Chạy lại task cha sẽ mở lại cả task này.',
  'agent': 'Agent đang chạy task đã tự kết thúc nó là huỷ.',
  'failed': 'Hệ thống đã thử hết lượt mà không ra kết quả.',
  'rejected': 'Agent được giao đã từ chối task này.',
}

// The cancel marker the v43 backfill writes (coord/taskpause.go).
const BEFORE_43 = 'trước v43'

const CLOSED_LINE = /^closed by (\S+): ([\s\S]*)$/

/** howItEnded reads how a task in Không làm got there: closed by an agent
 *  with a reason (CloseTask appends "closed by X: why" to the result), a
 *  person's cancel, a cancel that came down from a parent, or the run's own
 *  end. events, when the drawer has them, add who and when for the rest. */
export function howItEnded(t: Task, events?: TaskEvent[]): Ended | null {
  if (!['canceled', 'failed', 'rejected'].includes(t.state)) return null
  const ends = events?.filter(e => e.to_state === t.state) ?? []
  const last = ends.length ? ends[ends.length - 1] : undefined
  if (t.state === 'canceled') {
    const lines = (t.result ?? '').split('\n').map(l => l.trim()).filter(Boolean)
    for (let i = lines.length - 1; i >= 0; i--) {
      const m = CLOSED_LINE.exec(lines[i])
      if (m) return { kind: 'closed', by: m[1], reason: m[2], at: last?.created_at }
    }
    const by = t.canceled_by === BEFORE_43 ? '' : (t.canceled_by ?? '')
    if (t.canceled_with) return { kind: 'canceled-with', by, reason: '', parent: t.canceled_with, at: last?.created_at }
    if (t.canceled_by) return { kind: 'canceled', by, reason: '', at: last?.created_at }
    return { kind: 'agent', by: last?.agent_id ?? t.claimed_by ?? '', reason: last?.note && last.note !== 'canceled' ? last.note : '', at: last?.created_at }
  }
  return { kind: t.state as 'failed' | 'rejected', by: last?.agent_id ?? t.claimed_by ?? '', reason: '', at: last?.created_at }
}

/** stripLevel drops the "[Story] " prefix a badge already says. */
export function stripLevel(title: string): string {
  return title.replace(/^\s*\[(epic|story|task)\]\s*/i, '')
}

// ── progress ─────────────────────────────────────────────────────────────

export interface Progress {
  /** completed */
  done: number
  /** every child except those decided against (canceled, rejected) */
  total: number
  /** in flight: doing, review or waiting */
  active: number
  /** failed — counted in total, never in done */
  failed: number
  /** canceled or rejected, left out of total */
  dropped: number
}

export function progressOf(children: Task[]): Progress {
  const p: Progress = { done: 0, total: 0, active: 0, failed: 0, dropped: 0 }
  for (const c of children) {
    if (NOT_DOING.has(c.state)) { p.dropped++; continue }
    p.total++
    if (c.state === 'completed') p.done++
    else if (c.state === 'failed') p.failed++
    else if (c.state !== 'backlog' && c.state !== 'submitted') p.active++
  }
  return p
}

/** childrenIndex groups the flat list by parent, oldest first: siblings run
 *  in the order they were made, so that is the order to read them in. */
export function childrenIndex(tasks: Task[]): Map<string, Task[]> {
  const m = new Map<string, Task[]>()
  for (const t of tasks) {
    if (!t.parent_id) continue
    const list = m.get(t.parent_id)
    if (list) list.push(t)
    else m.set(t.parent_id, [t])
  }
  for (const list of m.values()) list.sort((a, b) => a.created_at.localeCompare(b.created_at))
  return m
}

// ── the tree ─────────────────────────────────────────────────────────────

export interface TreeNode {
  task: Task
  children: TreeNode[]
  progress: Progress | null
  /** leaves under this node — for an epic, the tasks under its stories */
  leaves: Progress | null
  /** the parent is not in the list (older than the board's window, or filed
   *  in another room) — shown as a root, and said so */
  orphan: boolean
}

/**
 * buildTree arranges the flat list as epic > story > task.
 *
 * Roots are epics and stories whose parent is not in the list, and any task
 * that has ticket children. Children are always newer than their parent and
 * the list is newest first, so a parent in the list has all of its children
 * in it too — the counts are exact within one room (a child filed in
 * another room is not in a room's list). `loose` is the [Task]
 * tickets that belong to no epic or story.
 */
export function buildTree(tasks: Task[]): { roots: TreeNode[]; loose: Task[] } {
  const byID = new Map(tasks.map(t => [t.id, t]))
  const kids = childrenIndex(tasks)

  const node = (t: Task, seen: Set<string>): TreeNode => {
    seen.add(t.id)
    const direct = (kids.get(t.id) ?? []).filter(c => !seen.has(c.id))
    const children = direct.map(c => node(c, seen))
    // The work under a parent, counted in [Task] tickets: a review or a
    // deploy a task hands off is part of that task, not one more task of the
    // epic, so the count stops at a [Task]. Below a branch with no levels,
    // its leaves stand in.
    const leaves: Task[] = []
    const collect = (n: TreeNode) => {
      if (n.task.level === 'task' || n.children.length === 0) leaves.push(n.task)
      else n.children.forEach(collect)
    }
    children.forEach(collect)
    return {
      task: t,
      children,
      progress: direct.length ? progressOf(direct) : null,
      // Only worth saying when it differs from the direct count.
      leaves: children.some(c => c.task.level !== 'task' && c.children.length > 0) ? progressOf(leaves) : null,
      orphan: !!t.parent_id && !byID.has(t.parent_id),
    }
  }

  // Every task with a ticket somewhere below it: a plain task that split off
  // tickets is the top of their tree even when it is not a ticket itself.
  const ticketBelow = new Set<string>()
  for (const t of tasks) {
    if (!t.level) continue
    for (let p = t.parent_id; p && byID.has(p) && !ticketBelow.has(p); p = byID.get(p)!.parent_id) ticketBelow.add(p)
  }

  const isRoot = (t: Task) => {
    if (t.parent_id && byID.has(t.parent_id)) return false
    return t.level === 'epic' || t.level === 'story' || ticketBelow.has(t.id)
  }

  const seen = new Set<string>()
  const roots = tasks.filter(isRoot).map(t => node(t, seen))
  // Open work first, newest first within each half; a finished tree is still
  // worth finding, but not before one in flight.
  roots.sort((a, b) => {
    const fa = isFinished(a.task.state) ? 1 : 0
    const fb = isFinished(b.task.state) ? 1 : 0
    return fa - fb || b.task.created_at.localeCompare(a.task.created_at)
  })
  const loose = tasks.filter(t => t.level === 'task' && !seen.has(t.id) && !(t.parent_id && byID.has(t.parent_id)))
  return { roots, loose }
}

// ── the Xong column's window ─────────────────────────────────────────────

export type DoneWindow = 'today' | '7d' | '30d' | 'all'

export const DONE_WINDOWS: { key: DoneWindow; label: string }[] = [
  { key: 'today', label: 'hôm nay' },
  { key: '7d', label: '7 ngày' },
  { key: '30d', label: '30 ngày' },
  { key: 'all', label: 'tất cả' },
]

/** finishedWithin: the task's last change (its completion, for a finished
 *  one) falls in the window. "today" is the viewer's local day. */
export function finishedWithin(t: Task, w: DoneWindow, now = new Date()): boolean {
  if (w === 'all') return true
  const at = new Date(t.updated_at).getTime()
  if (w === 'today') {
    const start = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime()
    return at >= start
  }
  const days = w === '7d' ? 7 : 30
  return at >= now.getTime() - days * 86400_000
}
