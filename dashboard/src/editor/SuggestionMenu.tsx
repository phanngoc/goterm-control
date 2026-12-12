import { forwardRef, useEffect, useImperativeHandle, useState, type ReactNode } from 'react'
import { Extension, type Editor, type Range } from '@tiptap/core'
import { PluginKey } from '@tiptap/pm/state'
import { ReactRenderer } from '@tiptap/react'
import Suggestion from '@tiptap/suggestion'
import { computePosition, flip, shift, offset } from '@floating-ui/dom'

// One popup for both triggers: `@` (mention an agent or person, in the
// composer) and `/` (insert a block, in the wiki). The list is rendered into
// document.body and placed beside the caret, so it is never clipped by the
// editor's own scroll box or the wiki dialog's overflow.

export interface MenuItem {
  key: string
  title: string
  /** Second line / right-hand text. */
  hint?: string
  /** Leading glyph or avatar. */
  icon?: ReactNode
  /** Extra words the filter also matches. */
  keywords?: string
  /** Heading this item is listed under; items arrive grouped in order. */
  group?: string
  /** Anything the `run` callback wants back. */
  data?: unknown
}

export interface MenuHandle { onKeyDown: (e: KeyboardEvent) => boolean }

interface ListProps {
  items: MenuItem[]
  command: (item: MenuItem) => void
  label: string
  empty: string
}

const List = forwardRef<MenuHandle, ListProps>(function List({ items, command, label, empty }, ref) {
  const [i, setI] = useState(0)
  useEffect(() => setI(0), [items])
  useImperativeHandle(ref, () => ({
    onKeyDown: e => {
      if (!items.length) return false
      if (e.key === 'ArrowDown') { setI(n => (n + 1) % items.length); return true }
      if (e.key === 'ArrowUp') { setI(n => (n - 1 + items.length) % items.length); return true }
      if (e.key === 'Enter' || e.key === 'Tab') { command(items[i]); return true }
      return false
    },
  }), [items, i, command])
  useEffect(() => {
    document.getElementById(`sg-${i}`)?.scrollIntoView({ block: 'nearest' })
  }, [i])
  return (
    <div role="listbox" aria-label={label}
      className="max-h-72 w-72 max-w-[calc(100vw-1.5rem)] overflow-y-auto rounded-xl border border-line bg-surface-raised p-1 shadow-2xl chat-scroll">
      {items.length === 0 && <div className="px-3 py-2 text-xs text-fg-subtle">{empty}</div>}
      {items.map((it, n) => (
        <div key={it.key}>
          {it.group && it.group !== items[n - 1]?.group && (
            <div className="px-2.5 pb-0.5 pt-1.5 text-[12px] font-semibold uppercase tracking-wide text-fg-subtle">{it.group}</div>
          )}
        <button
          id={`sg-${n}`} role="option" aria-selected={n === i} type="button"
          // mousedown, not click: a click would first blur the editor and close the menu.
          onMouseDown={e => { e.preventDefault(); command(it) }}
          onMouseMove={() => setI(n)}
          className={`flex w-full items-center gap-2.5 rounded-lg px-2.5 py-1.5 text-left ${n === i ? 'bg-accent-soft' : ''}`}
        >
          {it.icon && <span className="shrink-0">{it.icon}</span>}
          <span className="min-w-0 flex-1">
            <span className="block truncate text-sm text-fg">{it.title}</span>
            {it.hint && <span className="block truncate text-xs text-fg-subtle">{it.hint}</span>}
          </span>
        </button>
        </div>
      ))}
    </div>
  )
})

export interface SuggestionSpec {
  name: string
  char: string
  /** Where the trigger may sit: after a space or at the start of the line. */
  allowedPrefixes?: string[] | null
  startOfLine?: boolean
  label: string
  empty: string
  items: (query: string) => MenuItem[]
  /** More items that need a lookup. They are appended when they arrive; the
   *  list above is shown at once and never waits for them. */
  extra?: (query: string, signal: AbortSignal) => Promise<MenuItem[]>
  /** What choosing an item does. The range covers the trigger and the query. */
  run: (editor: Editor, range: Range, item: MenuItem) => void
  /** Told when the list opens and closes, so Enter can mean "choose" and not "send". */
  onActive?: (active: boolean) => void
}

/** Case- and accent-insensitive substring filter on title, hint and keywords. */
export function filterItems(all: MenuItem[], query: string, limit = 12): MenuItem[] {
  const fold = (s: string) => s.normalize('NFD').replace(/[̀-ͯ]/g, '').replace(/đ/g, 'd').toLowerCase()
  const q = fold(query.trim())
  if (!q) return all.slice(0, limit)
  const starts: MenuItem[] = []
  const has: MenuItem[] = []
  for (const it of all) {
    const t = fold(it.title)
    if (t.startsWith(q)) starts.push(it)
    else if (t.includes(q) || fold(`${it.hint ?? ''} ${it.keywords ?? ''}`).includes(q)) has.push(it)
  }
  return [...starts, ...has].slice(0, limit)
}

export function suggestionExtension(spec: SuggestionSpec) {
  return Extension.create({
    name: spec.name,
    // Above the composer's own Enter handling.
    priority: 1100,
    addProseMirrorPlugins() {
      return [Suggestion<MenuItem, MenuItem>({
        editor: this.editor,
        pluginKey: new PluginKey(spec.name),
        char: spec.char,
        allowedPrefixes: spec.allowedPrefixes,
        startOfLine: spec.startOfLine,
        items: ({ query }) => spec.items(query),
        command: ({ editor, range, props }) => spec.run(editor, range, props),
        render: () => {
          let comp: ReactRenderer<MenuHandle, ListProps> | null = null
          let base: MenuItem[] = []
          let extras: MenuItem[] = []
          let lastQuery: string | null = null
          let ctl: AbortController | null = null
          let timer: ReturnType<typeof setTimeout> | undefined
          const push = (props: any) => {
            comp?.updateProps({ items: [...base, ...extras], command: (it: MenuItem) => props.command(it), label: spec.label, empty: spec.empty })
            // The list changed height: place it again once it has rendered.
            requestAnimationFrame(() => place(props.clientRect))
          }
          // Lookups wait for a pause in typing and are dropped when the query moves on.
          const lookup = (props: any) => {
            if (!spec.extra || props.query === lastQuery) return
            lastQuery = props.query
            extras = []
            ctl?.abort(); clearTimeout(timer)
            if (!props.query.trim()) return
            const c = (ctl = new AbortController())
            timer = setTimeout(() => {
              spec.extra!(props.query, c.signal).then(r => { if (!c.signal.aborted) { extras = r; push(props) } }).catch(() => {})
            }, 180)
          }
          const place = (rect: (() => DOMRect | null) | null | undefined) => {
            if (!comp || !rect) return
            const el = comp.element as HTMLElement
            const ref = { getBoundingClientRect: () => rect() ?? new DOMRect() }
            computePosition(ref, el, {
              strategy: 'fixed', placement: 'bottom-start',
              middleware: [offset(6), flip({ padding: 8 }), shift({ padding: 8 })],
            }).then(({ x, y }) => { el.style.left = `${x}px`; el.style.top = `${y}px` })
          }
          return {
            onStart: props => {
              base = props.items; extras = []; lastQuery = null
              comp = new ReactRenderer(List, {
                editor: props.editor,
                props: { items: props.items, command: (it: MenuItem) => props.command(it), label: spec.label, empty: spec.empty },
              })
              const el = comp.element as HTMLElement
              el.style.position = 'fixed'; el.style.zIndex = '80'; el.style.left = '0'; el.style.top = '0'
              document.body.appendChild(el)
              place(props.clientRect)
              lookup(props)
              spec.onActive?.(true)
            },
            onUpdate: props => {
              base = props.items
              lookup(props)
              push(props)
              place(props.clientRect)
            },
            onKeyDown: ({ event }) => {
              if (event.key === 'Escape') return false // the plugin closes itself
              return comp?.ref?.onKeyDown(event) ?? false
            },
            onExit: () => {
              spec.onActive?.(false)
              ctl?.abort(); clearTimeout(timer)
              comp?.element.remove()
              comp?.destroy()
              comp = null
            },
          }
        },
      })]
    },
  })
}
