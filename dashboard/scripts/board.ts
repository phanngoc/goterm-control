// Checks the board's reading of tasks (src/admin/board.ts): which column a
// task lands in, the PR it links to, and the epic tree's counts.
//
//   npm run test:board
import assert from 'node:assert/strict'
import type { Task } from '../src/admin/types'
import { buildTree, finishedWithin, howItEnded, inReview, laneOf, prOf, progressOf, stripLevel, waitingFor } from '../src/admin/board'

let n = 0
const T = (over: Partial<Task>): Task => ({
  id: `t_${++n}`, context_id: 'ctx', created_by: 'bomclaw', state: 'submitted', priority: 0,
  title: 'x', lease_until: '0001-01-01T00:00:00Z', attempts: 0, max_attempts: 3, depth: 0,
  created_at: `2026-12-18T00:00:${String(n).padStart(2, '0')}Z`, updated_at: '2026-12-18T00:00:00Z',
  kind: 'manual', continuations: 0, max_continuations: 20,
  ...over,
})

let checks = 0
const check = (name: string, fn: () => void) => {
  try { fn(); checks++ } catch (e) { console.error(`FAIL ${name}`); throw e }
}

check('a state places a task in its workflow column', () => {
  const cases: [Partial<Task>, string][] = [
    [{ state: 'backlog' }, 'backlog'],
    [{ state: 'submitted' }, 'ready'],
    [{ state: 'working' }, 'doing'],
    // Running right now is doing, even with its PR in review.
    [{ state: 'working', stage: 'review' }, 'doing'],
    [{ state: 'working', checkpoint: 'chờ review PR #399 (t_c391cf8c); khi thức: đọc review' }, 'doing'],
    [{ state: 'blocked', blocked_on: 'children' }, 'waiting'],
    [{ state: 'blocked', blocked_on: 'human' }, 'waiting'],
    [{ state: 'input-required' }, 'waiting'],
    [{ state: 'completed' }, 'done'],
    [{ state: 'completed', stage: 'review' }, 'done'],
    [{ state: 'failed' }, 'dropped'],
    [{ state: 'canceled' }, 'dropped'],
    [{ state: 'rejected' }, 'dropped'],
    // A ticket in review that split off its reviewer waits on children, but
    // what a person wants to know is that its PR is in review.
    [{ state: 'blocked', blocked_on: 'children', stage: 'review' }, 'review'],
    // Woken back after the review: still in review until it is done.
    [{ state: 'submitted', stage: 'review' }, 'review'],
    // A question for a person outranks the review: only one needs them.
    [{ state: 'blocked', blocked_on: 'human', stage: 'review' }, 'waiting'],
    [{ state: 'backlog', stage: 'review' }, 'backlog'],
  ]
  for (const [over, lane] of cases) assert.equal(laneOf(T(over)), lane, JSON.stringify(over))
})

check('the review checkpoint stands in for stage on an older server', () => {
  assert.ok(inReview(T({ state: 'working', checkpoint: 'review: PR #392 (7e47766), chờ t_071b29f5' })))
  assert.ok(inReview(T({ state: 'working', checkpoint: 'Review: #12' })))
  assert.ok(inReview(T({ state: 'working', checkpoint: 'review: https://github.com/o/r/pull/7' })))
  // What task-flow's step 4 leaves once the ticket blocks on its reviewer,
  // as found on the live board.
  assert.ok(inReview(T({ state: 'blocked', blocked_on: 'children', checkpoint: 'chờ review PR #398 (t_3761433c, bomclaw3). Khi thức: đọc review' })))
  assert.ok(inReview(T({ state: 'blocked', blocked_on: 'children', checkpoint: 'Chờ review PR #396 (t_64c6771a, bomclaw3).' })))
  assert.ok(inReview(T({ state: 'blocked', blocked_on: 'children', checkpoint: 'review vòng 2: PR #392, nhánh feat/x đã rebase' })))
  assert.ok(inReview(T({ state: 'blocked', blocked_on: 'children', checkpoint: 'review vòng 2: t_e1e00239 (bomclaw2) cho PR #393 head 9c1a3fe' })))
  assert.equal(prOf(T({ checkpoint: 'chờ review PR #398 (t_3761433c)' }))?.label, 'PR #398')
  assert.equal(laneOf(T({ state: 'blocked', blocked_on: 'children', checkpoint: 'chờ review PR #397; khi thức: merge' })), 'review')
  // No PR named: not a review this board can show.
  assert.ok(!inReview(T({ state: 'blocked', blocked_on: 'children', checkpoint: 'Vòng 1 review (t_856108ed): 1 Critical' })))
  assert.ok(!inReview(T({ state: 'blocked', blocked_on: 'children', checkpoint: 'chờ review của owner' })))
  // A task whose job is reviewing is not waiting on a review.
  assert.ok(!inReview(T({ state: 'working', checkpoint: 'Review PR #389 cho bomclaw2: approve' })))
  assert.ok(!inReview(T({ state: 'working', checkpoint: 'reviewed the plan, coding next' })))
  assert.ok(!inReview(T({ state: 'working' })))
  // …but the lane is Đang làm while an agent runs it: woken from review, it
  // is working on what the review said.
  assert.equal(laneOf(T({ state: 'working', checkpoint: 'review: PR #5' })), 'doing')
  assert.equal(laneOf(T({ state: 'submitted', checkpoint: 'review: PR #5' })), 'review')
  // A server with stage: pr_url set and no stage is a review that ended
  // (changes asked for), whatever the checkpoint still says.
  const url = 'https://github.com/o/r/pull/5'
  assert.ok(!inReview(T({ state: 'submitted', pr_url: url, checkpoint: 'review: PR #5' })))
  assert.equal(laneOf(T({ state: 'submitted', pr_url: url, checkpoint: 'review: PR #5' })), 'ready')
})

check('a card links its PR', () => {
  const url = 'https://github.com/phanngoc/goterm-control/pull/392'
  assert.deepEqual(prOf(T({ pr_url: url })), { label: 'PR #392', url })
  assert.deepEqual(prOf(T({ pr_url: '392' })), { label: 'PR #392' })
  assert.deepEqual(prOf(T({ pr_url: '#392' })), { label: 'PR #392' })
  assert.deepEqual(prOf(T({ checkpoint: `opened ${url} for review` })), { label: 'PR #392', url })
  assert.deepEqual(prOf(T({ result: `merged in ${url}.` })), { label: 'PR #392', url })
  assert.deepEqual(prOf(T({ checkpoint: 'review: PR #12' })), { label: 'PR #12' })
  // A link labelled "PR" opens github only.
  assert.deepEqual(prOf(T({ checkpoint: 'review: https://evil.example/o/r/pull/7' })), { label: 'PR #7' })
  // pr_url wins over whatever the agent wrote.
  assert.equal(prOf(T({ pr_url: url, checkpoint: 'https://github.com/o/r/pull/1' }))?.label, 'PR #392')
  assert.equal(prOf(T({ checkpoint: 'no PR here' })), null)
  // The body is the brief, and names other PRs freely.
  assert.equal(prOf(T({ body: 'see https://github.com/o/r/pull/1' })), null)
})

check('progress counts done over everything not decided against', () => {
  const p = progressOf([
    T({ state: 'completed' }), T({ state: 'completed' }), T({ state: 'working' }),
    T({ state: 'failed' }), T({ state: 'canceled' }), T({ state: 'submitted' }), T({ state: 'blocked' }),
  ])
  assert.deepEqual(p, { done: 2, total: 6, active: 2, failed: 1, dropped: 1 })
  assert.deepEqual(progressOf([]), { done: 0, total: 0, active: 0, failed: 0, dropped: 0 })
})

check('the waiting line says what is waited on', () => {
  const kids = progressOf([T({ state: 'completed' }), T({ state: 'working' }), T({ state: 'submitted' })])
  assert.equal(waitingFor(T({ state: 'blocked', blocked_on: 'children' }), kids), 'chờ 2 ticket con')
  assert.equal(waitingFor(T({ state: 'blocked', blocked_on: 'human' })), 'chờ bạn trả lời')
  assert.equal(waitingFor(T({ state: 'blocked', blocked_on: 'human', question: 'Deploy giờ?' })), 'chờ bạn: Deploy giờ?')
  assert.equal(waitingFor(T({ state: 'input-required' })), 'chờ input')
  assert.equal(waitingFor(T({ state: 'working' })), null)
})

check('the epic tree nests stories and tasks with exact counts', () => {
  n = 0
  const epic = T({ level: 'epic', title: '[Epic] E', state: 'blocked', blocked_on: 'children' })
  const s1 = T({ level: 'story', title: '[Story] S1', parent_id: epic.id, state: 'completed' })
  const s2 = T({ level: 'story', title: '[Story] S2', parent_id: epic.id, state: 'blocked', blocked_on: 'children' })
  const t1 = T({ level: 'task', title: '[Task] a', parent_id: s1.id, state: 'completed' })
  const t2 = T({ level: 'task', title: '[Task] b', parent_id: s2.id, state: 'completed' })
  const t3 = T({ level: 'task', title: '[Task] c', parent_id: s2.id, state: 'working', stage: 'review' })
  const t4 = T({ level: 'task', title: '[Task] d', parent_id: s2.id, state: 'backlog' })
  // The reviews a task hands off are part of that task, not tasks of the epic.
  const rv3 = T({ title: 'Review PR #7', parent_id: t3.id, state: 'completed' })
  const rv4 = T({ level: 'task', title: '[Task] Review PR #8', parent_id: t4.id, state: 'completed' })
  const orphanStory = T({ level: 'story', title: '[Story] old parent', parent_id: 't_gone' })
  const lone = T({ level: 'task', title: '[Task] alone' })
  const plain = T({ title: 'not a ticket' })
  // A plain task that split off a plain task that split off a ticket.
  const top = T({ title: 'goal' })
  const mid = T({ title: 'step', parent_id: top.id })
  const deep = T({ level: 'task', title: '[Task] deep', parent_id: mid.id })
  // The list is newest first, as tasks.list returns it.
  const list = [epic, s1, s2, t1, t2, t3, t4, rv3, rv4, orphanStory, lone, plain, top, mid, deep].reverse()

  const { roots, loose } = buildTree(list)
  assert.deepEqual(roots.map(r => r.task.title), ['goal', '[Story] old parent', '[Epic] E'])
  const e = roots.find(r => r.task.id === epic.id)!
  assert.deepEqual(e.children.map(c => c.task.title), ['[Story] S1', '[Story] S2'], 'children oldest first')
  assert.equal(e.progress!.done, 1); assert.equal(e.progress!.total, 2)
  assert.deepEqual([e.leaves!.done, e.leaves!.total], [2, 4], 'leaves are the tasks under its stories')
  const st2 = e.children[1]
  assert.deepEqual([st2.progress!.done, st2.progress!.total], [1, 3])
  assert.equal(st2.leaves, null, 'a story of tasks needs no second count, reviews under them or not')
  assert.deepEqual(st2.children[1].progress && [st2.children[1].progress.done, st2.children[1].progress.total], [1, 1], 'a task still counts its own sub-tasks')
  assert.equal(roots.find(r => r.task.id === orphanStory.id)!.orphan, true)
  assert.equal(e.orphan, false)
  assert.deepEqual(loose.map(t => t.title), ['[Task] alone'])
  const g = roots.find(r => r.task.id === top.id)!
  assert.equal(g.children[0].children[0].task.title, '[Task] deep')
  // Finished trees go after open ones.
  const done = T({ level: 'epic', title: '[Epic] finished', state: 'completed' })
  assert.equal(buildTree([done, ...list]).roots.at(-1)!.task.title, '[Epic] finished')
})

check('a parent cycle does not hang the tree', () => {
  const a = T({ level: 'story', title: '[Story] a' })
  const b = T({ level: 'task', title: '[Task] b', parent_id: a.id })
  a.parent_id = b.id
  buildTree([a, b])
})

check('the Xong window', () => {
  const now = new Date('2026-12-18T15:00:00')
  const at = (iso: string) => T({ state: 'completed', updated_at: new Date(iso).toISOString() })
  assert.ok(finishedWithin(at('2026-12-18T00:30:00'), 'today', now))
  assert.ok(!finishedWithin(at('2026-12-17T23:30:00'), 'today', now))
  assert.ok(finishedWithin(at('2026-12-12T16:00:00'), '7d', now))
  assert.ok(!finishedWithin(at('2026-12-11T14:00:00'), '7d', now))
  assert.ok(finishedWithin(at('2026-11-20T00:00:00'), '30d', now))
  assert.ok(finishedWithin(at('2020-01-01T00:00:00'), 'all', now))
})

check('the level prefix is dropped where a badge says it', () => {
  assert.equal(stripLevel('[Story] Board'), 'Board')
  assert.equal(stripLevel('  [epic]   Big'), 'Big')
  assert.equal(stripLevel('[Bug] stays'), '[Bug] stays')
})

check('how a task ended, in words', () => {
  const closed = howItEnded(T({ state: 'canceled',
    result: 'closed by bomclaw2: done: review đã đăng trên PR #388\nmore: line' }))
  assert.deepEqual([closed?.kind, closed?.by], ['closed', 'bomclaw2'])
  assert.equal(closed?.reason, 'done: review đã đăng trên PR #388')
  const closedLast = howItEnded(T({ state: 'canceled', result: 'partial work\nclosed by bomclaw: duplicate of t_9' }))
  assert.deepEqual([closedLast?.kind, closedLast?.by, closedLast?.reason], ['closed', 'bomclaw', 'duplicate of t_9'])
  assert.deepEqual(howItEnded(T({ state: 'canceled', canceled_by: 'ngoc' }))?.kind, 'canceled')
  const old = howItEnded(T({ state: 'canceled', canceled_by: 'trước v43' }))
  assert.deepEqual([old?.kind, old?.by], ['canceled', ''])
  const down = howItEnded(T({ state: 'canceled', canceled_by: 'ngoc', canceled_with: 't_p' }))
  assert.deepEqual([down?.kind, down?.parent], ['canceled-with', 't_p'])
  const agent = howItEnded(T({ state: 'canceled', claimed_by: 'bomclaw3' }), [
    { id: 1, task_id: 'x', agent_id: 'bomclaw3', from_state: 'working', to_state: 'canceled', note: '', created_at: 'now' },
  ])
  assert.deepEqual([agent?.kind, agent?.by], ['agent', 'bomclaw3'])
  assert.equal(howItEnded(T({ state: 'failed' }))?.kind, 'failed')
  assert.equal(howItEnded(T({ state: 'completed' })), null)
})

console.log(`board: ${checks} checks passed`)
