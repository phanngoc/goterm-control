import { Node, mergeAttributes, type AnyExtension, type MarkdownToken } from '@tiptap/core'
import StarterKit from '@tiptap/starter-kit'
import { Markdown } from '@tiptap/markdown'
import { TaskItem, TaskList } from '@tiptap/extension-list'
import { Table, TableCell, TableHeader, TableRow } from '@tiptap/extension-table'
import { Placeholder } from '@tiptap/extensions'
import CodeBlockLowlight from '@tiptap/extension-code-block-lowlight'
import { common, createLowlight } from 'lowlight'
import { SmartEscape } from './markdownIO'

// The editors' schema. Storage stays markdown — agents read and write the same
// text — so every node here has to survive a markdown round trip, and anything
// that cannot (underline, colours, alignment) is simply not offered.
//
// Two profiles share it: the chat composer (inline marks, lists, quotes, code)
// and the wiki (adds headings, tables, callouts, rules, task lists).

export const lowlight = createLowlight(common)

/** Languages the code block's picker offers (all are in lowlight's common set). */
export const CODE_LANGUAGES = [
  'bash', 'c', 'cpp', 'css', 'diff', 'go', 'graphql', 'ini', 'java', 'javascript', 'json', 'kotlin',
  'markdown', 'php', 'python', 'ruby', 'rust', 'shell', 'sql', 'swift', 'typescript', 'xml', 'yaml',
]

// --- callout ----------------------------------------------------------------
// Written as the `> [!NOTE]` alert syntax: a plain blockquote to every
// markdown reader that does not know it, and a callout to the ones that do.

export const CALLOUT_KINDS = ['note', 'tip', 'important', 'warning', 'caution'] as const
export type CalloutKind = (typeof CALLOUT_KINDS)[number]
export const CALLOUT_LABEL: Record<CalloutKind, string> = {
  note: 'Ghi chú', tip: 'Mẹo', important: 'Quan trọng', warning: 'Cảnh báo', caution: 'Nguy hiểm',
}

const ALERT_HEAD = /^ {0,3}>[ \t]?\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\][ \t]*(?:\n|$)/i

export const Callout = Node.create({
  name: 'callout',
  group: 'block',
  content: 'block+',
  defining: true,
  addAttributes() {
    return {
      kind: {
        default: 'note',
        parseHTML: el => el.getAttribute('data-callout') || 'note',
        renderHTML: attrs => ({ 'data-callout': attrs.kind, 'data-label': CALLOUT_LABEL[attrs.kind as CalloutKind] ?? '' }),
      },
    }
  },
  parseHTML() { return [{ tag: 'div[data-callout]' }] },
  renderHTML({ HTMLAttributes }) {
    return ['div', mergeAttributes(HTMLAttributes, { class: 'callout' }), 0]
  },
  markdownTokenName: 'callout',
  markdownTokenizer: {
    name: 'callout',
    level: 'block',
    start: (src: string) => src.search(/^ {0,3}>[ \t]?\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]/im),
    tokenize(src, _tokens, lexer) {
      const head = ALERT_HEAD.exec(src) ?? /^ {0,3}>[ \t]?\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]/i.exec(src)
      if (!head) return undefined
      // The marker line, then every following line that is still quoted.
      const lines = src.split('\n')
      const body: string[] = []
      let used = 1
      const first = lines[0].replace(/^ {0,3}>[ \t]?\[![A-Za-z]+\][ \t]*/, '')
      if (first.trim()) body.push(first)
      for (let i = 1; i < lines.length; i++) {
        if (!/^ {0,3}>/.test(lines[i])) break
        body.push(lines[i].replace(/^ {0,3}> ?/, ''))
        used++
      }
      const raw = lines.slice(0, used).join('\n')
      return {
        type: 'callout',
        raw,
        kind: head[1].toLowerCase(),
        tokens: lexer.blockTokens(body.join('\n')),
      } as MarkdownToken
    },
  },
  parseMarkdown(token, h) {
    const kind = CALLOUT_KINDS.includes(token.kind as CalloutKind) ? token.kind : 'note'
    const content = h.parseChildren(token.tokens ?? [])
    return h.createNode('callout', { kind }, content.length ? content : [h.createNode('paragraph')])
  },
  renderMarkdown(node, h) {
    const kind = String(node.attrs?.kind ?? 'note').toUpperCase()
    const inner = h.renderChildren(node.content ?? [], '\n\n')
    const quoted = inner.split('\n').map(l => (l ? `> ${l}` : '>'))
    return [`> [!${kind}]`, ...quoted].join('\n')
  },
  addCommands() {
    return {
      setCallout: (kind: CalloutKind = 'note') => ({ commands }: any) => commands.wrapIn(this.name, { kind }),
      toggleCallout: (kind: CalloutKind = 'note') => ({ commands }: any) => commands.toggleWrap(this.name, { kind }),
    } as any
  },
})

// --- profiles ---------------------------------------------------------------

function markdown() {
  return Markdown.configure({ markedOptions: { gfm: true, breaks: false } })
}

/** Chat: inline marks, lists, quotes, code. No headings or tables — a message
 *  is a sentence or three, and an h1 in a thread is shouting. */
export function chatExtensions(placeholder: string | (() => string)): AnyExtension[] {
  return [
    StarterKit.configure({
      heading: false, underline: false, codeBlock: false, horizontalRule: false,
      link: { openOnClick: false, autolink: true, linkOnPaste: true, HTMLAttributes: { rel: 'noopener noreferrer nofollow', target: '_blank' } },
    }),
    CodeBlockLowlight.configure({ lowlight, defaultLanguage: null }),
    TaskList, TaskItem.configure({ nested: true }),
    Placeholder.configure({ placeholder: typeof placeholder === 'function' ? () => placeholder() : placeholder }),
    markdown(), SmartEscape,
  ]
}

/** Wiki: the full document set. `codeBlock` is passed in so the editor can
 *  give it a language picker without this file importing React. */
export function wikiExtensions(placeholder: string, codeBlock?: AnyExtension): AnyExtension[] {
  return [
    StarterKit.configure({
      heading: { levels: [1, 2, 3, 4] }, underline: false, codeBlock: false,
      link: { openOnClick: false, autolink: true, linkOnPaste: true, HTMLAttributes: { rel: 'noopener noreferrer nofollow', target: '_blank' } },
    }),
    codeBlock ?? CodeBlockLowlight.configure({ lowlight, defaultLanguage: null }),
    TaskList, TaskItem.configure({ nested: true }),
    Table.configure({ resizable: true }), TableRow, TableHeader, TableCell,
    Callout,
    Placeholder.configure({ placeholder }),
    markdown(), SmartEscape,
  ]
}
