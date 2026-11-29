import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import Markdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { Editor } from '@tiptap/core'
import { remarkCallouts } from './markdownPlugins'
import { wikiExtensions, chatExtensions } from './extensions'
import { toMarkdown } from './markdownIO'

// "Would opening this page in the rich editor change what it says?"
//
// Agents write markdown the editor's schema may not have a place for — raw
// HTML, footnotes, definition lists. Opening such a page in a WYSIWYG editor
// and saving would silently drop them. So before a page is opened for rich
// editing it is parsed and written back, and both the original and the result
// are rendered with the reader's own pipeline: if the HTML differs, something
// would be lost and the page opens in the raw markdown editor instead.

const html = (md: string) => renderToStaticMarkup(
  createElement(Markdown, { remarkPlugins: [remarkGfm, remarkCallouts] as any }, md))

export function throughEditor(profile: 'chat' | 'wiki', md: string): string {
  const editor = new Editor({
    extensions: profile === 'chat' ? chatExtensions('') : wikiExtensions(''),
    content: md, contentType: 'markdown',
  })
  try { return toMarkdown(editor) } finally { editor.destroy() }
}

export function sameRendering(a: string, b: string): boolean {
  return html(a) === html(b)
}

/** True when the rich editor holds this markdown without loss. */
export function roundTripsCleanly(md: string, profile: 'chat' | 'wiki' = 'wiki'): boolean {
  try { return sameRendering(md, throughEditor(profile, md)) } catch { return false }
}
