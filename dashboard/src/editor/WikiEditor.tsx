import { useEffect, useMemo, useRef, useState } from 'react'
import { EditorContent, NodeViewContent, NodeViewWrapper, ReactNodeViewRenderer, useEditor, useEditorState, type ReactNodeViewProps } from '@tiptap/react'
import { BubbleMenu } from '@tiptap/react/menus'
import CodeBlockLowlight from '@tiptap/extension-code-block-lowlight'
import type { Editor } from '@tiptap/core'
import { CALLOUT_KINDS, CALLOUT_LABEL, CODE_LANGUAGES, lowlight, wikiExtensions, type CalloutKind } from './extensions'
import { toMarkdown } from './markdownIO'
import { filterItems, suggestionExtension, type MenuItem } from './SuggestionMenu'
import { I, Sep, ToolButton } from './ui'

// The wiki's page editor: blocks, not markup.
//
// WYSIWYG over markdown storage, built for the way Confluence is used — a
// toolbar for the structure, a floating bar for the words you selected, and
// "/" to insert a block without leaving the keyboard. The page is still the
// .md file agents read and write; what this editor cannot represent it never
// opens (see lossless.ts), so saving cannot drop anything.

function CodeBlockView({ node, updateAttributes }: ReactNodeViewProps) {
  return (
    <NodeViewWrapper as="pre">
      <select
        className="code-block-lang" contentEditable={false} aria-label="Ngôn ngữ"
        value={node.attrs.language ?? ''}
        onChange={e => updateAttributes({ language: e.target.value || null })}
      >
        <option value="">văn bản</option>
        {CODE_LANGUAGES.map(l => <option key={l} value={l}>{l}</option>)}
      </select>
      <NodeViewContent {...({ as: 'code' } as object)} />
    </NodeViewWrapper>
  )
}

const CodeBlockWithPicker = CodeBlockLowlight.extend({
  addNodeView() { return ReactNodeViewRenderer(CodeBlockView) },
}).configure({ lowlight, defaultLanguage: null })

const box = (n: React.ReactNode) => (
  <span className="grid h-7 w-7 place-items-center rounded-md border border-line bg-surface-raised text-fg-muted">{n}</span>
)

interface Slash extends MenuItem { run: (e: Editor) => void }

const SLASH: Slash[] = [
  { key: 'p', title: 'Đoạn văn', hint: 'Văn bản thường', icon: box(I.text), keywords: 'paragraph text van ban', run: e => e.chain().focus().setParagraph().run() },
  { key: 'h1', title: 'Tiêu đề 1', hint: 'Mục lớn', icon: box(I.h1), keywords: 'heading h1 title', run: e => e.chain().focus().setHeading({ level: 1 }).run() },
  { key: 'h2', title: 'Tiêu đề 2', hint: 'Mục vừa', icon: box(I.h2), keywords: 'heading h2', run: e => e.chain().focus().setHeading({ level: 2 }).run() },
  { key: 'h3', title: 'Tiêu đề 3', hint: 'Mục nhỏ', icon: box(I.h3), keywords: 'heading h3', run: e => e.chain().focus().setHeading({ level: 3 }).run() },
  { key: 'ul', title: 'Danh sách chấm', icon: box(I.bullets), keywords: 'bullet list ul', run: e => e.chain().focus().toggleBulletList().run() },
  { key: 'ol', title: 'Danh sách số', icon: box(I.numbers), keywords: 'numbered ordered list ol', run: e => e.chain().focus().toggleOrderedList().run() },
  { key: 'task', title: 'Danh sách việc', hint: 'Checkbox', icon: box(I.tasks), keywords: 'task todo checkbox', run: e => e.chain().focus().toggleTaskList().run() },
  { key: 'table', title: 'Bảng', hint: '3 × 3, có hàng tiêu đề', icon: box(I.table), keywords: 'table bang', run: e => e.chain().focus().insertTable({ rows: 3, cols: 3, withHeaderRow: true }).run() },
  { key: 'code', title: 'Khối mã', hint: 'Tô màu cú pháp', icon: box(I.codeBlock), keywords: 'code block snippet', run: e => e.chain().focus().toggleCodeBlock().run() },
  { key: 'mermaid', title: 'Sơ đồ', hint: 'Mermaid: flowchart, sequence…', icon: box(I.codeBlock), keywords: 'mermaid diagram so do flowchart sequence',
    run: e => e.chain().focus().insertContent({
      type: 'codeBlock', attrs: { language: 'mermaid' },
      content: [{ type: 'text', text: 'flowchart LR\n  A[Bắt đầu] --> B{Điều kiện?}\n  B -- Có --> C[Làm việc]\n  B -- Không --> D[Kết thúc]' }],
    }).run() },
  { key: 'quote', title: 'Trích dẫn', icon: box(I.quote), keywords: 'quote blockquote', run: e => e.chain().focus().toggleBlockquote().run() },
  ...CALLOUT_KINDS.map<Slash>(k => ({
    key: `callout-${k}`, title: `Callout · ${CALLOUT_LABEL[k]}`, hint: `> [!${k.toUpperCase()}]`, icon: box(I.info),
    keywords: `callout panel info ${k}`, run: e => (e.chain().focus() as any).setCallout(k).run(),
  })),
  { key: 'hr', title: 'Đường kẻ', icon: box(I.rule), keywords: 'divider rule hr line', run: e => e.chain().focus().setHorizontalRule().run() },
]

interface Props {
  value: string
  onChange: (md: string) => void
  /** Called with Ctrl/Cmd+S from inside the editor. */
  onSave?: () => void
  editable?: boolean
}

export default function WikiEditor({ value, onChange, onSave }: Props) {
  const lastMd = useRef(value)
  const live = useRef({ onChange, onSave })
  live.current = { onChange, onSave }
  const [link, setLink] = useState<string | null>(null)

  const extensions = useMemo(() => [
    ...wikiExtensions('Gõ nội dung, hoặc nhấn "/" để chèn khối…', CodeBlockWithPicker),
    suggestionExtension({
      name: 'slashMenu', char: '/', label: 'Chèn khối', empty: 'Không có khối nào khớp',
      items: q => filterItems(SLASH, q, 14),
      run: (editor, range, item) => {
        editor.chain().focus().deleteRange(range).run()
        SLASH.find(s => s.key === item.key)?.run(editor)
      },
    }),
  ], [])

  const editor = useEditor({
    extensions,
    content: value,
    contentType: 'markdown',
    editorProps: {
      attributes: {
        class: 'md-body md-doc wiki-doc min-h-[60vh] pb-40 outline-none',
        role: 'textbox', 'aria-multiline': 'true', 'aria-label': 'Nội dung trang',
      },
      handleKeyDown: (_v, e) => {
        if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') { e.preventDefault(); setLink(editor?.getAttributes('link').href ?? ''); return true }
        return false
      },
    },
    onUpdate: ({ editor }) => {
      const md = toMarkdown(editor)
      lastMd.current = md
      live.current.onChange(md)
    },
  })

  // Opening another page, or an agent's newer version, replaces the document.
  useEffect(() => {
    if (!editor || value === lastMd.current) return
    lastMd.current = value
    editor.commands.setContent(value, { contentType: 'markdown', emitUpdate: false })
  }, [editor, value])

  const st = useEditorState({
    editor,
    selector: s => {
      const e = s.editor
      if (!e) return null
      return {
        bold: e.isActive('bold'), italic: e.isActive('italic'), strike: e.isActive('strike'), code: e.isActive('code'), link: e.isActive('link'),
        h1: e.isActive('heading', { level: 1 }), h2: e.isActive('heading', { level: 2 }), h3: e.isActive('heading', { level: 3 }),
        bullet: e.isActive('bulletList'), ordered: e.isActive('orderedList'), task: e.isActive('taskList'),
        quote: e.isActive('blockquote'), codeBlock: e.isActive('codeBlock'), callout: e.isActive('callout'), table: e.isActive('table'),
        undo: e.can().undo(), redo: e.can().redo(),
        block: e.isActive('heading') ? `h${e.getAttributes('heading').level}` : 'p',
      }
    },
  })

  if (!editor) return null
  const cmd = (f: (c: any) => any) => () => f(editor.chain().focus()).run()
  const applyLink = () => {
    const url = (link ?? '').trim()
    const c = editor.chain().focus().extendMarkRange('link')
    if (!url) c.unsetLink().run()
    else c.setLink({ href: /^([a-z][a-z0-9+.-]*:|\/|#)/i.test(url) ? url : `https://${url}` }).run()
    setLink(null)
  }

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div role="toolbar" aria-label="Định dạng trang"
        className="flex shrink-0 flex-wrap items-center gap-0.5 border-b border-line bg-surface-raised px-3 py-1.5">
        <ToolButton title="Hoàn tác (Ctrl+Z)" disabled={!st?.undo} onClick={cmd(c => c.undo())}>{I.undo}</ToolButton>
        <ToolButton title="Làm lại (Ctrl+Shift+Z)" disabled={!st?.redo} onClick={cmd(c => c.redo())}>{I.redo}</ToolButton>
        <Sep />
        <select
          aria-label="Kiểu khối" value={st?.block ?? 'p'}
          onChange={e => {
            const v = e.target.value
            const c = editor.chain().focus()
            if (v === 'p') c.setParagraph().run(); else c.setHeading({ level: Number(v[1]) as 1 | 2 | 3 }).run()
          }}
          className="h-7 rounded-md border border-line bg-surface px-1.5 text-xs text-fg outline-none focus:border-accent-fg"
        >
          <option value="p">Đoạn văn</option>
          <option value="h1">Tiêu đề 1</option>
          <option value="h2">Tiêu đề 2</option>
          <option value="h3">Tiêu đề 3</option>
        </select>
        <Sep />
        <ToolButton title="Đậm (Ctrl+B)" active={st?.bold} onClick={cmd(c => c.toggleBold())}>{I.bold}</ToolButton>
        <ToolButton title="Nghiêng (Ctrl+I)" active={st?.italic} onClick={cmd(c => c.toggleItalic())}>{I.italic}</ToolButton>
        <ToolButton title="Gạch ngang" active={st?.strike} onClick={cmd(c => c.toggleStrike())}>{I.strike}</ToolButton>
        <ToolButton title="Mã trong dòng" active={st?.code} onClick={cmd(c => c.toggleCode())}>{I.code}</ToolButton>
        <ToolButton title="Liên kết (Ctrl+K)" active={st?.link || link !== null} onClick={() => setLink(link === null ? editor.getAttributes('link').href ?? '' : null)}>{I.link}</ToolButton>
        <Sep />
        <ToolButton title="Danh sách chấm" active={st?.bullet} onClick={cmd(c => c.toggleBulletList())}>{I.bullets}</ToolButton>
        <ToolButton title="Danh sách số" active={st?.ordered} onClick={cmd(c => c.toggleOrderedList())}>{I.numbers}</ToolButton>
        <ToolButton title="Danh sách việc" active={st?.task} onClick={cmd(c => c.toggleTaskList())}>{I.tasks}</ToolButton>
        <Sep />
        <ToolButton title="Trích dẫn" active={st?.quote} onClick={cmd(c => c.toggleBlockquote())}>{I.quote}</ToolButton>
        <ToolButton title="Callout" active={st?.callout} onClick={cmd(c => (st?.callout ? c.lift('callout') : c.setCallout('note')))}>{I.info}</ToolButton>
        <ToolButton title="Khối mã" active={st?.codeBlock} onClick={cmd(c => c.toggleCodeBlock())}>{I.codeBlock}</ToolButton>
        <ToolButton title="Bảng" active={st?.table} onClick={cmd(c => c.insertTable({ rows: 3, cols: 3, withHeaderRow: true }))}>{I.table}</ToolButton>
        <ToolButton title="Đường kẻ" onClick={cmd(c => c.setHorizontalRule())}>{I.rule}</ToolButton>
        {st?.table && (
          <>
            <Sep />
            <TableBtn label="+ Cột" onClick={cmd(c => c.addColumnAfter())} />
            <TableBtn label="+ Hàng" onClick={cmd(c => c.addRowAfter())} />
            <TableBtn label="− Cột" onClick={cmd(c => c.deleteColumn())} />
            <TableBtn label="− Hàng" onClick={cmd(c => c.deleteRow())} />
            <TableBtn label="Hàng tiêu đề" onClick={cmd(c => c.toggleHeaderRow())} />
            <TableBtn label="Xoá bảng" danger onClick={cmd(c => c.deleteTable())} />
          </>
        )}
      </div>

      {link !== null && (
        <form onSubmit={e => { e.preventDefault(); applyLink() }} className="flex shrink-0 items-center gap-2 border-b border-line bg-surface-raised px-3 py-1.5">
          <label htmlFor="wiki-link" className="text-xs text-fg-subtle">Liên kết</label>
          <input id="wiki-link" autoFocus value={link} onChange={e => setLink(e.target.value)} placeholder="https://… hoặc /đường-dẫn"
            onKeyDown={e => { if (e.key === 'Escape') { e.preventDefault(); setLink(null); editor.commands.focus() } }}
            className="min-w-0 flex-1 rounded-md border border-line bg-surface px-2 py-1 text-sm text-fg outline-none focus:border-accent-fg" />
          <button type="submit" className="rounded-md bg-accent px-2.5 py-1 text-xs font-medium text-white hover:brightness-110">Áp dụng</button>
        </form>
      )}

      {/* Floating bar over a selection: the inline marks, and the two heading sizes. */}
      <BubbleMenu editor={editor} options={{ placement: 'top', offset: 8 }}
        shouldShow={({ editor: e, state }) => !state.selection.empty && !e.isActive('codeBlock') && e.isEditable}>
        <div role="toolbar" aria-label="Định dạng chữ đã chọn" className="flex items-center gap-0.5 rounded-xl border border-line bg-surface-raised p-1 shadow-2xl">
          <ToolButton title="Đậm" active={st?.bold} onClick={cmd(c => c.toggleBold())}>{I.bold}</ToolButton>
          <ToolButton title="Nghiêng" active={st?.italic} onClick={cmd(c => c.toggleItalic())}>{I.italic}</ToolButton>
          <ToolButton title="Gạch ngang" active={st?.strike} onClick={cmd(c => c.toggleStrike())}>{I.strike}</ToolButton>
          <ToolButton title="Mã" active={st?.code} onClick={cmd(c => c.toggleCode())}>{I.code}</ToolButton>
          <ToolButton title="Liên kết" active={st?.link} onClick={() => setLink(editor.getAttributes('link').href ?? '')}>{I.link}</ToolButton>
          <Sep />
          <ToolButton title="Tiêu đề 2" active={st?.h2} onClick={cmd(c => c.toggleHeading({ level: 2 }))}>{I.h2}</ToolButton>
          <ToolButton title="Tiêu đề 3" active={st?.h3} onClick={cmd(c => c.toggleHeading({ level: 3 }))}>{I.h3}</ToolButton>
          <ToolButton title="Trích dẫn" active={st?.quote} onClick={cmd(c => c.toggleBlockquote())}>{I.quote}</ToolButton>
        </div>
      </BubbleMenu>

      <div className="chat-scroll min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto w-full max-w-[820px] px-5 py-8 sm:px-10 sm:py-10">
          <EditorContent editor={editor} />
        </div>
      </div>
    </div>
  )
}

function TableBtn({ label, onClick, danger }: { label: string; onClick: () => void; danger?: boolean }) {
  return (
    <button type="button" onMouseDown={e => e.preventDefault()} onClick={onClick}
      className={`h-7 shrink-0 cursor-pointer rounded-md px-2 text-xs transition-colors hover:bg-surface-hover ${danger ? 'text-danger' : 'text-fg-muted hover:text-fg'}`}>
      {label}
    </button>
  )
}

export type { CalloutKind }
