import { forwardRef, useCallback, useEffect, useImperativeHandle, useMemo, useRef, useState, type ReactNode } from 'react'
import { Extension } from '@tiptap/core'
import { EditorContent, useEditor, useEditorState } from '@tiptap/react'
import { filesFrom } from '../components/attachments'
import { chatExtensions } from './extensions'
import { toMarkdown } from './markdownIO'
import { mentionExtensions } from './mentions'
import { I, Sep, ToolButton } from './ui'
import { touchTyping, usePhone } from '../lib/phone'

// The chat composer: Slack's message box.
//
// A rich text editor over markdown storage. What is typed is formatted as it
// is typed (**bold**, _italic_, `code`, "> ", "- ", "1. " and ``` all work as
// shortcuts, and the toolbar does the same for the mouse), and what is sent is
// plain markdown — the same text an agent would have written.
//
//   Enter           send
//   Shift+Enter     new line
//   Ctrl/⌘+Enter    send from inside a list or a code block, where Enter keeps
//                   its ordinary job (next bullet, next line)
//   @               pick an agent or a person
//
// On a phone it is Slack's mobile box: one line until it is touched, then the
// text with a row under it (+ attach, Aa formatting, @, send). Enter there is
// a new line; the button sends.
//
//   Tab / Esc       handed to onTab / onEscape when given (queue a line, stop
//                   the agent's turn); outside a list, a code block and the
//                   @ menu, and only when they take it
//
// It takes the props ChatInput takes, so a chat surface swaps one for the
// other. Enter during IME composition (Vietnamese Telex, Japanese, Korean)
// commits the candidate and is never a send.

export interface RichComposerHandle { focus: () => void }

interface Props {
  value: string
  onChange: (s: string) => void
  onSend: () => void
  placeholder?: string
  canSend?: boolean
  disabled?: boolean
  /** Left of the footer row: who it is for, "give as a task"… */
  tools?: ReactNode
  autoFocus?: boolean
  className?: string
  /** Files dropped on the box or pasted into it. */
  onFiles?: (files: File[]) => void
  /** Chips for what is waiting to go with the text, above the box. */
  attachments?: ReactNode
  /** The draft has files, so it may be sent with no text. */
  hasFiles?: boolean
  /** Tab outside a list or code block; return true when it was taken. */
  onTab?: () => boolean
  /** Esc with no menu open; return true when it was taken. */
  onEscape?: () => boolean
  /** Replaces the send arrow: the buttons for an agent that is mid-turn. */
  actions?: ReactNode
}

const RichComposer = forwardRef<RichComposerHandle, Props>(function RichComposer({
  value, onChange, onSend, placeholder = '', canSend = true, disabled, tools, autoFocus, className = '',
  onFiles, attachments, hasFiles, onTab, onEscape, actions,
}, ref) {
  // The editor is built once; what it calls lives in refs so it never goes stale.
  const live = useRef({ onSend, onChange, onFiles, onTab, onEscape, ready: false })
  // The placeholder says who a line goes to, which changes with the room
  // (a direct room's agent) after the editor exists: read it live, not once.
  const placeholderRef = useRef(placeholder)
  placeholderRef.current = placeholder
  const menuOpen = useRef(false)
  const lastMd = useRef(value)
  const [dragging, setDragging] = useState(false)
  const depth = useRef(0)
  const [linkOpen, setLinkOpen] = useState(false)
  const [linkText, setLinkText] = useState('')
  const phone = usePhone()
  const [focused, setFocused] = useState(false)
  const [formatting, setFormatting] = useState(false)
  const picker = useRef<HTMLInputElement>(null)

  const sendKeys = useMemo(() => Extension.create({
    name: 'sendKeys',
    priority: 1000,
    addKeyboardShortcuts() {
      const send = () => { if (live.current.ready) live.current.onSend(); return true }
      return {
        Enter: ({ editor }) => {
          if (menuOpen.current || editor.view.composing) return false
          // Inside a list or a code block Enter keeps its own job.
          if (editor.isActive('codeBlock') || editor.isActive('listItem') || editor.isActive('taskItem')) return false
          if (touchTyping()) return editor.commands.setHardBreak()
          return send()
        },
        'Mod-Enter': () => send(),
        Tab: ({ editor }) => {
          if (menuOpen.current || editor.view.composing) return false
          if (editor.isActive('codeBlock') || editor.isActive('listItem') || editor.isActive('taskItem')) return false
          return live.current.onTab?.() ?? false
        },
        Escape: () => {
          if (menuOpen.current) return false
          return live.current.onEscape?.() ?? false
        },
        'Shift-Enter': ({ editor }) => editor.commands.setHardBreak(),
        'Mod-k': () => { setLinkText(''); setLinkOpen(true); return true },
      }
    },
  }), [])

  const editor = useEditor({
    extensions: [
      ...chatExtensions(() => placeholderRef.current),
      ...mentionExtensions(open => { menuOpen.current = open }),
      sendKeys,
    ],
    content: value,
    contentType: 'markdown',
    editable: !disabled,
    autofocus: autoFocus ? 'end' : false,
    editorProps: {
      attributes: {
        class: 'md-body composer-body min-h-[2.75rem] max-h-[40vh] overflow-y-auto px-3.5 py-2.5 outline-none chat-scroll',
        role: 'textbox', 'aria-multiline': 'true', 'aria-label': placeholder || 'Soạn tin nhắn',
        spellcheck: 'true',
      },
      // A screenshot on the clipboard arrives as a file, not text.
      handlePaste: (_v, e) => {
        const cb = e.clipboardData
        if (!cb || !live.current.onFiles) return false
        if (cb.getData('text/plain').trim()) return false
        const files = filesFrom(cb)
        if (!files.length) return false
        e.preventDefault()
        live.current.onFiles(files)
        return true
      },
    },
    onUpdate: ({ editor }) => {
      const md = toMarkdown(editor)
      lastMd.current = md
      live.current.onChange(md)
    },
  })

  // The draft belongs to the parent: it clears after a send, fills when
  // something composes a line for you ("review this file"), and differs per
  // room. Anything other than what this editor last said is pushed in.
  useEffect(() => {
    if (!editor || value === lastMd.current) return
    lastMd.current = value
    editor.commands.setContent(value, { contentType: 'markdown', emitUpdate: false })
    if (value) editor.commands.focus('end')
  }, [editor, value])

  useEffect(() => { editor?.setEditable(!disabled) }, [editor, disabled])
  useEffect(() => {
    if (!editor || editor.isDestroyed) return
    // Redraw the placeholder decoration, and keep the label read aloud in step.
    editor.view.dispatch(editor.state.tr.setMeta('placeholder', placeholder))
    editor.view.dom.setAttribute('aria-label', placeholder || 'Soạn tin nhắn')
  }, [editor, placeholder])
  useImperativeHandle(ref, () => ({ focus: () => editor?.commands.focus('end') }), [editor])

  const empty = useEditorState({ editor, selector: s => s.editor?.isEmpty ?? true })
  live.current.onSend = () => { onSend(); requestAnimationFrame(() => editor?.commands.focus()) }
  live.current.onFiles = onFiles
  live.current.onTab = onTab
  live.current.onEscape = onEscape
  live.current.ready = canSend && !disabled && (!empty || !!hasFiles)

  const st = useEditorState({
    editor,
    selector: s => {
      const e = s.editor
      if (!e) return null
      return {
        bold: e.isActive('bold'), italic: e.isActive('italic'), strike: e.isActive('strike'), code: e.isActive('code'),
        link: e.isActive('link'), bullet: e.isActive('bulletList'), ordered: e.isActive('orderedList'),
        quote: e.isActive('blockquote'), codeBlock: e.isActive('codeBlock'),
        inBlock: e.isActive('codeBlock') || e.isActive('listItem') || e.isActive('taskItem'),
      }
    },
  })

  const applyLink = useCallback(() => {
    if (!editor) return
    const url = linkText.trim()
    const chain = editor.chain().focus().extendMarkRange('link')
    if (!url) chain.unsetLink().run()
    else chain.setLink({ href: /^[a-z][a-z0-9+.-]*:/i.test(url) ? url : `https://${url}` }).run()
    setLinkOpen(false)
  }, [editor, linkText])

  const openLink = () => {
    if (!editor) return
    setLinkText(editor.getAttributes('link').href ?? '')
    setLinkOpen(o => !o)
  }

  const ready = live.current.ready
  const open = !phone || focused || !empty || !!hasFiles
  // A fresh chain per click: a chain is spent once it has run.
  const cmd = (f: (c: any) => any) => () => { if (editor) f(editor.chain().focus()).run() }

  const attach = onFiles && (
    <button type="button" aria-label="Đính kèm ảnh hoặc tệp" onClick={() => picker.current?.click()}
      className="grid h-10 w-10 shrink-0 place-items-center rounded-full text-fg-muted active:bg-surface-hover">
      <svg viewBox="0 0 20 20" className="h-5 w-5" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" aria-hidden><path d="M10 4v12M4 10h12" /></svg>
    </button>
  )

  return (
    <div
      onFocus={() => setFocused(true)}
      onBlur={e => { if (!e.currentTarget.contains(e.relatedTarget)) setFocused(false) }}
      // A tap on a button must not take the focus, or the keyboard closes and
      // the row folds away under the finger.
      onMouseDown={phone ? e => { if ((e.target as HTMLElement).closest('button')) e.preventDefault() } : undefined}
      onDragEnter={onFiles && (e => {
        if (!Array.from(e.dataTransfer.types).includes('Files')) return
        e.preventDefault(); depth.current++; setDragging(true)
      })}
      onDragOver={onFiles && (e => {
        if (!Array.from(e.dataTransfer.types).includes('Files')) return
        e.preventDefault(); e.dataTransfer.dropEffect = 'copy'
      })}
      onDragLeave={onFiles && (() => {
        depth.current = Math.max(0, depth.current - 1)
        if (depth.current === 0) setDragging(false)
      })}
      onDrop={onFiles && (e => {
        depth.current = 0; setDragging(false)
        const files = filesFrom(e.dataTransfer)
        if (!files.length) return
        e.preventDefault()
        onFiles(files)
        editor?.commands.focus()
      })}
      className={`relative rounded-xl border bg-surface-raised transition-colors ${
        dragging ? 'border-accent-fg bg-accent-soft' : 'border-line-strong focus-within:border-accent-fg'
      } ${className}`}
    >
      {dragging && (
        <div className="pointer-events-none absolute inset-0 z-10 grid place-items-center rounded-xl text-sm text-accent-fg">
          Thả ảnh / tệp vào đây
        </div>
      )}

      {phone && onFiles && (
        <input ref={picker} type="file" multiple hidden onChange={e => {
          const files = Array.from(e.target.files ?? [])
          e.target.value = ''
          if (files.length) onFiles(files)
        }} />
      )}

      {/* Formatting row, on top as in Slack. */}
      <div role="toolbar" aria-label="Định dạng" className={`${phone && !(open && formatting) ? 'hidden' : 'flex'} items-center gap-0.5 overflow-x-auto border-b border-line px-1.5 py-1 max-md:[&_button]:h-9 max-md:[&_button]:min-w-9 sm:flex-wrap sm:overflow-visible`}>
        <ToolButton title="Đậm (Ctrl+B)" active={st?.bold} onClick={cmd(c => c.toggleBold())}>{I.bold}</ToolButton>
        <ToolButton title="Nghiêng (Ctrl+I)" active={st?.italic} onClick={cmd(c => c.toggleItalic())}>{I.italic}</ToolButton>
        <ToolButton title="Gạch ngang (Ctrl+Shift+S)" active={st?.strike} onClick={cmd(c => c.toggleStrike())}>{I.strike}</ToolButton>
        <ToolButton title="Mã trong dòng (Ctrl+E)" active={st?.code} onClick={cmd(c => c.toggleCode())}>{I.code}</ToolButton>
        <Sep />
        <ToolButton title="Liên kết (Ctrl+K)" active={st?.link || linkOpen} onClick={openLink}>{I.link}</ToolButton>
        <Sep />
        <ToolButton title="Danh sách chấm" active={st?.bullet} onClick={cmd(c => c.toggleBulletList())}>{I.bullets}</ToolButton>
        <ToolButton title="Danh sách số" active={st?.ordered} onClick={cmd(c => c.toggleOrderedList())}>{I.numbers}</ToolButton>
        <Sep />
        <ToolButton title="Trích dẫn" active={st?.quote} onClick={cmd(c => c.toggleBlockquote())}>{I.quote}</ToolButton>
        <ToolButton title="Khối mã" active={st?.codeBlock} onClick={cmd(c => c.toggleCodeBlock())}>{I.codeBlock}</ToolButton>
        <ToolButton title="Nhắc đến ai đó (@)" onClick={cmd(c => c.insertContent('@'))}>
          <span className="font-semibold">@</span>
        </ToolButton>
      </div>

      {linkOpen && (
        <form
          onSubmit={e => { e.preventDefault(); applyLink() }}
          className="flex items-center gap-2 border-b border-line px-2.5 py-1.5"
        >
          <label className="text-xs text-fg-subtle" htmlFor="composer-link">Liên kết</label>
          <input
            id="composer-link" autoFocus value={linkText} onChange={e => setLinkText(e.target.value)}
            onKeyDown={e => { if (e.key === 'Escape') { e.preventDefault(); setLinkOpen(false); editor?.commands.focus() } }}
            placeholder="https://…" inputMode="url"
            className="min-w-0 flex-1 rounded-md border border-line bg-surface px-2 py-1 text-base text-fg outline-none placeholder:text-fg-subtle focus:border-accent-fg sm:text-sm"
          />
          <button type="submit" className="rounded-md bg-accent px-2.5 py-1 text-xs font-medium text-white hover:brightness-110">Áp dụng</button>
        </form>
      )}

      {attachments}
      <div className={open ? '' : 'flex items-center pl-1'}>
        {!open && attach}
        <EditorContent key="text" editor={editor} className={`text-fg [--md-size:16px] sm:[--md-size:15px] ${open ? '' : 'min-w-0 flex-1 [&_.composer-body]:px-1!'}`} />
      </div>

      <div className={`${open ? 'flex' : 'hidden'} flex-wrap items-center gap-2 px-2 pb-2 pt-0.5 max-md:gap-1 max-md:px-1 max-md:pb-1`}>
        {phone && (<>
          {attach}
          <button type="button" aria-label="Định dạng chữ" aria-pressed={formatting} onClick={() => setFormatting(f => !f)}
            className={`h-10 w-10 shrink-0 rounded-full text-[15px] font-semibold ${formatting ? 'bg-accent-soft text-accent-fg' : 'text-fg-muted active:bg-surface-hover'}`}>Aa</button>
          <button type="button" aria-label="Nhắc đến ai đó" onClick={cmd(c => c.insertContent('@'))}
            className="h-10 w-10 shrink-0 rounded-full text-[17px] font-semibold text-fg-muted active:bg-surface-hover">@</button>
        </>)}
        <div className="flex min-w-0 shrink items-center gap-2 text-xs">{tools}</div>
        {/* Only where Enter does not send: the one thing nobody would guess. */}
        <span className="hidden min-w-0 flex-1 truncate text-right text-[12px] text-fg-subtle select-none sm:block">
          {st?.inBlock ? '⌘/Ctrl+Enter gửi' : ''}
        </span>
        <span className="flex-1 sm:hidden" />
        {actions ?? (
          <button
            type="button" onClick={() => live.current.onSend()} disabled={!ready}
            title="Gửi (Enter · Shift+Enter xuống dòng)" aria-label="Gửi"
            className="grid h-8 w-9 max-md:h-10 max-md:w-11 shrink-0 cursor-pointer place-items-center rounded-lg bg-accent text-white transition hover:brightness-110 disabled:cursor-not-allowed disabled:bg-surface-hover disabled:text-fg-subtle"
          >
            <svg viewBox="0 0 20 20" className="h-4 w-4" fill="currentColor" aria-hidden>
              <path d="M10 3.5a.75.75 0 0 1 .53.22l5 5a.75.75 0 1 1-1.06 1.06l-3.72-3.72V16a.75.75 0 0 1-1.5 0V6.06L5.53 9.78a.75.75 0 0 1-1.06-1.06l5-5A.75.75 0 0 1 10 3.5Z" />
            </svg>
          </button>
        )}
      </div>
    </div>
  )
})

export default RichComposer
