// A line diff, for comparing a page with an earlier version of itself — the
// "what changed in the plan since yesterday" question Confluence's compare
// view answers. Longest common subsequence over lines: plain, exact, and fast
// enough for the pages a wiki holds (a few thousand lines).

export type DiffLine = { op: ' ' | '+' | '-'; text: string }

/** MAX_CELLS bounds the table: 4M cells is ~16 MB of Uint32 and well under a
 *  second. A pair of pages past it is compared as "too long" rather than
 *  freezing the tab. */
const MAX_CELLS = 4_000_000

export function diffLines(before: string, after: string): DiffLine[] | null {
  const a = before.split('\n')
  const b = after.split('\n')
  // Common head and tail cost nothing to match and shrink the table.
  let head = 0
  while (head < a.length && head < b.length && a[head] === b[head]) head++
  let tail = 0
  while (tail < a.length - head && tail < b.length - head && a[a.length - 1 - tail] === b[b.length - 1 - tail]) tail++
  const A = a.slice(head, a.length - tail)
  const B = b.slice(head, b.length - tail)
  const n = A.length, m = B.length
  if ((n + 1) * (m + 1) > MAX_CELLS) return null

  // lcs[i][j] = length of the LCS of A[i:] and B[j:].
  const w = m + 1
  const lcs = new Uint32Array((n + 1) * w)
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) {
      lcs[i * w + j] = A[i] === B[j] ? lcs[(i + 1) * w + j + 1] + 1 : Math.max(lcs[(i + 1) * w + j], lcs[i * w + j + 1])
    }
  }
  const out: DiffLine[] = a.slice(0, head).map(text => ({ op: ' ', text }))
  let i = 0, j = 0
  while (i < n && j < m) {
    if (A[i] === B[j]) { out.push({ op: ' ', text: A[i] }); i++; j++ }
    else if (lcs[(i + 1) * w + j] >= lcs[i * w + j + 1]) { out.push({ op: '-', text: A[i] }); i++ }
    else { out.push({ op: '+', text: B[j] }); j++ }
  }
  while (i < n) out.push({ op: '-', text: A[i++] })
  while (j < m) out.push({ op: '+', text: B[j++] })
  for (const text of a.slice(a.length - tail)) out.push({ op: ' ', text })
  return out
}

/** Hunks keep the changed lines and a few around each, folding the long
 *  unchanged stretches between them, as a code review does. */
export type Hunk = { lines: DiffLine[] } | { skipped: number }

export function hunks(lines: DiffLine[], context = 3): Hunk[] {
  const keep = new Uint8Array(lines.length)
  lines.forEach((l, i) => {
    if (l.op === ' ') return
    for (let k = Math.max(0, i - context); k <= Math.min(lines.length - 1, i + context); k++) keep[k] = 1
  })
  const out: Hunk[] = []
  let run: DiffLine[] = []
  let skipped = 0
  lines.forEach((l, i) => {
    if (keep[i]) {
      if (skipped) { out.push({ skipped }); skipped = 0 }
      run.push(l)
    } else {
      if (run.length) { out.push({ lines: run }); run = [] }
      skipped++
    }
  })
  if (run.length) out.push({ lines: run })
  if (skipped) out.push({ skipped })
  return out
}
