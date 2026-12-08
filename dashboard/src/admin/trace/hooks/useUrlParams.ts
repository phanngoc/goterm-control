import { useCallback } from 'react'

/** ?trace=&obs=&view=&tab= — kept with replaceState so moving around a trace
 *  is not history spam, while a copied address still opens the same place. */
export function readParam(key: string): string {
  try { return new URLSearchParams(window.location.search).get(key) ?? '' } catch { return '' }
}

export function writeParams(p: Record<string, string | null | undefined>) {
  try {
    const q = new URLSearchParams(window.location.search)
    for (const [k, v] of Object.entries(p)) { if (v) q.set(k, v); else q.delete(k) }
    const s = q.toString()
    history.replaceState(history.state, '', window.location.pathname + (s ? '?' + s : '') + window.location.hash)
  } catch { /* no history API */ }
}

export function useWriteParams() {
  return useCallback(writeParams, [])
}
