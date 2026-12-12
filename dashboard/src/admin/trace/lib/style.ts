import { runColor } from '../../format'
import type { Level, RunNode } from '../types'

const EXTRA: Record<string, { dot: string; bar: string; text: string; chip: string }> = {
  generation: { dot: 'bg-cyan-400', bar: 'bg-cyan-500', text: 'text-cyan-300', chip: 'bg-cyan-500/15 text-cyan-300 ring-cyan-500/30' },
  event: { dot: 'bg-rose-400', bar: 'bg-rose-400', text: 'text-rose-300', chip: 'bg-rose-500/15 text-rose-300 ring-rose-500/30' },
}

/** One hue per run_type: format.ts has the old ones, generation and event are new. */
export function typeStyle(type: string) {
  const e = EXTRA[type]
  if (e) return e
  const c = runColor(type)
  return { dot: c.bar, ...c }
}

export const LEVEL_RANK: Record<Level, number> = { DEBUG: 0, DEFAULT: 1, WARNING: 2, ERROR: 3 }
export const LEVELS: Level[] = ['DEBUG', 'DEFAULT', 'WARNING', 'ERROR']

/** Old traces have no level: DEFAULT, or ERROR when the run failed. */
export function effLevel(r: { level?: string; status?: string }): Level {
  const l = r.level as Level | undefined
  if (l && l in LEVEL_RANK) return l
  return r.status === 'error' ? 'ERROR' : 'DEFAULT'
}

export const LEVEL_CHIP: Record<Level, string> = {
  DEBUG: 'bg-gray-500/15 text-gray-400 ring-gray-500/30',
  DEFAULT: 'bg-gray-500/15 text-gray-400 ring-gray-500/30',
  WARNING: 'bg-amber-500/15 text-amber-300 ring-amber-500/30',
  ERROR: 'bg-red-500/15 text-red-300 ring-red-500/30',
}

export const STATUS_DOT: Record<string, string> = {
  error: 'bg-red-400',
  pending: 'bg-amber-400 animate-pulse',
  success: 'bg-emerald-400',
}

export function runLevel(r: RunNode): Level { return effLevel(r) }

export const FOCUS = 'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-indigo-500/70'
