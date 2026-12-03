import { useMemo } from 'react'
import Markdown, { defaultUrlTransform } from 'react-markdown'
import remarkGfm from 'remark-gfm'
import remarkBreaks from 'remark-breaks'
import rehypeHighlight from 'rehype-highlight'
import type { Components } from 'react-markdown'
import { RECORD_HREF, remarkCallouts, remarkMentions, remarkRecords } from '../editor/markdownPlugins'
import { useMentionables } from '../editor/mentionables'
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
        history.pushState({}, '', href!)
        window.dispatchEvent(new PopStateEvent('popstate'))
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
const docComponents: Components = {
  ...components,
  a: (props) => isAppHref(props.href) ? (
    <a
      href={props.href}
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

export default function MessageMarkdown({ children, wide, doc, breaks, className = '', urlTransform }: {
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
}) {
  const plugins = useMemo(() => [
    remarkGfm, remarkCallouts, remarkRecords,
    [remarkMentions, () => useMentionables.getState().names],
    ...(breaks ? [remarkBreaks] : []),
  ] as any, [breaks])
  return (
    <div className={`md-body ${doc || wide ? 'md-doc' : ''} ${className}`}>
      <Markdown remarkPlugins={plugins} rehypePlugins={rehype}
        components={urlTransform ? docComponents : components}
        urlTransform={urlTransform ? (url, key) => urlTransform(defaultUrlTransform(url), key) : undefined}>
        {children}
      </Markdown>
    </div>
  )
}
