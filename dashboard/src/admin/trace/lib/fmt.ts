export function usd(n: number | undefined): string {
  if (!n) return '$0'
  if (n < 0.001) return '<$0.001'
  return '$' + n.toFixed(n < 1 ? 3 : n < 100 ? 2 : 0)
}

/** Wall-clock time with millisecond precision. */
export function clockMs(iso?: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  const p = (n: number, w = 2) => String(n).padStart(w, '0')
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}.${p(d.getMilliseconds(), 3)}`
}

export function dateTime(iso?: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  return d.toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit' })
}

/** Duration with enough precision for a timeline axis: 0 is "0", not "—". */
export function dur(n: number): string {
  if (n <= 0) return '0'
  if (n < 1000) return `${Math.round(n)}ms`
  if (n < 60_000) return `${+(n / 1000).toFixed(n < 10_000 ? 2 : 1)}s`
  if (n < 3_600_000) {
    const m = Math.floor(n / 60_000), s = Math.round((n % 60_000) / 1000)
    return s ? `${m}m ${s}s` : `${m}m`
  }
  const h = Math.floor(n / 3_600_000), m = Math.round((n % 3_600_000) / 60_000)
  return m ? `${h}h ${m}m` : `${h}h`
}

export function pct(n: number): string { return `${Math.round(n * 100)}%` }

export function minutes(msGap: number): string {
  const m = Math.round(msGap / 60_000)
  if (m < 60) return `${m} phút`
  const h = Math.floor(m / 60), r = m % 60
  return r ? `${h} giờ ${r} phút` : `${h} giờ`
}
