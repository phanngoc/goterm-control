// Payload decoding, moved here from the old TraceExplorer.
//
// A tool's payload reaches the page as a JSON *string*, so rendering it raw
// shows the escapes rather than the content: `&&` arrives as &&, quotes as \",
// and a heredoc as one line of literal \n. Parsing it back is most of the
// readability win; lifting the one field that matters out of the wrapper is
// the rest — for a Bash span that field is the command someone actually ran.
import type { RunNode } from '../types'

export const PRIMARY_FIELD: Record<string, string> = {
  Bash: 'command',
  PowerShell: 'command',
  run_shell: 'command',
  Read: 'file_path',
  Write: 'file_path',
  Edit: 'file_path',
  MultiEdit: 'file_path',
  NotebookEdit: 'notebook_path',
  Grep: 'pattern',
  Glob: 'pattern',
  WebFetch: 'url',
  browse_url: 'url',
  browser_navigate: 'url',
  Task: 'prompt',
  Agent: 'prompt',
}

// Tried in order when the span name is not one we know — the shapes above
// cover the tools that actually appear, and this catches the rest.
export const FALLBACK_FIELDS = [
  'command', 'script', 'prompt', 'file_path', 'pattern', 'url', 'query',
  // Result-side shapes. PRIMARY_FIELD names the field a *call* is about, so the
  // output payload is matched by these instead.
  'stdout', 'output', 'result', 'content', 'text',
]

export type Decoded = { primary?: { key: string; text: string }; rest: [string, unknown][] }

export function tryParse(body: string): unknown {
  try { return JSON.parse(body) } catch { return undefined }
}

export function decodePayload(body: string, name?: string): Decoded | null {
  const parsed = tryParse(body)
  if (parsed === undefined || parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) return null
  return decodeObject(parsed as Record<string, unknown>, name)
}

export function decodeObject(obj: Record<string, unknown>, name?: string): Decoded {
  const wanted = (name && PRIMARY_FIELD[name]) || FALLBACK_FIELDS.find(f => typeof obj[f] === 'string')
  let primary: Decoded['primary']
  if (wanted && typeof obj[wanted] === 'string') primary = { key: wanted, text: obj[wanted] as string }
  return { primary, rest: Object.entries(obj).filter(([k]) => k !== primary?.key) }
}

/** Pulls `"key":"value"` out of a JSON string that was cut off mid-way (the
 *  list previews are 300 chars), so a collapsed Bash row can still say what
 *  it ran. Returns undefined when the key is not there. */
function lenientField(body: string, key: string): string | undefined {
  const m = new RegExp('"' + key + '"\\s*:\\s*"((?:[^"\\\\]|\\\\.)*)').exec(body)
  if (!m) return undefined
  const raw = m[1]
  try { return JSON.parse('"' + raw + '"') } catch {
    // Cut inside an escape: drop a dangling backslash and retry once.
    try { return JSON.parse('"' + raw.replace(/\\$/, '') + '"') } catch { return raw }
  }
}

// summarise is the one line a collapsed span gets. Without it a trace of twelve
// Bash calls renders as twelve rows saying "Bash", which tells you something ran
// but never what.
//
// description wins when the caller supplied one: it is a human summary of the
// command's intent. Otherwise the command itself, flattened, because a
// heredoc's newlines would otherwise break the row. `body` is the full input
// when we have it, else the 300-char preview.
export function summarise(run: Pick<RunNode, 'name' | 'input_preview'>, body?: string): string | null {
  const src = body ?? run.input_preview
  if (!src) return null
  let text: string | undefined
  const d = decodePayload(src, run.name)
  if (d) {
    const desc = d.rest.find(([k]) => k === 'description')?.[1]
    text = typeof desc === 'string' && desc.trim() ? desc : d.primary?.text
  } else if (src.trimStart().startsWith('{')) {
    const key = PRIMARY_FIELD[run.name]
    text = lenientField(src, 'description') || (key ? lenientField(src, key) : undefined)
      || FALLBACK_FIELDS.map(f => lenientField(src, f)).find(Boolean)
  }
  if (!text) return null
  const flat = text.replace(/\s+/g, ' ').trim()
  return flat || null
}

export type DiffLine = { kind: ' ' | '-' | '+'; text: string }

/** A deliberately simple line diff for Edit inputs: common head and tail are
 *  context, everything between is shown as removed then added. */
export function lineDiff(a: string, b: string): DiffLine[] {
  const x = a.split('\n'), y = b.split('\n')
  let s = 0
  while (s < x.length && s < y.length && x[s] === y[s]) s++
  let ex = x.length, ey = y.length
  while (ex > s && ey > s && x[ex - 1] === y[ey - 1]) { ex--; ey-- }
  const out: DiffLine[] = []
  const ctx = 2
  for (let i = Math.max(0, s - ctx); i < s; i++) out.push({ kind: ' ', text: x[i] })
  for (let i = s; i < ex; i++) out.push({ kind: '-', text: x[i] })
  for (let i = s; i < ey; i++) out.push({ kind: '+', text: y[i] })
  for (let i = ex; i < Math.min(x.length, ex + ctx); i++) out.push({ kind: ' ', text: x[i] })
  return out
}
