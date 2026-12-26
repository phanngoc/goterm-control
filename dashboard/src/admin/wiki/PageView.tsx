import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useLayout } from '../../lib/layout'
import MessageMarkdown from '../../components/MessageMarkdown'
import WikiEditor from '../../editor/WikiEditor'
import { roundTripsCleanly } from '../../editor/lossless'
import { goHome, isDenied, navigate, wikiHref } from '../../lib/route'
import {
  type Call, type WikiPageInfo, type WikiVersion, type WikiStale, type Draft, HtmlFrame, KINDS, PAGE_EXT, ago, formatOf, hostedURL,
  headingSlug, kindOf, looksLikeHTML, readDraft, resolveRelative, size, when, who, writeDraft,
} from './lib'
import { diffLines, hunks } from './diff'

// One wiki page on a page of its own, read the way Confluence shows one: where
// it sits (breadcrumb), what it is called, who wrote it and when, then the
// document — with its outline beside it — and the page's own actions. It used
// to be the right half of a modal over the room, with no address.
//
// Editing happens in place. What is typed is kept as a draft in the browser
// until it is saved, so leaving the page loses nothing; a save carries the
// version it was opened at, and one that would overwrite someone else's
// change is refused and asked about.

type Mode = 'view' | 'edit' | 'raw' | 'split'

export default function PageView({ call, channelID, channelName, path, pages, onChanged, onDeleted, onMenu }: {
  call: Call; channelID: string; channelName: string; path: string
  /** Every page of the wiki, to resolve [[Liên kết]] against. */
  pages?: WikiPageInfo[]
  /** The page list should be read again: a save, a rename. */
  onChanged: () => void
  onDeleted: () => void
  /** Opens the page tree on a narrow screen. */
  onMenu?: () => void
}) {
  const { focus, setFocus } = useLayout()
  const [body, setBody] = useState('')
  const [saved, setSaved] = useState('')
  const [mtime, setMtime] = useState('')
  const [page, setPage] = useState<WikiPageInfo | null>(null)
  const [loading, setLoading] = useState(true)
  const [missing, setMissing] = useState(false)
  const [err, setErr] = useState('')
  const [mode, setModeState] = useState<Mode>('view')
  const [richNote, setRichNote] = useState('')
  const [busy, setBusy] = useState(false)
  const [draft, setDraft] = useState<Draft | null>(null)
  const [history, setHistory] = useState<WikiVersion[] | null>(null)
  const [viewing, setViewing] = useState<{ v: WikiVersion; body: string } | null>(null)
  const [compare, setCompare] = useState(false)
  const [menu, setMenu] = useState(false)
  const [toast, setToast] = useState('')
  const [stale, setStale] = useState<WikiStale | null>(null)
  const [back, setBack] = useState<{ path: string; title: string }[]>([])
  const [refreshing, setRefreshing] = useState(false)
  const article = useRef<HTMLDivElement>(null)
  // A page just made blank opens in the editor: /app/wiki/<room>/<page>?edit=1.
  const wantEdit = useRef(new URLSearchParams(location.search).has('edit'))
  const [toc, setToc] = useState<{ level: number; text: string; el: HTMLElement }[]>([])

  const fmt = formatOf(path)
  const kind = kindOf(path)
  const editing = mode !== 'view'
  const dirty = editing && body !== saved

  const flash = (s: string) => { setToast(s); setTimeout(() => setToast(''), 2200) }

  const load = useCallback(async () => {
    setLoading(true); setErr(''); setMissing(false)
    try {
      const r = await call('channels.wiki', { channel_id: channelID, op: 'read', path })
      setBody(r.body); setSaved(r.body); setMtime(r.mtime); setPage(r.page ?? null)
      setStale(r.stale && (r.stale.changed?.length || r.stale.commits) ? r.stale : null)
      // Backlinks are a newer op; a gateway without it just shows none.
      call('channels.wiki', { channel_id: channelID, op: 'links', path })
        .then(l => setBack(l?.back ?? [])).catch(() => setBack([]))
      const d = readDraft(channelID, path)
      setDraft(d && d.body !== r.body ? d : null)
      if (d && d.body === r.body) writeDraft(channelID, path, null)
    } catch (e: any) {
      const msg = String(e?.message ?? e)
      if (/no such wiki page/i.test(msg)) setMissing(true)
      else if (isDenied(e)) goHome()
      else setErr(msg)
    } finally { setLoading(false) }
  }, [call, channelID, path])

  useEffect(() => {
    setModeState('view'); setRichNote(''); setHistory(null); setViewing(null); setCompare(false); setMenu(false)
    load()
  }, [load])

  useEffect(() => {
    if (loading || !page || !wantEdit.current) return
    wantEdit.current = false
    window.history.replaceState(window.history.state, '', location.pathname)
    startEdit(saved)
  }, [loading, page]) // eslint-disable-line react-hooks/exhaustive-deps

  // The draft: written as it is typed, gone once saved or thrown away.
  useEffect(() => {
    if (!editing) return
    const id = setTimeout(() => writeDraft(channelID, path, body !== saved ? { body, base: mtime, at: new Date().toISOString() } : null), 400)
    return () => clearTimeout(id)
  }, [editing, body, saved, mtime, channelID, path])

  // The block editor writes markdown back out, so it only opens a page it can
  // hold without loss; anything else opens as source, with the reason shown.
  const setMode = (m: Mode, text = body) => {
    setRichNote('')
    if (m === 'edit' && !roundTripsCleanly(text)) {
      setRichNote('Trang này dùng cú pháp mà trình soạn thảo trực quan chưa giữ nguyên được (ví dụ HTML thô), nên mở dạng Markdown để không mất nội dung.')
      setModeState('raw')
      return
    }
    setModeState(m)
  }
  const startEdit = (text = body) => {
    setViewing(null); setHistory(null)
    if (fmt === 'md') setMode('edit', text)
    else if (fmt === 'html' || looksLikeHTML(text)) setMode('split', text)
    else setMode('raw', text)
  }

  const save = useCallback(async (overwrite = false): Promise<void> => {
    if (busy) return
    setBusy(true); setErr('')
    try {
      const r = await call('channels.wiki', {
        channel_id: channelID, op: 'save', path, body, base_mtime: overwrite ? '' : mtime,
      })
      setSaved(body); setMtime(r.mtime); if (r.page) setPage(r.page)
      writeDraft(channelID, path, null); setDraft(null)
      setModeState('view'); setRichNote('')
      onChanged()
      flash(r.page?.version ? `Đã lưu · v${r.page.version}` : 'Đã lưu')
    } catch (e: any) {
      const msg = String(e?.message ?? e)
      if (msg.includes('conflict') && confirm('Trang vừa được người khác (hoặc agent) sửa. Ghi đè bằng bản của bạn? (bản kia vẫn còn trong Lịch sử)')) {
        setBusy(false)
        return save(true)
      }
      setErr(msg)
    } finally { setBusy(false) }
  }, [busy, call, channelID, path, body, mtime, onChanged])

  const cancel = () => {
    if (dirty && !confirm('Bỏ những gì vừa sửa?')) return
    setBody(saved); writeDraft(channelID, path, null); setModeState('view'); setRichNote('')
  }

  // ⌘S saves while editing.
  useEffect(() => {
    if (!editing) return
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 's') { e.preventDefault(); save() }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [editing, save])

  const openHistory = async () => {
    setMenu(false)
    if (history) { setHistory(null); setViewing(null); setCompare(false); return }
    try {
      const r = await call('channels.wiki', { channel_id: channelID, op: 'history', path })
      setHistory(r.versions ?? [])
    } catch (e: any) { setErr(String(e?.message ?? e)) }
  }
  const viewVersion = async (v: WikiVersion) => {
    if (v.current) { setViewing(null); setCompare(false); return }
    try {
      const r = await call('channels.wiki', { channel_id: channelID, op: 'version', path, version: v.version })
      setViewing({ v: r.version ?? v, body: r.body })
    } catch (e: any) { setErr(String(e?.message ?? e)) }
  }
  const restore = async () => {
    if (!viewing || !confirm(`Khôi phục phiên bản v${viewing.v.version}? Bản hiện tại vẫn được giữ trong Lịch sử.`)) return
    setBusy(true)
    try {
      const r = await call('channels.wiki', { channel_id: channelID, op: 'save', path, body: viewing.body, base_mtime: mtime })
      setBody(viewing.body); setSaved(viewing.body); setMtime(r.mtime); if (r.page) setPage(r.page)
      setViewing(null); setCompare(false)
      const h = await call('channels.wiki', { channel_id: channelID, op: 'history', path })
      setHistory(h.versions ?? [])
      onChanged()
      flash(`Đã khôi phục thành v${r.page?.version ?? ''}`)
    } catch (e: any) { setErr(String(e?.message ?? e)) } finally { setBusy(false) }
  }

  const copyLink = async () => {
    setMenu(false)
    const url = location.origin + wikiHref(channelID, path)
    try { await navigator.clipboard.writeText(url); flash('Đã sao chép link trang') } catch { prompt('Link trang', url) }
  }
  const rename = async () => {
    setMenu(false)
    const to = prompt('Đường dẫn mới — đổi tên hoặc chuyển thư mục (giữ đuôi .md / .html …)', path)?.trim().replace(/^\/+/, '')
    if (!to || to === path) return
    try {
      await call('channels.wiki', { channel_id: channelID, op: 'rename', path, to })
      writeDraft(channelID, path, null)
      onChanged()
      navigate(wikiHref(channelID, to))
    } catch (e: any) { setErr(String(e?.message ?? e)) }
  }
  const remove = async () => {
    setMenu(false)
    if (!confirm(`Xoá trang "${page?.title ?? path}" cùng toàn bộ lịch sử của nó?`)) return
    try {
      await call('channels.wiki', { channel_id: channelID, op: 'delete', path })
      writeDraft(channelID, path, null)
      onDeleted()
    } catch (e: any) { setErr(String(e?.message ?? e)) }
  }
  const download = () => {
    setMenu(false)
    const a = document.createElement('a')
    a.href = URL.createObjectURL(new Blob([saved], { type: fmt === 'html' ? 'text/html' : 'text/plain' }))
    a.download = path.split('/').pop() ?? 'page'
    a.click()
    setTimeout(() => URL.revokeObjectURL(a.href), 10_000)
  }

  // A markdown page usually opens with its own "# Title"; the page header
  // already says it, so the document starts after it.
  const shownBody = viewing ? viewing.body : body
  const reading = useMemo(() => {
    if (fmt !== 'md' || !page) return shownBody
    const m = /^\s*#\s+(.+?)\s*#*\s*\n/.exec(shownBody)
    return m && m[1].trim() === (viewing?.v.title ?? page.title).trim() ? shownBody.slice(m[0].length) : shownBody
  }, [fmt, page, shownBody, viewing])

  // Links written in a page point at the pages beside it.
  const urlTransform = useCallback((url: string, key: string) => {
    if (!url || /^[a-z][a-z0-9+.-]*:/i.test(url) || url.startsWith('/') || url.startsWith('#')) return url
    const [rel, hash = ''] = url.split('#')
    const target = resolveRelative(path, rel.split('?')[0])
    if (key === 'href' && PAGE_EXT.test(target)) return wikiHref(channelID, target) + (hash ? '#' + hash : '')
    return hostedURL(channelID, target)
  }, [channelID, path])

  // [[Liên kết]]: resolved against the wiki's pages, opened in place.
  const wikiLinks = useMemo(() => ({
    pages: pages ?? [],
    href: (p: string) => wikiHref(channelID, p),
  }), [pages, channelID])

  // The outline: the document's headings, for the "On this page" column.
  // Each heading gets its anchor (headingSlug), so a link to page#mục — what
  // "Hỏi wiki" cites — lands on that section.
  useEffect(() => {
    if (fmt !== 'md' || editing) { setToc([]); return }
    const id = requestAnimationFrame(() => {
      const hs = Array.from(article.current?.querySelectorAll<HTMLElement>('h1, h2, h3, h4') ?? [])
      const seen = new Map<string, number>()
      for (const el of hs) {
        let slug = headingSlug(el.textContent ?? '')
        const n = seen.get(slug) ?? 0
        seen.set(slug, n + 1)
        if (n) slug += '-' + n
        if (slug && !el.id) el.id = slug
      }
      setToc(hs.filter(el => el.tagName !== 'H4').map(el => ({ level: Number(el.tagName[1]), text: el.textContent ?? '', el })))
      scrollToHash()
    })
    return () => cancelAnimationFrame(id)
  }, [fmt, editing, reading])

  // A link to a section of this page that is already open: no remount, so
  // follow the address ourselves.
  useEffect(() => {
    const on = () => requestAnimationFrame(scrollToHash)
    window.addEventListener('popstate', on)
    return () => window.removeEventListener('popstate', on)
  }, [])

  const refreshGenerated = async () => {
    setRefreshing(true); setErr('')
    try {
      const r = await call('channels.wiki', { channel_id: channelID, op: 'code_gen', refresh: true })
      flash(r?.title ? `Đã giao: ${r.title}` : 'Đã giao agent cập nhật')
    } catch (e: any) { setErr(String(e?.message ?? e)) } finally { setRefreshing(false) }
  }

  const diff = useMemo(() => compare && viewing ? diffLines(viewing.body, saved) : null, [compare, viewing, saved])

  if (loading && !page) return <div className="grid h-full place-items-center text-sm text-fg-subtle">Đang mở trang…</div>
  if (missing) return (
    <div className="grid h-full place-items-center p-6 text-center">
      <div>
        <p className="text-sm text-fg">Không có trang <code className="font-mono">{path}</code> trong wiki của {channelName}.</p>
        <p className="mt-1 text-xs text-fg-subtle">Có thể nó đã được đổi tên hoặc xoá.</p>
        <button onClick={() => navigate(wikiHref(channelID))} className="mt-3 text-xs text-indigo-300 hover:underline">← Về wiki của phòng</button>
      </div>
    </div>
  )

  const title = page?.title ?? path.split('/').pop() ?? path
  const segs = path.split('/').slice(0, -1)
  const isHTML = fmt === 'html' || (fmt !== 'md' && looksLikeHTML(shownBody))

  const editor = mode === 'edit'
    ? <WikiEditor key={path} value={body} onChange={setBody} />
    : <textarea value={body} onChange={e => setBody(e.target.value)} spellCheck={false} aria-label="Mã nguồn"
        className="chat-scroll h-full w-full resize-none bg-surface-sunken px-4 py-3 font-mono text-[13px] leading-5 text-fg outline-none" />
  const livePreview = isHTML
    ? <HtmlFrame html={body} title={title} />
    : fmt === 'md'
      ? <div className="chat-scroll h-full overflow-y-auto"><div className="mx-auto max-w-[820px] px-6 py-8"><MessageMarkdown doc urlTransform={urlTransform} wikiLinks={wikiLinks}>{body}</MessageMarkdown></div></div>
      : <pre className="h-full overflow-auto px-6 py-4 font-mono text-xs text-fg-muted whitespace-pre-wrap">{body}</pre>

  // The title and byline, placed by each layout: above a frame, in the
  // reading column, over a comparison.
  const header = (cls: string) => (
    <div className={cls}>
      <div className="flex items-start gap-3">
        <h1 className="min-w-0 flex-1 text-2xl font-semibold leading-tight text-fg sm:text-[28px]">{viewing?.v.title || title}</h1>
      </div>
      <div className="mt-2 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-fg-subtle">
        {kind && <span className={`rounded px-1.5 py-0.5 text-[11px] font-medium ${KINDS[kind].tone}`}>{KINDS[kind].icon} {KINDS[kind].label}</span>}
        {page?.generated && <span className="rounded bg-violet-500/15 px-1.5 py-0.5 text-[11px] font-medium text-violet-300"
          title="Trang này do agent sinh từ code. Lần làm mới sau sẽ ghi đè những gì sửa tay (lịch sử vẫn giữ).">⚙ tự sinh</span>}
        <span className={`rounded px-1.5 py-0.5 font-mono text-[11px] uppercase ${isHTML ? 'bg-orange-500/15 text-orange-300' : fmt === 'md' ? 'bg-indigo-500/15 text-indigo-300' : 'bg-gray-700/50 text-fg-muted'}`}>{isHTML ? 'html' : fmt}</span>
        {page?.created_by !== undefined && <span>Tạo bởi <b className="font-medium text-fg-muted">{who(page.created_by)}</b>{page.created_at ? ` · ${when(page.created_at)}` : ''}</span>}
        <span>· Sửa lần cuối {ago(viewing?.v.updated_at ?? mtime)} bởi <b className="font-medium text-fg-muted">{who(viewing?.v.updated_by ?? page?.updated_by)}</b></span>
        <button onClick={openHistory} className="hover:text-indigo-300" title="Xem các phiên bản">· v{viewing?.v.version ?? page?.version ?? 1}</button>
        <span>· {size(viewing?.v.bytes ?? page?.bytes ?? new Blob([saved]).size)}</span>
      </div>
    </div>
  )

  return (
    <div className="relative flex h-full min-h-0 flex-col">
      {/* Where the page sits, and what can be done with it. */}
      <div className="flex min-h-11 flex-wrap items-center gap-2 border-b border-line px-3 py-1.5 text-xs max-md:text-[13px] max-md:[&_button]:min-h-9">
        {onMenu && <button onClick={onMenu} className="rounded-lg px-2.5 text-fg-muted ring-1 ring-line md:hidden" aria-label="Danh sách trang">☰</button>}
        <nav className="flex min-w-0 flex-1 items-center gap-1 overflow-hidden text-fg-subtle max-md:[&>:not(.crumb-here)]:hidden" aria-label="Breadcrumb">
          <a href="/app/wiki" onClick={e => { e.preventDefault(); navigate('/app/wiki') }} className="shrink-0 hover:text-fg">Wiki</a>
          <span>›</span>
          <a href={wikiHref(channelID)} onClick={e => { e.preventDefault(); navigate(wikiHref(channelID)) }} className="max-w-[10rem] shrink-0 truncate hover:text-fg">{channelName}</a>
          {segs.map((s, i) => (
            <span key={i} className="flex min-w-0 items-center gap-1"><span>›</span><span className="truncate">{s === KINDS.plan.folder ? '📋 plans' : s === KINDS.doc.folder ? '📄 docs' : s}</span></span>
          ))}
          <span>›</span>
          <span className="crumb-here truncate text-fg-muted">{title}</span>
          {dirty && <span className="crumb-here shrink-0 text-warn">● chưa lưu</span>}
        </nav>

        <button onClick={() => setFocus(!focus)} aria-pressed={focus}
          title={focus ? 'Thoát toàn trang (Esc)' : 'Xem toàn trang: ẩn hai sidebar và tiêu đề (Esc để thoát)'}
          className={`hidden md:inline-flex shrink-0 rounded px-2 py-0.5 ring-1 ${focus ? 'bg-accent-soft text-fg ring-accent' : 'text-fg-muted ring-line hover:text-fg'}`}>
          {focus ? '⤡ Thoát toàn trang' : '⤢ Toàn trang'}
        </button>
        {editing ? (<>
          <div className="flex shrink-0 overflow-hidden rounded ring-1 ring-line-strong">
            {([...(fmt === 'md' ? [['edit', 'Soạn']] : []), ['raw', fmt === 'md' ? 'Markdown' : 'Mã nguồn'], ['split', 'Chia đôi']] as [Mode, string][]).map(([m, label]) => (
              <button key={m} onClick={() => setMode(m)} aria-pressed={mode === m}
                className={`px-2.5 py-0.5 ${mode === m ? 'bg-accent text-white' : 'text-fg-muted hover:text-fg'}`}>{label}</button>
            ))}
          </div>
          <button onClick={cancel} className="shrink-0 rounded px-2 py-0.5 text-fg-muted hover:text-fg">Huỷ</button>
          <button onClick={() => save()} disabled={!dirty || busy} title="Lưu (⌘S)"
            className="shrink-0 rounded bg-accent px-3 py-0.5 font-medium text-white disabled:bg-surface-hover disabled:text-fg-subtle">
            {busy ? 'Đang lưu…' : 'Lưu'}
          </button>
        </>) : (<>
          <button onClick={() => startEdit()} className="shrink-0 rounded bg-accent px-3 py-0.5 font-medium text-white">✎ Sửa</button>
          <button onClick={copyLink} className="max-md:hidden shrink-0 rounded px-2 py-0.5 text-fg-muted ring-1 ring-line hover:text-indigo-300" title="Sao chép link trang để gửi">🔗 Link</button>
          <button onClick={openHistory} aria-pressed={!!history}
            className={`max-md:hidden shrink-0 rounded px-2 py-0.5 ring-1 ${history ? 'text-indigo-300 ring-indigo-500/40' : 'text-fg-muted ring-line hover:text-fg'}`}>🕘 Lịch sử</button>
          <div className="relative shrink-0">
            <button onClick={() => setMenu(v => !v)} aria-label="Thêm" className="rounded px-2 py-0.5 text-fg-muted ring-1 ring-line hover:text-fg">⋯</button>
            {menu && (
              <div className="absolute right-0 top-7 z-20 w-52 rounded-lg bg-surface-raised py-1 ring-1 ring-line shadow-xl" onMouseLeave={() => setMenu(false)}>
                <button onClick={() => { setMenu(false); copyLink() }} className="block w-full px-3 py-1.5 text-left text-fg-muted hover:bg-surface-hover hover:text-fg md:hidden">Chép link trang</button>
                <button onClick={() => { setMenu(false); openHistory() }} className="block w-full px-3 py-1.5 text-left text-fg-muted hover:bg-surface-hover hover:text-fg md:hidden">Lịch sử phiên bản</button>
                <a href={hostedURL(channelID, path)} target="_blank" rel="noopener noreferrer" onClick={() => setMenu(false)}
                  className="block px-3 py-1.5 text-fg-muted hover:bg-surface-hover hover:text-fg">Mở file gốc ↗</a>
                <button onClick={download} className="block w-full px-3 py-1.5 text-left text-fg-muted hover:bg-surface-hover hover:text-fg">Tải về</button>
                <button onClick={rename} className="block w-full px-3 py-1.5 text-left text-fg-muted hover:bg-surface-hover hover:text-fg">Đổi tên / chuyển thư mục</button>
                <button onClick={remove} className="block w-full px-3 py-1.5 text-left text-red-300 hover:bg-surface-hover">Xoá trang</button>
              </div>
            )}
          </div>
        </>)}
      </div>

      {err && <div className="border-b border-red-900/50 bg-red-950/40 px-3 py-1 text-[12px] text-red-300">{err}</div>}
      {richNote && <div className="border-b border-warn/40 bg-surface-raised px-3 py-1.5 text-xs text-warn">{richNote}</div>}
      {stale && !editing && !viewing && (
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1 border-b border-amber-900/50 bg-amber-950/30 px-3 py-1.5 text-xs text-amber-200">
          <span>⚠ Có thể lỗi thời: {stale.changed?.length ?? 0} file đổi sau khi trang được viết
            {stale.commits ? ` (${stale.commits} commit)` : ''}
            {stale.changed?.length ? <> — <span className="font-mono text-[12px]">{stale.changed.slice(0, 4).join(', ')}{stale.changed.length > 4 ? ` +${stale.changed.length - 4}` : ''}</span></> : null}
          </span>
          {page?.generated === 'code' && (
            <button onClick={refreshGenerated} disabled={refreshing} className="rounded bg-amber-600 px-2 py-0.5 text-white disabled:opacity-50">
              {refreshing ? 'Đang giao…' : 'Giao agent cập nhật'}
            </button>
          )}
        </div>
      )}
      {page?.generated && editing && (
        <div className="border-b border-violet-900/50 bg-violet-950/30 px-3 py-1.5 text-xs text-violet-200">
          Trang tự sinh từ code: lần làm mới sau sẽ ghi đè những gì bạn sửa ở đây (bản cũ vẫn nằm trong Lịch sử).
        </div>
      )}
      {draft && !editing && (
        <div className="flex flex-wrap items-center gap-2 border-b border-indigo-900/50 bg-indigo-950/30 px-3 py-1.5 text-xs text-indigo-200">
          Bạn có bản nháp chưa lưu của trang này ({ago(draft.at)}).
          {draft.base !== mtime && <span className="text-warn">Trang đã được sửa sau đó — xem kỹ trước khi lưu.</span>}
          <button onClick={() => { setBody(draft.body); startEdit(draft.body); setDraft(null) }} className="rounded bg-brand px-2 py-0.5 text-white">Sửa tiếp</button>
          <button onClick={() => { writeDraft(channelID, path, null); setDraft(null) }} className="text-indigo-300 hover:underline">Bỏ nháp</button>
        </div>
      )}
      {viewing && (
        <div className="flex flex-wrap items-center gap-2 border-b border-amber-900/50 bg-amber-950/30 px-3 py-1.5 text-xs text-amber-200">
          Đang xem phiên bản <b>v{viewing.v.version}</b> — {when(viewing.v.updated_at)} bởi {who(viewing.v.updated_by)}.
          <button onClick={() => setCompare(v => !v)} aria-pressed={compare} className={`rounded px-2 py-0.5 ring-1 ${compare ? 'bg-amber-500/20 ring-amber-500/50' : 'ring-amber-700/60 hover:bg-amber-500/10'}`}>
            {compare ? 'Xem nội dung' : 'So với bản hiện tại'}
          </button>
          <button onClick={restore} disabled={busy} className="rounded bg-amber-600 px-2 py-0.5 text-white disabled:opacity-50">Khôi phục bản này</button>
          <button onClick={() => { setViewing(null); setCompare(false) }} className="text-amber-300 hover:underline">← Bản hiện tại</button>
        </div>
      )}

      <div className="flex min-h-0 flex-1">
        <div className="flex min-w-0 flex-1 flex-col">
          {editing ? (
            <div className="flex min-h-0 flex-1">
              {<div className={`min-w-0 ${mode === 'split' ? 'w-1/2 border-r border-line' : 'flex-1'}`}>{editor}</div>}
              {mode === 'split' && <div className="w-1/2 min-w-0">{livePreview}</div>}
            </div>
          ) : compare && viewing ? (
            <div className="chat-scroll min-h-0 flex-1 overflow-auto">
              {header('mx-auto max-w-[820px] px-5 pt-8 sm:px-10')}
              <DiffView lines={diff} from={viewing.v.version} to={page?.version ?? 0} />
            </div>
          ) : isHTML ? (
            <div className="flex min-h-0 flex-1 flex-col">
              {!focus && header('px-5 pt-4 pb-3 sm:px-8')}
              <div className={`min-h-0 flex-1 ${focus ? '' : 'border-t border-line'}`}>
                <HtmlFrame title={title}
                  src={hostedURL(channelID, path, viewing?.v.version, viewing ? undefined : mtime)} />
              </div>
            </div>
          ) : (
            <div className="chat-scroll min-h-0 flex-1 overflow-y-auto">
              <div className="mx-auto flex max-w-[1180px] gap-10 px-5 pb-16 sm:px-10">
                <div className="min-w-0 max-w-[820px] flex-1">
                {header(focus ? 'pt-6 pb-4' : 'pt-8 pb-6')}
                <div ref={article} data-wiki-article>
                  {fmt === 'md'
                    ? <MessageMarkdown doc urlTransform={urlTransform} wikiLinks={wikiLinks}>{reading}</MessageMarkdown>
                    : fmt === 'svg'
                      ? <div className="rounded bg-white p-6"><img alt={title} src={hostedURL(channelID, path, viewing?.v.version, mtime)} /></div>
                      : <pre className="whitespace-pre-wrap font-mono text-xs text-fg-muted">{shownBody}</pre>}
                </div>
                {back.length > 0 && !viewing && (
                  <section className="mt-10 border-t border-line pt-4" aria-label="Được nhắc tới ở">
                    <h2 className="mb-2 text-xs font-medium uppercase tracking-wider text-fg-subtle">Được nhắc tới ở</h2>
                    <ul className="flex flex-wrap gap-1.5">
                      {back.map(b => (
                        <li key={b.path}>
                          <a href={wikiHref(channelID, b.path)} onClick={e => { e.preventDefault(); navigate(wikiHref(channelID, b.path)) }}
                            title={b.path} className="block rounded-full bg-surface-raised px-2.5 py-0.5 text-xs text-fg-muted ring-1 ring-line hover:text-indigo-300">↩ {b.title || b.path}</a>
                        </li>
                      ))}
                    </ul>
                  </section>
                )}
                </div>
                {toc.length >= 3 && (
                  <aside className="sticky top-8 mt-8 hidden max-h-[80vh] w-56 shrink-0 self-start overflow-y-auto xl:block" aria-label="Trên trang này">
                    <div className="mb-2 text-[12px] font-medium uppercase tracking-wider text-fg-subtle">Trên trang này</div>
                    <ul className="space-y-1 border-l border-line">
                      {toc.map((h, i) => (
                        <li key={i}>
                          <button onClick={() => h.el.scrollIntoView({ behavior: 'smooth', block: 'start' })}
                            className="block w-full truncate py-0.5 text-left text-xs text-fg-subtle hover:text-indigo-300"
                            style={{ paddingLeft: `${(h.level - 1) * 10 + 10}px` }} title={h.text}>{h.text}</button>
                        </li>
                      ))}
                    </ul>
                  </aside>
                )}
              </div>
            </div>
          )}
        </div>

        {history && !editing && (
          <aside className="flex w-72 shrink-0 flex-col border-l border-line bg-surface" aria-label="Lịch sử trang">
            <div className="flex items-center border-b border-line px-3 py-2 text-xs">
              <span className="font-medium text-fg">Lịch sử trang</span>
              <span className="ml-1 text-fg-subtle">· {history.length} phiên bản</span>
              <button onClick={() => { setHistory(null); setViewing(null); setCompare(false) }} className="ml-auto text-fg-subtle hover:text-fg">✕</button>
            </div>
            <ol className="min-h-0 flex-1 overflow-y-auto p-1">
              {history.map(v => {
                const on = viewing ? viewing.v.version === v.version : v.current
                return (
                  <li key={v.version}>
                    <button onClick={() => viewVersion(v)}
                      className={`block w-full rounded px-2 py-1.5 text-left ${on ? 'bg-accent-soft' : 'hover:bg-surface-raised'}`}>
                      <div className="flex items-center gap-1.5 text-xs">
                        <span className="font-mono text-fg">v{v.version}</span>
                        {v.current && <span className="rounded bg-emerald-500/15 px-1 text-[11px] text-emerald-300">hiện tại</span>}
                        <span className="ml-auto text-[11px] text-fg-subtle">{size(v.bytes)}</span>
                      </div>
                      <div className="mt-0.5 truncate text-[12px] text-fg-subtle">{when(v.updated_at)} · {who(v.updated_by)}</div>
                      {v.title !== title && <div className="truncate text-[12px] text-fg-muted">“{v.title}”</div>}
                    </button>
                  </li>
                )
              })}
            </ol>
            <p className="border-t border-line px-3 py-2 text-[11px] leading-4 text-fg-subtle">Mỗi lần lưu làm thay đổi nội dung là một phiên bản; giữ 50 bản gần nhất.</p>
          </aside>
        )}
      </div>

      {toast && <div className="pointer-events-none absolute bottom-4 left-1/2 -translate-x-1/2 rounded-full bg-gray-900/90 px-3 py-1.5 text-xs text-white shadow-lg ring-1 ring-white/10">{toast}</div>}
    </div>
  )
}

function scrollToHash() {
  const h = decodeURIComponent(location.hash.slice(1))
  if (!h || /^L\d+$/.test(h)) return
  document.getElementById(h)?.scrollIntoView({ behavior: 'smooth', block: 'start' })
}

function DiffView({ lines, from, to }: { lines: ReturnType<typeof diffLines>; from: number; to: number }) {
  if (!lines) return <p className="mx-auto max-w-[820px] px-10 py-6 text-sm text-fg-subtle">Hai phiên bản quá dài để so sánh từng dòng ở đây.</p>
  const add = lines.filter(l => l.op === '+').length
  const del = lines.filter(l => l.op === '-').length
  return (
    <div className="mx-auto max-w-[820px] px-5 pb-16 pt-4 sm:px-10">
      <div className="mb-2 text-xs text-fg-subtle">
        v{from} → v{to}: <span className="text-emerald-300">+{add}</span> <span className="text-red-300">−{del}</span> dòng
      </div>
      {add + del === 0 ? <p className="text-sm text-fg-subtle">Nội dung giống hệt.</p> : (
        <div className="overflow-x-auto rounded-lg font-mono text-[12px] leading-5 ring-1 ring-line">
          {hunks(lines).map((h, i) => 'skipped' in h ? (
            <div key={i} className="bg-surface-raised px-3 py-0.5 text-[12px] text-fg-subtle">⋯ {h.skipped} dòng không đổi</div>
          ) : h.lines.map((l, j) => (
            <div key={`${i}-${j}`} className={`whitespace-pre-wrap px-3 ${l.op === '+' ? 'bg-emerald-500/10 text-emerald-200' : l.op === '-' ? 'bg-red-500/10 text-red-200 line-through decoration-red-400/40' : 'text-fg-muted'}`}>
              <span className="mr-2 select-none text-fg-subtle">{l.op}</span>{l.text || ' '}
            </div>
          )))}
        </div>
      )}
    </div>
  )
}
