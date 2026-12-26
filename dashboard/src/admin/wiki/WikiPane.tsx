import { useCallback, useEffect, useMemo, useState } from 'react'
import type { Channel } from '../types'
import { goHome, isDenied, navigate, wikiHref } from '../../lib/route'
import { type Call, type TreeNode, type WikiPageInfo, type WikiSearchHit, KINDS, Snippet, ago, archived, buildTree, formatOf, kindOf, who } from './lib'
import AskPanel from './AskPanel'
import PageView from './PageView'
import { useLayout } from '../../lib/layout'
import AddPageDialog, { type AddTab } from './AddPageDialog'

// The Wiki, on a page of its own — learnt from Confluence:
//
//   /app/wiki                  every room's wiki ("spaces"), and what changed lately
//   /app/wiki/<room>           one room's wiki: its page tree and an overview
//   /app/wiki/<room>/<page>    one page, read with its byline, outline and history
//
// Each page is a link that can be sent to someone, bookmarked and reloaded. It
// used to be a modal over the room: no address, so "read the plan" meant
// "open the room, open the wiki, find the page".
//
// A wiki still belongs to its room (project): the pages are rows of that room
// in the shared database, and who may read the room may read its wiki.

export default function WikiPane({ call, channelID, path }: {
  call: Call
  /** '' = every room's wiki. */
  channelID: string
  /** '' = the room's overview. */
  path: string
}) {
  if (!channelID) return <WikiHome call={call} />
  return <Space key={channelID} call={call} channelID={channelID} path={path} />
}

// --- one room's wiki ----------------------------------------------------------

function Space({ call, channelID, path }: { call: Call; channelID: string; path: string }) {
  const [pages, setPages] = useState<WikiPageInfo[] | null>(null)
  const [channel, setChannel] = useState<Channel | null>(null)
  const [rooms, setRooms] = useState<Channel[]>([])
  const [filter, setFilter] = useState('')
  const [err, setErr] = useState('')
  // Nothing of the room — its name, its pages, the page asked for — shows
  // until the server says the person may read it; a refusal goes home.
  // Held per room, so moving to another room hides the last one's until
  // that one is cleared too.
  const [allowedFor, setAllowedFor] = useState('')
  const [adding, setAdding] = useState<{ tab: AddTab; files?: File[] } | null>(null)
  const [dragging, setDragging] = useState(false)
  const [navOpen, setNavOpen] = useState(false)
  const [hits, setHits] = useState<WikiSearchHit[] | null>(null)
  const [searching, setSearching] = useState(false)
  const [asking, setAsking] = useState(false)
  const [genNote, setGenNote] = useState('')
  const [genBusy, setGenBusy] = useState(false)
  const { wikiNavHidden, setWikiNavHidden, focus, setFocus } = useLayout()
  // Leaving the wiki leaves full page: the next screen is not a page to read.
  useEffect(() => () => setFocus(false), [setFocus])
  const treeFolded = wikiNavHidden || focus

  const load = useCallback(async () => {
    try {
      const r = await call('channels.wiki', { channel_id: channelID, op: 'list' })
      setPages(r?.pages ?? []); setErr(''); setAllowedFor(channelID)
    } catch (e: any) {
      if (isDenied(e)) { goHome(); return }
      setErr(String(e?.message ?? e)); setPages([])
    }
  }, [call, channelID])
  useEffect(() => { load() }, [load])
  useEffect(() => {
    call('channels.list').then((cs: Channel[]) => {
      const list = (cs || []).filter(c => !archived(c))
      setRooms(list)
      setChannel(list.find(c => c.id === channelID) ?? null)
    }).catch(() => {})
  }, [call, channelID])
  useEffect(() => { setNavOpen(false) }, [path])

  const name = channel?.name ?? channelID
  const tree = useMemo(() => buildTree(pages ?? []), [pages])
  const q = filter.trim().toLowerCase()
  const found = q ? (pages ?? []).filter(p => p.title.toLowerCase().includes(q) || p.path.toLowerCase().includes(q)) : []
  const visible = (pages ?? []).filter(p => p.format !== 'other' || p.path.endsWith('.svg'))

  const open = (p: string) => navigate(wikiHref(channelID, p))

  // Full-text search: the title filter answers at once, the pages' text
  // after a pause in typing.
  useEffect(() => {
    if (q.length < 2) { setHits(null); setSearching(false); return }
    setSearching(true)
    let cancelled = false
    const id = setTimeout(() => {
      call('channels.wiki', { channel_id: channelID, op: 'search', q: filter.trim() })
        .then(r => { if (!cancelled) setHits(r?.results ?? []) })
        .catch(() => { if (!cancelled) setHits([]) })
        .finally(() => { if (!cancelled) setSearching(false) })
    }, 250)
    return () => { cancelled = true; clearTimeout(id) }
  }, [q, filter, call, channelID])
  const inBody = (hits ?? []).filter(h => !found.some(p => p.path === h.path) || h.snippet)

  const genCode = async () => {
    if (!confirm('Giao một agent đọc code của dự án và viết (hoặc làm mới) khu code/ trong wiki? Việc này tốn token.')) return
    setGenBusy(true); setGenNote('')
    try {
      const r = await call('channels.wiki', { channel_id: channelID, op: 'code_gen' })
      setGenNote(r?.title ? `Đã giao task: ${r.title}` : 'Đã giao task sinh wiki Code')
    } catch (e: any) { setGenNote(String(e?.message ?? e)) } finally { setGenBusy(false) }
  }

  if (allowedFor !== channelID) {
    return <div className="p-6 text-sm text-fg-subtle">{err ? 'Không mở được wiki lúc này.' : 'Đang tải…'}</div>
  }

  const sidebar = (
    <aside className={`${navOpen ? 'fixed inset-y-0 left-0 z-30 flex max-w-[85vw] shadow-2xl' : 'hidden'} w-72 shrink-0 flex-col border-r border-line bg-surface md:static md:shadow-none ${treeFolded && !navOpen ? 'md:hidden' : 'md:flex'}`}>
      <div className="border-b border-line px-3 py-3">
        <div className="flex items-center gap-2">
          <span className="grid h-8 w-8 shrink-0 place-items-center rounded-lg bg-accent-soft text-base">📚</span>
          <div className="min-w-0 flex-1">
            <select value={channelID} onChange={e => navigate(wikiHref(e.target.value))} aria-label="Chọn phòng"
              className="w-full truncate bg-transparent text-sm font-semibold text-fg outline-none">
              {!rooms.some(r => r.id === channelID) && <option value={channelID}>{name}</option>}
              {rooms.filter(r => r.kind === 'channel' || r.id === channelID).map(r => <option key={r.id} value={r.id}>{r.name}</option>)}
            </select>
            <div className="text-[12px] text-fg-subtle">Wiki dự án · {visible.length} trang</div>
          </div>
          {navOpen && <button onClick={() => setNavOpen(false)} className="text-fg-subtle md:hidden" aria-label="Đóng">✕</button>}
          <button onClick={() => setWikiNavHidden(true)} title="Thu gọn danh sách trang" aria-label="Thu gọn danh sách trang"
            className="hidden md:block shrink-0 rounded px-1 text-fg-subtle hover:bg-surface-hover hover:text-fg">«</button>
        </div>
        <div className="mt-3 flex gap-1.5">
          <button onClick={() => setAdding({ tab: 'new' })} className="flex-1 rounded bg-accent px-2 py-1 text-xs font-medium text-white">+ Trang mới</button>
          <button onClick={() => setAdding({ tab: 'paste' })} title="Dán hoặc tải lên plan / doc (md, html) — kể cả Claude artifact"
            className="flex-1 rounded px-2 py-1 text-xs text-fg-muted ring-1 ring-line-strong hover:text-indigo-300">⇪ Nhập plan/doc</button>
        </div>
        <div className="mt-2 flex gap-1.5">
          <input value={filter} onChange={e => setFilter(e.target.value)} placeholder="Tìm trang, cả nội dung…"
            className="min-w-0 flex-1 rounded bg-surface-raised px-2 py-1 text-xs text-fg ring-1 ring-line outline-none focus:ring-line-strong" />
          <button onClick={() => setAsking(v => !v)} aria-pressed={asking} title="Hỏi wiki: trả lời từ các trang, có trích nguồn"
            className={`shrink-0 rounded px-2 py-1 text-xs ring-1 ${asking ? 'bg-accent-soft text-fg ring-accent' : 'text-fg-muted ring-line-strong hover:text-indigo-300'}`}>💬 Hỏi</button>
        </div>
      </div>
      <nav className="chat-scroll min-h-0 flex-1 overflow-y-auto px-1.5 py-2 text-sm">
        <button onClick={() => navigate(wikiHref(channelID))}
          className={`mb-1 flex w-full items-center gap-2 rounded px-2 py-1 text-left text-xs ${!path ? 'bg-accent-soft text-fg' : 'text-fg-muted hover:bg-surface-raised'}`}>
          🏠 Tổng quan
        </button>
        {q ? (<>
          {found.length > 0 && <div className="px-2 pb-1 pt-2 text-[11px] font-medium uppercase tracking-wider text-fg-subtle">Tiêu đề</div>}
          {found.map(p => <PageLink key={p.path} p={p} active={p.path === path} depth={0} onOpen={open} href={wikiHref(channelID, p.path)} />)}
          {q.length >= 2 && (<>
            <div className="px-2 pb-1 pt-3 text-[11px] font-medium uppercase tracking-wider text-fg-subtle">Trong nội dung{searching ? ' …' : ''}</div>
            {hits !== null && inBody.length === 0 && !searching && <p className="px-2 text-xs text-fg-subtle">Không thấy trong nội dung trang nào.</p>}
            {inBody.map(h => (
              <a key={h.path} href={wikiHref(channelID, h.path)}
                onClick={e => { if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return; e.preventDefault(); open(h.path) }}
                className={`block rounded px-2 py-1.5 ${h.path === path ? 'bg-accent-soft' : 'hover:bg-surface-raised'}`}>
                <span className="block truncate text-[13px] text-fg">{h.title}</span>
                {h.snippet && <span className="mt-0.5 line-clamp-2 block text-[12px] leading-4 text-fg-subtle"><Snippet text={h.snippet} /></span>}
              </a>
            ))}
          </>)}
          {found.length === 0 && q.length < 2 && <p className="px-2 py-2 text-xs text-fg-subtle">Không có trang nào khớp.</p>}
        </>) : (
          <>
            <div className="px-2 pb-1 pt-2 text-[11px] font-medium uppercase tracking-wider text-fg-subtle">Các trang</div>
            {pages === null ? <p className="px-2 text-xs text-fg-subtle">Đang tải…</p> :
              tree.length === 0 ? <p className="px-2 text-xs text-fg-subtle">Chưa có trang nào.</p> :
                tree.map(n => <TreeItem key={n.path} n={n} depth={0} active={path} onOpen={open} channelID={channelID} />)}
          </>
        )}
      </nav>
      <div className="border-t border-line px-3 py-2">
        <button onClick={genCode} disabled={genBusy} title="Agent đọc code của dự án và viết khu code/ (tổng quan, kiến trúc, từng module) có trích file:dòng"
          className="w-full rounded px-2 py-1 text-xs text-fg-muted ring-1 ring-line-strong hover:text-violet-300 disabled:opacity-50">
          {genBusy ? 'Đang giao…' : '⚙ Sinh wiki Code'}
        </button>
        {genNote && <p className="mt-1 text-[12px] text-fg-subtle">{genNote}</p>}
      </div>
      <a href={`/app/messages/${encodeURIComponent(channelID)}`}
        onClick={e => { e.preventDefault(); navigate(`/app/messages/${encodeURIComponent(channelID)}`) }}
        className="border-t border-line px-3 py-2 text-[12px] text-fg-subtle hover:text-fg">← Về phòng #{name}</a>
    </aside>
  )

  return (
    <div
      className="relative flex h-full min-h-0 bg-surface"
      onDragOver={e => { if (Array.from(e.dataTransfer.types).includes('Files')) { e.preventDefault(); setDragging(true) } }}
      onDragLeave={e => { if (e.currentTarget === e.target) setDragging(false) }}
      onDrop={e => {
        if (!Array.from(e.dataTransfer.types).includes('Files')) return
        e.preventDefault(); setDragging(false)
        setAdding({ tab: 'file', files: Array.from(e.dataTransfer.files) })
      }}
    >
      {dragging && (
        <div className="pointer-events-none absolute inset-0 z-40 grid place-items-center bg-indigo-500/10 text-sm text-indigo-200 ring-2 ring-inset ring-indigo-400">
          Thả file .md / .html để thêm vào wiki của {name}
        </div>
      )}
      {sidebar}
      {treeFolded && !focus && (
        <button onClick={() => setWikiNavHidden(false)} title="Hiện danh sách trang" aria-label="Hiện danh sách trang"
          className="hidden md:flex w-5 shrink-0 items-start justify-center pt-3 border-r border-line bg-surface text-fg-subtle hover:text-fg hover:bg-surface-hover">»</button>
      )}
      {navOpen && <div className="fixed inset-0 z-20 bg-black/40 md:hidden" onClick={() => setNavOpen(false)} />}
      <main className="flex min-w-0 flex-1 flex-col">
        {err && <div className="border-b border-red-900/50 bg-red-950/40 px-3 py-1 text-xs text-red-300">{err}</div>}
        {asking && <AskPanel call={call} channelID={channelID} onClose={() => setAsking(false)} />}
        <div className="min-h-0 flex-1">{path ? (
          <PageView key={path} call={call} channelID={channelID} channelName={name} path={path} pages={pages ?? undefined}
            onChanged={load}
            onDeleted={() => { load(); navigate(wikiHref(channelID)) }}
            onMenu={() => setNavOpen(true)} />
        ) : (
          <SpaceHome channel={channel} channelID={channelID} name={name} pages={pages} onOpen={open}
            onAdd={tab => setAdding({ tab })} onMenu={() => setNavOpen(true)} />
        )}</div>
      </main>
      {adding && (
        <AddPageDialog call={call} channelID={channelID} pages={pages ?? []}
          initialTab={adding.tab} initialFiles={adding.files}
          onClose={() => setAdding(null)}
          onDone={async (p, edit) => {
            setAdding(null)
            await load()
            navigate(wikiHref(channelID, p) + (edit ? '?edit=1' : ''))
          }} />
      )}
    </div>
  )
}

function icon(p?: WikiPageInfo): string {
  if (!p) return '📁'
  const k = kindOf(p.path)
  if (k) return KINDS[k].icon
  const f = formatOf(p.path)
  return f === 'html' ? '🌐' : f === 'md' ? '📝' : f === 'svg' ? '🖼️' : '📃'
}

function PageLink({ p, active, depth, onOpen, href }: { p: WikiPageInfo; active: boolean; depth: number; onOpen: (p: string) => void; href: string }) {
  return (
    <a href={href} onClick={e => { if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return; e.preventDefault(); onOpen(p.path) }}
      title={`${p.path} · ${ago(p.mtime)}${p.updated_by ? ' · ' + who(p.updated_by) : ''}`}
      className={`flex cursor-pointer items-center gap-1.5 rounded py-1 pr-2 text-[13px] ${active ? 'bg-accent-soft text-fg' : 'text-fg-muted hover:bg-surface-raised hover:text-fg'}`}
      style={{ paddingLeft: `${depth * 14 + 22}px` }}>
      <span className="shrink-0 text-xs">{icon(p)}</span>
      <span className="truncate">{p.title}</span>
      {p.generated && <span className="shrink-0 text-[11px] text-violet-300" title="Trang tự sinh từ code">⚙</span>}
      {p.stale && <span className="ml-auto h-1.5 w-1.5 shrink-0 rounded-full bg-amber-400" title="Có thể lỗi thời: code nó mô tả đã đổi" />}
    </a>
  )
}

function TreeItem({ n, depth, active, onOpen, channelID }: { n: TreeNode; depth: number; active: string; onOpen: (p: string) => void; channelID: string }) {
  const holdsActive = active === n.path || active.startsWith(n.path + '/')
  const [open, setOpen] = useState(depth === 0 || holdsActive)
  useEffect(() => { if (holdsActive) setOpen(true) }, [holdsActive])
  if (!n.folder) return <PageLink p={n.page!} active={active === n.path} depth={depth} onOpen={onOpen} href={wikiHref(channelID, n.path)} />
  const label = n.path === KINDS.plan.folder ? 'Plans' : n.path === KINDS.doc.folder ? 'Docs' : n.page?.title ?? n.name
  const isActive = n.page && active === n.page.path
  return (
    <div>
      <div className={`flex items-center rounded text-[13px] ${isActive ? 'bg-accent-soft text-fg' : 'text-fg-muted hover:bg-surface-raised hover:text-fg'}`}
        style={{ paddingLeft: `${depth * 14 + 4}px` }}>
        <button onClick={() => setOpen(v => !v)} aria-label={open ? 'Thu gọn' : 'Mở rộng'} aria-expanded={open}
          className="grid h-6 w-[18px] shrink-0 place-items-center text-[11px] text-fg-subtle hover:text-fg">{open ? '▾' : '▸'}</button>
        <button onClick={() => n.page ? onOpen(n.page.path) : setOpen(v => !v)} className="flex min-w-0 flex-1 items-center gap-1.5 py-1 pr-2 text-left">
          <span className="shrink-0 text-xs">{n.path === KINDS.plan.folder ? KINDS.plan.icon : n.path === KINDS.doc.folder ? KINDS.doc.icon : n.page ? icon(n.page) : '📁'}</span>
          <span className="truncate">{label}</span>
          <span className="ml-auto shrink-0 text-[11px] text-fg-subtle">{count(n)}</span>
        </button>
      </div>
      {open && n.children.map(c => <TreeItem key={c.path + (c.folder ? '/' : '')} n={c} depth={depth + 1} active={active} onOpen={onOpen} channelID={channelID} />)}
    </div>
  )
}

function count(n: TreeNode): number {
  return n.children.reduce((s, c) => s + (c.folder ? count(c) + (c.page ? 1 : 0) : 1), 0)
}

// The room's overview, when no page is open: what is in it, newest first,
// plans and docs apart — Confluence's space home.
function SpaceHome({ channel, channelID, name, pages, onOpen, onAdd, onMenu }: {
  channel: Channel | null; channelID: string; name: string; pages: WikiPageInfo[] | null
  onOpen: (p: string) => void; onAdd: (tab: AddTab) => void; onMenu: () => void
}) {
  const list = (pages ?? []).filter(p => p.format !== 'other' || p.path.endsWith('.svg'))
  const home = list.find(p => /^(readme|index|home|overview|tong-quan)\.(md|html)$/i.test(p.path))
  const plans = list.filter(p => kindOf(p.path) === 'plan')
  const docs = list.filter(p => kindOf(p.path) === 'doc')
  const recent = [...list].sort((a, b) => b.mtime.localeCompare(a.mtime)).slice(0, 12)
  return (
    <div className="chat-scroll h-full overflow-y-auto">
      <div className="mx-auto max-w-[980px] px-4 pb-8 pt-4 sm:px-10 md:pt-8">
        <div className="flex items-start gap-3">
          <button onClick={onMenu} className="grid h-10 w-10 shrink-0 place-items-center rounded-lg text-fg-muted ring-1 ring-line md:hidden" aria-label="Danh sách trang">☰</button>
          <div className="min-w-0 flex-1">
            <div className="text-xs text-fg-subtle">
              <a href="/app/wiki" onClick={e => { e.preventDefault(); navigate('/app/wiki') }} className="hover:text-fg">Wiki</a> › {name}
            </div>
            <h1 className="mt-1 text-[28px] font-semibold leading-tight text-fg">Wiki · {name}</h1>
            {channel?.purpose && <p className="mt-1 text-sm text-fg-muted">{channel.purpose}</p>}
            <p className="mt-1 text-xs text-fg-subtle">{list.length} trang{recent[0] ? ` · cập nhật ${ago(recent[0].mtime)}` : ''}</p>
          </div>
        </div>
        <div className="mt-5 flex flex-wrap gap-2">
          <button onClick={() => onAdd('new')} className="rounded bg-accent px-3 py-1.5 text-xs font-medium text-white">+ Trang mới</button>
          <button onClick={() => onAdd('paste')} className="rounded px-3 py-1.5 text-xs text-fg-muted ring-1 ring-line-strong hover:text-indigo-300">⇪ Dán plan / doc HTML</button>
          <button onClick={() => onAdd('file')} className="rounded px-3 py-1.5 text-xs text-fg-muted ring-1 ring-line-strong hover:text-indigo-300">Tải file lên</button>
          <button onClick={() => onAdd('artifact')} className="rounded px-3 py-1.5 text-xs text-fg-muted ring-1 ring-line-strong hover:text-indigo-300">Từ artifact của task</button>
        </div>

        {pages !== null && list.length === 0 && (
          <div className="mt-8 rounded-xl border border-dashed border-line-strong p-6 text-sm text-fg-muted">
            <p className="font-medium text-fg">Wiki của {name} chưa có trang nào.</p>
            <p className="mt-2">Mỗi trang có link riêng để gửi cho người khác. Đưa plan hoặc doc vào bằng các nút ở trên, thả file .md/.html vào đây, hoặc nhờ agent:</p>
            <code className="mt-2 block break-all rounded bg-surface-sunken px-3 py-2 font-mono text-xs text-fg-muted">bomclaw wiki put --channel {channelID} --kind plan --file plan.md</code>
          </div>
        )}

        {home && (
          <button onClick={() => onOpen(home.path)} className="mt-6 block w-full rounded-xl bg-surface-raised p-4 text-left ring-1 ring-line hover:ring-line-strong">
            <div className="text-[12px] uppercase tracking-wider text-fg-subtle">Trang chủ</div>
            <div className="mt-1 text-base font-medium text-fg">{home.title}</div>
          </button>
        )}

        <div className="mt-8 grid grid-cols-1 gap-6 lg:grid-cols-2">
          {plans.length > 0 && <Section title="📋 Plans" pages={plans} onOpen={onOpen} />}
          {docs.length > 0 && <Section title="📄 Docs" pages={docs} onOpen={onOpen} />}
        </div>
        {recent.length > 0 && <div className="mt-8"><Section title="Cập nhật gần đây" pages={recent} onOpen={onOpen} wide /></div>}
      </div>
    </div>
  )
}

function Section({ title, pages, onOpen, wide }: { title: string; pages: WikiPageInfo[]; onOpen: (p: string) => void; wide?: boolean }) {
  const sorted = wide ? pages : [...pages].sort((a, b) => b.mtime.localeCompare(a.mtime))
  return (
    <section>
      <h2 className="mb-2 text-sm font-semibold text-fg">{title}</h2>
      <ul className="divide-y divide-line overflow-hidden rounded-xl ring-1 ring-line">
        {sorted.map(p => (
          <li key={p.path}>
            <button onClick={() => onOpen(p.path)} className="flex w-full items-center gap-3 px-3 py-2 text-left hover:bg-surface-raised">
              <span className="shrink-0">{icon(p)}</span>
              <span className="min-w-0 flex-1">
                <span className="block truncate text-sm text-fg">{p.title}</span>
                <span className="block truncate font-mono text-[11px] text-fg-subtle">{p.path}</span>
              </span>
              <span className="shrink-0 text-right text-[12px] text-fg-subtle">
                {ago(p.mtime)}<span className="max-md:hidden"><br />{who(p.updated_by)}{p.version && p.version > 1 ? ` · v${p.version}` : ''}</span>
              </span>
            </button>
          </li>
        ))}
      </ul>
    </section>
  )
}

// --- every room's wiki ------------------------------------------------------

function WikiHome({ call }: { call: Call }) {
  const [rows, setRows] = useState<{ c: Channel; pages: WikiPageInfo[] }[] | null>(null)
  const [err, setErr] = useState('')
  useEffect(() => {
    let cancelled = false
    ;(async () => {
      try {
        // Every project room the viewer can read — joined or not: a room's
        // wiki is readable by whoever may read the room.
        const cs: Channel[] = ((await call('channels.list')) || []).filter((c: Channel) => !archived(c) && c.kind === 'channel')
        const out = await Promise.all(cs.map(async c => {
          try {
            const r = await call('channels.wiki', { channel_id: c.id, op: 'list' })
            return { c, pages: (r?.pages ?? []) as WikiPageInfo[] }
          } catch { return { c, pages: [] } }
        }))
        if (!cancelled) setRows(out)
      } catch (e: any) { if (!cancelled) setErr(String(e?.message ?? e)) }
    })()
    return () => { cancelled = true }
  }, [call])

  const pagesOf = (ps: WikiPageInfo[]) => ps.filter(p => p.format !== 'other' || p.path.endsWith('.svg'))
  const spaces = (rows ?? []).map(r => ({ ...r, pages: pagesOf(r.pages) }))
    .sort((a, b) => (b.pages[0]?.mtime ?? '').localeCompare(a.pages[0]?.mtime ?? '') || a.c.name.localeCompare(b.c.name))
  const recent = spaces.flatMap(s => s.pages.map(p => ({ c: s.c, p })))
    .sort((a, b) => b.p.mtime.localeCompare(a.p.mtime)).slice(0, 15)

  return (
    <div className="chat-scroll h-full overflow-y-auto bg-surface">
      <div className="mx-auto max-w-[1080px] px-4 pb-8 pt-4 sm:px-10 md:pt-8">
        <h1 className="text-[28px] font-semibold text-fg">📚 Wiki</h1>
        <p className="mt-1 text-sm text-fg-muted">Plan, doc và báo cáo của từng dự án — mỗi phòng một wiki, mỗi trang một link riêng.</p>
        {err && <p className="mt-4 text-xs text-red-300">{err}</p>}
        {rows === null && !err && <p className="mt-6 text-sm text-fg-subtle">Đang tải…</p>}
        {rows !== null && spaces.length === 0 && <p className="mt-6 text-sm text-fg-subtle">Chưa có phòng dự án nào. Mỗi phòng có một wiki riêng.</p>}

        {spaces.length > 0 && (
          <div className="mt-6 grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
            {spaces.map(({ c, pages }) => (
              <a key={c.id} href={wikiHref(c.id)} onClick={e => { e.preventDefault(); navigate(wikiHref(c.id)) }}
                className="block rounded-xl bg-surface-raised p-4 ring-1 ring-line hover:ring-line-strong">
                <div className="flex items-center gap-2">
                  <span className="grid h-8 w-8 place-items-center rounded-lg bg-accent-soft">📚</span>
                  <span className="min-w-0 flex-1 truncate font-medium text-fg">{c.name}</span>
                </div>
                {c.purpose && <p className="mt-2 line-clamp-2 text-xs text-fg-muted">{c.purpose}</p>}
                <p className="mt-2 text-[12px] text-fg-subtle">
                  {pages.length ? `${pages.length} trang · ${pages.filter(p => kindOf(p.path) === 'plan').length} plan · ${pages.filter(p => kindOf(p.path) === 'doc').length} doc · ${ago(pages[0].mtime)}` : 'chưa có trang'}
                </p>
              </a>
            ))}
          </div>
        )}

        {recent.length > 0 && (
          <section className="mt-10">
            <h2 className="mb-2 text-sm font-semibold text-fg">Cập nhật gần đây</h2>
            <ul className="divide-y divide-line overflow-hidden rounded-xl ring-1 ring-line">
              {recent.map(({ c, p }) => (
                <li key={c.id + p.path}>
                  <a href={wikiHref(c.id, p.path)} onClick={e => { e.preventDefault(); navigate(wikiHref(c.id, p.path)) }}
                    className="flex items-center gap-3 px-3 py-2 hover:bg-surface-raised">
                    <span className="shrink-0">{icon(p)}</span>
                    <span className="min-w-0 flex-1">
                      <span className="block truncate text-sm text-fg">{p.title}</span>
                      <span className="block truncate text-[12px] text-fg-subtle">{c.name} · <span className="font-mono">{p.path}</span></span>
                    </span>
                    <span className="shrink-0 text-right text-[12px] text-fg-subtle">{ago(p.mtime)}<br />{who(p.updated_by)}</span>
                  </a>
                </li>
              ))}
            </ul>
          </section>
        )}
      </div>
    </div>
  )
}
