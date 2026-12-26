// One address per view, so a pane can be linked, bookmarked and reloaded.
//
// The gateway already serves index.html for any path that is not a real file,
// so every route below survives a hard refresh with no server change. What was
// missing was the client half: the admin panes lived in component state and
// never reached the address bar, so "send me the traces tab" meant "open /admin
// and then click Traces".
//
// Kept as pure functions on purpose — routing is the kind of thing that is
// easier to test than to debug through a browser.

// One screen and the editor page. 'chat' and 'status' were tabs of their own
// until the dashboard became channel > thread > message with every other page
// in the same sidebar; their addresses still resolve, to where that went.
// 'dms' and 'more' are the phone's tabs; a wide screen shows Messages there.
export type Tab = 'admin' | 'files'
export type AdminPane = 'inbox' | 'workspace' | 'agents' | 'network' | 'business' | 'wiki' | 'infra' | 'access' | 'traces' | 'tasks' | 'schedules' | 'notes' | 'messages' | 'plugins' | 'accounts' | 'connectors' | 'settings' | 'dms' | 'more'

export const ADMIN_PANES: AdminPane[] = ['inbox', 'workspace', 'agents', 'network', 'business', 'wiki', 'infra', 'access', 'traces', 'tasks', 'schedules', 'notes', 'messages', 'plugins', 'accounts', 'connectors', 'settings', 'dms', 'more']

export interface Route {
  tab: Tab
  adminPane?: AdminPane
  /** taskId opens that task's detail on the Tasks pane: /tasks/<id>.
   *  A drawer that lives only in component state cannot be sent to anybody —
   *  "look at this task" meant "open the board and find it". */
  taskId?: string
  /** channelId opens that room on the Messages pane: /messages/<id>.
   *  Same reason as taskId, and the same failure without it: every room in
   *  the sidebar shared one address, so "read what they said in #Trading"
   *  meant "open Messages and click around until you find it". */
  channelId?: string
  /** recordId opens that business record on the Business pane:
   *  /business/<id>. Messages and tasks about a record link here, so a
   *  person follows the same reference an agent reads as an id. */
  recordId?: string
  /** filePath, with tab 'files', is a file inside project channelId's folder:
   *  /files/<channel>/<path/in/project>, the editor on a page of its own. A
   *  line rides in the fragment (#L42), which the editor reads and keeps
   *  current — so the address bar is always a link to exactly where you are. */
  filePath?: string
  /** wikiChannel and wikiPath, on the Wiki pane, are a room's wiki and one of
   *  its pages: /wiki/<room>/<path/of/page.md>. A page used to open in
   *  a modal over the room, with no address of its own — "read the plan"
   *  meant "open the room, open the wiki, find the page". Now a page is a
   *  link, as it is in Confluence. */
  wikiChannel?: string
  wikiPath?: string
  /** infraTab is the Infra page's tab: /infra/<tab>. Status, Economics,
   *  Token burn and the infrastructure keys were pages of their own; they are
   *  tabs here now, and their old addresses open the tab. */
  infraTab?: InfraTab
}

export type InfraTab = 'overview' | 'alerts' | 'cloud' | 'machine' | 'credit' | 'tokens' | 'economics'
export const INFRA_TABS: InfraTab[] = ['overview', 'alerts', 'cloud', 'machine', 'credit', 'tokens', 'economics']

/** The pages Infra absorbed, and the tab each one is now. */
const INTO_INFRA: Partial<Record<string, InfraTab>> = {
  overview: 'overview', status: 'overview', economics: 'economics', burn: 'tokens', connections: 'cloud',
}

/** APP is where the dashboard lives; the site's landing page owns /. */
export const APP = '/app'

/** appPath strips the /app prefix, so a pathname can be read either way: the
 *  addresses from before the move (/admin/…) still name the same views. */
export function appPath(pathname: string): string {
  if (pathname === APP) return '/'
  return pathname.startsWith(APP + '/') ? pathname.slice(APP.length) : pathname
}

/** withApp puts an address the dashboard itself owns under /app. Anything
 *  already there, or outside the dashboard (/api, /wiki, /preview, …), is
 *  left alone. */
export function withApp(href: string): string {
  href = dropAdmin(href)
  return /^\/(admin|files|invite|reset|status|chat)(\/|$|\?|#)/.test(href) ? APP + href : href
}

/** dropAdmin rewrites an address from when every pane sat under /admin
 *  (/app/admin/wiki/…, /admin/tasks/…) to where it is now (/app/wiki/…).
 *  Links already sent — in rooms, wiki pages, Telegram — keep working.
 *  A bare /admin names no pane and is left for parseRoute (Overview). */
export function dropAdmin(href: string): string {
  return href.replace(/^(\/app)?\/admin(?=\/[^/?#])/, APP)
}

/** isLegacyAdmin says whether a pathname still carries the old /admin. */
export function isLegacyAdmin(pathname: string): boolean {
  return /^(\/app)?\/admin(\/|$)/.test(pathname)
}

/** parseRoute reads a pathname into the view it names. */
export function parseRoute(pathname: string): Route {
  let parts = appPath(pathname).split('/').filter(Boolean)
  // /admin/<pane>/… is the address from before the panes moved up to
  // /app/<pane>/…; it names the same view. A bare /admin is Overview.
  const legacy = parts[0] === 'admin'
  if (legacy) {
    parts = parts.slice(1)
    if (!parts.length) return { tab: 'admin', adminPane: 'infra', infraTab: 'overview' }
  }

  switch (parts[0]) {
    case undefined:
      return HOME

    case 'chat':
      // The web chat was the owner's conversation with agent 1, which the
      // Direct room carries now — Telegram included.
      return HOME

    case 'status':
      return { tab: 'admin', adminPane: 'infra', infraTab: 'overview' }

    case 'files':
      // /files/<channel>[/<path…>]. Without a channel there is nothing to
      // open, which is the rooms list's job to say, not a blank editor's.
      if (!parts[1]) return HOME
      return {
        tab: 'files',
        channelId: decodeURIComponent(parts[1]),
        filePath: parts.slice(2).map(decodeURIComponent).join('/') || undefined,
      }

    default: {
      // /<pane>[/<detail>]. Skills live inside plugins now; an old /skills
      // link lands there. An unknown pane under the old /admin lands on
      // Overview, as it always did; anything else unknown goes home.
      const wanted = parts[0] === 'skills' ? 'plugins' : parts[0]
      const into = INTO_INFRA[wanted]
      if (into) return { tab: 'admin', adminPane: 'infra', infraTab: into }
      const pane = ADMIN_PANES.find(p => p === wanted)
      if (!pane) return legacy ? { tab: 'admin', adminPane: 'infra', infraTab: 'overview' } : HOME
      const detail = parts[1] ? decodeURIComponent(parts[1]) : ''
      if (pane === 'tasks' && detail) return { tab: 'admin', adminPane: 'tasks', taskId: detail }
      if (pane === 'business' && detail) return { tab: 'admin', adminPane: 'business', recordId: detail }
      if (pane === 'messages' && detail) return { tab: 'admin', adminPane: 'messages', channelId: detail }
      if (pane === 'infra') {
        // The old #machine fragment is read by App, beside this.
        const t = INFRA_TABS.find(x => x === parts[1])
        return { tab: 'admin', adminPane: 'infra', infraTab: t ?? 'overview' }
      }
      if (pane === 'wiki' && detail) {
        return {
          tab: 'admin', adminPane: 'wiki', wikiChannel: detail,
          wikiPath: parts.slice(2).map(decodeURIComponent).join('/') || undefined,
        }
      }
      return { tab: 'admin', adminPane: pane }
    }
  }
}

/** HOME is where the bare address lands: every conversation, by room and
 *  thread, with the owner's Direct rooms beside them. It replaced a Sessions
 *  list that showed one channel's CLI sessions and nothing of the rooms. */
export const HOME: Route = { tab: 'admin', adminPane: 'messages' }

/** pathFor is parseRoute's inverse: the address a view should be showing. */
export function pathFor(r: Route): string {
  switch (r.tab) {
    case 'files':
      return filesPath(r.channelId ?? '', r.filePath)
    case 'admin':
      if (r.adminPane === 'tasks' && r.taskId) return `${APP}/tasks/${encodeURIComponent(r.taskId)}`
      if (r.adminPane === 'messages' && r.channelId) return `${APP}/messages/${encodeURIComponent(r.channelId)}`
      if (r.adminPane === 'business' && r.recordId) return `${APP}/business/${encodeURIComponent(r.recordId)}`
      if (r.adminPane === 'wiki' && r.wikiChannel) return wikiHref(r.wikiChannel, r.wikiPath)
      if (r.adminPane === 'infra') return `${APP}/infra/${r.infraTab ?? 'overview'}`
      return `${APP}/${r.adminPane ?? 'messages'}`
  }
}

/** filesPath is the editor's address for a file in a project, and optionally a
 *  line: /files/<channel>/<path>#L<line>. Each path segment is encoded on its
 *  own so the slashes stay slashes. */
export function filesPath(channelId: string, filePath?: string, line?: number): string {
  let p = `${APP}/files/${encodeURIComponent(channelId)}`
  if (filePath) p += '/' + filePath.split('/').map(encodeURIComponent).join('/')
  if (line && line > 1) p += `#L${line}`
  return p
}

/** wikiHref is the address of a room's wiki, or of one page in it:
 *  /app/wiki/<room>/<path>. Segments are encoded one by one, as filesPath. */
export function wikiHref(channelId: string, pagePath?: string): string {
  let p = `${APP}/wiki/${encodeURIComponent(channelId)}`
  if (pagePath) p += '/' + pagePath.split('/').map(encodeURIComponent).join('/')
  return p
}

/** navigate moves the dashboard to an address of its own without a page
 *  load: the address bar changes and App reads it, as it does for Back. */
export function navigate(href: string) {
  href = withApp(href)
  if (href === location.pathname + location.search + location.hash) return
  history.pushState({ inApp: true }, '', href)
  window.dispatchEvent(new PopStateEvent('popstate'))
}

/** isDenied says the server refused what an address names — a room, task
 *  or record the person is not in, or one that does not exist (the server
 *  answers both alike, so a name cannot be probed). */
export function isDenied(e: unknown): boolean {
  const m = String((e as any)?.message ?? e ?? '').trim()
  return /^forbidden\b/i.test(m) || /\bnot found\b/i.test(m)
}

/** goHome leaves an address the person may not open for the workspace's
 *  home, showing nothing of what it named: no room name, no page, no error
 *  that repeats it. The address is replaced, so Back does not return to it. */
export function goHome() {
  history.replaceState(null, '', pathFor(HOME))
  window.dispatchEvent(new PopStateEvent('popstate'))
}

/** isAppHref says whether a link points inside the dashboard, so a click on
 *  it can be a navigation rather than a new tab. */
export function isAppHref(href: string | undefined): boolean {
  if (!href) return false
  try {
    const u = new URL(href, location.href)
    if (u.origin !== location.origin) return false
    // Panes are only dashboard addresses under /app: a bare /wiki/… is the
    // gateway's hosted wiki file, not the Wiki pane.
    if (/^\/(admin|files)(\/|$)/.test(u.pathname)) return true
    const first = u.pathname.startsWith(APP + '/') ? u.pathname.slice(APP.length + 1).split('/')[0] : ''
    return first === 'admin' || first === 'files' || ADMIN_PANES.includes(first as AdminPane)
  } catch { return false }
}

/** lineFromHash reads #L42 into 42; anything else is no line. */
export function lineFromHash(hash: string): number | undefined {
  const m = /^#L(\d+)/.exec(hash)
  return m ? Number(m[1]) : undefined
}

/** isRefinement says whether moving from `here` to `path` is the same
 *  navigation finishing rather than a second one — the difference between
 *  replaceState and pushState.
 *
 *  It exists because getting this wrong is invisible until someone presses
 *  Back. A view that auto-selects something on arrival (the newest session,
 *  the busiest room) turns one click into two addresses; pushing the second
 *  leaves an entry that Back returns to and the auto-select immediately
 *  leaves again, so Back appears to do nothing.
 *
 *  Opening a task is the opposite: nothing opens a task on its own, so it
 *  earns a history entry and Back closes the drawer instead of leaving the
 *  admin tab. Switching rooms is not a prefix of the room you were in, so it
 *  pushes without needing a rule of its own.
 */
export function isRefinement(here: string, path: string): boolean {
  if (here === '/' || here === APP + '/' || !path.startsWith(here + '/')) return false
  return here === APP + '/messages' || here === APP + '/infra'
}
