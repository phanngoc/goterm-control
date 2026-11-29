import { Extension } from '@tiptap/core'
import { Plugin, PluginKey } from '@tiptap/pm/state'
import { Decoration, DecorationSet } from '@tiptap/pm/view'
import { AgentAvatar } from '../admin/AgentAvatar'
import { MENTION } from './markdownPlugins'
import { useMentionables } from './mentionables'
import { filterItems, suggestionExtension, type MenuItem } from './SuggestionMenu'

// @mentions in the composer.
//
// A mention is nothing but the text "@id": the server scans every body for
// that and wakes the agent it names. So there is no mention node — typing @
// opens a list, choosing one inserts the plain text, and a decoration paints
// @name in a chip when name is somebody in the workspace. What is stored, and
// what agents read, is ordinary markdown.

function toItem(m: ReturnType<typeof useMentionables.getState>['items'][number]): MenuItem {
  return {
    key: m.id,
    title: m.label && m.label !== m.id ? m.label : m.id,
    hint: m.kind === 'agent' ? `@${m.id} · bot` : `@${m.id}`,
    keywords: m.id,
    icon: <AgentAvatar id={m.uid ?? m.id} person={m.kind === 'user'} />,
  }
}

const highlight = Extension.create({
  name: 'mentionHighlight',
  addProseMirrorPlugins() {
    return [new Plugin({
      key: new PluginKey('mentionHighlight'),
      props: {
        decorations(state) {
          const names = useMentionables.getState().names
          if (!names.size) return DecorationSet.empty
          const decos: Decoration[] = []
          state.doc.descendants((node, pos, parent) => {
            if (!node.isText || !node.text) return
            if (parent?.type.name === 'codeBlock' || node.marks.some(m => m.type.name === 'code')) return
            for (const m of node.text.matchAll(MENTION)) {
              const at = m.index ?? 0
              if (at > 0 && /[\w.]/.test(node.text[at - 1])) continue // an address, not a mention
              if (!names.has(m[1].toLowerCase())) continue
              decos.push(Decoration.inline(pos + at, pos + at + m[0].length, { class: 'md-mention' }))
            }
          })
          return DecorationSet.create(state.doc, decos)
        },
      },
    })]
  },
})

/** The `@` list and the chip highlight. `onActive` is told when the list is
 *  open, so the composer does not take Enter for "send" while it is. */
export function mentionExtensions(onActive: (open: boolean) => void) {
  return [
    suggestionExtension({
      name: 'mentionSuggest', char: '@', allowedPrefixes: [' ', '(', '\n'],
      label: 'Nhắc đến', empty: 'Không có ai khớp',
      items: q => filterItems(useMentionables.getState().items.map(toItem), q, 6).map(i => ({ ...i, group: 'Người & agent' })),
      // Records come from a search call. A failure (no business platform
      // here) just leaves the people and agents.
      extra: async (q, signal) => {
        const search = useMentionables.getState().searchRecords
        if (!search) return []
        try {
          const hits = await search(q, signal)
          return hits.slice(0, 8).map<MenuItem>(h => ({
            key: h.id, title: h.title || h.id, group: 'Records', data: h,
            hint: [h.object, h.snippet].filter(Boolean).join(' · '),
            icon: <span className="grid h-7 w-7 place-items-center rounded-md border border-line bg-surface-raised" aria-hidden>📇</span>,
          }))
        } catch { return [] }
      },
      run: (editor, range, item) => {
        if (item.data) {
          // A record is a plain markdown link, never @title — an @name wakes
          // agents, and the id in the href is what the server and agents read.
          const href = `/admin/business/${item.key}`
          editor.chain().focus().deleteRange(range).insertContent([
            { type: 'text', text: item.title, marks: [{ type: 'link', attrs: { href } }] },
            { type: 'text', text: ' ' },
          ]).run()
          return
        }
        editor.chain().focus().deleteRange(range).insertContent({ type: 'text', text: `@${item.key} ` }).run()
      },
      onActive,
    }),
    highlight,
  ]
}
