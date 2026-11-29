import { Extension, type Editor } from '@tiptap/core'

// Writing the editor's document back out as markdown.
//
// The stock serializer is careful to the point of damaging what it writes: it
// backslash-escapes every `_` and `*` and turns `<` into `&lt;`, so "@my_agent"
// is stored as "@my\_agent" — which the server's mention pattern reads as
// "@my" — and a pasted `a < b` is stored as `a &lt; b` for every agent to
// read. This escapes only what could actually be misread: a delimiter that
// could open or close emphasis, a `<` that starts a tag, an `&` that starts an
// entity. Everything else is stored as typed.

const alnum = /[\p{L}\p{N}]/u
const space = /\s/

export function smartEscape(t: string): string {
  let out = ''
  for (let i = 0; i < t.length; i++) {
    const c = t[i]
    const prev = i > 0 ? t[i - 1] : ''
    const next = i < t.length - 1 ? t[i + 1] : ''
    switch (c) {
      case '\\':
        // A backslash only means something before punctuation (or at a node's
        // end, where the next node's first character is unknown).
        out += !next || /[!-/:-@[-`{-~]/.test(next) ? '\\\\' : c
        break
      case '`':
        out += '\\`'
        break
      case '*':
        // `5 * 3` cannot open emphasis; `2*3` and `*x` can.
        out += (prev && !space.test(prev)) || (next && !space.test(next)) ? '\\*' : c
        break
      case '_':
        // Intraword underscores (snake_case, @my_agent) are never emphasis.
        if (alnum.test(prev) && alnum.test(next)) out += c
        else if ((!prev || space.test(prev)) && (!next || space.test(next))) out += c
        else out += '\\_'
        break
      case '~':
        out += next === '~' || prev === '~' ? '\\~' : c
        break
      case '[':
      case ']':
        // Only a bracket that could close into a link needs protecting.
        out += /\]\(/.test(t) ? '\\' + c : c
        break
      case '<':
        out += /[A-Za-z/!?]/.test(next) ? '\\<' : c
        break
      case '&':
        out += /^(#\d+|#x[0-9a-f]+|[A-Za-z][A-Za-z0-9]*);/i.test(t.slice(i + 1)) ? '&amp;' : c
        break
      default:
        out += c
    }
  }
  return out
}

/** Installs smartEscape in the markdown manager of every editor it is added to. */
export const SmartEscape = Extension.create({
  name: 'smartEscape',
  // Not onCreate: that fires on a timer, after the first serialization could
  // already have happened. Added after Markdown, whose onBeforeCreate makes
  // the manager.
  onBeforeCreate() {
    const m = (this.editor as any).markdown
    if (!m) return
    m.encodeTextForMarkdown = function (text: string, node: any, parent: any) {
      const inCode = (parent?.type != null && this.codeTypes.has(parent.type))
        || (node.marks || []).some((k: any) => this.codeTypes.has(typeof k === 'string' ? k : k.type))
      return inCode ? text : smartEscape(text)
    }
  },
})

/** The document as markdown, tidied: the serializer pads tables with blank
 *  lines, and a trailing empty paragraph (the cursor's landing place after a
 *  code block or table) comes out as an entity. Blank lines inside a fenced
 *  block are content and are left alone. */
export function toMarkdown(editor: Editor): string {
  const raw: string = editor.getMarkdown()
  const lines = raw.split('\n')
  const out: string[] = []
  let fence = ''
  let blank = 0
  for (const line of lines) {
    const f = /^ {0,3}(`{3,}|~{3,})/.exec(line)
    if (f) {
      if (!fence) fence = f[1][0]
      else if (f[1][0] === fence && /^ {0,3}[`~]+\s*$/.test(line)) fence = ''
    }
    if (!fence && line.trim() === '') {
      if (++blank > 1) continue
    } else blank = 0
    out.push(line)
  }
  return out.join('\n')
    .replace(/^(?:\s*\n)+/, '')
    .replace(/(?:\n\s*(?:&nbsp;| )?\s*)+$/, '')
    .replace(/\n+$/, '')
}
