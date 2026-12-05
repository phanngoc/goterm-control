// remark plugins for reading mode. They are hand-rolled walks over the mdast
// tree rather than dependencies: each is thirty lines, and neither needs the
// unist utilities.

type Node = {
  type: string; value?: string; children?: Node[]
  data?: { hName?: string; hProperties?: Record<string, unknown> }
}

const ALERT = /^\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\][ \t]*\n?/i
const LABEL: Record<string, string> = {
  note: 'Ghi chú', tip: 'Mẹo', important: 'Quan trọng', warning: 'Cảnh báo', caution: 'Nguy hiểm',
}

/** `> [!NOTE]` blockquotes become callouts, the same shape the wiki editor
 *  makes, so reading a page and editing it look alike. */
export function remarkCallouts() {
  const walk = (n: Node) => {
    if (n.type === 'blockquote' && n.children?.length) {
      const p = n.children[0]
      const t = p.type === 'paragraph' ? p.children?.[0] : undefined
      const m = t?.type === 'text' && t.value ? ALERT.exec(t.value) : null
      if (t && m) {
        const kind = m[1].toLowerCase()
        t.value = t.value!.slice(m[0].length)
        if (!t.value) p.children!.shift()
        if (!p.children!.length) n.children!.shift()
        n.data = { hName: 'div', hProperties: { className: ['callout'], 'data-callout': kind, 'data-label': LABEL[kind] } }
      }
    }
    n.children?.forEach(walk)
  }
  return (tree: Node) => walk(tree)
}

/** The server's mention pattern (internal/coord/channels.go): @ then a letter
 *  then 1-31 of letters, digits, _ and -. */
export const MENTION = /@([A-Za-z][A-Za-z0-9_-]{1,31})/g

/** Wraps @name in a chip when name is somebody in the workspace. Names are
 *  read through a function so the chips follow the member list without the
 *  plugin being rebuilt. */
export function remarkMentions(names: () => ReadonlySet<string>) {
  const walk = (n: Node) => {
    if (!n.children || n.type === 'link' || n.type === 'inlineCode' || n.type === 'code') return
    const known = names()
    const out: Node[] = []
    for (const c of n.children) {
      if (c.type !== 'text' || !c.value || !c.value.includes('@')) { walk(c); out.push(c); continue }
      let last = 0
      let hit = false
      for (const m of c.value.matchAll(MENTION)) {
        const at = m.index ?? 0
        // "name@host" is an address, not a mention.
        if (at > 0 && /[\w.]/.test(c.value[at - 1])) continue
        if (!known.has(m[1].toLowerCase())) continue
        hit = true
        if (at > last) out.push({ type: 'text', value: c.value.slice(last, at) })
        out.push({
          type: 'emphasis', children: [{ type: 'text', value: m[0] }],
          data: { hName: 'span', hProperties: { className: ['md-mention'] } },
        })
        last = at + m[0].length
      }
      if (!hit) { out.push(c); continue }
      if (last < c.value.length) out.push({ type: 'text', value: c.value.slice(last) })
    }
    n.children = out
  }
  return (tree: Node) => walk(tree)
}

/** A link to a business record, as written by the composer and by automation. */
export const RECORD_HREF = /^(\/app)?\/admin\/business\/rec_[a-z0-9]+$/

/** Drops the "📇 " an automation line puts before its link: the chip carries
 *  its own icon, and two would read as a stutter. */
export function remarkRecords() {
  const walk = (n: Node & { url?: string }) => {
    const kids = n.children
    if (!kids) return
    kids.forEach((c, i) => {
      const next = kids[i + 1] as (Node & { url?: string }) | undefined
      if (c.type === 'text' && c.value?.endsWith('📇 ') && next?.type === 'link' && RECORD_HREF.test(next.url ?? '')) {
        c.value = c.value.slice(0, -3)
      }
      walk(c)
    })
  }
  return (tree: Node) => walk(tree)
}
