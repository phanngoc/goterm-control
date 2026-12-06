import { useMemo, useRef } from 'react'
import Markdown, { defaultUrlTransform } from 'react-markdown'
import remarkGfm from 'remark-gfm'
import remarkBreaks from 'remark-breaks'
import rehypeHighlight from 'rehype-highlight'
import type { Components } from 'react-markdown'
import { RECORD_HREF, remarkCallouts, remarkMentions, remarkRecords } from '../editor/markdownPlugins'
import { useMentionables } from '../editor/mentionables'
import { remarkWikiLinks, type WikiLinkPage } from '../editor/wikiLinks'
import MermaidBlock from './MermaidBlock'
import { isAppHref, navigate } from '../lib/route'

// The agents write GitHub-flavoured markdown — tables above all, since a
// comparison is what people most often ask for. remark-gfm turns tables, task
// lists, strikethrough and bare URLs into real elements.
//
// Styling is the shared `.md-body` typography in editor-theme.css, the same
// rules the composer and the wiki editor are typeset with. A table wider than
// its column scrolls inside its own container instead of stretching the room.
const components: Components = {
  table: ({ children }) => (
    <div className="table-scroll">
      <table>{children}</table>
    </div>
  ),
  // Links leave the dashboard; the chat should stay where it is.
  a: ({ href, children }) => RECORD_HREF.test(href ?? '') ? (
    // A business record: a chip, opened in the app without a page load.
    <a
      href={href} data-record
      onClick={e => {
        if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return
        e.preventDefault()
        navigate(href!)
      }}
      className="record-chip"
    >
      <span aria-hidden>📇</span>{children}
    </a>
  ) : (
    <a href={href} target="_blank" rel="noopener noreferrer">
      {children}
    </a>
  ),
}

// A page in the wiki links to its neighbours and to the rest of the dashboard;
// those open in place, as a link inside Confluence does, rather than in a tab.
// The text of a hast node: what a ```mermaid block says, whatever
// highlighting did to it.
function hastText(n: any): string {
  if (!n) return ''
  if (n.type === 'text') return n.value ?? ''
  return (n.children ?? []).map(hastText).join('')
}

const docComponents: Components = {
  ...components,
  // A ```mermaid block is a diagram, in a page only — never in chat.
  pre: ({ node, children, ...rest }) => {
    const code = (node as any)?.children?.find((c: any) => c.type === 'element' && c.tagName === 'code')
    const cls = code?.properties?.className
    if ((Array.isArray(cls) ? cls : [cls]).includes('language-mermaid')) return <MermaidBlock code={hastText(code).replace(/\n$/, '')} />
    return <pre {...rest}>{children}</pre>
  },
  a: (props) => isAppHref(props.href) ? (
    <a
      href={props.href} className={props.className} title={props.title}
      onClick={e => {
        if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return
        e.preventDefault()
        navigate(props.href!)
      }}
    >
      {props.children}
    </a>
  ) : (components.a as any)(props),
}

const rehype = [[rehypeHighlight, { detect: false, ignoreMissing: true }]] as any

export default function MessageMarkdown({ children, wide, doc, breaks, className = '', urlTransform, wikiLinks }: {
  children: string
  /** Report-sized: more air between paragraphs, wrapped table cells. */
  wide?: boolean
  /** A page: larger type, headings with rules — the wiki's reading mode. */
  doc?: boolean
  /** A single newline is a line break. What a person types in the composer
   *  (and what older plain-text messages are) — agents write real paragraphs. */
  breaks?: boolean
  className?: string
  /** Rewrites a link or picture's address after the usual sanitising: a wiki
   *  page points its relative links at the pages beside it. Also makes links
   *  into the dashboard open in place. */
  urlTransform?: (url: string, key: string) => string
  /** A wiki page: [[Liên kết]] resolve against these pages. */
  wikiLinks?: { pages: readonly WikiLinkPage[]; href: (path: string) => string }
}) {
  const linksRef = useRef(wikiLinks)
  linksRef.current = wikiLinks
  const hasLinks = !!wikiLinks
  const plugins = useMemo(() => [
    remarkGfm, remarkCallouts, remarkRecords,
    [remarkMentions, () => useMentionables.getState().names],
    ...(hasLinks ? [[remarkWikiLinks, () => linksRef.current ?? null]] : []),
    ...(breaks ? [remarkBreaks] : []),
  ] as any, [breaks, hasLinks])
  return (
    <div className={`md-body ${doc || wide ? 'md-doc' : ''} ${className}`}>
      <Markdown remarkPlugins={plugins} rehypePlugins={rehype}
        components={urlTransform || doc ? docComponents : components}
        urlTransform={urlTransform ? (url, key) => urlTransform(defaultUrlTransform(url), key) : undefined}>
        {children}
      </Markdown>
    </div>
  )
}
