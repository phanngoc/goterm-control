import { useEffect, useMemo, useRef, useState } from 'react'
import type { Artifact } from '../types'
import {
  type Call, type Kind, type WikiPageInfo, KINDS, PAGE_EXT, foldersOf, looksLikeHTML, saveArtifactToWiki,
  size, slugify, suggestPath, titleOf, ago,
} from './lib'

// Adding to a room's wiki: a blank page, or a plan or doc that already exists
// somewhere else — pasted from a Claude artifact, a file on disk, a task's
// output. Every way in ends the same: a page with its own address, opened.
//
// A plan uploaded again under the same name lands on the same page as its
// next version — the earlier one is kept — instead of a second page beside
// it. The path is shown before saving, with what saving will do to it.

export type AddTab = 'new' | 'paste' | 'file' | 'artifact'

const STARTERS: Record<string, (t: string, kind: Kind) => string> = {
  md: (t, kind) => kind === 'plan'
    ? `# ${t}\n\n## Mục tiêu\n\n## Phạm vi\n\n## Các bước\n\n1. \n\n## Rủi ro\n\n## Xong khi\n\n`
    : `# ${t}\n\n`,
  html: t => `<!doctype html>\n<html lang="vi">\n<head>\n<meta charset="utf-8">\n<meta name="viewport" content="width=device-width,initial-scale=1">\n<title>${t}</title>\n</head>\n<body>\n<h1>${t}</h1>\n\n</body>\n</html>\n`,
}

interface Pending { name: string; body: string; path: string }

// What can be a page: text. Pictures, videos and spreadsheets a task filed
// stay artifacts — the wiki would only show them as noise.
const BINARY = /\.(png|jpe?g|gif|webp|avif|mp4|mov|webm|mkv|mp3|wav|m4a|ogg|zip|gz|tgz|pdf|xlsx?|docx?|pptx?|db|sqlite|bin)$/i
/** The format an artifact is in, from its file on disk: md, html… */
function extOf(a: Artifact): string {
  if (a.content_type?.includes('html')) return 'html'
  const m = /\.([a-z0-9]+)$/i.exec(a.path ?? '') ?? /\.([a-z0-9]+)$/i.exec(a.title)
  const e = m?.[1].toLowerCase() ?? ''
  return e === 'htm' ? 'html' : e === 'markdown' ? 'md' : e || a.kind
}

function isText(a: Artifact): boolean {
  if (a.kind === 'link') return false
  if (a.content_type && !/text|html|markdown|json|csv|xml|svg/i.test(a.content_type)) return false
  return !BINARY.test(a.path ?? '') && !BINARY.test(a.title.replace(/\s*\(.*\)\s*$/, ''))
}

export default function AddPageDialog({ call, channelID, pages, initialTab = 'new', initialFiles, onClose, onDone }: {
  call: Call; channelID: string; pages: WikiPageInfo[]
  initialTab?: AddTab
  /** Files dropped on the wiki, already read: the dialog opens on them. */
  initialFiles?: File[]
  onClose: () => void
  /** A page was saved: open it, in the editor when it was made blank here. */
  onDone: (path: string, edit: boolean) => void
}) {
  const [tab, setTab] = useState<AddTab>(initialFiles?.length ? 'file' : initialTab)
  const [kind, setKind] = useState<Kind>('doc')
  const [title, setTitle] = useState('')
  const [fmt, setFmt] = useState<'md' | 'html'>('md')
  const [folder, setFolder] = useState('') // '' = by kind
  const [pathEdit, setPathEdit] = useState<string | null>(null) // a path typed by hand
  const [paste, setPaste] = useState('')
  const [files, setFiles] = useState<Pending[]>([])
  const [arts, setArts] = useState<Artifact[] | null>(null)
  const [artSel, setArtSel] = useState<Artifact | null>(null)
  const [artBody, setArtBody] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const fileInput = useRef<HTMLInputElement>(null)

  const folders = useMemo(() => foldersOf(pages), [pages])
  const dir = folder || (kind ? KINDS[kind].folder : '')
  const existing = (p: string) => pages.find(x => x.path === p)

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') onClose() }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])

  // Files: read, named, shown with where each will land.
  const addFiles = async (list: File[]) => {
    const out: Pending[] = []
    for (const f of list) {
      if (!PAGE_EXT.test(f.name)) { setErr(`${f.name}: chỉ nhận .md .html .txt .json .csv .svg`); continue }
      if (f.size > 2 << 20) { setErr(`${f.name}: quá 2 MB, một trang wiki tối đa 2 MB`); continue }
      out.push({ name: f.name, body: await f.text(), path: '' })
    }
    setFiles(prev => [...prev, ...out])
  }
  useEffect(() => { if (initialFiles?.length) addFiles(initialFiles) }, []) // eslint-disable-line react-hooks/exhaustive-deps

  // The room's task outputs, for "from an artifact".
  useEffect(() => {
    if (tab !== 'artifact' || arts) return
    call('artifacts.list', { channel_id: channelID, limit: 200 })
      .then((a: Artifact[]) => setArts((a || []).filter(isText)))
      .catch((e: any) => { setArts([]); setErr(String(e?.message ?? e)) })
  }, [tab, arts, call, channelID])

  const pickArtifact = async (a: Artifact) => {
    setArtSel(a); setArtBody(''); setPathEdit(null)
    // Plans are mostly called plans.
    setKind(/plan|kế hoạch|ke-hoach|roadmap/i.test(a.title) ? 'plan' : 'doc')
    try {
      const r = await call('artifacts.get', { id: a.id })
      setArtBody(r?.content ?? '')
    } catch { /* named from its title alone */ }
  }

  // Where the page will land, for each way in.
  const pastedHTML = looksLikeHTML(paste)
  const autoPath = useMemo(() => {
    switch (tab) {
      case 'new': return `${dir ? dir + '/' : ''}${slugify(title || 'trang')}.${fmt}`
      case 'paste': return suggestPath(kind, title, paste, '', dir)
      case 'artifact': {
        if (!artSel) return ''
        const fileLike = PAGE_EXT.test(artSel.title)
        return suggestPath(kind, title || (fileLike ? '' : artSel.title), artBody,
          fileLike ? artSel.title : (artSel.content_type?.includes('html') || looksLikeHTML(artBody) ? 'x.html' : 'x.md'), dir)
      }
      default: return ''
    }
  }, [tab, dir, title, fmt, kind, paste, artSel, artBody])
  const target = (pathEdit ?? autoPath).trim().replace(/^\/+/, '')
  const filePaths = files.map(f => f.path || suggestPath(kind, files.length === 1 ? title : '', f.body, f.name, dir))

  const save = async () => {
    setBusy(true); setErr('')
    try {
      switch (tab) {
        case 'new': {
          let p = target
          if (existing(p)) p = p.replace(/(\.[^.]+)$/, `-${Date.now() % 10000}$1`)
          const starter = STARTERS[fmt](title.trim() || 'Trang mới', kind)
          await call('channels.wiki', { channel_id: channelID, op: 'save', path: p, body: starter })
          onDone(p, true)
          return
        }
        case 'paste': {
          if (!paste.trim()) throw new Error('Dán nội dung vào trước đã')
          await call('channels.wiki', { channel_id: channelID, op: 'save', path: target, body: paste })
          onDone(target, false)
          return
        }
        case 'file': {
          if (!files.length) throw new Error('Chọn hoặc thả file vào trước đã')
          for (let i = 0; i < files.length; i++) {
            await call('channels.wiki', { channel_id: channelID, op: 'save', path: filePaths[i], body: files[i].body })
          }
          onDone(filePaths[0], false)
          return
        }
        case 'artifact': {
          if (!artSel) throw new Error('Chọn một artifact')
          const p = await saveArtifactToWiki(call, channelID, artSel.id, { path: target })
          onDone(p, false)
          return
        }
      }
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally { setBusy(false) }
  }

  const TABS: [AddTab, string][] = [['new', 'Trang mới'], ['paste', 'Dán nội dung'], ['file', 'Tải file'], ['artifact', 'Từ artifact']]
  const willUpdate = tab !== 'new' && tab !== 'file' && target && existing(target)

  const kindPicker = (
    <div className="flex flex-wrap items-center gap-1.5">
      <span className="w-20 shrink-0 text-xs text-fg-subtle">Loại</span>
      {([['plan', '📋 Plan'], ['doc', '📄 Doc'], ['', 'Trang']] as [Kind, string][]).map(([k, label]) => (
        <button key={k || 'page'} onClick={() => { setKind(k); setFolder(''); setPathEdit(null) }} aria-pressed={kind === k}
          className={`rounded-full px-2.5 py-0.5 text-xs ring-1 ${kind === k ? 'bg-accent text-white ring-accent' : 'text-fg-muted ring-line-strong hover:text-fg'}`}>
          {label}
        </button>
      ))}
      <span className="ml-1 text-[12px] text-fg-subtle">
        {kind ? `→ thư mục ${KINDS[kind].folder}/` : 'ở gốc wiki'}
      </span>
    </div>
  )
  const folderPicker = (
    <label className="flex items-center gap-1.5">
      <span className="w-20 shrink-0 text-xs text-fg-subtle">Thư mục</span>
      <select value={folder} onChange={e => { setFolder(e.target.value); setPathEdit(null) }}
        className="rounded bg-surface-raised px-2 py-1 text-xs text-fg ring-1 ring-line outline-none">
        <option value="">{kind ? `${KINDS[kind].folder}/ (theo loại)` : '(gốc)'}</option>
        {folders.filter(f => f !== (kind ? KINDS[kind].folder : '')).map(f => <option key={f} value={f}>{f}/</option>)}
      </select>
    </label>
  )
  const titleInput = (placeholder: string) => (
    <label className="flex items-center gap-1.5">
      <span className="w-20 shrink-0 text-xs text-fg-subtle">Tiêu đề</span>
      <input value={title} onChange={e => { setTitle(e.target.value); setPathEdit(null) }} placeholder={placeholder}
        className="min-w-0 flex-1 rounded bg-surface-raised px-2 py-1 text-sm text-fg ring-1 ring-line outline-none focus:ring-line-strong" />
    </label>
  )
  const pathRow = target && tab !== 'file' && (
    <div className="space-y-1">
      <label className="flex items-center gap-1.5">
        <span className="w-20 shrink-0 text-xs text-fg-subtle">Đường dẫn</span>
        <input value={pathEdit ?? autoPath} onChange={e => setPathEdit(e.target.value)} spellCheck={false}
          className="min-w-0 flex-1 rounded bg-surface-sunken px-2 py-1 font-mono text-xs text-fg ring-1 ring-line outline-none focus:ring-line-strong" />
      </label>
      {willUpdate && (
        <p className="pl-[5.4rem] text-[12px] text-warn">
          Đã có trang này (v{existing(target)!.version ?? 1}). Lưu sẽ thành phiên bản v{(existing(target)!.version ?? 1) + 1} — bản cũ vẫn xem lại được trong Lịch sử. Đổi đường dẫn nếu muốn trang riêng.
        </p>
      )}
    </div>
  )

  return (
    <div className="fixed inset-0 z-50 grid place-items-center bg-black/60 p-3" onClick={onClose}>
      <div onClick={e => e.stopPropagation()} role="dialog" aria-modal="true" aria-label="Thêm vào Wiki"
        onDragOver={e => { if (Array.from(e.dataTransfer.types).includes('Files')) e.preventDefault() }}
        onDrop={e => { e.preventDefault(); setTab('file'); addFiles(Array.from(e.dataTransfer.files)) }}
        className="flex max-h-[90vh] w-full max-w-2xl flex-col overflow-hidden rounded-xl bg-surface ring-1 ring-line shadow-2xl">
        <header className="flex items-center gap-3 border-b border-line px-4 py-3">
          <span className="text-sm font-semibold text-fg">Thêm vào Wiki</span>
          <span className="text-xs text-fg-subtle">plan, doc (md / html) — mỗi trang có link riêng</span>
          <button onClick={onClose} className="ml-auto text-xs text-fg-subtle hover:text-fg">đóng</button>
        </header>
        <nav className="flex gap-1 border-b border-line px-3 pt-2">
          {TABS.map(([k, label]) => (
            <button key={k} onClick={() => { setTab(k); setErr(''); setPathEdit(null) }} aria-pressed={tab === k}
              className={`-mb-px rounded-t px-3 py-1.5 text-xs ${tab === k ? 'border border-b-surface border-line bg-surface text-fg' : 'text-fg-subtle hover:text-fg'}`}>
              {label}
            </button>
          ))}
        </nav>

        <div className="min-h-0 flex-1 space-y-3 overflow-y-auto px-4 py-4">
          {tab === 'new' && (<>
            {titleInput('Ví dụ: Kế hoạch ra mắt Q1')}
            {kindPicker}
            <div className="flex items-center gap-1.5">
              <span className="w-20 shrink-0 text-xs text-fg-subtle">Định dạng</span>
              {(['md', 'html'] as const).map(f => (
                <button key={f} onClick={() => setFmt(f)} aria-pressed={fmt === f}
                  className={`rounded px-2 py-0.5 font-mono text-xs ring-1 ${fmt === f ? 'bg-indigo-500/20 text-indigo-300 ring-indigo-500/40' : 'text-fg-subtle ring-line hover:text-fg'}`}>.{f}</button>
              ))}
              <span className="text-[12px] text-fg-subtle">{fmt === 'md' ? 'soạn trực quan như Confluence' : 'trang HTML tự do'}</span>
            </div>
            {folderPicker}
            {pathRow}
          </>)}

          {tab === 'paste' && (<>
            <div className="space-y-1">
              <div className="flex items-center gap-2 text-xs text-fg-subtle">
                Dán plan (markdown) hoặc doc HTML — ví dụ mã của một Claude artifact
                {paste.trim() && <span className={`rounded px-1.5 font-mono text-[11px] uppercase ${pastedHTML ? 'bg-orange-500/15 text-orange-300' : 'bg-indigo-500/15 text-indigo-300'}`}>{pastedHTML ? 'html' : 'md'}</span>}
                {paste && <span className="ml-auto">{size(new Blob([paste]).size)}</span>}
              </div>
              <textarea value={paste} onChange={e => { setPaste(e.target.value); setPathEdit(null) }} autoFocus spellCheck={false}
                placeholder={'# Kế hoạch …\n\nhoặc <!doctype html> …'}
                className="h-56 w-full resize-y rounded bg-surface-sunken px-3 py-2 font-mono text-xs leading-5 text-fg ring-1 ring-line outline-none focus:ring-line-strong" />
            </div>
            {titleInput(titleOf(paste, pastedHTML) || 'lấy từ tiêu đề trong nội dung')}
            {kindPicker}
            {folderPicker}
            {pathRow}
          </>)}

          {tab === 'file' && (<>
            <button onClick={() => fileInput.current?.click()}
              className="grid w-full place-items-center rounded-lg border-2 border-dashed border-line-strong px-4 py-8 text-sm text-fg-muted hover:border-indigo-500/60 hover:text-indigo-300">
              Thả file .md / .html vào đây, hoặc bấm để chọn
              <span className="mt-1 text-[12px] text-fg-subtle">nhiều file một lúc được — mỗi file một trang</span>
            </button>
            <input ref={fileInput} type="file" multiple hidden accept=".md,.markdown,.html,.htm,.txt,.json,.csv,.svg"
              onChange={e => { addFiles(Array.from(e.target.files ?? [])); e.target.value = '' }} />
            {files.length > 0 && (
              <ul className="space-y-1">
                {files.map((f, i) => (
                  <li key={i} className="flex items-center gap-2 rounded bg-surface-raised px-2 py-1.5 text-xs ring-1 ring-line">
                    <span className="min-w-0 truncate text-fg">{f.name}</span>
                    <span className="shrink-0 text-fg-subtle">→</span>
                    <input value={filePaths[i]} spellCheck={false}
                      onChange={e => setFiles(fs => fs.map((x, j) => j === i ? { ...x, path: e.target.value } : x))}
                      className="min-w-0 flex-1 rounded bg-surface-sunken px-1.5 py-0.5 font-mono text-[12px] text-fg ring-1 ring-line outline-none" />
                    {existing(filePaths[i]) && <span className="shrink-0 text-[11px] text-warn" title="Trang đã có: lưu thành phiên bản mới">v{(existing(filePaths[i])!.version ?? 1) + 1}</span>}
                    <button onClick={() => setFiles(fs => fs.filter((_, j) => j !== i))} className="shrink-0 text-fg-subtle hover:text-red-300" aria-label="Bỏ file">✕</button>
                  </li>
                ))}
              </ul>
            )}
            {files.length === 1 && titleInput(titleOf(files[0].body, /\.html?$/i.test(files[0].name)) || 'lấy từ tiêu đề trong file')}
            {kindPicker}
            {folderPicker}
          </>)}

          {tab === 'artifact' && (<>
            <p className="text-xs text-fg-subtle">Báo cáo, plan, trang HTML mà các task của phòng này đã nộp. Lưu vào wiki thì có link riêng và được giữ lâu dài.</p>
            {arts === null ? <p className="text-xs text-fg-subtle">Đang tải…</p> : arts.length === 0 ? (
              <p className="text-xs text-fg-subtle">Phòng này chưa có artifact nào.</p>
            ) : (
              <ul className="max-h-56 space-y-0.5 overflow-y-auto rounded ring-1 ring-line p-1">
                {arts.map(a => (
                  <li key={a.id}>
                    <button onClick={() => pickArtifact(a)}
                      className={`flex w-full items-center gap-2 rounded px-2 py-1.5 text-left text-xs ${artSel?.id === a.id ? 'bg-accent-soft' : 'hover:bg-surface-raised'}`}>
                      <span className={`shrink-0 rounded px-1 font-mono text-[9px] uppercase ${extOf(a) === 'html' ? 'bg-orange-500/15 text-orange-300' : 'bg-indigo-500/15 text-indigo-300'}`}>
                        {extOf(a)}
                      </span>
                      <span className="min-w-0 flex-1 truncate text-fg">{a.title}</span>
                      <span className="shrink-0 text-[11px] text-fg-subtle">{size(a.bytes)} · {a.created_by} · {ago(a.created_at)}</span>
                    </button>
                  </li>
                ))}
              </ul>
            )}
            {artSel && (<>
              {titleInput(artBody ? (titleOf(artBody, looksLikeHTML(artBody)) || artSel.title) : artSel.title)}
              {kindPicker}
              {folderPicker}
              {pathRow}
            </>)}
          </>)}

          {err && <p className="rounded bg-red-950/40 px-2 py-1 text-xs text-red-300 ring-1 ring-red-900/50">{err}</p>}
        </div>

        <footer className="flex items-center gap-2 border-t border-line px-4 py-3">
          <span className="text-[12px] text-fg-subtle">Agent: <code className="font-mono">bomclaw wiki put --channel {channelID} --kind plan --file plan.md</code></span>
          <button onClick={onClose} className="ml-auto rounded px-3 py-1 text-xs text-fg-muted hover:text-fg">Huỷ</button>
          <button onClick={save} disabled={busy || (tab === 'new' && !title.trim()) || (tab === 'paste' && !paste.trim()) || (tab === 'file' && !files.length) || (tab === 'artifact' && !artSel)}
            className="rounded bg-accent px-3 py-1 text-xs font-medium text-white disabled:opacity-40">
            {busy ? 'Đang lưu…' : tab === 'new' ? 'Tạo và soạn' : tab === 'file' && files.length > 1 ? `Lưu ${files.length} trang` : willUpdate ? 'Lưu thành phiên bản mới' : 'Lưu vào wiki'}
          </button>
        </footer>
      </div>
    </div>
  )
}
