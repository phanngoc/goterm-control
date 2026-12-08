import { useCallback, useEffect, useReducer, useRef } from 'react'
import type { RunIO, TracesIOResult } from '../types'

type Call = (method: string, params?: any) => Promise<any>

/** Per-trace cache of run payloads. Requests are batched (≤20 ids per
 *  traces.io call) so hovering through a tree does not fire one call per row;
 *  ids already cached or in flight are skipped unless `fresh` is set (a
 *  pending run's IO changes). Use one instance per open trace. */
export function useTraceIO(call: Call) {
  const cache = useRef(new Map<string, RunIO>())
  const failed = useRef(new Map<string, string>())
  const inflight = useRef(new Set<string>())
  const queue = useRef(new Set<string>())
  const timer = useRef<number | undefined>(undefined)
  const alive = useRef(true)
  const [version, bump] = useReducer((n: number) => n + 1, 0)

  useEffect(() => { alive.current = true; return () => { alive.current = false; window.clearTimeout(timer.current) } }, [])

  const flush = useCallback(async () => {
    timer.current = undefined
    const ids = [...queue.current]
    queue.current.clear()
    for (let i = 0; i < ids.length; i += 20) {
      const batch = ids.slice(i, i + 20)
      batch.forEach(id => inflight.current.add(id))
      try {
        const res: TracesIOResult = (await call('traces.io', { run_ids: batch })) || {}
        for (const id of batch) {
          if (res[id]) { cache.current.set(id, res[id]); failed.current.delete(id) }
          else cache.current.set(id, { inputs: '', outputs: '', input_len: 0, output_len: 0, truncated: false })
        }
      } catch (e: any) {
        for (const id of batch) failed.current.set(id, String(e?.message ?? e))
      }
      batch.forEach(id => inflight.current.delete(id))
      if (alive.current) bump()
    }
  }, [call])

  const request = useCallback((ids: string[], fresh = false) => {
    let any = false
    for (const id of ids) {
      if (inflight.current.has(id) || queue.current.has(id)) continue
      if (!fresh && (cache.current.has(id) || failed.current.has(id))) continue
      queue.current.add(id)
      any = true
    }
    if (any && timer.current === undefined) timer.current = window.setTimeout(flush, 40)
  }, [flush])

  const get = useCallback((id: string) => cache.current.get(id), [])
  const error = useCallback((id: string) => failed.current.get(id), [])
  const retry = useCallback((id: string) => { failed.current.delete(id); request([id]); bump() }, [request])

  // `version` is returned so consumers re-render when the cache changes.
  return { get, request, error, retry, version }
}

export type TraceIO = ReturnType<typeof useTraceIO>
