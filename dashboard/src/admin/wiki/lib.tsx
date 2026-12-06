// What the wiki's views share: how a page is named, what it is, where it is
// read. Pure functions where possible — easier to check than a browser.

export type Call = (method: string, params?: any) => Promise<any>

/** One page as listed: the byline without the body. */
export interface WikiPageInfo {
  path: string
  title: string
  format: string
  bytes: number
  mtime: string
  updated_by?: string
  created_by?: string
  created_at?: string
  version?: number
  /** Set when a file the page covers changed after it was written. */
  stale?: WikiStale | null
  /** 'code' for a page the code wiki generates; '' for one people write. */
  generated?: string
}

/** Why a page may be out of date: files it covers changed since it was saved. */
export interface WikiStale { since?: string; changed?: string[]; commits?: number }

export interface WikiSearchHit { path: string; title: string; format: string; snippet: string; updated_at?: string }

export interface WikiAskSource { n: number; path: string; title: string; heading?: string; url?: string }

/** A search snippet, its matches marked \u0002…\u0003 by the server, as
 *  React nodes — never as HTML, since the snippet is the page's own text. */
export function Snippet({ text }: { text: string }) {
  const parts = text.split(/(\u0002[^\u0003]*\u0003)/)
  return <>{parts.map((p, i) => p.startsWith('\u0002')
    ? <mark key={i} className="rounded bg-amber-400/25 px-0.5 text-fg">{p.slice(1, -1)}</mark>
    : <span key={i}>{p.replace(/[\u0002\u0003]/g, '')}</span>)}</>
}

/** headingSlug is a heading's anchor: lowercase, letters and digits of any
 *  script kept, the rest dashes — "Kiến trúc & dữ liệu" → "kiến-trúc-dữ-liệu". */
export function headingSlug(s: string): string {
  return s.trim().toLowerCase().replace(/[^\p{L}\p{N}]+/gu, '-').replace(/^-+|-+$/g, '')
}

export interface WikiVersion {
  version: number
  title: string
  bytes: number
  updated_by?: string
  updated_at: string
  current?: boolean
}

/** The kinds a page is uploaded as, each with the folder it lands in. A plan
 *  is what will be done; a doc is how something is. */
export const KINDS = {
  plan: { folder: 'plans', label: 'Plan', icon: '📋', tone: 'bg-violet-500/15 text-violet-300' },
  doc: { folder: 'docs', label: 'Doc', icon: '📄', tone: 'bg-emerald-500/15 text-emerald-300' },
} as const
export type Kind = keyof typeof KINDS | ''

export const PAGE_EXT = /\.(md|markdown|html?|txt|json|csv|svg)$/i

export function looksLikeHTML(s: string): boolean {
  return /^\s*(<!doctype html|<html[\s>]|<head[\s>]|<body[\s>])/i.test(s)
}

export function formatOf(path: string): string {
  const ext = path.split('.').pop()?.toLowerCase() ?? ''
  if (ext === 'md' || ext === 'markdown') return 'md'
  if (ext === 'html' || ext === 'htm') return 'html'
  return ext
}

/** kindOf reads a page's kind from its folder: plans/… or docs/…. */
export function kindOf(path: string): Kind {
  const top = path.split('/')[0]
  for (const [k, v] of Object.entries(KINDS)) if (v.folder === top && path.includes('/')) return k as Kind
  return ''
}

/** A file name from a title: ascii, dashes, kept short. Matches the server's
 *  WikiSlug, so a page named here and one named by `bomclaw wiki put` agree. */
export function slugify(s: string): string {
  return s.normalize('NFD').replace(/[̀-ͯ]/g, '').replace(/đ/g, 'd').replace(/Đ/g, 'D')
    .toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 60).replace(/-+$/, '') || 'trang'
}

/** titleOf is what a document calls itself: the first # or ## heading of
 *  markdown, the <title> (else first <h1>) of HTML. */
export function titleOf(body: string, html: boolean): string {
  const head = body.slice(0, 8192)
  let m: RegExpExecArray | null
  if (html) {
    m = /<title[^>]*>([\s\S]*?)<\/title>/i.exec(head) ?? /<h1[^>]*>([\s\S]*?)<\/h1>/i.exec(head)
  } else {
    m = /^#{1,2}\s+(.+?)\s*#*\s*$/m.exec(head)
  }
  if (!m) return ''
  const t = m[1].replace(/<[^>]+>/g, '').replace(/\s+/g, ' ').trim()
  const el = document.createElement('textarea')
  el.innerHTML = t // &amp; and friends, as the page shows them
  return el.value.slice(0, 120)
}

/** suggestPath names an uploaded page the way the server does: the kind's
 *  folder, a slug of the title, the format's extension. */
export function suggestPath(kind: Kind, title: string, body: string, fileName = '', folder = ''): string {
  const html = /\.html?$/i.test(fileName) || (!/\.(md|markdown|txt|json|csv|svg)$/i.test(fileName) && looksLikeHTML(body))
  let ext = html ? 'html' : 'md'
  const m = /\.(txt|json|csv|svg)$/i.exec(fileName)
  if (m) ext = m[1].toLowerCase()
  const name = title.trim() || titleOf(body, html) || fileName.replace(/\.[^.]+$/, '') || 'trang'
  const dir = folder || (kind ? KINDS[kind].folder : '')
  return `${dir ? dir + '/' : ''}${slugify(name)}.${ext}`
}

/** Where a page's own file is hosted, sandboxed: the frame an HTML page is
 *  read in, and the link to open it alone. */
export function hostedURL(channelID: string, path: string, version?: number, bust?: string): string {
  const u = `/wiki/${encodeURIComponent(channelID)}/${path.split('/').map(encodeURIComponent).join('/')}`
  const q = new URLSearchParams()
  if (version) q.set('v', String(version))
  if (bust) q.set('t', bust)
  const qs = q.toString()
  return qs ? `${u}?${qs}` : u
}

/** resolveRelative joins a link written in a page to the page's folder:
 *  "../docs/a.md" from "plans/x.md" is "docs/a.md". */
export function resolveRelative(fromPath: string, href: string): string {
  const parts = fromPath.split('/').slice(0, -1)
  for (const seg of href.split('/')) {
    if (seg === '' || seg === '.') continue
    if (seg === '..') parts.pop()
    else parts.push(seg)
  }
  return parts.join('/')
}

/** archived says whether a room was archived. The server sends a zero time
 *  ("0001-01-01T…") for a room that never was, which is truthy. */
export function archived(c: { archived_at?: string }): boolean {
  return !!c.archived_at && !c.archived_at.startsWith('0001-')
}

export function ago(iso?: string): string {
  if (!iso) return ''
  const s = (Date.now() - new Date(iso).getTime()) / 1000
  if (s < 60) return 'vừa xong'
  if (s < 3600) return `${Math.floor(s / 60)} phút trước`
  if (s < 86400) return `${Math.floor(s / 3600)} giờ trước`
  if (s < 86400 * 30) return `${Math.floor(s / 86400)} ngày trước`
  return new Date(iso).toLocaleDateString('vi-VN')
}

export function when(iso?: string): string {
  if (!iso) return ''
  return new Date(iso).toLocaleString('vi-VN', { dateStyle: 'medium', timeStyle: 'short' })
}

export function size(n: number): string {
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(n < 10240 ? 1 : 0)} KB`
  return `${(n / 1024 / 1024).toFixed(1)} MB`
}

/** Who someone is, as a byline says it. */
export function who(id?: string): string {
  if (!id || id === 'owner') return 'bạn'
  if (id === 'import') return 'nhập từ file'
  if (id === 'cli') return 'dòng lệnh'
  return id
}

export interface TreeNode {
  name: string // the segment
  path: string // full path: a page's, or a folder's without a trailing slash
  folder: boolean
  page?: WikiPageInfo // a page; for a folder, its own page (docs.md beside docs/)
  children: TreeNode[]
}

/** buildTree turns the flat list of paths into folders and pages: folders
 *  first, then pages by title. A page named like its folder (docs.md beside
 *  docs/) is that folder's own page, as a parent page is in Confluence. */
export function buildTree(pages: WikiPageInfo[]): TreeNode[] {
  const root: TreeNode = { name: '', path: '', folder: true, children: [] }
  for (const p of pages) {
    const segs = p.path.split('/')
    let at = root
    for (let i = 0; i < segs.length - 1; i++) {
      const fp = segs.slice(0, i + 1).join('/')
      let f = at.children.find(c => c.folder && c.path === fp)
      if (!f) { f = { name: segs[i], path: fp, folder: true, children: [] }; at.children.push(f) }
      at = f
    }
    at.children.push({ name: segs[segs.length - 1], path: p.path, folder: false, page: p, children: [] })
  }
  const merge = (n: TreeNode) => {
    for (const c of [...n.children]) {
      if (c.folder) continue
      const stem = c.path.replace(/\.[^.]+$/, '')
      const f = n.children.find(x => x.folder && x.path === stem && !x.page)
      if (f) { f.page = c.page; n.children.splice(n.children.indexOf(c), 1) }
    }
    n.children.filter(c => c.folder).forEach(merge)
  }
  merge(root)
  const sort = (n: TreeNode) => {
    n.children.sort((a, b) => {
      if (a.folder !== b.folder) return a.folder ? -1 : 1
      return (a.page?.title ?? a.name).localeCompare(b.page?.title ?? b.name, 'vi')
    })
    n.children.forEach(sort)
  }
  sort(root)
  return root.children
}

/** folders lists every folder the pages are in, for "put it under…". */
export function foldersOf(pages: WikiPageInfo[]): string[] {
  const set = new Set<string>([KINDS.plan.folder, KINDS.doc.folder])
  for (const p of pages) {
    const segs = p.path.split('/')
    for (let i = 1; i < segs.length; i++) set.add(segs.slice(0, i).join('/'))
  }
  return [...set].sort()
}

/** A page shown as a page, sandboxed: its scripts run, but it is not this
 *  origin, so it cannot act as the person signed in to the dashboard. */
export function HtmlFrame({ html, src, title, className = 'h-full w-full' }: { html?: string; src?: string; title: string; className?: string }) {
  return (
    <iframe
      title={title}
      {...(src ? { src } : { srcDoc: html ?? '' })}
      sandbox="allow-scripts allow-popups allow-popups-to-escape-sandbox allow-forms allow-modals"
      className={`${className} border-0 bg-white`}
    />
  )
}

/** Keeps an artifact — a task's report or plan — in its room's wiki, copied
 *  by the server so a document bigger than the preview arrives whole.
 *  Returns the page's path. */
export async function saveArtifactToWiki(call: Call, channelID: string, artifactID: string, opts: { kind?: Kind; title?: string; path?: string } = {}): Promise<string> {
  const r = await call('channels.wiki', {
    channel_id: channelID, op: 'import_artifact', artifact_id: artifactID,
    kind: opts.kind || undefined, title: opts.title || undefined, path: opts.path || undefined,
  })
  return r.path as string
}

/** Drafts: what is typed into a page and not saved yet survives a reload, a
 *  click elsewhere in the sidebar, a closed tab — as Confluence keeps one. */
const draftKey = (channelID: string, path: string) => `bomclaw.wiki.draft:${channelID}/${path}`
export interface Draft { body: string; base: string; at: string }
export function readDraft(channelID: string, path: string): Draft | null {
  try { const s = localStorage.getItem(draftKey(channelID, path)); return s ? JSON.parse(s) : null } catch { return null }
}
export function writeDraft(channelID: string, path: string, d: Draft | null) {
  try {
    if (d) localStorage.setItem(draftKey(channelID, path), JSON.stringify(d))
    else localStorage.removeItem(draftKey(channelID, path))
  } catch { /* full or blocked: the draft is only a convenience */ }
}
