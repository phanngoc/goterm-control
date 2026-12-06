// [[Liên kết]] between wiki pages, in reading mode.
//
//   [[docs/kien-truc]]            → docs/kien-truc.md
//   [[docs/kien-truc.md|nhãn]]    → that page, shown as "nhãn"
//   [[Kiến trúc hệ thống]]        → the page with that title
//
// The server resolves the same way when it records links and backlinks
// (coord/wiki.go), so what is red here is what it lists as "chưa có trang".

type Node = {
  type: string; value?: string; url?: string; children?: Node[]
  data?: { hName?: string; hProperties?: Record<string, unknown> }
}

export interface WikiLinkPage { path: string; title: string }

export const WIKI_LINK = /\[\[([^\[\]|\n]{1,200})(?:\|([^\[\]\n]{1,200}))?\]\]/g

/** resolveWikiLink finds the page a [[target]] names: the exact path, the
 *  path with .md, then a title (case and accents as written, case-insensitive).
 *  null when no page matches. */
export function resolveWikiLink(target: string, pages: readonly WikiLinkPage[]): WikiLinkPage | null {
  const t = target.trim().replace(/^\/+/, '')
  if (!t) return null
  const byPath = new Map(pages.map(p => [p.path.toLowerCase(), p]))
  const lower = t.toLowerCase()
  const hit = byPath.get(lower) ?? byPath.get(lower + '.md') ?? byPath.get(lower + '.html')
  if (hit) return hit
  return pages.find(p => p.title.trim().toLowerCase() === lower) ?? null
}

/** The path a missing [[target]] would be made at: as written, .md added. */
export function missingPath(target: string): string {
  const t = target.trim().replace(/^\/+/, '')
  return /\.[a-z0-9]{1,8}$/i.test(t) ? t : t + '.md'
}

export function remarkWikiLinks(opts: () => { pages: readonly WikiLinkPage[]; href: (path: string) => string } | null) {
  const walk = (n: Node) => {
    if (!n.children || n.type === 'link' || n.type === 'inlineCode' || n.type === 'code') return
    const o = opts()
    if (!o) return
    const out: Node[] = []
    for (const c of n.children) {
      if (c.type !== 'text' || !c.value || !c.value.includes('[[')) { walk(c); out.push(c); continue }
      let last = 0
      for (const m of c.value.matchAll(WIKI_LINK)) {
        const at = m.index ?? 0
        if (at > last) out.push({ type: 'text', value: c.value.slice(last, at) })
        const page = resolveWikiLink(m[1], o.pages)
        const label = (m[2] ?? '').trim() || (page ? page.title : m[1].trim())
        out.push({
          type: 'link', url: o.href(page ? page.path : missingPath(m[1])),
          children: [{ type: 'text', value: label }],
          data: { hProperties: { className: [page ? 'wiki-link' : 'wiki-missing'], title: page ? page.path : 'Chưa có trang ' + missingPath(m[1]) } },
        })
        last = at + m[0].length
      }
      if (last === 0) { out.push(c); continue }
      if (last < c.value.length) out.push({ type: 'text', value: c.value.slice(last) })
    }
    n.children = out
  }
  return (tree: Node) => walk(tree)
}
