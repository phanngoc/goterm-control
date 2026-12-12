import { useState, type ReactNode } from 'react'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import type { RunIO, RunNode } from './types'
import { decodeObject, decodePayload, lineDiff, tryParse } from './lib/payload'
import { FOCUS } from './lib/style'

const HUGE = 200_000   // above this we never try to parse or lay out the payload
const HEAD = 20_000    // ...and show just this much
const FOLD = 500       // strings longer than this are folded
const PROMPT_LINES = 40

export function CopyButton({ text, label = 'copy' }: { text: string; label?: string }) {
  const [done, setDone] = useState(false)
  return (
    <button
      type="button"
      onClick={() => {
        void navigator.clipboard?.writeText(text).then(
          () => { setDone(true); setTimeout(() => setDone(false), 1200) },
          () => {},
        )
      }}
      className={`text-[12px] px-1.5 py-0.5 rounded ring-1 ring-gray-700 text-gray-400 hover:text-gray-200 hover:bg-gray-800 ${FOCUS}`}
      title="Copy"
    >
      {done ? 'copied' : label}
    </button>
  )
}

function Label({ children, right }: { children: ReactNode; right?: ReactNode }) {
  return (
    <div className="flex items-center gap-2 mb-1">
      <span className="text-[12px] uppercase tracking-wider text-gray-600">{children}</span>
      {right}
    </div>
  )
}

const PRE = 'text-xs bg-gray-950 rounded p-2 ring-1 ring-gray-800 whitespace-pre-wrap break-words overflow-y-auto font-mono'

/** A long string, folded to its head with a "… +N ký tự" button. */
function Folded({ text, className = '' }: { text: string; className?: string }) {
  const [open, setOpen] = useState(false)
  if (text.length <= FOLD || open) {
    return <span className={`whitespace-pre-wrap break-words ${className}`}>{text}</span>
  }
  return (
    <span className={`whitespace-pre-wrap break-words ${className}`}>
      {text.slice(0, FOLD)}
      <button type="button" onClick={() => setOpen(true)} className={`ml-1 text-indigo-400 hover:underline ${FOCUS}`}>
        … +{text.length - FOLD} ký tự
      </button>
    </span>
  )
}

/** Lines collapsed after `max`, with an expand button (llm / chain prompts). */
function Collapsible({ text, max = PROMPT_LINES }: { text: string; max?: number }) {
  const [open, setOpen] = useState(false)
  const lines = text.split('\n')
  const cut = !open && lines.length > max
  return (
    <div>
      <pre className={`${PRE} text-gray-300 ${open ? 'max-h-[70vh]' : ''}`}>{cut ? lines.slice(0, max).join('\n') : text}</pre>
      {lines.length > max && (
        <button type="button" onClick={() => setOpen(o => !o)} className={`mt-1 text-[12px] text-indigo-400 hover:underline ${FOCUS}`}>
          {open ? 'Thu gọn' : `Xem hết (+${lines.length - max} dòng)`}
        </button>
      )}
    </div>
  )
}

export function JsonView({ value, open = 2 }: { value: unknown; open?: number }) {
  return <div className="text-xs font-mono text-gray-300 bg-gray-950 rounded p-2 ring-1 ring-gray-800 overflow-x-auto"><JsonNode v={value} depth={0} open={open} /></div>
}

function JsonNode({ k, v, depth, open }: { k?: string; v: unknown; depth: number; open: number }) {
  const [shown, setShown] = useState(depth < open)
  const key = k !== undefined && <span className="text-indigo-300/80">{k}<span className="text-gray-600">: </span></span>
  if (v === null || typeof v !== 'object') {
    const cls = typeof v === 'string' ? 'text-emerald-200/90' : typeof v === 'number' ? 'text-amber-200' : 'text-violet-300'
    return (
      <div className="pl-3">{key}
        {typeof v === 'string' ? <Folded text={v} className={cls} /> : <span className={cls}>{String(v)}</span>}
      </div>
    )
  }
  const entries: [string, unknown][] = Array.isArray(v) ? v.map((x, i) => [String(i), x]) : Object.entries(v as object)
  const br = Array.isArray(v) ? ['[', ']'] : ['{', '}']
  return (
    <div className="pl-3">
      <button type="button" onClick={() => setShown(s => !s)} className={`text-left hover:text-white ${FOCUS}`} aria-expanded={shown}>
        <span className="text-gray-500 inline-block w-3">{shown ? '▾' : '▸'}</span>{key}
        <span className="text-gray-500">{br[0]}{!shown && ` ${entries.length} ${Array.isArray(v) ? 'mục' : 'khoá'} `}{!shown && br[1]}</span>
      </button>
      {shown && (
        <>
          {entries.map(([ek, ev]) => <JsonNode key={ek} k={Array.isArray(v) ? undefined : ek} v={ev} depth={depth + 1} open={open} />)}
          <div className="text-gray-500 pl-3">{br[1]}</div>
        </>
      )}
    </div>
  )
}

export function Diff({ oldText, newText, path }: { oldText: string; newText: string; path?: string }) {
  const lines = lineDiff(oldText, newText)
  return (
    <div className="rounded ring-1 ring-gray-800 bg-gray-950 overflow-hidden">
      {path && <div className="px-2 py-1 text-[12px] font-mono text-gray-500 border-b border-gray-800">{path}</div>}
      <pre className="text-xs font-mono overflow-x-auto max-h-96 overflow-y-auto">
        {lines.map((l, i) => (
          <div key={i} className={l.kind === '-' ? 'bg-red-500/15 text-red-200' : l.kind === '+' ? 'bg-emerald-500/15 text-emerald-200' : 'text-gray-500'}>
            <span className="select-none inline-block w-5 text-center opacity-70">{l.kind === ' ' ? '' : l.kind}</span>{l.text || ' '}
          </div>
        ))}
      </pre>
    </div>
  )
}

/** A tool call or result: the primary field lifted out with a copy button and
 *  everything else one line each, as the old viewer did. */
function ObjectPayload({ obj, name }: { obj: Record<string, unknown>; name?: string }) {
  const d = decodeObject(obj, name)
  const edits: { old_string: string; new_string: string }[] | null =
    typeof obj.old_string === 'string' && typeof obj.new_string === 'string'
      ? [{ old_string: obj.old_string, new_string: obj.new_string }]
      : Array.isArray(obj.edits) && obj.edits.every(e => e && typeof e.old_string === 'string' && typeof e.new_string === 'string')
        ? (obj.edits as any[]) : null
  const isEdit = (name === 'Edit' || name === 'MultiEdit') && edits && edits.length > 0
  const rest = isEdit ? d.rest.filter(([k]) => k !== 'old_string' && k !== 'new_string' && k !== 'edits') : d.rest
  return (
    <div className="space-y-1.5">
      {d.primary && (
        <div>
          <div className="flex items-center gap-2 mb-1">
            <span className="text-[12px] font-mono text-gray-500">{d.primary.key}</span>
            <CopyButton text={d.primary.text} />
          </div>
          {isEdit
            ? null
            : <pre className={`${PRE} text-gray-200 max-h-80`}>{d.primary.text}</pre>}
        </div>
      )}
      {isEdit && (
        <div className="space-y-2">
          {edits!.map((e, i) => <Diff key={i} oldText={e.old_string} newText={e.new_string} path={i === 0 ? String(d.primary?.text ?? '') : undefined} />)}
        </div>
      )}
      {rest.length > 0 && (
        <dl className="space-y-0.5">
          {rest.map(([k, v]) => (
            <div key={k} className="flex gap-2 text-[12px]">
              <dt className="font-mono text-gray-600 shrink-0">{k}</dt>
              <dd className="text-gray-400 break-words min-w-0">
                {typeof v === 'string' ? <Folded text={v} /> : <Folded text={JSON.stringify(v)} />}
              </dd>
            </div>
          ))}
        </dl>
      )}
    </div>
  )
}

interface Block { type: string; text?: string; thinking?: string; len?: number; name?: string; input?: unknown }

function asBlocks(parsed: unknown): Block[] | null {
  const isBlock = (b: any) => b && typeof b === 'object' && typeof b.type === 'string'
  if (Array.isArray(parsed) && parsed.length && parsed.every(isBlock)) return parsed as Block[]
  if (parsed && typeof parsed === 'object') {
    const o = parsed as Record<string, any>
    if (Array.isArray(o.content) && o.content.length && o.content.every(isBlock)) return o.content
    const out: Block[] = []
    if (typeof o.thinking === 'string' && o.thinking) out.push({ type: 'thinking', thinking: o.thinking, len: typeof o.thinking_len === 'number' ? o.thinking_len : undefined })
    if (typeof o.text === 'string' && o.text) out.push({ type: 'text', text: o.text })
    if (typeof o.stop_reason === 'string' && o.stop_reason && out.length) out.push({ type: 'stop', text: o.stop_reason })
    if (typeof o.content === 'string' && o.content) out.push({ type: 'text', text: o.content })
    for (const key of ['tool_uses', 'tool_calls', 'tools']) {
      if (Array.isArray(o[key])) for (const t of o[key]) if (t && typeof t === 'object') out.push({ type: 'tool_use', name: t.name, input: t.input ?? t.arguments })
    }
    if (out.length) return out
  }
  return null
}

function Markdown({ text }: { text: string }) {
  return <div className="prose prose-invert prose-sm max-w-none"><ReactMarkdown remarkPlugins={[remarkGfm]}>{text}</ReactMarkdown></div>
}

/** A generation's answer as a chat message: thinking collapsed, text as
 *  markdown, each tool call as a line with its primary field. */
function ChatOutput({ body }: { body: string }) {
  const parsed = tryParse(body)
  const blocks = parsed === undefined ? null : asBlocks(parsed)
  if (!blocks) {
    if (parsed !== undefined && typeof parsed === 'object') return <JsonView value={parsed} />
    return <div className="rounded-lg bg-gray-900 ring-1 ring-gray-800 p-3"><Markdown text={typeof parsed === 'string' ? parsed : body} /></div>
  }
  return (
    <div className="space-y-2">
      {blocks.map((b, i) => {
        if (b.type === 'thinking' || b.type === 'redacted_thinking') {
          const t = b.thinking ?? ''
          return (
            <details key={i} className="rounded bg-gray-900/60 ring-1 ring-gray-800 px-2 py-1">
              <summary className={`cursor-pointer text-[12px] text-gray-500 ${FOCUS}`}>thinking ({(b.len ?? t.length).toLocaleString()} ký tự, đã gập{b.len && b.len > t.length ? ', hiện bản xem trước' : ''})</summary>
              <pre className="mt-1 text-xs text-gray-400 whitespace-pre-wrap break-words font-sans max-h-80 overflow-y-auto">{t}</pre>
            </details>
          )
        }
        if (b.type === 'stop') return <div key={i} className="text-[12px] text-gray-600">stop_reason: <span className="font-mono">{b.text}</span></div>
        if (b.type === 'text') return <div key={i} className="rounded-lg bg-gray-900 ring-1 ring-gray-800 p-3"><Markdown text={b.text ?? ''} /></div>
        if (b.type === 'tool_use') {
          const inp = b.input && typeof b.input === 'object' ? decodeObject(b.input as Record<string, unknown>, b.name) : null
          const text = inp?.primary?.text ?? (b.input !== undefined ? JSON.stringify(b.input) : '')
          return (
            <div key={i} className="flex items-start gap-2 text-xs rounded bg-emerald-500/5 ring-1 ring-emerald-500/20 px-2 py-1">
              <span className="font-mono text-emerald-300 shrink-0">{b.name ?? 'tool'}</span>
              <span className="font-mono text-gray-400 break-all min-w-0 flex-1 line-clamp-3">{text}</span>
              {text && <CopyButton text={text} />}
            </div>
          )
        }
        return <JsonView key={i} value={b} open={1} />
      })}
    </div>
  )
}

function download(name: string, text: string) {
  const url = URL.createObjectURL(new Blob([text], { type: 'text/plain;charset=utf-8' }))
  const a = document.createElement('a')
  a.href = url; a.download = name; a.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

/** One side (input or output) of a run. */
export function Payload({ label, body, run, side }: { label: string; body: string; run: RunNode; side: 'in' | 'out' }) {
  if (!body) return null
  const save = (
    <button type="button" onClick={() => download(`${run.id}-${side === 'in' ? 'input' : 'output'}.txt`, body)}
      className={`text-[12px] px-1.5 py-0.5 rounded ring-1 ring-gray-700 text-gray-400 hover:text-gray-200 ${FOCUS}`}>Tải về</button>
  )
  if (body.length > HUGE) {
    return (
      <section>
        <Label right={<>{save}<span className="text-[12px] text-gray-600">{(body.length / 1024).toFixed(0)} KB, hiện 20 KB đầu</span></>}>{label}</Label>
        <pre className={`${PRE} text-gray-300 max-h-80`}>{body.slice(0, HEAD)}{'\n… +'}{(body.length - HEAD).toLocaleString()} ký tự</pre>
      </section>
    )
  }
  const t = run.run_type
  const parsed = tryParse(body)
  let view: ReactNode
  if (t === 'generation' && side === 'out') view = <ChatOutput body={body} />
  else if (t === 'tool' && parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
    view = <ObjectPayload obj={parsed as Record<string, unknown>} name={side === 'in' ? run.name : undefined} />
  } else if (parsed !== undefined && typeof parsed === 'object' && parsed !== null) {
    // llm / chain / anything else: an object with a liftable field reads like a
    // tool call, otherwise a collapsible tree.
    const d = !Array.isArray(parsed) ? decodePayload(body, run.name) : null
    view = d?.primary ? <ObjectPayload obj={parsed as Record<string, unknown>} /> : <JsonView value={parsed} />
  } else {
    const text = typeof parsed === 'string' ? parsed : body
    view = t === 'tool'
      ? <pre className={`${PRE} text-gray-300 max-h-80`}><Folded text={text} /></pre>
      : <Collapsible text={text} />
  }
  return (
    <section>
      <Label>{label}</Label>
      {view}
    </section>
  )
}

function Skeleton() {
  return (
    <div className="space-y-2 animate-pulse" aria-label="Đang tải">
      <div className="h-3 w-16 bg-gray-800 rounded" />
      <div className="h-16 bg-gray-900 rounded ring-1 ring-gray-800" />
      <div className="h-3 w-16 bg-gray-800 rounded" />
      <div className="h-24 bg-gray-900 rounded ring-1 ring-gray-800" />
    </div>
  )
}

export function RunIOView({ run, io, error, onRetry }: { run: RunNode; io?: RunIO; error?: string; onRetry: () => void }) {
  if (error) {
    return (
      <div className="text-xs text-red-300 bg-red-500/10 ring-1 ring-red-500/30 rounded p-2">
        Không tải được IO: {error}
        <button type="button" onClick={onRetry} className={`ml-2 underline ${FOCUS}`}>Thử lại</button>
      </div>
    )
  }
  if (!io) return <Skeleton />
  if (!io.inputs && !io.outputs) {
    return <div className="text-xs text-gray-600">Không có input/output được ghi lại cho node này.</div>
  }
  return (
    <div className="space-y-4">
      {io.truncated && <div className="text-[12px] text-amber-300">Payload đã bị cắt khi lưu ({io.input_len.toLocaleString()} / {io.output_len.toLocaleString()} ký tự gốc).</div>}
      <Payload label="Input" body={io.inputs} run={run} side="in" />
      <Payload label="Output" body={io.outputs} run={run} side="out" />
    </div>
  )
}
