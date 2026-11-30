import { useCallback, useEffect, useMemo, useState } from 'react'
import MessageMarkdown from '../components/MessageMarkdown'
import WikiEditor from '../editor/WikiEditor'
import { roundTripsCleanly } from '../editor/lossless'

// WikiPanel is a room's wiki: the documents people and agents keep for it —
// markdown, HTML, plain text — listed on the left, read or edited on the
// right, and hosted at /wiki/<room>/<page> so a page can be linked to.
//
// Pages are files (a project's wiki/ folder, or ~/goterm-shared/wiki/<room>),
// so an agent writes them with `bomclaw wiki put` or by saving a file, and a
// person edits the same file here. A save carries the mtime the page was
// opened at; if an agent changed it meanwhile the save is refused, not merged.

type Call = (method: string, params?: any) => Promise<any>

interface Page { path: string; title: string; format: string; bytes: number; mtime: string; updated_by?: string }

const PAGE_EXT = /\.(md|markdown|html?|txt|json|csv|svg)$/i

export function looksLikeHTML(s: string): boolean {
  return /^\s*(<!doctype html|<html[\s>]|<head[\s>]|<body[\s>])/i.test(s)
}

/** A page shown as a page, sandboxed: its scripts run, but it is not this
 *  origin, so it cannot act as the person signed in to the dashboard. */
export function HtmlFrame({ html, src, title }: { html?: string; src?: string; title: string }) {
  return (
    <iframe
      title={title}
      {...(src ? { src } : { srcDoc: html ?? '' })}
      sandbox="allow-scripts allow-popups allow-popups-to-escape-sandbox allow-forms allow-modals"
      className="h-full w-full border-0 bg-white"
    />
  )
}

function formatOf(path: string): string {
  const ext = path.split('.').pop()?.toLowerCase() ?? ''
  if (ext === 'md' || ext === 'markdown') return 'md'
  if (ext === 'html' || ext === 'htm') return 'html'
  return ext
}

function ago(iso: string): string {
  const s = (Date.now() - new Date(iso).getTime()) / 1000
  if (s < 60) return 'vừa xong'
  if (s < 3600) return `${Math.floor(s / 60)} phút`
  if (s < 86400) return `${Math.floor(s / 3600)} giờ`
  return `${Math.floor(s / 86400)} ngày`
}

/** A file name from a title: ascii, dashes, kept short. */
export function slugify(s: string): string {
  return s.normalize('NFD').replace(/[̀-ͯ]/g, '').replace(/đ/g, 'd').replace(/Đ/g, 'D')
    .toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 60) || 'trang'
}

const NEW_BODY: Record<string, (t: string) => string> = {
  md: t => `# ${t}\n\n`,
  html: t => `<!doctype html>\n<html lang="vi">\n<head>\n<meta charset="utf-8">\n<title>${t}</title>\n</head>\n<body>\n<h1>${t}</h1>\n\n</body>\n</html>\n`,
  txt: () => '',
}

export default function WikiPanel({ call, channelID, channelName, onClose }: {
  call: Call; channelID: string; channelName: string; onClose: () => void
}) {
  const [pages, setPages] = useState<Page[]>([])
  const [baseURL, setBaseURL] = useState('')
  const [sel, setSel] = useState<string | null>(null)
  const [body, setBody] = useState('')
  const [saved, setSaved] = useState('') // body as last read/saved
  const [mtime, setMtime] = useState('')
  // view: the typeset page. edit: the block editor (markdown pages only).
  // raw: the markdown source. split: source beside the page.
  const [mode, setModeState] = useState<'view' | 'edit' | 'raw' | 'split'>('view')
  // Why a page was opened as source instead of in the block editor.
  const [richNote, setRichNote] = useState('')
  const [filter, setFilter] = useState('')
  const [err, setErr] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [creating, setCreating] = useState(false)
  const [newName, setNewName] = useState('')
  const [newFmt, setNewFmt] = useState<'md' | 'html' | 'txt'>('md')
  const [dragging, setDragging] = useState(false)
  const dirty = sel !== null && body !== saved

  // The block editor writes markdown back out, so it only opens a page it can
  // hold without loss. Raw HTML, say, would be dropped on the first save — that
  // page opens as source instead, with the reason shown.
  const setMode = useCallback((m: 'view' | 'edit' | 'raw' | 'split', text?: string) => {
    setRichNote('')
    if (m === 'edit' && !roundTripsCleanly(text ?? body)) {
      setRichNote('Trang này dùng cú pháp mà trình soạn thảo trực quan chưa giữ nguyên được (ví dụ HTML thô), nên mở dạng Markdown để không mất nội dung.')
      setModeState('raw')
      return
    }
    setModeState(m)
  }, [body])

  const load = useCallback(async () => {
    const r = await call('channels.wiki', { channel_id: channelID, op: 'list' })
    setPages(r?.pages ?? [])
    setBaseURL(r?.base_url ?? '')
    return (r?.pages ?? []) as Page[]
  }, [call, channelID])

  const open = useCallback(async (path: string, keepMode = false) => {
    setErr(null)
    try {
      const r = await call('channels.wiki', { channel_id: channelID, op: 'read', path })
      setSel(path); setBody(r.body); setSaved(r.body); setMtime(r.mtime)
      if (!keepMode) { setRichNote(''); setModeState('view') }
    } catch (e: any) { setErr(String(e?.message ?? e)) }
  }, [call, channelID])

  useEffect(() => {
    load().then(ps => { if (ps.length) open(ps[0].path) }).catch(e => setErr(String(e?.message ?? e)))
  }, [load, open])

  const confirmLeave = () => !dirty || confirm('Trang đang sửa chưa lưu. Bỏ thay đổi?')

  const save = useCallback(async (overwrite = false) => {
    if (!sel || busy) return
    setBusy(true); setErr(null)
    try {
      const r = await call('channels.wiki', {
        channel_id: channelID, op: 'save', path: sel, body, base_mtime: overwrite ? '' : mtime,
      })
      setSaved(body); setMtime(r.mtime)
      await load()
    } catch (e: any) {
      const msg = String(e?.message ?? e)
      if (msg.includes('conflict') && confirm('Trang vừa được người khác (hoặc agent) sửa. Ghi đè bằng bản của bạn?')) {
        setBusy(false)
        return save(true)
      }
      setErr(msg)
    } finally { setBusy(false) }
  }, [sel, busy, call, channelID, body, mtime, load])

  // ⌘S / Ctrl+S saves; Escape closes when nothing is unsaved.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 's') { e.preventDefault(); save() }
      if (e.key === 'Escape' && !creating && confirmLeave()) onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  })

  const create = async () => {
    const title = newName.trim()
    if (!title) return
    let path = PAGE_EXT.test(title) ? title : `${slugify(title)}.${newFmt}`
    if (pages.some(p => p.path === path)) path = path.replace(/(\.[^.]+)$/, `-${Date.now() % 10000}$1`)
    const fmt = formatOf(path)
    const starter = (NEW_BODY[fmt] ?? NEW_BODY.txt)(PAGE_EXT.test(title) ? title.replace(PAGE_EXT, '') : title)
    try {
      await call('channels.wiki', { channel_id: channelID, op: 'save', path, body: starter })
      setCreating(false); setNewName('')
      await load()
      await open(path)
      setMode(formatOf(path) === 'md' ? 'edit' : 'split', starter)
    } catch (e: any) { setErr(String(e?.message ?? e)) }
  }

  const remove = async () => {
    if (!sel || !confirm(`Xoá trang ${sel}?`)) return
    try {
      await call('channels.wiki', { channel_id: channelID, op: 'delete', path: sel })
      setSel(null); setBody(''); setSaved('')
      const ps = await load()
      if (ps.length) open(ps[0].path)
    } catch (e: any) { setErr(String(e?.message ?? e)) }
  }

  const rename = async () => {
    if (!sel) return
    const to = prompt('Tên mới (giữ đuôi .md / .html …)', sel)?.trim()
    if (!to || to === sel) return
    try {
      await call('channels.wiki', { channel_id: channelID, op: 'rename', path: sel, to })
      await load(); await open(to, true)
    } catch (e: any) { setErr(String(e?.message ?? e)) }
  }

  // Files dropped on the panel become pages: a report saved on the desktop,
  // an export from another tool. Text formats only; the server refuses others.
  const importFiles = async (files: File[]) => {
    let last = ''
    for (const f of files) {
      if (!PAGE_EXT.test(f.name)) { setErr(`${f.name}: chỉ nhận .md .html .txt .json .csv .svg`); continue }
      const path = f.name.replace(/[^\w.\-]+/g, '-')
      try {
        await call('channels.wiki', { channel_id: channelID, op: 'save', path, body: await f.text() })
        last = path
      } catch (e: any) { setErr(`${f.name}: ${String(e?.message ?? e)}`) }
    }
    await load()
    if (last) open(last)
  }

  const shown = useMemo(() => {
    const q = filter.trim().toLowerCase()
    return pages
      .filter(p => p.format !== 'other' || p.path.endsWith('.svg'))
      .filter(p => !q || p.title.toLowerCase().includes(q) || p.path.toLowerCase().includes(q))
  }, [pages, filter])

  const fmt = sel ? formatOf(sel) : ''
  const hostURL = sel && baseURL ? baseURL + sel.split('/').map(encodeURIComponent).join('/') : ''

  const page = pages.find(p => p.path === sel)
  const preview = (
    fmt === 'html' || (fmt !== 'md' && looksLikeHTML(body))
      ? <HtmlFrame html={body} title={sel ?? ''} />
      : fmt === 'md'
        // A well-typeset document: a measure of about 75 characters, generous
        // leading, a title that looks like one.
        ? <div className="chat-scroll h-full overflow-y-auto"><div className="mx-auto max-w-[820px] px-5 py-8 sm:px-10 sm:py-10"><MessageMarkdown doc>{body}</MessageMarkdown></div></div>
        : fmt === 'svg'
          ? <div className="h-full overflow-auto p-6 bg-white"><img alt={sel ?? ''} src={`data:image/svg+xml;charset=utf-8,${encodeURIComponent(body)}`} /></div>
          : <pre className="h-full overflow-auto px-6 py-4 text-xs text-fg-muted font-mono whitespace-pre-wrap">{body}</pre>
  )
  const raw = (
    <textarea
      value={body}
      onChange={e => setBody(e.target.value)}
      spellCheck={false}
      aria-label="Markdown"
      className="chat-scroll h-full w-full resize-none bg-surface-sunken px-4 py-3 font-mono text-[13px] leading-5 text-fg outline-none"
    />
  )
  const rich = <WikiEditor key={sel ?? ''} value={body} onChange={setBody} />
  const editor = mode === 'edit' ? rich : raw

  return (
    <div className="fixed inset-0 z-50 bg-black/60 flex items-center justify-center p-3 sm:p-6"
      onClick={() => { if (confirmLeave()) onClose() }}>
      <div
        onClick={e => e.stopPropagation()}
        onDragOver={e => { if (Array.from(e.dataTransfer.types).includes('Files')) { e.preventDefault(); setDragging(true) } }}
        onDragLeave={e => { if (e.currentTarget === e.target) setDragging(false) }}
        onDrop={e => { e.preventDefault(); setDragging(false); importFiles(Array.from(e.dataTransfer.files)) }}
        className={`relative flex h-[92vh] w-full max-w-7xl flex-col overflow-hidden rounded-xl bg-surface ring-1 ${dragging ? 'ring-2 ring-sky-400' : 'ring-line'} shadow-2xl`}
      >
        {dragging && (
          <div className="pointer-events-none absolute inset-0 z-10 grid place-items-center bg-sky-500/10 text-sky-200">
            Thả file .md / .html vào để thêm vào Wiki
          </div>
        )}
        <header className="flex items-center gap-3 border-b border-line px-4 py-2.5">
          <span className="text-sm font-semibold text-fg">📚 Wiki <span className="font-normal text-fg-subtle">›</span> {channelName}</span>
          <span className="text-[10px] px-1.5 rounded ring-1 ring-line-strong text-fg-subtle"
            title="Trang wiki thuộc về dự án và lưu trong database chung — mọi agent và dashboard thấy cùng một bản">
            lưu trong DB
          </span>
          <a href={baseURL} target="_blank" rel="noopener noreferrer" title="Mở bản host của wiki"
            className="text-[11px] text-fg-subtle hover:text-sky-300 font-mono truncate">{baseURL}</a>
          <button onClick={() => { if (confirmLeave()) onClose() }} className="ml-auto text-xs text-fg-subtle hover:text-fg">đóng</button>
        </header>

        <div className="flex min-h-0 flex-1">
          {/* Pages */}
          <aside className="flex w-64 shrink-0 flex-col border-r border-line">
            <div className="space-y-2 p-2">
              <input value={filter} onChange={e => setFilter(e.target.value)} placeholder="Tìm trang…"
                className="w-full rounded bg-surface-raised px-2 py-1 text-xs text-fg ring-1 ring-line outline-none focus:ring-line-strong" />
              {creating ? (
                <div className="space-y-1.5 rounded bg-surface-raised p-2 ring-1 ring-line">
                  <input autoFocus value={newName} onChange={e => setNewName(e.target.value)}
                    onKeyDown={e => { if (e.key === 'Enter' && !e.nativeEvent.isComposing) create(); if (e.key === 'Escape') setCreating(false) }}
                    placeholder="Tên trang" className="w-full rounded bg-surface px-2 py-1 text-xs text-fg outline-none ring-1 ring-line" />
                  <div className="flex items-center gap-1">
                    {(['md', 'html', 'txt'] as const).map(f => (
                      <button key={f} onClick={() => setNewFmt(f)}
                        className={`rounded px-1.5 py-0.5 text-[11px] font-mono ${newFmt === f ? 'bg-sky-500/20 text-sky-300' : 'text-fg-subtle hover:text-fg'}`}>.{f}</button>
                    ))}
                    <button onClick={create} disabled={!newName.trim()} className="ml-auto rounded bg-accent px-2 py-0.5 text-[11px] text-white disabled:opacity-40">tạo</button>
                  </div>
                </div>
              ) : (
                <button onClick={() => setCreating(true)} className="w-full rounded px-2 py-1 text-left text-xs text-fg-muted ring-1 ring-line hover:text-sky-300">
                  + Trang mới
                </button>
              )}
            </div>
            <div className="flex-1 overflow-y-auto px-1 pb-2">
              {shown.length === 0 && (
                <p className="px-2 py-3 text-[11px] leading-5 text-fg-subtle">
                  Chưa có trang nào. Tạo trang mới, kéo file .md/.html vào đây, hoặc nhờ agent:
                  <code className="mt-1 block break-all text-fg-subtle">bomclaw wiki put --channel {channelID} --path x.md --file …</code>
                </p>
              )}
              {shown.map(p => (
                <button key={p.path}
                  onClick={() => { if (p.path !== sel && confirmLeave()) open(p.path) }}
                  className={`block w-full rounded px-2 py-1.5 text-left ${p.path === sel ? 'bg-accent-soft' : 'hover:bg-surface-raised'}`}>
                  <div className="flex items-center gap-1.5">
                    <span className={`shrink-0 rounded px-1 text-[9px] font-mono uppercase ${p.format === 'html' ? 'bg-orange-500/15 text-orange-300' : p.format === 'md' ? 'bg-sky-500/15 text-sky-300' : 'bg-gray-700/50 text-fg-muted'}`}>{p.format === 'other' ? 'svg' : p.format}</span>
                    <span className="truncate text-xs text-fg">{p.title}</span>
                  </div>
                  <div className="mt-0.5 truncate pl-0.5 text-[10px] text-fg-subtle font-mono">{p.path} · {ago(p.mtime)}{p.updated_by && p.updated_by !== 'owner' ? ` · ${p.updated_by}` : ''}</div>
                </button>
              ))}
            </div>
          </aside>

          {/* Page */}
          <section className="flex min-w-0 flex-1 flex-col">
            {sel ? (
              <>
                <div className="flex items-center gap-2 border-b border-line px-3 py-1.5 text-xs">
                  <span className="min-w-0 truncate text-fg-muted"><span className="font-mono">{sel}</span>{page && <span className="text-fg-subtle"> · cập nhật {ago(page.mtime)}{page.updated_by && page.updated_by !== 'owner' ? ` bởi ${page.updated_by}` : ''}</span>}{dirty && <span className="text-warn"> ● chưa lưu</span>}</span>
                  <div className="ml-auto flex shrink-0 overflow-hidden rounded ring-1 ring-line-strong">
                    {([['view', 'Xem'], ...(fmt === 'md' ? [['edit', 'Soạn']] : []), ['raw', fmt === 'md' ? 'Markdown' : 'Sửa'], ['split', 'Chia đôi']] as [typeof mode, string][]).map(([m, label]) => (
                      <button key={m} onClick={() => setMode(m)} aria-pressed={mode === m}
                        className={`px-2.5 py-0.5 ${mode === m ? 'bg-accent text-white' : 'text-fg-muted hover:text-fg'}`}>{label}</button>
                    ))}
                  </div>
                  <button onClick={() => save()} disabled={!dirty || busy} title="Lưu (⌘S)"
                    className="shrink-0 rounded bg-accent px-2.5 py-0.5 font-medium text-white disabled:bg-surface-hover disabled:text-fg-subtle">
                    {busy ? 'đang lưu…' : 'Lưu'}
                  </button>
                  {hostURL && <a href={hostURL} target="_blank" rel="noopener noreferrer" title="Mở trang đã lưu (link chia sẻ được khi đã đăng nhập)"
                    className="shrink-0 text-fg-muted hover:text-sky-300">Mở ↗</a>}
                  <button onClick={rename} className="shrink-0 text-fg-subtle hover:text-fg">Đổi tên</button>
                  <button onClick={remove} className="shrink-0 text-fg-subtle hover:text-red-300">Xoá</button>
                </div>
                {err && <div className="border-b border-red-900/50 bg-red-950/40 px-3 py-1 text-[11px] text-red-300">{err}</div>}
                {richNote && <div className="border-b border-warn/40 bg-surface-raised px-3 py-1.5 text-xs text-warn">{richNote}</div>}
                <div className="flex min-h-0 flex-1">
                  {mode !== 'view' && <div className={`min-w-0 ${mode === 'split' ? 'w-1/2 border-r border-line' : 'flex-1'}`}>{editor}</div>}
                  {(mode === 'view' || mode === 'split') && <div className={`min-w-0 ${mode === 'split' ? 'w-1/2' : 'flex-1'}`}>{preview}</div>}
                </div>
              </>
            ) : (
              <div className="grid flex-1 place-items-center text-sm text-fg-subtle">
                {err ? <span className="text-red-300">{err}</span> : 'Chọn một trang, hoặc tạo trang mới.'}
              </div>
            )}
          </section>
        </div>
      </div>
    </div>
  )
}

/** Saves an artifact's body as a wiki page and returns the page path. */
export async function saveArtifactToWiki(call: Call, channelID: string, title: string, body: string): Promise<string> {
  const ext = looksLikeHTML(body) || /\.html?$/i.test(title) ? 'html' : 'md'
  const base = PAGE_EXT.test(title) ? title.replace(/\.[^.]+$/, '') : title
  let path = `${slugify(base)}.${ext}`
  const list = await call('channels.wiki', { channel_id: channelID, op: 'list' })
  if ((list?.pages ?? []).some((p: Page) => p.path === path)) path = path.replace(`.${ext}`, `-${Date.now() % 100000}.${ext}`)
  await call('channels.wiki', { channel_id: channelID, op: 'save', path, body })
  return path
}
