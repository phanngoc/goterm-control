// Pure helpers behind the tree, timeline and log views: building the visible
// tree out of the flat run list, level filtering, collapse, aggregates, search
// and the timeline axis. No React in here, so it can be tested on its own.
import type { Level, RunNode } from '../types'
import { effLevel, LEVEL_RANK } from './style'

export interface TNode {
  run: RunNode
  level: Level
  children: TNode[]
  parent?: TNode
  /** depth among the *visible* nodes — differs from run.depth once a level
   *  filter has promoted children */
  depth: number
}

export interface Tree { roots: TNode[]; byId: Map<string, TNode>; order: TNode[] }

/** buildTree links runs by parent_run_id. A run below minLevel is hidden and
 *  its children are PROMOTED to its parent — a branch is never dropped, since
 *  the slow tool under a DEBUG phase is exactly what you came to see. A run
 *  whose parent is not in the list becomes a root. */
export function buildTree(runs: RunNode[], minLevel: Level): Tree {
  const ids = new Set(runs.map(r => r.id))
  const kids = new Map<string, RunNode[]>()
  const tops: RunNode[] = []
  for (const r of runs) {
    if (r.parent_run_id && ids.has(r.parent_run_id) && r.parent_run_id !== r.id) {
      const l = kids.get(r.parent_run_id)
      l ? l.push(r) : kids.set(r.parent_run_id, [r])
    } else tops.push(r)
  }
  const min = LEVEL_RANK[minLevel]
  const byId = new Map<string, TNode>()
  const order: TNode[] = []
  const seen = new Set<string>() // a cycle in bad data must not hang the page

  function place(r: RunNode, into: TNode[], parent: TNode | undefined, depth: number) {
    if (seen.has(r.id)) return
    seen.add(r.id)
    const level = effLevel(r)
    if (LEVEL_RANK[level] < min) {
      for (const c of kids.get(r.id) ?? []) place(c, into, parent, depth)
      return
    }
    const n: TNode = { run: r, level, children: [], parent, depth }
    byId.set(r.id, n)
    order.push(n)
    into.push(n)
    for (const c of kids.get(r.id) ?? []) place(c, n.children, n, depth + 1)
  }
  const roots: TNode[] = []
  for (const r of tops) place(r, roots, undefined, 0)
  return { roots, byId, order }
}

export interface Row {
  node: TNode
  depth: number
  hasChildren: boolean
  expanded: boolean
}

/** flatten lists the rows a tree shows: a collapsed node keeps itself but
 *  hides everything under it. forceOpen overrides collapse (used so a search
 *  match is never hidden inside a collapsed branch). */
export function flatten(roots: TNode[], collapsed: Set<string>, forceOpen?: Set<string>): Row[] {
  const out: Row[] = []
  const walk = (n: TNode) => {
    const has = n.children.length > 0
    const expanded = has && (!collapsed.has(n.run.id) || !!forceOpen?.has(n.run.id))
    out.push({ node: n, depth: n.depth, hasChildren: has, expanded })
    if (expanded) n.children.forEach(walk)
  }
  roots.forEach(walk)
  return out
}

/** Ids of every node that has children — "collapse all" collapses these. */
export function collapsibleIds(tree: Tree): string[] {
  return tree.order.filter(n => n.children.length > 0).map(n => n.run.id)
}

export interface SubtreeStats { count: number; errors: number; tools: number; maxLevel: Level }

/** Counts over a node and everything under it in the visible tree. */
export function subtreeStats(n: TNode): SubtreeStats {
  let count = 0, errors = 0, tools = 0
  let max: Level = 'DEBUG'
  const walk = (x: TNode) => {
    count++
    if (x.run.status === 'error' || x.level === 'ERROR') errors++
    if (x.run.run_type === 'tool') tools++
    if (LEVEL_RANK[x.level] > LEVEL_RANK[max]) max = x.level
    x.children.forEach(walk)
  }
  walk(n)
  return { count, errors, tools, maxLevel: max }
}

export function runStart(r: RunNode): number { return new Date(r.started_at).getTime() }

/** A run's own duration; a pending run is still going, so it runs to `now`. */
export function runDuration(r: RunNode, now: number): number {
  if (r.status === 'pending' && !r.ended_at) return Math.max(0, now - runStart(r))
  return r.duration_ms > 0 ? r.duration_ms : 0
}

export interface Bounds { t0: number; total: number }

export function traceBounds(runs: RunNode[], now: number): Bounds {
  if (runs.length === 0) return { t0: 0, total: 1 }
  let t0 = Infinity, t1 = -Infinity
  for (const r of runs) {
    const s = runStart(r)
    if (Number.isNaN(s)) continue
    t0 = Math.min(t0, s)
    t1 = Math.max(t1, s + runDuration(r, now))
  }
  if (!Number.isFinite(t0)) return { t0: 0, total: 1 }
  return { t0, total: Math.max(t1 - t0, 1) }
}

export interface Totals { ms: number; cost: number; rootId?: string; soleChildId?: string }

/** emphasised: a row that takes >= 75% of the trace's duration or cost. The
 *  root trivially does, and a sole top-level child is just the root's other
 *  half, so neither is highlighted — it would mark the whole tree. */
export function isEmphasised(n: TNode, t: Totals, now: number): boolean {
  if (n.run.id === t.rootId || n.run.id === t.soleChildId) return false
  const d = t.ms > 0 ? runDuration(n.run, now) / t.ms : 0
  const c = t.cost > 0 ? (n.run.subtree_cost_usd ?? n.run.cost_usd ?? 0) / t.cost : 0
  return d >= 0.75 || c >= 0.75
}

export function totalsOf(tree: Tree, ms: number, cost: number): Totals {
  const root = tree.roots[0]
  const sole = root && tree.roots.length === 1 && root.children.length === 1 ? root.children[0] : undefined
  return { ms, cost, rootId: root?.run.id, soleChildId: sole?.run.id }
}

/** Search over name, run_type, id and the IO previews (Langfuse stops at name
 *  and id). Case-insensitive; an empty query matches nothing. */
export function matchRuns(runs: RunNode[], q: string): Set<string> {
  const needle = q.trim().toLowerCase()
  const out = new Set<string>()
  if (!needle) return out
  for (const r of runs) {
    if ([r.name, r.run_type, r.id, r.input_preview, r.output_preview, r.model]
      .some(f => f && f.toLowerCase().includes(needle))) out.add(r.id)
  }
  return out
}

/** Every ancestor of the given ids in the visible tree. */
export function ancestorsOf(tree: Tree, ids: Set<string>): Set<string> {
  const out = new Set<string>()
  for (const id of ids) {
    let p = tree.byId.get(id)?.parent
    while (p && !out.has(p.run.id)) { out.add(p.run.id); p = p.parent }
  }
  return out
}

// ---- timeline axis -------------------------------------------------------

export const NICE_STEPS_MS = [
  1, 2, 5, 10, 20, 25, 50, 100, 200, 250, 500,
  1000, 2000, 5000, 10_000, 15_000, 30_000,
  60_000, 120_000, 300_000, 600_000, 900_000, 1_800_000,
  3_600_000, 7_200_000, 10_800_000, 21_600_000, 43_200_000, 86_400_000,
]

/** The smallest "nice" step that keeps ticks at least minPx apart. */
export function niceStep(spanMs: number, widthPx: number, minPx = 56): number {
  const perPx = spanMs / Math.max(widthPx, 1)
  const want = perPx * minPx
  return NICE_STEPS_MS.find(s => s >= want) ?? NICE_STEPS_MS[NICE_STEPS_MS.length - 1]
}

/** Tick positions (ms from trace start) inside [start, start+span]. */
export function niceTicks(start: number, span: number, widthPx: number, minPx = 56): number[] {
  const step = niceStep(span, widthPx, minPx)
  const out: number[] = []
  for (let t = Math.ceil(start / step) * step; t <= start + span; t += step) out.push(t)
  return out
}

/** Zoom the window [start, start+span] by `factor` (<1 zooms in) keeping the
 *  point at fraction `anchor` (0..1) of the window fixed. Clamped to the trace. */
export function zoomWindow(start: number, span: number, total: number, factor: number, anchor: number) {
  const minSpan = Math.min(total, Math.max(1, total / 5000))
  const next = Math.min(total, Math.max(minSpan, span * factor))
  const at = start + span * anchor
  return clampWindow(at - next * anchor, next, total)
}

export function clampWindow(start: number, span: number, total: number) {
  return { start: Math.max(0, Math.min(start, total - span)), span }
}
