import { lazy, Suspense, useEffect, useState } from 'react'
import { useStore } from './stores/store'
import { useGateway } from './hooks/useGateway'
import AdminView from './admin/AdminView'
import type { Me } from './Root'
import { isOperator } from './lib/session'
import WorkspaceSwitcher from './components/WorkspaceSwitcher'
import ThemeToggle from './components/ThemeToggle'
import { isPhone, useAppHeight, usePhone } from './lib/phone'
import { parseRoute, pathFor, isRefinement, lineFromHash, type AdminPane, type InfraTab } from './lib/route'

// Monaco is several MB; only the editor's own page and dialog load it.
const ProjectEditor = lazy(() => import('./admin/ProjectEditor'))

export default function App({ me, onLogout }: { me: Me; onLogout?: () => void }) {
  const { call } = useGateway()
  const phone = usePhone()
  useAppHeight()
  const tab = useStore(s => s.tab)
  const setTab = useStore(s => s.setTab)
  const connected = useStore(s => s.connected)
  const setSessions = useStore(s => s.setSessions)
  const setStatus = useStore(s => s.setStatus)

  // The view the address names, read once, so the first render already shows
  // it. Starting from defaults and correcting them in an effect was a detour
  // through /app/messages: the state → URL effect below runs in that same
  // first commit, pushed the default pane's address over the one being
  // opened — dropping its query, so /app/traces?trace=<id> opened the list —
  // and left two history entries for Back to bounce through.
  const [boot] = useState(() => parseRoute(location.pathname))
  const bootAdmin = boot.tab === 'admin' ? boot : undefined

  // Which admin pane is on screen. Lifted out of AdminView so that one place
  // owns the address bar; AdminView is now told which pane to show.
  const [adminPane, setAdminPane] = useState<AdminPane>(bootAdmin?.adminPane ?? 'messages')
  // Which task's detail is open, mirrored in the address bar. A drawer that
  // lives only in component state cannot be sent to anybody — "look at this
  // task" meant "open the board and find it".
  const [adminTask, setAdminTask] = useState<string>(bootAdmin?.taskId ?? '')
  const [adminRecord, setAdminRecord] = useState<string>(bootAdmin?.recordId ?? '')
  // Which room the Messages pane is showing, for the same reason as the task
  // above: one address per room, so a room can be linked and reloaded.
  const [adminChannel, setAdminChannel] = useState<string>(bootAdmin?.channelId ?? '')
  // The wiki on the Wiki pane: a room's, and one of its pages — the address
  // a page is shared by (/app/wiki/<room>/<page>).
  const [wikiChannel, setWikiChannel] = useState<string>(bootAdmin?.wikiChannel ?? '')
  const [wikiPath, setWikiPath] = useState<string>(bootAdmin?.wikiPath ?? '')
  // The Infra page's tab: /app/infra/<tab>.
  const [infraTab, setInfraTab] = useState<InfraTab>(bootAdmin?.infraTab ?? 'overview')
  // The editor on a page of its own: /files/<channel>/<path>#L<line>.
  const [filesRoute, setFilesRoute] = useState<{ channelId: string; filePath?: string; line?: number; preview?: boolean; agent?: boolean; code?: boolean } | null>(null)
  const [filesRoot, setFilesRoot] = useState('')

  // Sync URL → state, on load and whenever the browser navigates. The popstate
  // half is new: without it Back and Forward changed the address bar and left
  // the view where it was.
  useEffect(() => {
    const apply = () => {
      const r = parseRoute(location.pathname)
      setTab(r.tab)
      if (r.adminPane) setAdminPane(r.adminPane)
      setAdminTask(r.taskId ?? '')
      setAdminRecord(r.recordId ?? '')
      setWikiChannel(r.wikiChannel ?? '')
      setWikiPath(r.wikiPath ?? '')
      // The old Infra page kept "This machine" in #machine. Read here, with
      // the rest of the address: read by the page, this effect undid it.
      if (r.infraTab) setInfraTab(r.infraTab === 'overview' && location.hash === '#machine' ? 'machine' : r.infraTab)
      if (r.tab === 'files') {
        setFilesRoute({
          channelId: r.channelId!, filePath: r.filePath, line: lineFromHash(location.hash),
          preview: new URLSearchParams(location.search).has('preview'),
          agent: new URLSearchParams(location.search).has('agent'),
          code: new URLSearchParams(location.search).has('code'),
        })
        return
      }
      // Only when the address names one. A bare /app/messages leaves the
      // pane's own pick alone rather than blanking the room it just chose.
      // On a phone it is the list of rooms, a screen of its own.
      if (r.channelId || (isPhone() && r.adminPane === 'messages')) setAdminChannel(r.channelId ?? '')
    }
    apply()
    window.addEventListener('popstate', apply)
    return () => window.removeEventListener('popstate', apply)
  }, [setTab])

  // State → URL. pushState rather than replaceState, so moving between tabs
  // leaves history to go back through; and only when the path actually differs,
  // which keeps the effect from stacking an entry per render (including the one
  // right after the read above).
  //
  // The exception is filling in a detail already on screen — /app/messages
  // becoming /app/messages/<id> when the busiest room is auto-selected. That
  // is the same navigation, not a second one (see isRefinement).
  useEffect(() => {
    // The editor page keeps its own address current (file and line); this
    // effect knowing nothing of either would only undo that.
    // The store, not only `tab`: on first load this effect runs in the same
    // commit as the read above, with `tab` still the default.
    if (tab === 'files' || useStore.getState().tab === 'files') return
    const path = pathFor({
      tab, adminPane,
      taskId: adminTask || undefined,
      recordId: adminRecord || undefined,
      channelId: adminChannel || undefined,
      wikiChannel: wikiChannel || undefined,
      wikiPath: wikiPath || undefined,
      infraTab,
    })
    const here = location.pathname
    if (path === here) return
    // An address that is only another spelling of this view (/app/, /app/status,
    // /app/skills, a trailing slash, the old /admin/…) is replaced, keeping its
    // query and fragment, rather than left behind for Back to bounce off.
    const alias = pathFor(parseRoute(here)) === path
    const keep = alias ? location.search + location.hash : ''
    // On a phone, picking a room is a step into it, and leaving one that was
    // opened cold goes up to the list instead of stacking the list on top.
    const replace = phone
      ? alias || here.startsWith(path + '/') || (adminPane !== 'messages' && isRefinement(here, path))
      : alias || isRefinement(here, path)
    if (replace) history.replaceState(history.state, '', path + keep)
    else history.pushState({ inApp: true }, '', path + keep)
  }, [tab, adminPane, adminTask, adminChannel, adminRecord, wikiChannel, wikiPath, infraTab, phone])

  // The phone's own tabs are Messages on a wide screen (a rotated tablet, a
  // link sent from a phone).
  useEffect(() => {
    if (!phone && (adminPane === 'dms' || adminPane === 'more')) setAdminPane('messages')
  }, [phone, adminPane])

  const operator = isOperator(me)

  // This gateway's status and session totals, for Status in the sidebar.
  // The operator's alone: they describe the machine, not the workspace.
  useEffect(() => {
    if (!connected || !operator) return

    const loadAll = async () => {
      try {
        const [sessions, status] = await Promise.all([
          call('sessions.list'),
          call('status'),
        ])
        setSessions(sessions || [])
        setStatus(status)
      } catch {}
    }

    loadAll()
    const interval = setInterval(() => {
      call('sessions.list').then((s: any) => setSessions(s || [])).catch(() => {})
      call('status').then(setStatus).catch(() => {})
    }, 10_000)
    return () => clearInterval(interval)
  }, [connected, call, setSessions, setStatus, operator])

  // The editor page needs the project's folder, for its title bar.
  useEffect(() => {
    if (tab !== 'files' || !filesRoute || !connected) return
    call('channels.list')
      .then((cs: any) => setFilesRoot((cs || []).find((c: any) => c.id === filesRoute.channelId)?.workspace ?? ''))
      .catch(() => {})
  }, [tab, filesRoute, connected, call])

  const goMessages = () => { setTab('admin'); setAdminPane('messages') }

  if (tab === 'files' && filesRoute) {
    return (
      <Suspense fallback={<div className="h-full flex items-center justify-center bg-[#1e1e1e] text-sm text-gray-500">Đang mở editor…</div>}>
        <ProjectEditor
          key={filesRoute.channelId}
          call={call} channelID={filesRoute.channelId} root={filesRoot}
          standalone initialFile={filesRoute.filePath} initialLine={filesRoute.line} initialPreview={filesRoute.preview} initialAgent={filesRoute.agent} initialCode={filesRoute.code}
          onClose={() => {
            setAdminChannel(filesRoute.channelId)
            setAdminPane('messages')
            setTab('admin')
          }}
        />
      </Suspense>
    )
  }

  // No top bar: the name and connection head the sidebar, and who is signed in
  // closes it. Everything else is a room, a thread, or a tool in that sidebar.
  // The workspace's name heads the sidebar, as in Slack; it is also where you
  // switch to another company or start one.
  const brand = (
    <div className="flex items-center gap-2 px-3 py-2.5 border-b border-gray-800">
      <WorkspaceSwitcher me={me} onHome={goMessages} />
      <span
        className={`w-2 h-2 shrink-0 rounded-full ${connected ? 'bg-green-400' : 'bg-red-400'}`}
        title={connected ? 'đã kết nối gateway' : 'mất kết nối gateway'}
      />
    </div>
  )
  // Always there: the theme switch is not something only a signed-in
  // session should have.
  const footer = (
    <div className="flex items-center gap-2 px-3 py-2 border-t border-gray-800 text-xs">
      {onLogout && (
        <button onClick={() => { setTab('admin'); setAdminPane('workspace') }} className="truncate text-gray-500 hover:text-gray-200"
          title="Tài khoản và workspace">
          {me.account?.display_name || me.username}
        </button>
      )}
      <ThemeToggle className="ml-auto" />
      {onLogout && <button onClick={onLogout} className="text-gray-500 hover:text-gray-200">Logout</button>}
    </div>
  )

  return (
    <div className="h-full bg-gray-950 text-gray-100">
      <AdminView
        call={call} me={me} pane={adminPane} onPane={setAdminPane}
        taskId={adminTask} onTaskId={setAdminTask}
        recordId={adminRecord} onRecordId={setAdminRecord}
        channelId={adminChannel} onChannelId={setAdminChannel}
        wikiChannel={wikiChannel} wikiPath={wikiPath}
        infraTab={infraTab} onInfraTab={setInfraTab}
        onWiki={(ch, p = '') => { setWikiChannel(ch); setWikiPath(p); setAdminPane('wiki') }}
        brand={brand} footer={footer}
      />
    </div>
  )
}
