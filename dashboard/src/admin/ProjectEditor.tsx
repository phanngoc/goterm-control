import { lazy, Suspense, useCallback, useEffect, useRef, useState } from 'react'
import PublishButton from './PublishButton'
import ConnectorsButton from './Connectors'
import PluginsButton from './ProjectPlugins'
import { usePersisted } from '../lib/persisted'
import { startPathDrag } from '../components/attachments'
import EnvPanel from './EnvPanel'
import Editor, { type OnMount } from '@monaco-editor/react'
import { monaco } from './monacoSetup'
import MessageMarkdown from '../components/MessageMarkdown'
import { QuickOpen, SearchPanel, type Reveal } from './EditorFinders'
import { filesPath, goHome, isDenied } from '../lib/route'

// xterm loads only when a terminal is first opened.
const TerminalPanel = lazy(() => import('./TerminalPanel'))
const PreviewPanel = lazy(() => import('./PreviewPanel'))
const AgentPanel = lazy(() => import('./AgentPanel'))

// usePersisted is useState remembered in this browser, so the editor opens the
// way it was left — which panels, how big. Storage can be unavailable (private
// windows); the editor then simply starts from the defaults.

// dragWidth resizes a column from its handle: a column on the right grows as
// the handle moves left (dir -1, the default), one on the left as it moves
// right (dir 1). width is the width the column is SHOWN at, not the stored
// wish: the layout shrinks columns that ask for more than the window has, and
// starting from the larger stored number made the handle look stuck until the
// drag had used up the difference. The pointer is captured on the handle and
// iframes (the preview) stop taking the pointer meanwhile, or the drag froze
// the moment the cursor crossed into the preview.
function dragWidth(e: React.PointerEvent, width: number, set: (w: number) => void, dir: 1 | -1 = -1, min = 280, max = window.innerWidth - 320) {
  e.preventDefault()
  const el = e.currentTarget as HTMLElement
  try { el.setPointerCapture(e.pointerId) } catch { /* the window listeners still work */ }
  document.body.classList.add('col-resizing')
  const startX = e.clientX
  const hi = Math.max(min, max)
  const move = (ev: PointerEvent) => set(Math.round(Math.max(min, Math.min(hi, width + dir * (ev.clientX - startX)))))
  const up = () => {
    window.removeEventListener('pointermove', move)
    window.removeEventListener('pointerup', up)
    window.removeEventListener('pointercancel', up)
    document.body.classList.remove('col-resizing')
  }
  window.addEventListener('pointermove', move)
  window.addEventListener('pointerup', up)
  window.addEventListener('pointercancel', up)
}

// Toggle icons for the title bar, drawn like VS Code's layout controls.
const Icon = {
  sidebar: <svg viewBox="0 0 16 16" className="w-4 h-4" fill="none" stroke="currentColor"><rect x="1.5" y="2.5" width="13" height="11" rx="1" /><path d="M5.5 2.5v11" /></svg>,
  code: <svg viewBox="0 0 16 16" className="w-4 h-4" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round"><path d="m5.5 4.5-3.5 3.5 3.5 3.5M10.5 4.5l3.5 3.5-3.5 3.5" /></svg>,
  panel: <svg viewBox="0 0 16 16" className="w-4 h-4" fill="none" stroke="currentColor"><rect x="1.5" y="2.5" width="13" height="11" rx="1" /><path d="M1.5 9.5h13" /></svg>,
  preview: <svg viewBox="0 0 16 16" className="w-4 h-4" fill="none" stroke="currentColor"><rect x="1.5" y="2.5" width="13" height="11" rx="1" /><path d="M9.5 2.5v11M5 6.5l2 1.5-2 1.5" /></svg>,
  agent: <svg viewBox="0 0 16 16" className="w-4 h-4" fill="none" stroke="currentColor"><path d="M2.5 3.5h11v7h-6l-3 2.5v-2.5h-2z" /><path d="M5.5 7h5" /></svg>,
}

type Call = (method: string, params?: any) => Promise<any>

interface Entry {
  name: string
  path: string
  dir: boolean
  bytes: number
  mtime: string
}

interface Tab {
  path: string
  saved: string // what is on disk, as far as this editor knows
  mtime: string // when it was last read or written, for the conflict check
  truncated: boolean
  binary: boolean
  dirty: boolean
  conflict?: boolean
  preview?: boolean
}

const IMAGE = /\.(png|jpe?g|gif|webp|bmp|ico|avif)$/i
const isMarkdown = (p: string) => /\.(md|markdown)$/i.test(p)
const parentOf = (p: string) => (p.includes('/') ? p.slice(0, p.lastIndexOf('/')) : '')
const baseOf = (p: string) => p.slice(p.lastIndexOf('/') + 1)
const join = (dir: string, name: string) => (dir ? `${dir}/${name}` : name).replace(/\/+/g, '/').replace(/^\//, '')
const errText = (e: any) => String(e?.message ?? e)
const within = (p: string, prefix: string) => p === prefix || p.startsWith(prefix + '/')
// On a phone the tree and the editor cannot share the width.
const narrow = () => window.innerWidth < 768

// ProjectEditor is the project folder as an editor: tree, tabs, Monaco.
//
// Everything it does goes through channels.files, which the dashboard process
// answers itself from the project folder — so it keeps working while the agents
// restart, and it is confined to the folder by the same guard as before.
//
// Agents write in this folder while it is open. A save therefore carries the
// mtime the file was opened at and is refused if the file moved on since; the
// person then picks between the version on disk and their own.
export default function ProjectEditor({ call, channelID, root, onClose, standalone, initialFile, initialLine, initialPreview, initialAgent, initialCode }: {
  call: Call; channelID: string; root: string; onClose: () => void
  /** standalone is the editor as its own page, /files/<channel>/<path>: it
   *  keeps the address bar pointing at the open file and line. */
  standalone?: boolean
  /** initialFile (and initialLine) open on arrival — a link to a spot. */
  initialFile?: string
  initialLine?: number
  /** initialPreview opens the Preview panel on arrival (?preview=1). */
  initialPreview?: boolean
  /** initialAgent opens the agent column on arrival (?agent=1): the room
   *  header's "Code" button lands a reviewer on code, app and agent at once. */
  initialAgent?: boolean
  /** initialCode shows the code on arrival (?code=1) — the room's "Code"
   *  button. A file in the address alone does not: after a reload the address
   *  is simply the last file you had open, and the layout you left wins. */
  initialCode?: boolean
}) {
  const [dirs, setDirs] = useState<Record<string, Entry[]>>({})
  // Folders left open stay open, per project.
  const [savedExpanded, setSavedExpanded] = usePersisted<string[]>(`expanded.${channelID}`, [''])
  const [expanded, setExpanded] = useState<Set<string>>(() => new Set(['', ...savedExpanded]))
  useEffect(() => { setSavedExpanded([...expanded]) }, [expanded]) // eslint-disable-line react-hooks/exhaustive-deps
  // Open tabs and the file in view, per project — restored on the next visit.
  const [savedTabs, setSavedTabs] = usePersisted<{ path: string; preview?: boolean }[]>(`tabs.${channelID}`, [])
  const [savedActive, setSavedActive] = usePersisted(`active.${channelID}`, '')
  const [tabs, setTabs] = useState<Tab[]>([])
  const [active, setActive] = useState('')
  const [folder, setFolder] = useState('') // where "new file" and "new folder" land
  const [err, setErr] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  const [cursor, setCursor] = useState({ line: 1, col: 1 })
  const [lang, setLang] = useState('')
  const [live, setLive] = useState('') // the active buffer, for the markdown preview
  const [sidebar, setSidebar] = usePersisted('sidebar', !narrow())
  const [view, setView] = usePersisted<'explorer' | 'search'>('explorerView', 'explorer')
  const [explorerWidth, setExplorerWidth] = usePersisted('explorerWidth', 256)
  const [quickOpen, setQuickOpen] = useState(false)
  const [searchFocus, setSearchFocus] = useState(0)
  // The terminal panel: mounted on first open and kept mounted after, so
  // hiding it does not end the shells in it.
  const [termOpen, setTermOpen] = usePersisted('terminal', false)
  const [termMounted, setTermMounted] = useState(termOpen)
  const [termMax, setTermMax] = usePersisted('terminalMax', false)
  const [termHeight, setTermHeight] = usePersisted('terminalHeight', Math.round(window.innerHeight * 0.35))
  // The running project, and the agents, beside the code — each its own
  // column, each shown or hidden on its own.
  // Preview and the agent are what the page opens on; the code is one click
  // away. A link to a file (?file / the room's "Code" button) opens the code,
  // because that is what it was clicked for.
  const [previewOpen, setPreviewOpen] = usePersisted('preview', true)
  // Code is the editor column as a whole — tabs, editor and the explorer
  // beside it. Off means all of it goes; the explorer's own state (Files,
  // ⌘B) is kept apart, so turning Code back on brings the tree back the way
  // it was left instead of needing it opened again.
  const [codeOpen, setCodeOpen] = usePersisted('code', !!initialFile)
  const [previewWidth, setPreviewWidth] = usePersisted('previewWidth', Math.round(window.innerWidth * 0.4))
  const [agentOpen, setAgentOpen] = usePersisted('agent', true)
  const [envOpen, setEnvOpen] = useState(false)
  const [agentWidth, setAgentWidth] = usePersisted('agentWidth', 440)
  // On a phone one column fits: the agent, else the preview, else the code.
  const phone = narrow()
  // The code keeps at least MIN_MAIN px: when the side columns asked for more
  // than the window has, they give way in proportion rather than squeezing the
  // editor into a strip.
  const [vw, setVw] = useState(window.innerWidth)
  useEffect(() => {
    const on = () => setVw(window.innerWidth)
    window.addEventListener('resize', on)
    return () => window.removeEventListener('resize', on)
  }, [])
  const MIN_MAIN = 360
  // The main column holds the code and the terminal; with neither, the
  // preview (or else the agent) takes the remaining width instead.
  const mainWanted = codeOpen || termOpen
  const showMain = mainWanted && (!phone || (!previewOpen && !agentOpen))
  const showPreviewCol = previewOpen && (!phone || !agentOpen)
  const previewFlex = !showMain && showPreviewCol && !phone
  const agentFlex = !showMain && !showPreviewCol && agentOpen && !phone
  const room = vw - (showMain ? (codeOpen && sidebar ? explorerWidth : 0) : 0) - MIN_MAIN
  const asked = (showPreviewCol && !previewFlex ? previewWidth : 0) + (agentOpen && !agentFlex ? agentWidth : 0)
  const fit = asked > room && asked > 0 ? Math.max(room, 0) / asked : 1
  const previewW = Math.max(260, Math.round(previewWidth * fit))
  const agentW = Math.max(300, Math.round(agentWidth * fit))
  // How wide a drag may take each side column: the code keeps MIN_MAIN and
  // the other side column keeps what it shows now.
  const previewMax = showMain ? room - (agentOpen && !agentFlex ? agentW : 0) : vw - 320
  const agentMax = showMain ? room - (showPreviewCol && !previewFlex ? previewW : 0) : vw - 320
  const editorRef = useRef<monaco.editor.IStandaloneCodeEditor | null>(null)
  // A search hit waits here until its file's model is in the editor.
  const pendingReveal = useRef<{ path: string; at: Reveal } | null>(null)

  const tabsRef = useRef(tabs)
  tabsRef.current = tabs
  const activeRef = useRef(active)
  activeRef.current = active

  const project = root.split('/').pop() || 'project'
  const uriFor = useCallback((path: string) => monaco.Uri.parse(`file:///${channelID}/${path}`), [channelID])
  const modelFor = useCallback((path: string) => monaco.editor.getModel(uriFor(path)), [uriFor])
  const activeTab = tabs.find(t => t.path === active)

  const loadDir = useCallback(async (path: string) => {
    try {
      const r = await call('channels.files', { channel_id: channelID, path })
      setDirs(d => ({ ...d, [path]: r?.entries ?? [] }))
    } catch (e) {
      // The room's root refused means the room is not theirs; a missing
      // folder further down is only a missing folder.
      if (path === '' && isDenied(e)) { goHome(); return }
      setErr(errText(e))
    }
  }, [call, channelID])

  useEffect(() => { for (const d of expanded) loadDir(d) }, [loadDir]) // eslint-disable-line react-hooks/exhaustive-deps

  // ?preview=1 is a request to see the project running, whatever was left last time.
  useEffect(() => { if (initialPreview) setPreviewOpen(true) }, [initialPreview]) // eslint-disable-line react-hooks/exhaustive-deps
  useEffect(() => { if (initialAgent) setAgentOpen(true) }, [initialAgent]) // eslint-disable-line react-hooks/exhaustive-deps
  useEffect(() => { if (initialCode) setCodeOpen(true) }, [initialCode]) // eslint-disable-line react-hooks/exhaustive-deps
  // ?preview=1, ?agent=1 and ?code=1 are requests made by the link that
  // brought you here — once. Left in the address they would be made again by
  // every reload, undoing whatever you have changed since.
  useEffect(() => {
    if (!standalone) return
    const q = new URLSearchParams(location.search)
    let changed = false
    for (const k of ['preview', 'agent', 'code']) if (q.has(k)) { q.delete(k); changed = true }
    if (changed) history.replaceState(history.state, '', location.pathname + (q.toString() ? '?' + q : '') + location.hash)
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  // A link to a file opens it, with the tree unfolded down to it so you can see
  // where it sits. Once only: the link is where you arrived, not where you are.
  const arrived = useRef(false)
  useEffect(() => {
    if (arrived.current || !initialFile) return
    arrived.current = true
    const parents: string[] = []
    for (let d = parentOf(initialFile); d; d = parentOf(d)) parents.unshift(d)
    setExpanded(s => new Set([...s, ...parents]))
    parents.forEach(d => loadDir(d))
    openFile(initialFile, initialLine ? { line: initialLine, col: 1, len: 0 } : undefined, false)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [initialFile])

  // Models outlive the component unless disposed; a second open of the same
  // project would otherwise start from stale buffers.
  useEffect(() => () => {
    for (const m of monaco.editor.getModels()) {
      if (m.uri.path.startsWith(`/${channelID}/`)) m.dispose()
    }
  }, [channelID])

  const anyDirty = tabs.some(t => t.dirty)
  useEffect(() => {
    if (!anyDirty) return
    const warn = (e: BeforeUnloadEvent) => { e.preventDefault() }
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [anyDirty])

  const refresh = () => { for (const p of expanded) loadDir(p) }

  const toggleDir = (path: string) => {
    setFolder(path)
    const isOpen = expanded.has(path)
    setExpanded(s => {
      const n = new Set(s)
      if (isOpen) n.delete(path)
      else n.add(path)
      return n
    })
    if (!isOpen && !dirs[path]) loadDir(path)
  }

  const read = async (path: string) => {
    const r = await call('channels.files', { channel_id: channelID, path, read: true })
    return {
      path, saved: r?.body ?? '', mtime: r?.mtime ?? '',
      truncated: !!r?.truncated, binary: !!r?.binary, dirty: false,
    } as Tab
  }

  const revealIn = (ed: monaco.editor.IStandaloneCodeEditor, at: Reveal) => {
    ed.revealLineInCenter(at.line)
    ed.setSelection(new monaco.Range(at.line, at.col, at.line, at.col + at.len))
    ed.focus()
  }

  // show: opened by you (tree, ⌘P, a search hit) — so the code comes into
  // view. A restore or an address after a reload passes false: it opens the
  // tab and leaves the layout as it was.
  const openFile = async (path: string, at?: Reveal, show = true) => {
    if (show) setCodeOpen(true)
    setFolder(parentOf(path))
    if (narrow()) setSidebar(false)
    pendingReveal.current = at ? { path, at } : null
    if (tabsRef.current.some(t => t.path === path)) {
      if (path === activeRef.current && at && editorRef.current) {
        pendingReveal.current = null
        revealIn(editorRef.current, at)
      }
      setActive(path)
      return
    }
    try {
      const tab = await read(path)
      // A model left from a tab closed without disposing would show old text.
      modelFor(path)?.dispose()
      setTabs(ts => [...ts, tab])
      setActive(path)
      setErr(null)
    } catch (e) {
      setErr(errText(e))
    }
  }

  // The tabs you left, back on the next visit: read again from disk (a file
  // gone since is skipped), the markdown preview of each as it was, and the
  // one in view — unless the address names a file, which then wins.
  const restored = useRef(false)
  useEffect(() => {
    if (restored.current) return
    restored.current = true
    ;(async () => {
      for (const t of savedTabs) {
        if (tabsRef.current.some(x => x.path === t.path)) continue
        try {
          const tab = await read(t.path)
          modelFor(t.path)?.dispose()
          setTabs(ts => (ts.some(x => x.path === t.path) ? ts : [...ts, { ...tab, preview: t.preview }]))
        } catch { /* deleted or moved since: leave it closed */ }
      }
      if (!initialFile && savedActive && tabsRef.current.some(x => x.path === savedActive)) setActive(savedActive)
      restoreDone.current = true
    })()
  }, []) // eslint-disable-line react-hooks/exhaustive-deps
  const restoreDone = useRef(false)
  // Saved only once the restore is over, so it cannot overwrite the list it
  // is still reading with the empty one the page started with.
  useEffect(() => {
    if (!restoreDone.current) return
    setSavedTabs(tabs.map(t => ({ path: t.path, ...(t.preview ? { preview: true } : {}) })))
  }, [tabs]) // eslint-disable-line react-hooks/exhaustive-deps
  useEffect(() => {
    if (restoreDone.current) setSavedActive(active)
  }, [active]) // eslint-disable-line react-hooks/exhaustive-deps

  const closeTab = (path: string, ask = true) => {
    const tab = tabsRef.current.find(t => t.path === path)
    if (!tab) return
    if (ask && tab.dirty && !window.confirm(`${baseOf(path)} có thay đổi chưa lưu. Đóng và bỏ thay đổi?`)) return
    modelFor(path)?.dispose()
    const rest = tabsRef.current.filter(t => t.path !== path)
    setTabs(rest)
    if (activeRef.current === path) {
      const i = tabsRef.current.findIndex(t => t.path === path)
      setActive(rest[Math.min(i, rest.length - 1)]?.path ?? '')
    }
  }

  const save = async (force = false) => {
    const path = activeRef.current
    const tab = tabsRef.current.find(t => t.path === path)
    const model = modelFor(path)
    if (!tab || !model || tab.binary || tab.truncated) return
    const body = model.getValue()
    setSaving(true)
    try {
      const r = await call('channels.files', {
        channel_id: channelID, path, body,
        ...(force || !tab.mtime ? {} : { base_mtime: tab.mtime }),
      })
      setTabs(ts => ts.map(t => t.path === path
        ? { ...t, saved: body, mtime: r?.mtime ?? '', dirty: model.getValue() !== body, conflict: false }
        : t))
      setErr(null)
    } catch (e) {
      const msg = errText(e)
      if (msg.includes('conflict')) setTabs(ts => ts.map(t => t.path === path ? { ...t, conflict: true } : t))
      else setErr(msg)
    } finally {
      setSaving(false)
    }
  }
  const saveRef = useRef(save)
  saveRef.current = save

  // Take what is on disk, as an edit, so Cmd+Z still reaches the person's own
  // version if they change their mind.
  const reloadFromDisk = async (path: string) => {
    try {
      const fresh = await read(path)
      const model = modelFor(path)
      if (model) model.pushEditOperations([], [{ range: model.getFullModelRange(), text: fresh.saved }], () => null)
      setTabs(ts => ts.map(t => t.path === path ? { ...fresh, preview: t.preview } : t))
      if (path === activeRef.current) setLive(fresh.saved)
    } catch (e) {
      setErr(errText(e))
    }
  }

  // Cmd+P opens a file by name, Cmd+Shift+F searches every file.
  const findFile = () => setQuickOpen(true)
  const findInFiles = () => {
    setSidebar(true)
    setView('search')
    setSearchFocus(n => n + 1)
  }
  const findFileRef = useRef(findFile)
  findFileRef.current = findFile
  const findInFilesRef = useRef(findInFiles)
  findInFilesRef.current = findInFiles

  // The shortcuts anywhere in the editor window, not only with the cursor in
  // Monaco. Capture phase, so the browser's own Cmd+P (print) never opens.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      // Ctrl+` toggles the terminal, as in VS Code.
      if (e.ctrlKey && !e.metaKey && (e.code === 'Backquote' || e.key === '`')) {
        e.preventDefault(); e.stopPropagation(); toggleTermRef.current()
        return
      }
      if (!(e.metaKey || e.ctrlKey)) return
      // Inside a terminal, Ctrl+P, Ctrl+S and friends belong to the shell
      // (history, flow control…); only the Cmd variants are the editor's.
      if (!e.metaKey && (e.target as HTMLElement)?.closest?.('.xterm')) return
      const k = e.key.toLowerCase()
      if (e.metaKey || e.ctrlKey) {
        // Layout: ⌘B explorer, ⌘J terminal, ⌘⇧V preview, ⌘⇧I agent.
        if (k === 'b' && !e.shiftKey) { e.preventDefault(); e.stopPropagation(); layoutRef.current.sidebar(); return }
        if (k === 'j' && !e.shiftKey) { e.preventDefault(); e.stopPropagation(); toggleTermRef.current(); return }
        if (k === 'v' && e.shiftKey) { e.preventDefault(); e.stopPropagation(); layoutRef.current.preview(); return }
        if (k === 'i' && e.shiftKey) { e.preventDefault(); e.stopPropagation(); layoutRef.current.agent(); return }
      }
      if (k === 's' && !e.shiftKey) { e.preventDefault(); saveRef.current() }
      else if (k === 'p' && !e.shiftKey) { e.preventDefault(); e.stopPropagation(); findFileRef.current() }
      else if (k === 'f' && e.shiftKey) { e.preventDefault(); e.stopPropagation(); findInFilesRef.current() }
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [])

  const toggleTerm = () => {
    setTermMounted(true)
    setTermOpen(o => {
      if (o) editorRef.current?.focus()
      return !o
    })
  }
  const toggleTermRef = useRef(toggleTerm)
  toggleTermRef.current = toggleTerm
  const layoutRef = useRef({ sidebar: () => {}, code: () => {}, preview: () => {}, agent: () => {} })
  layoutRef.current = {
    // ⌘B with the code hidden shows the code, explorer open.
    sidebar: () => { if (!codeOpen) { setCodeOpen(true); setSidebar(true) } else setSidebar(v => !v) },
    code: () => setCodeOpen(v => !v),
    preview: () => setPreviewOpen(!previewOpen),
    agent: () => setAgentOpen(v => !v),
  }

  // What the agent panel offers to send along: the open file, the cursor
  // line, and whatever is selected.
  const getContext = () => {
    const ed = editorRef.current
    const path = activeRef.current
    if (!ed || !path) return null
    const model = ed.getModel()
    const sel = ed.getSelection()
    return {
      path,
      line: ed.getPosition()?.lineNumber ?? 1,
      language: model?.getLanguageId() ?? '',
      selection: model && sel && !sel.isEmpty() ? model.getValueInRange(sel) : '',
    }
  }

  // Dragging the bar above the terminal resizes it, within reason.
  const startDrag = (e: React.PointerEvent) => {
    e.preventDefault()
    const startY = e.clientY
    const startH = termHeight
    const move = (ev: PointerEvent) => {
      const h = startH + (startY - ev.clientY)
      setTermHeight(Math.max(120, Math.min(window.innerHeight - 160, h)))
    }
    const up = () => {
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', up)
    }
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', up)
  }

  const onMount: OnMount = (editor, m) => {
    editorRef.current = editor
    // The editor unmounts when no text file is showing; a stale handle would
    // be a disposed editor.
    editor.onDidDispose(() => { if (editorRef.current === editor) editorRef.current = null })
    editor.addCommand(m.KeyMod.CtrlCmd | m.KeyCode.KeyS, () => saveRef.current())
    editor.addCommand(m.KeyMod.CtrlCmd | m.KeyCode.KeyP, () => findFileRef.current())
    editor.addCommand(m.KeyMod.CtrlCmd | m.KeyMod.Shift | m.KeyCode.KeyF, () => findInFilesRef.current())
    editor.onDidChangeCursorPosition(e => setCursor({ line: e.position.lineNumber, col: e.position.column }))
    // Opening a file is a request to work in it: the cursor goes there, not
    // back to the tree row or button that was clicked.
    const syncModel = () => {
      const model = editor.getModel()
      setLang(model?.getLanguageId() ?? '')
      setLive(model?.getValue() ?? '')
      // Or the status bar and the address keep the last file's line.
      const pos = editor.getPosition()
      setCursor({ line: pos?.lineNumber ?? 1, col: pos?.column ?? 1 })
      editor.focus()
      const pending = pendingReveal.current
      if (pending && model && model.uri.toString() === uriFor(pending.path).toString()) {
        pendingReveal.current = null
        revealIn(editor, pending.at)
      }
    }
    editor.onDidChangeModel(syncModel)
    syncModel()
  }

  const onChange = (value: string | undefined) => {
    const path = activeRef.current
    const v = value ?? ''
    setLive(v)
    setTabs(ts => {
      const t = ts.find(x => x.path === path)
      if (!t || t.dirty === (v !== t.saved)) return ts
      return ts.map(x => x.path === path ? { ...x, dirty: v !== x.saved } : x)
    })
  }

  // --- tree operations ---

  const ensureOpen = (dir: string) => {
    setExpanded(s => {
      const n = new Set(s)
      let d = dir
      while (d) { n.add(d); d = parentOf(d) }
      return n
    })
  }

  const newFile = async () => {
    const name = window.prompt(`File mới trong ${folder ? folder + '/' : project + '/'}`)?.trim()
    if (!name) return
    const path = join(folder, name)
    try {
      // channels.files writes over an existing file, so ask first.
      const exists = await call('channels.files', { channel_id: channelID, path, read: true }).then(() => true, () => false)
      if (exists) { setErr(`${path} đã tồn tại`); return }
      await call('channels.files', { channel_id: channelID, path, body: '' })
      ensureOpen(parentOf(path))
      await loadDir(parentOf(path))
      await openFile(path)
    } catch (e) {
      setErr(errText(e))
    }
  }

  const newFolder = async () => {
    const name = window.prompt(`Thư mục mới trong ${folder ? folder + '/' : project + '/'}`)?.trim()
    if (!name) return
    const path = join(folder, name)
    try {
      await call('channels.files', { channel_id: channelID, path, op: 'mkdir' })
      ensureOpen(parentOf(path))
      await loadDir(parentOf(path))
      setFolder(path)
    } catch (e) {
      setErr(errText(e))
    }
  }

  const rename = async (e: Entry) => {
    const affected = tabsRef.current.filter(t => within(t.path, e.path))
    if (affected.some(t => t.dirty)) { setErr(`Lưu hoặc đóng các file đang sửa trong ${e.path} trước khi đổi tên`); return }
    const to = window.prompt('Đổi tên / chuyển tới', e.path)?.trim().replace(/^\/+/, '')
    if (!to || to === e.path) return
    try {
      await call('channels.files', { channel_id: channelID, path: e.path, to, op: 'rename' })
      const reopen = affected.map(t => to + t.path.slice(e.path.length))
      affected.forEach(t => closeTab(t.path, false))
      ensureOpen(parentOf(to))
      await Promise.all([loadDir(parentOf(e.path)), loadDir(parentOf(to))])
      for (const p of reopen) await openFile(p)
    } catch (x) {
      setErr(errText(x))
    }
  }

  const remove = async (e: Entry) => {
    const affected = tabsRef.current.filter(t => within(t.path, e.path))
    const unsaved = affected.some(t => t.dirty) ? ' (có thay đổi chưa lưu sẽ mất)' : ''
    if (!window.confirm(`Xoá ${e.dir ? 'thư mục' : 'file'} ${e.path}${e.dir ? ' và mọi thứ bên trong' : ''}${unsaved}?`)) return
    try {
      await call('channels.files', { channel_id: channelID, path: e.path, op: 'delete' })
      affected.forEach(t => closeTab(t.path, false))
      if (e.dir) setDirs(d => Object.fromEntries(Object.entries(d).filter(([k]) => !within(k, e.path))))
      if (within(folder, e.path)) setFolder(parentOf(e.path))
      await loadDir(parentOf(e.path))
    } catch (x) {
      setErr(errText(x))
    }
  }

  const close = () => {
    if (anyDirty && !window.confirm('Có file chưa lưu. Đóng editor và bỏ thay đổi?')) return
    onClose()
  }

  const renderDir = (path: string, depth: number): React.ReactNode => {
    const entries = dirs[path]
    if (!entries) return <div className="px-3 py-1 text-xs text-gray-600" style={{ paddingLeft: 12 + depth * 12 }}>…</div>
    if (entries.length === 0 && depth > 0) {
      return <div className="py-0.5 text-xs text-gray-600 italic" style={{ paddingLeft: 22 + depth * 12 }}>trống</div>
    }
    return entries.map(e => {
      const isActive = !e.dir && e.path === active
      const isFolder = e.dir && e.path === folder
      return (
        <div key={e.path}>
          <div
            onClick={() => (e.dir ? toggleDir(e.path) : openFile(e.path))}
            draggable onDragStart={ev => startPathDrag(ev, e.dir ? e.path + '/' : e.path)}
            title={`${e.path} — kéo vào khung Agent để nhắc tới`}
            className={`group flex items-center gap-1 pr-1 py-[3px] text-[13px] cursor-pointer select-none ${
              isActive ? 'bg-indigo-900/40 text-white' : isFolder ? 'bg-gray-800/60 text-gray-200' : 'text-gray-300 hover:bg-gray-800/50'}`}
            style={{ paddingLeft: 8 + depth * 12 }}
          >
            <span className="w-3 shrink-0 text-[11px] text-gray-500">{e.dir ? (expanded.has(e.path) ? '▾' : '▸') : ''}</span>
            <span className={`truncate ${e.dir ? 'text-indigo-300' : ''}`}>{e.name}</span>
            {tabs.some(t => t.path === e.path && t.dirty) && <span className="text-amber-300 text-[11px]">●</span>}
            {/* On the selected row always, so a touch screen — no hover — can
                still reach them. */}
            <span className={`ml-auto gap-0.5 shrink-0 ${isActive || isFolder ? 'flex' : 'hidden group-hover:flex'}`}>
              <button
                title="Đổi tên / chuyển"
                onClick={ev => { ev.stopPropagation(); rename(e) }}
                className="px-1 text-[12px] text-gray-400 hover:text-indigo-300"
              >đổi</button>
              <button
                title="Xoá"
                onClick={ev => { ev.stopPropagation(); remove(e) }}
                className="px-1 text-[12px] text-gray-400 hover:text-red-300"
              >xoá</button>
            </span>
          </div>
          {e.dir && expanded.has(e.path) && renderDir(e.path, depth + 1)}
        </div>
      )
    })
  }

  const projectURL = (path: string) =>
    `/project/${encodeURIComponent(channelID)}/${path.split('/').map(encodeURIComponent).join('/')}`

  const showPreview = !!activeTab?.preview && isMarkdown(active)

  // The address of exactly this spot: file and the line the cursor is on.
  const here = filesPath(channelID, active || undefined, active ? cursor.line : undefined)

  // As its own page, the address bar follows the editor, so copying it is
  // sharing where you are. replaceState: moving the cursor is not navigating,
  // and Back should leave the editor, not walk through every line visited.
  useEffect(() => {
    if (!standalone) return
    const t = setTimeout(() => {
      if (location.pathname + location.hash !== here) history.replaceState(null, '', here)
    }, 250)
    return () => clearTimeout(t)
  }, [standalone, here])

  useEffect(() => {
    if (!standalone) return
    const before = document.title
    document.title = `${active ? baseOf(active) + ' — ' : ''}${project}`
    return () => { document.title = before }
  }, [standalone, active, project])

  return (
    <div className="dark-island fixed inset-0 z-50 flex flex-col bg-[#1e1e1e] text-gray-200">
      {quickOpen && (
        <QuickOpen
          call={call} channelID={channelID} recent={tabs.map(t => t.path)}
          onOpen={p => { setQuickOpen(false); openFile(p) }}
          onClose={() => { setQuickOpen(false); editorRef.current?.focus() }}
        />
      )}
      {/* Title bar — Lovable's shape: the project on the left, the views in
          the middle as one segmented control, Publish on the right as the one
          primary action. The views stay independent toggles (VS Code's
          layout), so code, the running app and the agent can sit side by side. */}
      <header className="relative flex items-center gap-2 md:gap-3 h-12 pr-3 border-b border-black/40 bg-[#181818] text-sm shrink-0">
        {/* Above the agent column, as wide as it: the project, and the
            switch that folds the conversation away. */}
        {/* It gives way when the bar is short (the name truncates): the
            actions on the right must never run over the views. */}
        <div className="flex items-center gap-2 min-w-0 pl-3"
          style={agentOpen && !phone && !agentFlex ? { width: agentW + 4 } : undefined}>
          <span className="font-semibold text-gray-100 truncate">{project}</span>
          <button
            onClick={() => layoutRef.current.agent()} aria-pressed={agentOpen} aria-label="Agent"
            title={agentOpen ? 'Ẩn khung agent (⌘⇧I)' : 'Hiện khung agent (⌘⇧I)'}
            className={`ml-auto shrink-0 h-7 w-7 grid place-items-center rounded-lg cursor-pointer transition-colors duration-150
              focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-indigo-400
              ${agentOpen ? 'text-indigo-300 bg-[#2f3540]' : 'text-gray-400 hover:text-gray-100 hover:bg-white/5'}`}
          >{Icon.agent}</button>
        </div>
        {/* Views. */}
        <nav aria-label="Chế độ xem" className="shrink-0 flex items-center gap-0.5 rounded-full bg-black/30 ring-1 ring-white/5 p-0.5">
          {([
            ['preview', previewOpen, layoutRef.current.preview, 'Preview — chạy dự án (⌘⇧V)', 'Preview'],
            ['code', codeOpen, layoutRef.current.code, 'Code — editor và cây thư mục', 'Code'],
            ['panel', termOpen, toggleTerm, 'Terminal (⌘J · Ctrl+`)', 'Terminal'],
          ] as const).map(([icon, on, toggle, title, label]) => (
            <button
              key={icon} onClick={() => toggle()} title={title} aria-pressed={on} aria-label={label}
              className={`flex items-center gap-1.5 h-7 px-2.5 rounded-full text-xs cursor-pointer transition-colors duration-150
                focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-indigo-400
                ${on ? 'bg-[#2f3540] text-indigo-200 shadow-sm' : 'text-gray-400 hover:text-gray-100'}`}
            >
              {Icon[icon]}<span className="hidden lg:inline">{label}</span>
            </button>
          ))}
        </nav>
        {/* The folder gives way first: the actions keep their width and the
            path truncates, rather than the actions running over it. */}
        <span className="hidden xl:block flex-1 text-[12px] text-gray-500 font-mono truncate min-w-0" title={root}>{root}</span>
        <div className="ml-auto flex items-center justify-end gap-2 shrink-0">
          {standalone ? (
            <button
              onClick={() => navigator.clipboard?.writeText(location.origin + here)}
              title="Chép link tới file và dòng đang mở"
              className="shrink-0 whitespace-nowrap text-xs text-gray-400 hover:text-indigo-300 cursor-pointer hidden md:inline"
            >chép link</button>
          ) : (
            <a href={here} target="_blank" rel="noopener noreferrer" title="Mở editor ở tab riêng, tại file và dòng đang mở" className="text-xs text-gray-400 hover:text-indigo-300 hidden md:inline">Tab riêng ↗</a>
          )}
          <button onClick={close} title={standalone ? 'Về phòng chat của dự án' : 'Đóng editor'} aria-label={standalone ? 'Về phòng chat' : 'Đóng editor'}
            className="shrink-0 whitespace-nowrap text-xs text-gray-400 hover:text-white cursor-pointer">
            <span className="md:hidden text-sm px-1" aria-hidden>{standalone ? '←' : '✕'}</span>
            <span className="hidden md:inline">{standalone ? 'về phòng chat' : 'đóng'}</span>
          </button>
          <PluginsButton call={call} channelID={channelID} projectName={project} />
          <ConnectorsButton call={call} channelID={channelID} projectName={project} />
          <PublishButton call={call} channelID={channelID} onDetails={() => setEnvOpen(true)} />
        </div>
      </header>
      {envOpen && <EnvPanel call={call} channelID={channelID} channelName={project} onClose={() => setEnvOpen(false)} />}

      {err && (
        <div className="flex items-center gap-3 px-3 py-1.5 text-xs bg-red-950/70 text-red-200 shrink-0">
          <span className="truncate">{err}</span>
          <button onClick={() => setErr(null)} className="ml-auto text-red-300 hover:text-white">×</button>
        </div>
      )}

      <div className="flex flex-1 min-h-0">
        {/* The agent, on the left — Lovable's layout: the conversation is
            where work continues, and the project is the stage beside it. */}
        {agentOpen && (
          <>
            <div className={agentFlex ? 'flex-1 min-w-0' : 'shrink-0 min-w-0'} style={phone ? { width: '100%' } : agentFlex ? undefined : { width: agentW }}>
              <Suspense fallback={<div className="h-full flex items-center justify-center text-xs text-gray-500">Đang mở…</div>}>
                <AgentPanel call={call} channelID={channelID} getContext={getContext} onClose={() => setAgentOpen(false)} />
              </Suspense>
            </div>
            {!phone && !agentFlex && (
              <div onPointerDown={e => dragWidth(e, agentW, setAgentWidth, 1, 300, agentMax)} className="w-1 shrink-0 cursor-col-resize bg-black/40 hover:bg-indigo-700" title="Kéo để đổi cỡ" />
            )}
          </>
        )}
        {/* Explorer */}
        {showMain && codeOpen && sidebar && (
          <aside className="max-w-[45vw] shrink-0 flex flex-col border-r border-black/40 bg-[#181818] relative" style={{ width: explorerWidth }}>
            <div
              onPointerDown={e => dragWidth(e, explorerWidth, w => setExplorerWidth(Math.min(520, w)), 1, 180)}
              className="absolute top-0 right-0 h-full w-1 cursor-col-resize hover:bg-indigo-700 z-10" title="Kéo để đổi cỡ"
            />
            <div className="flex items-center gap-2 px-3 h-8 text-[12px] uppercase tracking-wide shrink-0">
              <button
                onClick={() => setView('explorer')}
                className={view === 'explorer' ? 'text-gray-200' : 'text-gray-500 hover:text-gray-300'}
              >Explorer</button>
              <button
                onClick={findInFiles} title="Tìm trong mọi file (⌘⇧F)"
                className={view === 'search' ? 'text-gray-200' : 'text-gray-500 hover:text-gray-300'}
              >Search</button>
              {view === 'explorer' && (
                <span className="ml-auto flex gap-1 normal-case tracking-normal">
                  <button onClick={findFile} title="Mở file theo tên (⌘P)" className="px-1 text-gray-400 hover:text-white">⌘P</button>
                  <button onClick={newFile} title="File mới" className="px-1 text-gray-400 hover:text-white">+file</button>
                  <button onClick={newFolder} title="Thư mục mới" className="px-1 text-gray-400 hover:text-white">+dir</button>
                  <button onClick={refresh} title="Làm mới" className="px-1 text-gray-400 hover:text-white">⟳</button>
                </span>
              )}
            </div>
            {view === 'search' ? (
              <SearchPanel call={call} channelID={channelID} focusKey={searchFocus} onOpen={openFile} />
            ) : (<>
              <div
                onClick={() => setFolder('')}
                className={`px-3 py-1 text-[12px] font-medium cursor-pointer ${folder === '' ? 'text-gray-100' : 'text-gray-400'}`}
              >{project}</div>
              <div className="flex-1 overflow-y-auto pb-4">{renderDir('', 0)}</div>
            </>)}
          </aside>
        )}

        {!showMain && !showPreviewCol && !agentOpen && (
          <div className="flex-1 grid place-items-center text-sm text-gray-500">
            <div className="text-center space-y-3">
              <div>Không panel nào đang mở.</div>
              <div className="flex gap-2 justify-center">
                <button onClick={() => setPreviewOpen(true)} className="px-3 h-8 rounded-full ring-1 ring-gray-700 text-gray-300 hover:text-white cursor-pointer">Preview</button>
                <button onClick={() => setCodeOpen(true)} className="px-3 h-8 rounded-full ring-1 ring-gray-700 text-gray-300 hover:text-white cursor-pointer">Code</button>
                <button onClick={() => setAgentOpen(true)} className="px-3 h-8 rounded-full ring-1 ring-gray-700 text-gray-300 hover:text-white cursor-pointer">Agent</button>
              </div>
            </div>
          </div>
        )}
        {/* Editor area */}
        <main className="flex-1 min-w-0 flex flex-col" hidden={!showMain}>
          {/* Tabs — led by the explorer toggle, where VS Code keeps it. */}
          <div className="flex items-stretch h-9 bg-[#181818] overflow-x-auto shrink-0" hidden={!codeOpen}>
            <button
              onClick={() => setSidebar(v => !v)} aria-pressed={sidebar}
              title="Files — cây thư mục / tìm kiếm (⌘B)" aria-label="Files"
              className={`shrink-0 px-2.5 grid place-items-center border-r border-black/40 cursor-pointer ${sidebar ? 'text-indigo-300' : 'text-gray-500 hover:text-gray-200'}`}
            >{Icon.sidebar}</button>
            {tabs.map(t => (
              <div
                key={t.path}
                onClick={() => setActive(t.path)}
                draggable onDragStart={ev => startPathDrag(ev, t.path)}
                title={t.path}
                className={`group flex items-center gap-2 pl-3 pr-2 text-[13px] cursor-pointer border-r border-black/40 whitespace-nowrap ${
                  t.path === active ? 'bg-[#1e1e1e] text-white' : 'text-gray-400 hover:text-gray-200'}`}
              >
                <span>{baseOf(t.path)}</span>
                <button
                  onClick={e => { e.stopPropagation(); closeTab(t.path) }}
                  className="w-4 text-center text-gray-500 hover:text-white"
                  title="Đóng"
                >{t.dirty ? <span className="text-amber-300 group-hover:hidden">●</span> : null}<span className={t.dirty ? 'hidden group-hover:inline' : ''}>×</span></button>
              </div>
            ))}
            {activeTab && isMarkdown(active) && (
              <button
                onClick={() => setTabs(ts => ts.map(t => t.path === active ? { ...t, preview: !t.preview } : t))}
                className={`ml-auto px-3 text-xs ${activeTab.preview ? 'text-indigo-300' : 'text-gray-400 hover:text-white'}`}
              >xem trước</button>
            )}
          </div>

          {codeOpen && activeTab?.conflict && (
            <div className="flex flex-wrap items-center gap-3 px-3 py-2 text-xs bg-amber-950/70 text-amber-100 shrink-0">
              <span>File đã bị sửa trên đĩa (có thể bởi một agent) sau khi bạn mở.</span>
              <button onClick={() => reloadFromDisk(active)} className="underline hover:text-white">Lấy bản trên đĩa</button>
              <button onClick={() => save(true)} className="underline hover:text-white">Ghi đè bằng bản của tôi</button>
              <button onClick={() => setTabs(ts => ts.map(t => t.path === active ? { ...t, conflict: false } : t))} className="ml-auto hover:text-white">để sau</button>
            </div>
          )}
          {codeOpen && activeTab?.truncated && (
            <div className="px-3 py-1.5 text-xs bg-gray-800 text-gray-300 shrink-0">
              File lớn hơn 512 KB — chỉ hiện phần đầu và không sửa được ở đây.
            </div>
          )}

          <div className="flex-1 min-h-0 flex" hidden={!codeOpen || (termOpen && termMax)}>
            {!activeTab ? (
              <div className="flex-1 flex items-center justify-center text-sm text-gray-500">
                ⌘P mở file theo tên · ⌘⇧F tìm trong mọi file · ⌘S lưu
              </div>
            ) : activeTab.binary ? (
              <div className="flex-1 flex flex-col items-center justify-center gap-3 p-6 overflow-auto">
                {IMAGE.test(active)
                  ? <img src={projectURL(active)} alt={active} className="max-w-full max-h-[70vh] object-contain" />
                  : <p className="text-sm text-gray-500">File nhị phân — không mở được trong editor.</p>}
                <a href={projectURL(active)} target="_blank" rel="noopener noreferrer" className="text-xs text-indigo-300 hover:underline">mở file ↗</a>
              </div>
            ) : (
              <>
                <div className={showPreview ? 'w-1/2 min-w-0' : 'flex-1 min-w-0'}>
                  <Editor
                    path={uriFor(active).toString()}
                    defaultValue={activeTab.saved}
                    theme="vs-dark"
                    onMount={onMount}
                    onChange={onChange}
                    options={{
                      readOnly: activeTab.truncated,
                      fontSize: 13,
                      minimap: { enabled: !narrow() },
                      automaticLayout: true,
                      scrollBeyondLastLine: false,
                      wordWrap: isMarkdown(active) ? 'on' : 'off',
                      tabSize: 2,
                      renderWhitespace: 'selection',
                    }}
                  />
                </div>
                {showPreview && (
                  <div className="w-1/2 min-w-0 overflow-y-auto border-l border-black/40 bg-gray-950 px-6 py-4">
                    <MessageMarkdown wide>{live}</MessageMarkdown>
                  </div>
                )}
              </>
            )}
          </div>

          {termMounted && (
            <div
              hidden={!termOpen}
              className={termMax || !codeOpen ? 'flex-1 min-h-0 flex flex-col' : 'shrink-0 flex flex-col'}
              style={termMax || !codeOpen ? undefined : { height: termHeight }}
            >
              {!termMax && codeOpen && (
                <div onPointerDown={startDrag} className="h-1 shrink-0 cursor-row-resize bg-black/40 hover:bg-indigo-700" title="Kéo để đổi cỡ" />
              )}
              <div className="flex-1 min-h-0">
                <Suspense fallback={<div className="h-full flex items-center justify-center text-xs text-gray-500">Đang mở terminal…</div>}>
                  <TerminalPanel
                    channelID={channelID}
                    visible={termOpen}
                    onHide={() => { setTermOpen(false); editorRef.current?.focus() }}
                    maximized={termMax}
                    onToggleMax={() => setTermMax(m => !m)}
                  />
                </Suspense>
              </div>
            </div>
          )}

          {/* Status bar */}
          <footer className="flex items-center gap-4 h-6 px-3 text-[12px] bg-[#007acc] text-white shrink-0" hidden={!codeOpen}>
            <span className="truncate">{active || project}</span>
            {activeTab && !activeTab.binary && (
              <span className="ml-auto flex items-center gap-4 whitespace-nowrap">
                <span>Ln {cursor.line}, Col {cursor.col}</span>
                <span>{lang}</span>
                <span>{saving ? 'đang lưu…' : activeTab.truncated ? 'chỉ đọc' : activeTab.dirty ? 'chưa lưu' : 'đã lưu'}</span>
              </span>
            )}
          </footer>
        </main>

        {showPreviewCol && (
          <>
            {!phone && showMain && (
              <div onPointerDown={e => dragWidth(e, previewW, setPreviewWidth, -1, 260, previewMax)} className="w-1 shrink-0 cursor-col-resize bg-black/40 hover:bg-indigo-700" title="Kéo để đổi cỡ" />
            )}
            <div className={previewFlex ? 'flex-1 min-w-0' : 'shrink-0 min-w-0'} style={phone ? { width: '100%' } : previewFlex ? undefined : { width: previewW }}>
              <Suspense fallback={<div className="h-full flex items-center justify-center text-xs text-gray-500">Đang mở preview…</div>}>
                <PreviewPanel call={call} channelID={channelID} onClose={() => setPreviewOpen(false)} />
              </Suspense>
            </div>
          </>
        )}
      </div>
    </div>
  )
}
