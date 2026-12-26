import { PILL_BASE, PILL_TONE } from './pills'
import { useLayout, useLayoutKeys } from '../lib/layout'
import { Fragment, createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import type { Artifact, Channel, ChannelGateway, ChannelMessage, GatewayList, Task } from './types'
import RichComposer from '../editor/RichComposer'
import { useMentionables } from '../editor/mentionables'
import MessageMarkdown from '../components/MessageMarkdown'
import { AttachmentChips, PostedFiles, attachmentBlock, splitAttachments, useAttachments } from '../components/attachments'
import { ArtifactModal } from './ArtifactView'
import { saveArtifactToWiki } from './wiki/lib'
import { APP, goHome, isDenied, parseRoute, wikiHref } from '../lib/route'
import GatewayEditor from './GatewayEditor'
import EnvPanel from './EnvPanel'
import { BookIcon, CloudIcon, CodeIcon, InfraBadge, SignalIcon, useEnvStatus } from './InfraBadge'
import PublishButton from './PublishButton'
import ConnectorsButton from './Connectors'
import { ProjectPluginsDialog, PuzzleIcon } from './ProjectPlugins'
import RepoEditor, { GitHubMark, type ChannelRepo } from './RepoEditor'
import ProgressCard, { ProgressSummary, isProgressLine, parseProgress } from './ProgressCard'

import { ago, clock } from './format'
import { AgentAvatar, AgentName, agentLook } from './AgentAvatar'
import { personName, usePeople, type WorkspaceMember } from '../lib/session'
import Sheet, { SHEET_ROW } from '../mobile/Sheet'
import { AppBar, BackButton, DMList, MoreScreen, ROOT_TABS, SearchBox, TabBar } from '../mobile/shell'
import { goBack, isPhone, pushEntry, usePhone } from '../lib/phone'
import TaskSession, { ThreadSession } from './TaskSession'
import { SendModeButtons, useSendModes, type SendMode } from '../components/SendModes'

type Call = (method: string, params?: any) => Promise<any>

// What a person can do to their own line and to the turn answering it
// (gateway/threadcontrol.go): ■ Dừng the turn, Sửa the line, Gửi lại it.
type MsgActions = {
  meID: string
  agents: string[]
  // Each resolves to null when done, or the reason it was refused, which the
  // caller shows beside the button pressed.
  edit: (id: string, body: string, resend: boolean) => Promise<string | null>
  resend: (id: string) => Promise<string | null>
  stop: (rootID: string) => Promise<string | null>
}
const MsgActionsCtx = createContext<MsgActions | null>(null)

// The agents' shared room.
//
// This replaces a flat from→to stream in which every line had to pick one
// recipient, so a third agent could not read along and the human's own words
// were not in the history at all. Here the human is an ordinary member: the
// composer posts as "you" unless you deliberately speak as an agent.

const PAGE = 30

// pill is the shape every action in a room's header shares: one height, one
// radius, a visible keyboard focus and a short colour transition.
const pill = 'h-7 shrink-0 whitespace-nowrap inline-flex items-center gap-1.5 px-2.5 rounded-full ring-1 text-[12px] cursor-pointer ' +
  'transition-colors duration-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-fg ' +
  'ring-line-strong bg-surface text-fg-muted hover:bg-surface-hover hover:text-fg'

/** A tool in the sidebar's System section: a page that replaces the room on
 *  screen while the rooms stay where they are. */
export interface SidebarTool { key: string; label: string; badge?: number }

export default function ChannelView({ call, agents, selfID, bots, channelID, onChannel, openThreadID, onOpenedThread, onOpenTask, onOpenWiki, tools, tool, onTool, toolPane, brand, footer, operator = true, meID = 'owner', members = [] }: {
  call: Call; agents: string[]; selfID: string
  /** operator: the machine's operator, who also sees the project tools
   *  (publish, code, repos, gateways). A workspace member sees the room. */
  operator?: boolean
  /** meID is the signed-in account; members the people and bots of the
   *  workspace, for naming and for adding to a room. */
  meID?: string; members?: WorkspaceMember[]
  /** channelID is the room on screen, and onChannel is how it changes. The
   *  selection lives in the address bar rather than in this component, so a
   *  room can be linked, bookmarked and reloaded — every room in the sidebar
   *  used to share the one address /app/messages. */
  channelID: string; onChannel: (id: string) => void
  /** bots maps an agent id to its own Telegram bot name, so a direct room can
   *  offer the private chat that agent actually answers on. */
  bots?: Record<string, string>
  openThreadID?: string; onOpenedThread?: () => void; onOpenTask?: (taskID: string) => void
  /** Opens a room's wiki on its own page (/app/wiki/<room>). It was a
   *  modal over the room, with no address for a page. */
  onOpenWiki?: (channelID: string) => void
  /** The rest of the dashboard lives in this sidebar too, under the rooms: one
   *  screen rather than a top bar of separate apps. tool is the one on screen
   *  ('' = the room), toolPane its content. Picking a room leaves the tool. */
  tools?: SidebarTool[]; tool?: string; onTool?: (key: string) => void; toolPane?: ReactNode
  /** brand sits above the rooms, footer below everything (who is signed in). */
  brand?: ReactNode; footer?: ReactNode
}) {
  // The System section folds away; most of the time it is the rooms that
  // matter. Remembered per viewer.
  const [toolsOpen, setToolsOpenState] = useState<boolean>(() => {
    try { return localStorage.getItem('bomclaw.toolsOpen') !== '0' } catch { return true }
  })
  const setToolsOpen = (v: boolean) => {
    setToolsOpenState(v)
    try { localStorage.setItem('bomclaw.toolsOpen', v ? '1' : '0') } catch { /* storage unavailable */ }
  }
  // Below md the columns are screens of their own (lib/phone): the room list,
  // the room over it, the thread over that.
  const phone = usePhone()
  const [roomSheet, setRoomSheet] = useState(false)
  const [roomFilter, setRoomFilter] = useState('')
  const [channels, setChannels] = useState<Channel[]>([])
  const active = channelID
  const setActive = onChannel
  const [msgs, setMsgs] = useState<ChannelMessage[]>([])
  // Whose messages those are: a room just opened shows none until its own
  // arrive, rather than the last room's.
  const [msgsOf, setMsgsOf] = useState('')
  const [thread, setThread] = useState<ChannelMessage[] | null>(null)
  const [threadRoot, setThreadRoot] = useState<string>('')
  const [body, setBody] = useState('')
  // The thread keeps its own draft. One shared box meant typing a reply in the
  // panel on the right while the words appeared in the box on the left.
  const [threadBody, setThreadBody] = useState('')
  // Whether the thread's Files list is open. Per viewer, remembered; storage
  // can be missing (private window), and then it simply starts collapsed.
  const [filesOpen, setFilesOpenState] = useState<boolean>(() => {
    try { return localStorage.getItem('bomclaw.threadFilesOpen') === '1' } catch { return false }
  })
  const setFilesOpen = (v: boolean) => {
    setFilesOpenState(v)
    try { localStorage.setItem('bomclaw.threadFilesOpen', v ? '1' : '0') } catch { /* not worth a crash */ }
  }
  // Who a line is for is written in it, as in Slack: "@bomclaw2 …" wakes
  // bomclaw2, and a line that names nobody interrupts nobody. The server reads
  // the same @names out of the body; this copy only lets the box say who will
  // be called before you send, and tells "Giao việc" whose job it is.
  const [err, setErr] = useState<string | null>(null)
  // The room's tasks by id, so a "took the task" line can show the task —
  // its title first, where it stands — instead of a sentence with a uuid in it.
  const [tasks, setTasks] = useState<Record<string, Task>>({})
  // A task's thread opens on what the agent is doing; the discussion is the
  // other tab.
  const [threadTab, setThreadTab] = useState<'session' | 'talk'>('session')
  const [threadTask, setThreadTask] = useState<Task | null>(null)
  // "Giao việc": the line is sent as a task for the chosen agent rather than
  // a message — a job that runs as long as it needs, with its own card.
  const [asTask, setAsTask] = useState(false)
  // What this conversation has produced. A path named in prose is findable for
  // about a day; these are findable by id and survive the file moving.
  const [files, setFiles] = useState<Artifact[]>([])
  const [more, setMore] = useState(false)
    // Where each room speaks outside the dashboard. Loaded for every room at
  // once — it is a short list — so the header can show a count without a call
  // per room.
  const [gateways, setGateways] = useState<ChannelGateway[]>([])
  const [gatewaysFor, setGatewaysFor] = useState('')
  // The project's Plugins dialog: from the header row, or the ⋯ menu.
  const [pluginsFor, setPluginsFor] = useState('')
  const [envFor, setEnvFor] = useState('')
  // The room's GitHub repos, primary first — shown in the header like a
  // Lovable project's GitHub connection.
  const [repos, setRepos] = useState<ChannelRepo[]>([])
  const [reposFor, setReposFor] = useState('')
  const sending = useRef(false)
  // The @ list: this workspace's agents and people, and (when the business
  // platform is there) a search over its records.
  const people = usePeople(s => s.people)
  useEffect(() => {
    useMentionables.getState().set([
      ...agents.map(id => ({ id, kind: 'agent' as const })),
      ...Object.values(people)
        .filter(p => p.username)
        .map(p => ({ id: p.username!, uid: p.id, kind: 'user' as const, label: p.display_name })),
    ])
  }, [agents, people, meID])
  useEffect(() => {
    useMentionables.getState().setSearch(async q => {
      const r = await call('bop.search', { q, kind: 'record', limit: 8 })
      return (Array.isArray(r) ? r : r?.results ?? []).map((h: any) => ({ id: h.id, object: h.object, title: h.title, snippet: h.snippet }))
    })
    return () => useMentionables.getState().setSearch(undefined)
  }, [call])
  // How many lines were unread when each room was last seen with news in it.
  // Opening a room marks it read, which empties the count the server reports,
  // so the "N tin mới" line is drawn from what was captured before that.
  const unreadMark = useRef<Record<string, number>>({})
  const loadingOlder = useRef(false)
  const scroller = useRef<HTMLDivElement>(null)
  const atBottom = useRef(true)
  const lastTop = useRef(0)
  const bottom = useRef<HTMLDivElement>(null)

  const loadChannels = useCallback(async () => {
    try {
      const list: Channel[] = (await call('channels.list')) || []
      for (const c of list) if (c.unread > 0 && !(c.id in unreadMark.current)) unreadMark.current[c.id] = c.unread
      setChannels(list)
      setErr(null)
      // Where rooms speak outside the dashboard is the operator's business.
      if (operator) {
        const gw: GatewayList = await call('channels.gateways').catch(() => null)
        setGateways(gw?.gateways ?? [])
      }
      return list
    } catch (e: any) {
      setErr(String(e?.message ?? e))
      return []
    }
  }, [call, operator])

  // A page, not the whole room. A reader arrives wanting the end of the
  // conversation; loading thousands of messages to show the last screenful is
  // work nobody asked for and a wait nobody wanted.
  const loadMessages = useCallback(async (channelID: string) => {
    if (!channelID) return
    try {
      const page: ChannelMessage[] = (await call('channels.messages', { channel_id: channelID, limit: PAGE })) || []
      if (wanted.current !== channelID) return // moved on while it was loading
      setMsgs(page)
      setMsgsOf(channelID)
      setMore(page.length === PAGE)
      setErr(null)
    } catch (e: any) {
      if (wanted.current !== channelID) return
      // A room the person is not in (a link from elsewhere, another
      // workspace's): back to the workspace's own rooms, naming nothing.
      if (isDenied(e)) { setMsgs([]); onChannel(''); goHome(); return }
      setErr(String(e?.message ?? e))
    }
  }, [call, onChannel])

  // Scrolling up asks for what came before the oldest message on screen. The
  // scroll position is pinned across the insert, because a list that jumps
  // when it grows upwards is a list you cannot read.
  const loadOlder = useCallback(async () => {
    const box = scroller.current
    if (!box || !active || msgsOf !== active || loadingOlder.current || !more) return
    const oldest = msgs[msgs.length - 1]
    if (!oldest) return
    loadingOlder.current = true
    const before = box.scrollHeight - box.scrollTop
    try {
      const page: ChannelMessage[] = (await call('channels.messages', {
        channel_id: active, limit: PAGE, before: oldest.created_at,
      })) || []
      if (wanted.current !== active) return
      if (page.length) {
        setMsgs(m => [...m, ...page])
      }
      setMore(page.length === PAGE)
      requestAnimationFrame(() => {
        if (scroller.current) scroller.current.scrollTop = scroller.current.scrollHeight - before
      })
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      loadingOlder.current = false
    }
  }, [active, call, more, msgs, msgsOf])

  const loadTasks = useCallback(async (channelID: string) => {
    if (!channelID) return
    try {
      const list: Task[] = (await call('tasks.list', { channel_id: channelID, limit: 200 })) || []
      setTasks(Object.fromEntries(list.map(t => [t.id, t])))
    } catch { /* the cards fall back to the message text */ }
  }, [call])
  useEffect(() => { setTasks({}); loadTasks(active) }, [active, loadTasks])

  // The thread meant to be on screen. A poll that answers after the thread was
  // closed, or another opened, must not bring the old one back.
  const wantThread = useRef('')
  const loadThread = useCallback(async (rootID: string) => {
    try {
      const msgs: ChannelMessage[] = (await call('channels.messages', { thread_root: rootID })) || []
      if (wantThread.current !== rootID) return
      setThread(msgs)
      if (rootID !== threadRoot) {
        // A new thread: a task's opens on its session, anything else on talk.
        setThreadTab(msgs[0]?.task_id ? 'session' : 'talk')
      }
      setThreadRoot(rootID)
      const tid = msgs[0]?.task_id
      if (tid) {
        call('tasks.get', { id: tid }).then((d: any) => setThreadTask(d?.task ?? null)).catch(() => setThreadTask(null))
      } else {
        setThreadTask(null)
      }
      // Only a thread bound to a task can have produced anything; that binding
      // is what #134 put on the root message.
      const taskID = msgs[0]?.task_id
      const made = taskID ? ((await call('artifacts.list', { task_id: taskID, tree: true })) || []) : []
      if (wantThread.current === rootID) setFiles(made)
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
  }, [call, threadRoot])

  const openThread = useCallback((rootID: string) => {
    wantThread.current = rootID
    return loadThread(rootID)
  }, [loadThread])
  const dropThread = useCallback(() => {
    wantThread.current = ''
    setThread(null); setThreadRoot(''); setThreadTask(null)
  }, [])

  // ?thread=<id> on a room's address opens that thread: the link a phone's
  // "Chép link" gives, and what makes a thread a screen Back can leave. Only
  // the phone writes it; every screen size reads it.
  const threadNow = useRef(threadRoot)
  threadNow.current = threadRoot
  useEffect(() => {
    const read = () => {
      const id = threadParam()
      if (id) { if (id !== threadNow.current) void openThread(id) }
      else if (isPhone() && parseRoute(location.pathname).adminPane === 'messages') dropThread()
    }
    read()
    window.addEventListener('popstate', read)
    return () => window.removeEventListener('popstate', read)
    // Once: what it calls only closes over call.
  }, []) // eslint-disable-line react-hooks/exhaustive-deps
  useEffect(() => {
    if (!phone || !threadRoot || tool) return
    // After App has written the room's own address in this same commit.
    const t = setTimeout(() => {
      const r = parseRoute(location.pathname)
      if (wantThread.current !== threadRoot || r.adminPane !== 'messages' || r.channelId !== active) return
      if (threadParam() !== threadRoot) pushEntry(threadHref(active, threadRoot))
    }, 0)
    return () => clearTimeout(t)
  }, [phone, threadRoot, active, tool])
  const closeThread = () => {
    const up = () => {
      dropThread()
      if (threadParam()) history.replaceState(history.state, '', location.pathname)
    }
    if (phone) goBack(up); else up()
  }

  // First load picks the busiest room so the tab opens on something to read —
  // but only when the address named no room. A link to one has to survive the
  // first load, which is the whole point of putting it in the address.
  //
  // Read through a ref, not the captured prop: the check happens after an
  // await, and whether the address had been applied by then depends on mount
  // order in another file. The ref is right whenever it is read.
  const wanted = useRef(channelID)
  wanted.current = channelID
  useEffect(() => {
    let cancelled = false
    loadChannels().then(list => {
      // A phone opens on the list itself, as Slack's app does.
      if (cancelled || phone || !list.length || wanted.current) return
      setActive((list.find(c => c.mentions > 0) ?? list[0]).id)
    })
    return () => { cancelled = true }
  }, [loadChannels, setActive, phone])

  useEffect(() => { loadMessages(active) }, [active, loadMessages])
  useEffect(() => {
    if (!active) { setRepos([]); return }
    let stale = false
    call('channels.repos', { channel_id: active })
      .then((r: any) => { if (!stale) setRepos(r?.repos ?? []) })
      .catch(() => { if (!stale) setRepos([]) })
    return () => { stale = true }
  }, [active, call])

  // Land on the newest message when a room opens, and follow it while you are
  // already at the bottom — but never yank the view down while somebody is
  // reading further up.
  useEffect(() => {
    if (!msgs.length) return
    if (atBottom.current) bottom.current?.scrollIntoView({ block: 'end' })
  }, [msgs])

  useEffect(() => { atBottom.current = true; lastTop.current = 0 }, [active])
  // Still at the newest line after the room's own height changed under it:
  // the keyboard opened, the composer grew.
  useEffect(() => stayAtEnd(scroller.current, atBottom), [])

  // Arriving from the board: open the conversation the task came out of.
  useEffect(() => {
    if (!openThreadID) return
    call('channels.messages', { thread_root: openThreadID })
      .then((t: ChannelMessage[]) => {
        if (!t?.length) return
        setActive(t[0].channel_id)
        wantThread.current = openThreadID
        setThread(t)
        setThreadRoot(openThreadID)
        // Its files too, now rather than at the next poll.
        const taskID = t[0]?.task_id
        if (taskID) call('artifacts.list', { task_id: taskID, tree: true }).then((a: Artifact[]) => setFiles(a || [])).catch(() => {})
        else setFiles([])
      })
      .catch((e: any) => setErr(String(e?.message ?? e)))
      .finally(() => onOpenedThread?.())
  }, [openThreadID, call, onOpenedThread])

  // Arriving from the board: open the project's folder, which is where a
  // task's work actually lands. Selecting the room too, so closing the browser
  // leaves you somewhere that makes sense rather than on whatever was open.

  // Poll: an agent posting from its own shell has no way to push to this page.
  //
  // Only while you are at the bottom. The poll replaces the list with the
  // newest page, so running it after somebody scrolled up would throw away the
  // history they just asked for and drop them back at the end — twice a
  // minute, while they were reading.
  //
  // Faster while an agent is mid-turn: its progress line (thinking, steps,
  // plan) is redrawn every couple of seconds, and a 4s poll halves that.
  const working = useMemo(
    () => [...msgs, ...(thread ?? [])].some(m => isProgressLine(m.body) || !!m.working || (m.last_reply_text ?? '').startsWith('⏳ ')),
    [msgs, thread],
  )
  useEffect(() => {
    const id = setInterval(() => {
      loadChannels()
      if (atBottom.current) loadMessages(active)
      if (threadRoot) loadThread(threadRoot)
      loadTasks(active)
    }, working ? 1500 : 4000)
    return () => clearInterval(id)
  }, [active, threadRoot, loadChannels, loadMessages, loadThread, loadTasks, working])

  // Opening a room is reading it — but only for the human. An agent's unread
  // is its own business and must not be cleared by someone looking at a page.
  const haveChannels = channels.length > 0
  useEffect(() => {
    if (!active || !haveChannels) return
    call('channels.read', { channel_id: active }).then(loadChannels).catch(() => {})
    // Leaving a room forgets its marker, so the next visit shows only what is new since.
    return () => { delete unreadMark.current[active] }
  }, [active, haveChannels, call, loadChannels])

  // One post per press. The body is only cleared once the round trip is over,
  // so without this latch a second Enter arriving before the reply re-sends the
  // same text — which is how the room ended up with a line in it twice.
  // One sender for two boxes: the channel's main line, and a thread. Which one
  // is decided by the caller, not by a mode the composer is left sitting in.

  // Resolves true once the line is posted, so the box knows to let go of the
  // files it was holding.
  //
  // mode is how a reply reaches an agent that is mid-turn in the thread
  // (components/SendModes): steer it into the turn, queue it for after, or
  // cut the turn and answer it now. A thread that is a task's run takes it as
  // a follow-up of that task; any other thread, as a line with `deliver`.
  const post = async (inThread: boolean, files: string[] = [], mode: SendMode = 'send', followUpTask = ''): Promise<boolean> => {
    const typed = (inThread ? threadBody : body).trim()
    const text = [typed, attachmentBlock(files)].filter(Boolean).join('\n\n')
    if (!text || !active || sending.current) return false
    const named = mentionedAgents(typed, agents)
    const taskAgent = named[0] || dmAgent
    if (asTask && !inThread && !taskAgent) return false
    if (inThread && !threadRoot) return false
    sending.current = true
    try {
      if (inThread && followUpTask && mode !== 'send') {
        await call('tasks.followup', {
          id: followUpTask, message: text,
          ...(mode === 'queue' ? { queue: true } : mode === 'interrupt' ? { interrupt: true } : {}),
        })
        setThreadBody('')
        // The line lives in the task's session now, not in this discussion.
        setThreadTab('session')
        await loadThread(threadRoot)
        return true
      }
      if (asTask && !inThread) {
        // A job, not a question: it goes on the board, the agent claims it,
        // and its card — title first, live session in its thread — appears
        // here the moment it starts.
        // "@bomclaw2 sửa trang login" is addressed to bomclaw2; its title is
        // the rest of the line.
        const title = typed.split('\n')[0].replace(MENTION_RE, (m, w) => agents.includes(w) ? '' : m)
          .replace(/\s+/g, ' ').trim().slice(0, 120) || 'Việc mới'
        const task: Task = await call('tasks.create', { title, body: text, assigned_to: taskAgent, channel_id: active })
        // Its card goes up now, not when an agent gets round to it: a job that
        // vanishes until claimed looks like a job that was never sent. The
        // card is the task's thread — the run reports there, and its session
        // plays back from it. No mention, so it summons nobody by itself.
        await call('channels.post', {
          channel_id: active, task_id: task.id,
          body: `📋 giao việc cho ${taskAgent}: \`${task.id.slice(0, 10)}\`\n${title}`,
        })
        setBody('')
        setAsTask(false)
        await loadTasks(active)
        await loadMessages(active)
        atBottom.current = true
        return true
      }
      const posted: ChannelMessage = await call('channels.post', {
        channel_id: active, body: text,
        // In a direct room an unaddressed line is for its agent. Anywhere
        // else the @names in the body are the whole of the addressing.
        notify: dmAgent && named.length === 0 ? [dmAgent] : [],
        ...(inThread ? { thread_root: threadRoot } : {}),
        ...(inThread && (mode === 'queue' || mode === 'interrupt') ? { deliver: mode } : {}),
      })
      if (inThread) setThreadBody(''); else setBody('')
      await loadMessages(active)
      if (inThread) {
        await loadThread(threadRoot)
      } else if (posted?.mentions?.length) {
        // Naming an agent is asking it something, and its answer goes into this
        // message's thread. Open that thread now so the reply arrives in view
        // instead of behind a click nobody knew to make.
        await openThread(posted.id)
      } else {
        atBottom.current = true
        bottom.current?.scrollIntoView({ behavior: 'smooth' })
      }
      return true
    } catch (e: any) {
      setErr(String(e?.message ?? e))
      return false
    } finally {
      sending.current = false
    }
  }

  // Asking for a review FILLS THE BOX; it does not send. A button that posts
  // words in your name the moment it is touched is a button you cannot try,
  // and the first thing it did was put a sentence nobody wrote into a thread.
  // Edit it, or delete it, then send — the way you would any other message.
  const reviewFile = (a: Artifact, who: string) => {
    setThreadBody(`@${who} Xem lại giúp mình artifact \`${a.id}\` (${a.title}) — đọc nội dung rồi nói thẳng chỗ nào sai, thiếu, hoặc đáng ngờ.`)
  }

  const loaded = msgsOf === active
  const ordered = useMemo(() => loaded ? [...msgs].reverse() : [], [msgs, loaded])
  const pickRoom = (id: string) => {
    setActive(id); dropThread()
    if (tool) onTool?.('')
  }
  // The phone's tabs. Home is the list of rooms, not the room last read.
  const pickTab = (key: string) => {
    if (key === '') { setActive(''); dropThread() }
    onTool?.(key)
  }
  const roomOpen = !tool && !!active
  const threadOpen = !tool && !!thread
  const current = channels.find(c => c.id === active)
  const listed = (c: Channel) => !phone || !roomFilter.trim() || c.name.toLowerCase().includes(roomFilter.trim().toLowerCase())
  const news = (kind: string) => channels.reduce((n, c) =>
    n + (c.kind === kind && c.joined !== false ? c.mentions || (kind === 'dm' ? c.unread : 0) : 0), 0)
  // A direct room has one agent in it, and talking there is talking to it:
  // no @ needed. Naming someone else still goes to them instead.
  const dmAgent = active.startsWith('dm_') ? current?.members?.find(m => m.kind === 'agent')?.id ?? '' : ''
  const { railHidden, setRailHidden, focus } = useLayout()
  // Full page folds it too, but only while reading: leaving keeps your choice.
  const railFolded = railHidden || focus
  useLayoutKeys()
  const roomGateways = gateways.filter(g => g.channel_id === active)
  const infra = useEnvStatus(call, operator && current?.workspace ? active : '', operator && !!current?.workspace && !tool)

  const msgActions = useMemo<MsgActions>(() => {
    const run = async (fn: () => Promise<any>) => {
      try {
        await fn()
      } catch (e: any) {
        return String(e?.message ?? e)
      }
      await loadMessages(active)
      if (threadRoot) await loadThread(threadRoot)
      return null
    }
    return {
      meID, agents,
      edit: (id, body, resend) => run(() => call('channels.edit', { id, body, resend })),
      resend: id => run(() => call('channels.resend', { id })),
      stop: rootID => run(() => call('threads.stop', { root_id: rootID })),
    }
  }, [call, meID, agents, active, threadRoot, loadMessages, loadThread])

  return (
    <MsgActionsCtx.Provider value={msgActions}>
    <div className="relative h-full min-w-0 flex min-h-0 max-md:flex-col max-md:overflow-hidden">
      {/* Rooms */}
      {/* Folded: a thin strip that brings it back. Not in full page — that
          has its own way out. */}
      {railFolded && !focus && (
        <button onClick={() => setRailHidden(false)} title="Hiện sidebar (⌘\)" aria-label="Hiện sidebar"
          className="hidden md:flex w-5 shrink-0 items-start justify-center pt-3 border-r border-line bg-surface-raised text-fg-subtle hover:text-fg hover:bg-surface-hover">»</button>
      )}
      <aside inert={phone && roomOpen}
        className={`w-60 shrink-0 border-r border-line bg-surface-raised flex flex-col min-h-0 max-md:w-full max-md:flex-1 max-md:shrink max-md:border-r-0 max-md:bg-surface ${tool ? 'max-md:hidden' : ''} ${railFolded ? 'md:hidden' : ''}`}>
        {brand}
        <div className="flex-1 min-h-0 overflow-y-auto max-md:overscroll-contain max-md:pb-4">
        {phone && <div className="px-3 pb-1 pt-3"><SearchBox value={roomFilter} onChange={setRoomFilter} placeholder="Tìm phòng" /></div>}
        <div className="px-3 py-2 text-[12px] font-semibold uppercase tracking-wide text-fg-subtle">Channels</div>
        {channels.filter(c => c.kind === 'channel' && c.joined !== false && listed(c)).map(c => (
          <ChannelRow key={c.id} c={c} active={!tool && c.id === active} onPick={() => pickRoom(c.id)} />
        ))}
        {/* Public rooms you have not joined, Slack's "browse channels": open
            one to read it; saying something there joins it. */}
        {channels.some(c => c.kind === 'channel' && c.joined === false) && (
          <div className="px-3 pt-2 pb-1 text-[11px] uppercase tracking-wide text-fg-subtle">Có thể tham gia</div>
        )}
        {channels.filter(c => c.kind === 'channel' && c.joined === false && listed(c)).map(c => (
          <ChannelRow key={c.id} c={c} active={!tool && c.id === active} onPick={() => pickRoom(c.id)} />
        ))}
        <div className="px-3 py-2 mt-2 text-[12px] font-semibold uppercase tracking-wide text-fg-subtle">Direct</div>
        {channels.filter(c => c.kind === 'dm' && listed(c)).map(c => (
          <ChannelRow
            key={c.id} c={c} active={!tool && c.id === active} bot={bots?.[c.name]}
            onPick={() => pickRoom(c.id)}
          />
        ))}
        <StartDM call={call} agents={agents} onOpened={async id => { await loadChannels(); pickRoom(id) }} />
        {channels.length === 0 && (
          <div className="px-3 py-2 text-xs text-gray-600">No channels yet.</div>
        )}
        <NewProject call={call} onCreated={loadChannels} />

        {!phone && tools && tools.length > 0 && (
          <>
            <button
              onClick={() => setToolsOpen(!toolsOpen)}
              aria-expanded={toolsOpen}
              className="w-full flex items-center gap-1 px-3 py-2 mt-3 text-[12px] uppercase tracking-wide text-gray-500 hover:text-gray-300"
            >
              <span className={`inline-block transition-transform ${toolsOpen ? 'rotate-90' : ''}`}>▸</span>
              Hệ thống
              {!toolsOpen && tools.some(t => t.badge) && (
                <span className="ml-auto normal-case tracking-normal text-[11px] px-1.5 rounded-full bg-amber-500/20 text-amber-300">
                  {tools.reduce((n, t) => n + (t.badge ?? 0), 0)}
                </span>
              )}
            </button>
            {/* The one on screen stays listed even folded, so you can see where you are. */}
            {tools.filter(t => toolsOpen || t.key === tool).map(t => (
              <button
                key={t.key}
                onClick={() => onTool?.(t.key)}
                className={`w-full text-left px-3 py-1.5 text-sm flex items-center gap-2 ${
                  t.key === tool ? 'bg-gray-800 text-white' : 'text-gray-400 hover:bg-gray-800/50 hover:text-gray-200'
                }`}
              >
                <span className="truncate">{t.label}</span>
                {!!t.badge && (
                  <span className="ml-auto text-[11px] px-1.5 rounded-full bg-amber-500/20 text-amber-300">{t.badge}</span>
                )}
              </button>
            ))}
          </>
        )}
        </div>
        <button onClick={() => setRailHidden(true)} title="Thu gọn sidebar (⌘\)"
          className="max-md:hidden flex items-center gap-1.5 border-t border-line px-3 py-1.5 text-[12px] text-fg-subtle hover:text-fg">
          « Thu gọn sidebar
        </button>
        {!phone && footer}
      </aside>

      {tool && (
        <div className="flex-1 min-w-0 min-h-0 overflow-hidden max-md:flex max-md:flex-col">
          {phone && (
            <AppBar title={tool === 'dms' ? 'Tin riêng' : tool === 'more' ? 'Thêm' : tools?.find(t => t.key === tool)?.label ?? ''}
              onBack={ROOT_TABS.includes(tool) ? undefined : () => goBack(() => onTool?.('more'))} />
          )}
          {phone && tool === 'dms' ? (
            <DMList rooms={channels.filter(c => c.kind === 'dm')} onPick={pickRoom}
              startDM={<StartDM call={call} agents={agents} onOpened={async id => { await loadChannels(); pickRoom(id) }} />} />
          ) : phone && tool === 'more' ? (
            <MoreScreen tools={tools ?? []} onTool={k => onTool?.(k)} footer={footer} />
          ) : <div className="h-full min-h-0 max-md:h-auto max-md:flex-1">{toolPane}</div>}
        </div>
      )}
      {phone && (
        <div inert={roomOpen}>
          <TabBar tab={tool ?? ''} onTab={pickTab}
            badges={{ home: news('channel'), dms: news('dm'), inbox: tools?.find(t => t.key === 'inbox')?.badge }} />
        </div>
      )}

      {/* Main line — kept mounted under a tool, so coming back finds the room
          scrolled where you left it. */}
      <div inert={phone && threadOpen}
        className={tool || (phone && !active) ? 'hidden' : 'isolate flex-1 min-w-0 overflow-x-clip flex flex-col bg-surface max-md:absolute max-md:inset-0 max-md:z-10 screen-in'}>
        {phone && (
          // Slack's room header: ‹, the name over who is here, and the name
          // opens everything else about the room.
          <header className="flex h-14 shrink-0 items-center gap-1 border-b border-line bg-surface-raised px-3">
            <BackButton onClick={() => goBack(() => setActive(''))} label="Về danh sách phòng" />
            <button onClick={() => setRoomSheet(true)} aria-haspopup="dialog" className="flex h-full min-w-0 flex-1 flex-col justify-center text-left">
              <span className="flex max-w-full items-center gap-1 text-[17px] font-bold leading-tight text-fg">
                <span className="truncate">{current?.kind === 'channel' && <span className="font-normal text-fg-subtle"># </span>}{current?.name ?? '—'}</span>
                <span className="shrink-0 text-fg-subtle" aria-hidden>›</span>
              </span>
              <span className="truncate text-xs text-fg-subtle">
                {current ? `${current.members?.length ?? 0} thành viên` : ''}{current?.workspace ? ' · dự án' : ''}{current?.read_only ? ' · read-only' : ''}
              </span>
            </button>
            {current && (
              <button onClick={() => onOpenWiki?.(current.id)} aria-label="Wiki của phòng" className="grid h-11 w-11 shrink-0 place-items-center rounded-lg text-fg-muted active:bg-surface-hover">
                <BookIcon className="h-5 w-5" />
              </button>
            )}
          </header>
        )}
        {/* A container, so the header answers to its own width: opening a
            thread halves the column, and the window size says nothing about
            that. Narrow, the actions drop their words and keep their icons
            (words only from @6xl: with every label the row is about 1000px
            wide, and at @4xl it pushed the members off the edge);
            the room's name truncates instead of running under them. */}
        {!phone && <header className="@container relative h-12 px-3 border-b border-line bg-surface flex items-center gap-1.5 @md:gap-2 @3xl:gap-2.5 min-w-0 overflow-x-clip">
          <div className="flex-1 flex items-baseline gap-2 min-w-[3.5rem]">
            <span className="text-[15px] text-fg font-bold truncate shrink-0 max-w-full" title={current?.name}>{current?.kind === 'channel' && <span className="text-fg-subtle font-normal"># </span>}{current?.name ?? '—'}</span>
            {current?.purpose && <span className="text-xs text-fg-subtle truncate min-w-0 hidden @6xl:block">{current.purpose}</span>}
          </div>

          {/* What the project runs on — the one thing a glance at a project
              room should answer. */}
          {operator && current?.workspace && (
            <InfraBadge st={infra.st} err={infra.err} onOpen={() => setEnvFor(current.id)} />
          )}

          <div className="flex items-center gap-1 @md:gap-1.5 shrink-0">
            {/* Publish — the primary action of a project, as in Lovable. */}
            {operator && current?.workspace && (
              <ConnectorsButton call={call} channelID={current.id} projectName={current.name} compact />
            )}
            {operator && current?.workspace && (
              <PublishButton call={call} channelID={current.id} onDetails={() => setEnvFor(current.id)} compact />
            )}
            {operator && current?.workspace && (
              // One door into the code, for the developer reviewing it: the
              // editor opens on AGENTS.md (what the agents are told), with the
              // running Preview and the agent beside it. These were two buttons
              // — "Preview ▸" and "AGENTS.md" — that both meant "let me look
              // at this project the way a developer does".
              <a
                href={`/app/files/${encodeURIComponent(current.id)}/AGENTS.md?code=1`}
                aria-label="Mở code: AGENTS.md, Preview và Agent"
                target="_blank"
                rel="noopener noreferrer"
                title={`Mở editor: AGENTS.md, Preview đang chạy và Agent bên cạnh — ${current.workspace}`}
                className={`${pill.replace('inline-flex', 'hidden @md:inline-flex')}`}
              >
                <CodeIcon className="h-3.5 w-3.5" />
                <span className="hidden @6xl:inline">Code</span>
                <span className="hidden @3xl:inline text-[11px] px-1 rounded bg-surface-hover text-fg-muted">Agent</span>
              </a>
            )}
            {/* Wiki, repos and gateways: in the row when it has room, in a
                menu when a thread has left the column too narrow for them. */}
            <div className="hidden @xl:flex items-center gap-1.5">
            {current && (
              <button
                onClick={() => onOpenWiki?.(current.id)}
                title="Wiki của dự án: plan, doc (.md / .html) — mỗi trang một link riêng, có lịch sử phiên bản"
                aria-label="Wiki"
                className={pill}
              >
                <BookIcon className="h-3.5 w-3.5" />
                <span className="hidden @6xl:inline">Wiki</span>
              </button>
            )}
            {current?.workspace && (
              <button
                onClick={() => setPluginsFor(current.id)}
                title="Plugins của dự án — bật, tin cậy, cấu hình cho mọi agent"
                aria-label="Plugins"
                className={pill}
              >
                <PuzzleIcon className="h-3.5 w-3.5" />
                <span className="hidden @6xl:inline">Plugins</span>
              </button>
            )}
            {operator && current && (() => {
              const primary = repos.find(r => r.role === 'primary')
              return (
                <span className="h-7 shrink-0 whitespace-nowrap flex items-center rounded-full ring-1 ring-line-strong bg-surface text-[12px] text-fg-muted">
                  {primary && (
                    <a href={primary.url} target="_blank" rel="noopener noreferrer" title={`Mở ${primary.repo} trên GitHub`}
                      className="h-full flex items-center gap-1.5 pl-2.5 pr-2 rounded-l-full font-mono cursor-pointer transition-colors duration-200 hover:text-fg hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-fg">
                      <GitHubMark className="h-3.5 w-3.5" /><span className="hidden @6xl:inline max-w-[9rem] truncate">{primary.repo.split('/')[1]}</span>
                    </a>
                  )}
                  <button
                    onClick={() => setReposFor(current.id)}
                    title="Các repo GitHub của phòng: một repo chính, thêm repo khác"
                    aria-label="Quản lý repo GitHub của phòng"
                    className={`h-full flex items-center gap-1.5 px-2.5 cursor-pointer transition-colors duration-200 hover:text-fg hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-fg ${primary ? 'border-l border-line-strong rounded-r-full px-2' : 'rounded-full'}`}
                  >
                    {!primary && <GitHubMark className="h-3.5 w-3.5" />}
                    {primary ? (repos.length > 1 ? `+${repos.length - 1}` : '⋯') : 'GitHub'}
                  </button>
                </span>
              )
            })()}
            {operator && current && (
              <button
                onClick={() => setGatewaysFor(current.id)}
                title="Nơi phòng này nói ra ngoài dashboard"
                aria-label="Gateways"
                className={pill}
              >
                <SignalIcon className="h-3.5 w-3.5" />
                <span className="hidden @6xl:inline">Gateways</span>
                {roomGateways.length > 0 && (
                  // Amber when one is paused: a destination that has quietly
                  // stopped carrying is worth seeing without opening the panel.
                  <span className={`min-w-4 px-1 rounded-full text-[11px] text-center ${roomGateways.some(g => g.mode === 'off') ? 'bg-warn/15 text-warn' : 'bg-surface-hover text-fg-muted'}`}>
                    {roomGateways.length}
                  </span>
                )}
              </button>
            )}
            </div>
            {current && (
              <MoreMenu items={!operator ? [
                { label: 'Wiki', icon: <BookIcon className="h-3.5 w-3.5" />, onPick: () => onOpenWiki?.(current.id) },
                ...(current.workspace
                  ? [{ label: 'Plugins', icon: <PuzzleIcon className="h-3.5 w-3.5" />, onPick: () => setPluginsFor(current.id) }]
                  : []),
              ] : [
                { label: 'Wiki', icon: <BookIcon className="h-3.5 w-3.5" />, onPick: () => onOpenWiki?.(current.id) },
                ...(current.workspace
                  ? [{ label: 'Plugins', icon: <PuzzleIcon className="h-3.5 w-3.5" />, onPick: () => setPluginsFor(current.id) }]
                  : []),
                ...(current.workspace
                  ? [{ label: 'Code', icon: <CodeIcon className="h-3.5 w-3.5" />, href: `/app/files/${encodeURIComponent(current.id)}/AGENTS.md?code=1` }]
                  : []),
                ...(repos.find(r => r.role === 'primary')
                  ? [{ label: repos.find(r => r.role === 'primary')!.repo, icon: <GitHubMark className="h-3.5 w-3.5" />, href: repos.find(r => r.role === 'primary')!.url }]
                  : []),
                { label: 'Repo GitHub của phòng', icon: <GitHubMark className="h-3.5 w-3.5" />, onPick: () => setReposFor(current.id) },
                { label: `Gateways${roomGateways.length ? ` · ${roomGateways.length}` : ''}`, icon: <SignalIcon className="h-3.5 w-3.5" />, onPick: () => setGatewaysFor(current.id) },
              ]} />
            )}
            {current && current.kind === 'channel' && (
              <RoomMembers call={call} channel={current} members={members} meID={meID} onChanged={loadChannels} />
            )}
          </div>
        </header>}

        <div
          ref={scroller}
          onScroll={e => {
            const el = e.currentTarget
            if (!el.clientHeight) return // hidden under a page: not a scroll
            atBottom.current = followsEnd(el, atBottom.current, lastTop, 80)
            if (el.scrollTop < 120) loadOlder()
          }}
          // A picture arrives after its message and pushes the end down.
          onLoadCapture={() => { if (atBottom.current) bottom.current?.scrollIntoView({ block: 'end' }) }}
          className="flex-1 overflow-y-auto overflow-x-hidden overscroll-contain py-3 chat-scroll"
        >
          {loaded && more && (
            <div className="text-center text-[12px] text-fg-subtle py-1">
              kéo lên để xem thêm…
            </div>
          )}
          {err && <div className="px-4 text-xs text-danger">{err}</div>}
          {!loaded && !err && active && <div className="px-4 text-sm text-fg-subtle">Đang tải…</div>}
          {loaded && ordered.length === 0 && !err && (
            <div className="px-4 text-sm text-fg-subtle">
              Nothing here yet. Agents post with{' '}
              <code className="font-mono text-fg-muted">bomclaw ch post {active || '&lt;channel&gt;'} "…"</code>.
              Write <code className="font-mono text-fg-muted">@agent</code> to wake one; without a mention nobody is interrupted.
            </div>
          )}
          {ordered.map((m, i) => {
            const prev = ordered[i - 1]
            const newFrom = unreadMark.current[active]
            const atNew = newFrom > 0 && newFrom < ordered.length && i === ordered.length - newFrom
            return (
              <Fragment key={m.id}>
                {(!prev || dayKey(prev.created_at) !== dayKey(m.created_at)) && <DayDivider iso={m.created_at} />}
                {atNew && <NewDivider n={newFrom} />}
                <Line m={m} selfID={selfID} task={m.task_id ? tasks[m.task_id] : undefined}
                  grouped={continues(prev, m) && !atNew}
                  active={m.id === threadRoot} onThread={() => openThread(m.id)} onOpenTask={onOpenTask} />
              </Fragment>
            )
          })}
          <div ref={bottom} />
        </div>

        {current?.read_only && !current?.can_manage ? (
          // Read-only: the room is for reading. Its managers still post, and
          // so do the bots; the box is not offered to anyone the server
          // would refuse.
          <div className="m-3 rounded-lg bg-surface-raised px-4 py-3 text-sm text-fg-muted ring-1 ring-line">
            🔒 Phòng này đang read-only: chỉ manager của phòng, admin workspace và bot được nhắn.
          </div>
        ) : (
        <Composer
          value={body} onChange={setBody} onSend={files => post(false, files)}
          agents={agents} fallback={dmAgent ? [dmAgent] : []} channel={active}
          asTask={asTask} setAsTask={setAsTask}
          placeholder={asTask
            ? (dmAgent ? `Mô tả việc giao cho ${dmAgent} — dòng đầu là tiêu đề` : '@agent rồi mô tả việc — dòng đầu là tiêu đề')
            : dmAgent ? `Nhắn ${dmAgent}` : phone ? `Nhắn #${current?.name ?? ''}` : agents.length ? 'Nhắn cả phòng — gõ @ để gọi agent' : 'Nhắn cả phòng'}
        />
        )}
      </div>

      {reposFor && (
        <RepoEditor
          call={call} channelID={reposFor}
          channelName={channels.find(c => c.id === reposFor)?.name ?? reposFor}
          onChanged={list => { if (reposFor === active) setRepos(list) }}
          onClose={() => setReposFor('')}
        />
      )}
      {envFor && (
        <EnvPanel
          call={call} channelID={envFor}
          channelName={channels.find(c => c.id === envFor)?.name ?? envFor}
          onClose={() => { setEnvFor(''); void infra.reload() }}
        />
      )}
      {gatewaysFor && (
        <GatewayEditor
          call={call} channelID={gatewaysFor}
          channelName={channels.find(c => c.id === gatewaysFor)?.name ?? gatewaysFor}
          agents={agents} bots={bots}
          onChanged={loadChannels}
          onClose={() => setGatewaysFor('')}
        />
      )}
      {pluginsFor && (
        <ProjectPluginsDialog
          call={call} channelID={pluginsFor}
          projectName={channels.find(c => c.id === pluginsFor)?.name ?? pluginsFor}
          onClose={() => setPluginsFor('')}
        />
      )}

      {roomSheet && current && (
        <Sheet label="Chi tiết phòng" onClose={() => setRoomSheet(false)}
          title={<>
            <span className="block truncate">{current.kind === 'channel' ? '# ' : ''}{current.name}</span>
            {current.purpose && <span className="mt-0.5 block text-[13px] font-normal text-fg-muted">{current.purpose}</span>}
          </>}>
          {(() => {
            const go = (fn: () => void) => () => { setRoomSheet(false); fn() }
            const primary = repos.find(x => x.role === 'primary')
            const ic = 'h-5 w-5 shrink-0 text-fg-muted'
            return (<>
              <button className={SHEET_ROW} onClick={go(() => onOpenWiki?.(current.id))}><BookIcon className={ic} />Wiki</button>
              {operator && current.workspace && (<>
                <button className={SHEET_ROW} onClick={go(() => setEnvFor(current.id))}><CloudIcon className={ic} />Môi trường DEV / PROD</button>
                <PublishButton call={call} channelID={current.id} onDetails={go(() => setEnvFor(current.id))} row />
                <ConnectorsButton call={call} channelID={current.id} projectName={current.name} row />
              </>)}
              {current.workspace && <button className={SHEET_ROW} onClick={go(() => setPluginsFor(current.id))}><PuzzleIcon className={ic} />Plugins</button>}
              {operator && current.workspace && (
                <a className={SHEET_ROW} href={`/app/files/${encodeURIComponent(current.id)}/AGENTS.md?code=1`} target="_blank" rel="noopener noreferrer"><CodeIcon className={ic} />Code, Preview và Agent</a>
              )}
              {operator && primary && (
                <a className={SHEET_ROW} href={primary.url} target="_blank" rel="noopener noreferrer"><GitHubMark className={ic} /><span className="truncate">{primary.repo}</span></a>
              )}
              {operator && (<>
                <button className={SHEET_ROW} onClick={go(() => setReposFor(current.id))}><GitHubMark className={ic} />Repo GitHub của phòng</button>
                <button className={SHEET_ROW} onClick={go(() => setGatewaysFor(current.id))}><SignalIcon className={ic} />Gateways{roomGateways.length ? ` · ${roomGateways.length}` : ''}</button>
              </>)}
              {current.kind === 'channel' && (
                <div className="mt-2 border-t border-line px-1 pt-3">
                  <RoomMembers call={call} channel={current} members={members} meID={meID} onChanged={loadChannels} inline />
                </div>
              )}
            </>)
          })()}
        </Sheet>
      )}

      {/* Thread */}
      {thread && !tool && (() => {
        const rootTask = thread[0]?.task_id ? (threadTask ?? tasks[thread[0].task_id]) : undefined
        // A thread bound to a task plays that task's session; any other
        // thread an agent answers in — a mention, a direct line, a Telegram
        // turn — plays the session of the turns taken there.
        const runnerTask = !!rootTask && rootTask.kind !== 'mention'
        const threadAgent = [...thread].reverse().find(m => m.author_kind === 'agent')?.author_id
          || dmAgent
        const hasSession = runnerTask || !!threadAgent
        const tab = hasSession ? threadTab : 'talk'
        // An agent is mid-turn here: its progress line is pinned under the
        // thread (ThreadPane), or the thread's task is running.
        const threadBusy = thread.slice(1).some(m => isProgressLine(m.body) && !!parseProgress(m.body))
          || (runnerTask && rootTask?.state === 'working')
        return (
        <aside className={`${hasSession ? 'w-[min(600px,46vw)]' : 'w-96'} shrink-0 min-w-0 max-w-[calc(100%-35rem)] overflow-x-hidden border-l border-line bg-surface flex flex-col min-h-0 max-md:absolute max-md:inset-0 max-md:z-20 max-md:w-full max-md:max-w-none max-md:border-l-0 screen-in`}>
          <header className="px-3 py-2 border-b border-line min-w-0">
            <div className="flex items-start gap-2 max-md:items-center max-md:gap-1">
              {phone && <BackButton onClick={closeThread} label="Đóng thread" />}
              {rootTask ? (
                <div className="min-w-0 flex-1">
                  <div className="flex items-center gap-2">
                    <TaskStatePill task={rootTask} />
                    {(rootTask.claimed_by || rootTask.assigned_to) && (
                      <AgentName id={rootTask.claimed_by || rootTask.assigned_to!} size="sm" />
                    )}
                  </div>
                  <div className="mt-1 text-sm font-semibold text-gray-100 leading-snug line-clamp-2">{rootTask.title}</div>
                  <button onClick={() => onOpenTask?.(rootTask.id)} title="Mở task trên bảng"
                    className="mt-0.5 font-mono text-[11px] text-gray-600 hover:text-indigo-300">{rootTask.id.slice(0, 10)} ↗</button>
                </div>
              ) : (
                <span className="text-[15px] font-bold text-fg">Thread{current && <span className="ml-2 text-xs font-normal text-fg-subtle">{current.kind === 'channel' ? '# ' : ''}{current.name}</span>}</span>
              )}
              <button
                onClick={closeThread}
                aria-label="Đóng thread"
                className="ml-auto max-md:hidden grid h-7 w-7 place-items-center rounded-md text-lg leading-none text-fg-muted hover:bg-surface-hover hover:text-fg"
              >×</button>
            </div>
            {hasSession && (
              <div className="mt-2 flex gap-1 text-xs">
                {([['session', runnerTask ? 'Agent đang làm' : 'Phiên agent'], ['talk', `Thảo luận${thread.length > 1 ? ` · ${thread.length - 1}` : ''}`]] as const).map(([k, label]) => (
                  <button key={k} onClick={() => setThreadTab(k)}
                    className={`px-2.5 py-1 max-md:py-2 max-md:flex-1 max-md:text-[13px] rounded-md ${tab === k ? 'bg-gray-800 text-gray-100' : 'text-gray-500 hover:text-gray-300'}`}>
                    {label}
                  </button>
                ))}
              </div>
            )}
          </header>
          {tab === 'session' && runnerTask ? (
            <div className="flex-1 min-h-0 flex flex-col">
              <TaskSession
                call={call} task={rootTask!}
                onChanged={() => { if (threadRoot) loadThread(threadRoot); loadTasks(active) }}
              />
            </div>
          ) : tab === 'session' ? (
            <div className="flex-1 min-h-0 flex flex-col">
              <ThreadSession
                call={call} rootID={threadRoot} channelID={active} agent={threadAgent!}
                onPosted={() => { if (threadRoot) loadThread(threadRoot) }}
              />
            </div>
          ) : (<>
          <ThreadPane thread={thread} rootID={threadRoot} selfID={selfID} onOpenTask={onOpenTask} />
          {files.length > 0 && (
            <div className="border-t border-gray-800 px-3 py-2">
              {/* Collapsed by default: a thread with nine artifacts gave them
                  more height than the conversation. The choice is remembered. */}
              <button
                onClick={() => setFilesOpen(!filesOpen)}
                aria-expanded={filesOpen}
                className="flex w-full items-center gap-1.5 text-[12px] uppercase tracking-wide text-gray-500 hover:text-gray-300"
              >
                <span className={`inline-block transition-transform ${filesOpen ? 'rotate-90' : ''}`}>▸</span>
                Files
                <span className="rounded bg-gray-800 px-1.5 text-gray-400 normal-case tracking-normal">{files.length}</span>
                {!filesOpen && (
                  <span className="ml-1 min-w-0 truncate normal-case tracking-normal text-gray-600">
                    {files.slice(0, 2).map(f => f.title).join(' · ')}{files.length > 2 ? ' …' : ''}
                  </span>
                )}
              </button>
              {filesOpen && (
                <div className="mt-1 max-h-60 space-y-1 overflow-y-auto pr-1">
                  {files.map(a => (
                    <FileRow
                      key={a.id} a={a} call={call} channelID={active}
                      onReview={() => reviewFile(a, threadAgent || agents[0])}
                      reviewer={threadAgent || agents[0] || ''}
                    />
                  ))}
                </div>
              )}
            </div>
          )}
          {/* Typing happens where you are reading. */}
          <Composer
            value={threadBody} onChange={setThreadBody}
            onSend={(files, mode) => post(true, files, mode, runnerTask ? rootTask!.id : '')}
            agents={agents} channel={active}
            // A reply that names nobody goes to the agents already answering here.
            fallback={threadAgent ? [threadAgent] : []}
            placeholder="Trả lời trong thread"
            busy={threadBusy}
            // ■ / Esc end a conversation turn. On a task's run a bare stop
            // would cancel the task, so there it needs words (an interrupt).
            onStop={runnerTask ? undefined : async () => {
              const fail = await msgActions.stop(threadRoot)
              if (fail) setErr(fail)
              return !fail
            }}
          />
          </>)}
        </aside>
        )
      })()}
    </div>
    </MsgActionsCtx.Provider>
  )
}

/** Whether a scroller is following its end after a scroll event. Only moving
 *  up leaves it: a picture that loads also puts distance under the last line,
 *  and that is not the reader scrolling away. */
function followsEnd(el: HTMLElement, was: boolean, lastTop: { current: number }, near: number): boolean {
  const up = el.scrollTop < lastTop.current - 1
  lastTop.current = el.scrollTop
  return el.scrollHeight - el.scrollTop - el.clientHeight < near || (was && !up)
}

/** Keeps a scroller at its end across changes of its own height, while the
 *  reader is there. */
function stayAtEnd(el: HTMLElement | null, atEnd: { current: boolean }) {
  if (!el) return
  const ro = new ResizeObserver(() => { if (atEnd.current) el.scrollTop = el.scrollHeight })
  ro.observe(el)
  return () => ro.disconnect()
}

/** The thread the address names, on a room's address: ?thread=<id>. */
const threadParam = () => new URLSearchParams(location.search).get('thread') ?? ''
const threadHref = (channelID: string, rootID: string) =>
  `${APP}/messages/${encodeURIComponent(channelID)}?thread=${encodeURIComponent(rootID)}`

// plainPreview is a reply's markdown as one plain line, for the two-line
// preview under a message: "⏳ _đang làm_ · 5s > _💭 x_" reads as noise there.
function plainPreview(s?: string): string {
  return (s ?? '')
    .replace(/^\s*>\s?/gm, '')
    .replace(/[*_`~]+/g, '')
    .replace(/^\s*[-•]\s+/gm, '· ')
    .replace(/\s+/g, ' ')
    .trim()
}

// THREAD_TAIL is how many replies a long thread shows before "show older":
// a thread an agent has worked in for an afternoon runs to hundreds of lines,
// and rendering them all is slow and buries the line you came to read.
const THREAD_TAIL = 30

// ThreadPane is the open thread, read from the newest end like a chat: it
// lands on the latest message, follows new ones while you are at the bottom,
// and leaves you alone while you scroll back. A long thread shows its root
// and the last THREAD_TAIL replies, with a button for the rest.
function ThreadPane({ thread, rootID, selfID, onOpenTask }: {
  thread: ChannelMessage[]; rootID: string; selfID: string; onOpenTask?: (taskID: string) => void
}) {
  const box = useRef<HTMLDivElement>(null)
  const atEnd = useRef(true)
  const lastTop = useRef(0)
  const lastID = useRef('')
  const keepFrom = useRef<number | null>(null) // scrollHeight before older lines were added
  const [showAll, setShowAll] = useState(false)
  const [unseen, setUnseen] = useState(false)

  // A different thread starts at its newest line, collapsed. Tracked by hand
  // rather than in an effect: an effect on rootID runs after the layout
  // effect below, and reset "first open" one update too late — so the next
  // poll yanked a reader at the top back down.
  const openRoot = useRef('')
  if (openRoot.current !== rootID) {
    openRoot.current = rootID
    atEnd.current = true
    lastTop.current = 0
    lastID.current = ''
    if (showAll) setShowAll(false)
  }

  useEffect(() => stayAtEnd(box.current, atEnd), [])

  const actions = useContext(MsgActionsCtx)
  const root = thread[0]
  // A line an agent is still working in is pinned under the thread, out of
  // the scroll: wherever you are reading, what is running stays in view.
  const live = thread.slice(1).filter(m => isProgressLine(m.body) && parseProgress(m.body))
  const replies = thread.slice(1).filter(m => !live.includes(m))
  const hidden = showAll ? 0 : Math.max(0, replies.length - THREAD_TAIL)
  const shown = hidden ? replies.slice(hidden) : replies

  const toEnd = () => {
    const el = box.current
    if (el) el.scrollTop = el.scrollHeight
    atEnd.current = true
    setUnseen(false)
  }

  useLayoutEffect(() => {
    const el = box.current
    if (!el) return
    // Older lines were just put above: keep the line you were reading where
    // it was instead of jumping.
    if (keepFrom.current !== null) {
      el.scrollTop += el.scrollHeight - keepFrom.current
      keepFrom.current = null
      return
    }
    const last = thread[thread.length - 1]
    const isNew = !!last && last.id !== lastID.current
    const first = lastID.current === ''
    lastID.current = last?.id ?? ''
    // Follow the end while you are at it — a progress line growing counts,
    // so the newest words stay in view — and always after your own message.
    if (first || atEnd.current || (isNew && last.author_kind === 'user')) {
      toEnd()
    } else if (isNew) {
      setUnseen(true)
    }
  }, [thread, showAll])

  const loadAll = () => {
    keepFrom.current = box.current?.scrollHeight ?? null
    setShowAll(true)
  }

  return (
    <div className="flex-1 min-h-0 flex flex-col">
    <div className="relative flex-1 min-h-0">
      <div
        ref={box}
        onScroll={e => {
          const el = e.currentTarget
          atEnd.current = followsEnd(el, atEnd.current, lastTop, 60)
          if (atEnd.current) setUnseen(false)
        }}
        onLoadCapture={() => { if (atEnd.current) toEnd() }}
        // The position is kept by hand when older lines arrive; the browser's
        // own scroll anchoring would apply it a second time, and only
        // sometimes (never at the very top).
        style={{ overflowAnchor: 'none' }}
        className="h-full overflow-y-auto py-2 chat-scroll"
      >
        {root && <Line m={root} selfID={selfID} compact onOpenTask={onOpenTask} />}
        {replies.length > 0 && (
          <div role="separator" className="flex items-center gap-3 px-4 py-2 text-xs text-fg-subtle">
            <span>{replies.length} trả lời</span><span className="h-px flex-1 bg-line" />
          </div>
        )}
        {hidden > 0 && (
          <button
            onClick={loadAll}
            className="w-full rounded-md border border-dashed border-gray-700 py-1.5 text-xs text-gray-400 hover:border-gray-500 hover:text-gray-200"
          >
            Hiện {hidden} tin cũ hơn · tải toàn bộ thread
          </button>
        )}
        {shown.map((m, i) => (
          <Line key={m.id} m={m} selfID={selfID} compact onOpenTask={onOpenTask}
            grouped={continues(i > 0 ? shown[i - 1] : undefined, m)} />
        ))}
      </div>
      {unseen && (
        <button
          onClick={toEnd}
          className="absolute bottom-3 left-1/2 -translate-x-1/2 rounded-full bg-brand px-3 py-1 text-xs text-white shadow-lg hover:bg-brand-hover"
        >
          ↓ tin mới nhất
        </button>
      )}
    </div>
    {live.length > 0 && (
      <div className="shrink-0 max-h-[45%] overflow-y-auto border-t border-gray-800 bg-gray-900/60 p-2 space-y-2">
        {live.map(m => (
          <ProgressCard key={m.id} p={parseProgress(m.body)!} author={m.author_id} fallbackSince={m.created_at}
            onStop={actions ? () => actions.stop(rootID) : undefined} />
        ))}
      </div>
    )}
    </div>
  )
}

function ChannelRow({ c, active, onPick, bot }: {
  c: Channel; active: boolean; onPick: () => void
  /** bot is the @name of this agent's own Telegram bot, for a direct room. Each
   *  agent here answers on a different one, so "message this one on my phone"
   *  is a different chat per agent and the row has to say which. */
  bot?: string
}) {
  // Unread rooms are set in bold, as in Slack: the list answers "where is
  // there news" before any badge is read.
  const news = c.mentions > 0 || c.unread > 0
  return (
    <div className={`group relative mx-1.5 flex items-center rounded-md ${
      active ? 'bg-accent-soft' : 'hover:bg-surface-hover'
    }`}>
    <button
      onClick={onPick}
      aria-current={active ? 'page' : undefined}
      className={`min-w-0 flex-1 text-left px-2.5 py-1.5 max-md:min-h-11 max-md:text-[16px] max-md:gap-2.5 text-sm flex items-center gap-1.5 ${
        active || news ? 'text-fg font-semibold' : 'text-fg-muted group-hover:text-fg'
      }`}
    >
      {c.kind !== 'dm' && <span className="text-fg-subtle font-normal">#</span>}
      <span className="truncate">{c.name}</span>
      {/* A mention is an obligation; unread is only news. Two badges, on purpose. */}
      {c.mentions > 0 && (
        <span className="ml-auto rounded-full bg-mention-bar px-1.5 text-[11px] font-bold text-[#1a1300]">@{c.mentions}</span>
      )}
      {c.mentions === 0 && c.unread > 0 && (
        <span className="ml-auto rounded-full bg-surface-hover px-1.5 text-[11px] font-semibold text-fg">{c.unread}</span>
      )}
    </button>
    {bot && (
      <a
        href={`https://t.me/${bot}`}
        target="_blank"
        rel="noopener noreferrer"
        onClick={e => e.stopPropagation()}
        title={`Nhắn riêng agent này trên Telegram — @${bot}`}
        className="shrink-0 px-2 py-1.5 text-[12px] text-fg-subtle hover:text-accent-fg"
      >
        ↗
      </a>
    )}
    </div>
  )
}

// Where a task stands, as a word and a color — the first thing a card says.
const STATE_PILL: Record<string, { text: string; cls: string; live?: boolean }> = {
  backlog: { text: 'backlog', cls: PILL_TONE.neutral },
  submitted: { text: 'chờ nhận', cls: PILL_TONE.neutral },
  working: { text: 'đang làm', cls: PILL_TONE.warn, live: true },
  blocked: { text: 'đang chờ', cls: PILL_TONE.accent },
  'input-required': { text: 'cần bạn', cls: PILL_TONE.accent },
  completed: { text: 'xong', cls: PILL_TONE.ok },
  failed: { text: 'lỗi', cls: PILL_TONE.danger },
  canceled: { text: 'đã huỷ', cls: PILL_TONE.neutral },
  rejected: { text: 'bị từ chối', cls: PILL_TONE.neutral },
}

function TaskStatePill({ task }: { task: Task }) {
  const waitingOnYou = task.state === 'blocked' && task.blocked_on === 'human'
  const p = waitingOnYou
    ? { text: 'chờ bạn trả lời', cls: PILL_TONE.accent + ' font-semibold' }
    : STATE_PILL[task.state] ?? { text: task.state, cls: PILL_TONE.neutral }
  return (
    <span className={`${PILL_BASE} ${p.cls}`}>
      {'live' in p && p.live
        ? <span className="w-1.5 h-1.5 rounded-full bg-warn motion-safe:animate-pulse" />
        : <span className="text-[8px]">●</span>}
      {p.text}
    </span>
  )
}

// "📋 bomclaw2 nhận việc t_…: <title> giao bởi bomclaw" — the line a runner
// posts when it takes a task. Read for its parts when the task itself is not
// loaded (another room's, or a list that has not arrived yet).
const CLAIM = /nhận việc\s+`?(t_[\w-]+)`?:?\s*([\s\S]*?)(?:\s*[_*]*giao bởi\s+([\w.-]+)[_*]*)?\s*$/

function claimParts(body: string): { title: string; by?: string } | null {
  const m = body.replace(/\*\*/g, '').match(CLAIM)
  if (!m) return null
  return { title: m[2].trim(), by: m[3] }
}

// --- message layout ---------------------------------------------------------
// A conversation reads like Slack's: consecutive lines from one author within
// a few minutes share one header (avatar, name, time), so a burst of messages
// is a paragraph of the same voice instead of a stack of cards.

const GROUP_MS = 5 * 60_000

function hm(iso?: string): string {
  const d = new Date(iso ?? '')
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
}

function dayKey(iso: string | Date): string {
  const d = new Date(iso)
  return `${d.getFullYear()}-${d.getMonth()}-${d.getDate()}`
}

function dayLabel(iso: string): string {
  const now = new Date()
  const yesterday = new Date(now.getTime() - 86_400_000)
  if (dayKey(iso) === dayKey(now)) return 'Hôm nay'
  if (dayKey(iso) === dayKey(yesterday)) return 'Hôm qua'
  return new Date(iso).toLocaleDateString('vi-VN', { weekday: 'long', day: 'numeric', month: 'numeric', year: 'numeric' })
}

/** Whether m carries on from the line above it: same author, same day, close
 *  in time, and neither is a card (a task, a live progress line) or has a
 *  thread hanging under it. */
function continues(prev: ChannelMessage | undefined, m: ChannelMessage): boolean {
  if (!prev) return false
  if (prev.author_kind !== m.author_kind || prev.author_id !== m.author_id) return false
  if (dayKey(prev.created_at) !== dayKey(m.created_at)) return false
  if (new Date(m.created_at).getTime() - new Date(prev.created_at).getTime() > GROUP_MS) return false
  if (prev.task_id || m.task_id || prev.replies) return false
  if (isProgressLine(prev.body) || isProgressLine(m.body)) return false
  return true
}

function DayDivider({ iso }: { iso: string }) {
  return (
    <div role="separator" className="flex items-center gap-3 px-4 pb-1 pt-4">
      <span className="h-px flex-1 bg-line" />
      <span className="rounded-full border border-line bg-surface px-3 py-0.5 text-xs font-semibold text-fg-muted">{dayLabel(iso)}</span>
      <span className="h-px flex-1 bg-line" />
    </div>
  )
}

function NewDivider({ n }: { n: number }) {
  return (
    <div role="separator" className="flex items-center gap-3 px-4 py-2">
      <span className="h-px flex-1 bg-danger/50" />
      <span className="text-xs font-semibold text-danger">{n} tin mới</span>
      <span className="h-px flex-1 bg-danger/50" />
    </div>
  )
}

function HoverButton({ title, onClick, children }: { title: string; onClick?: () => void; children: ReactNode }) {
  return (
    <button type="button" title={title} aria-label={title} onClick={onClick}
      className="grid h-7 w-7 cursor-pointer place-items-center rounded-md text-fg-muted transition-colors hover:bg-surface-hover hover:text-fg focus-visible:outline-2 focus-visible:outline-accent-fg">
      {children}
    </button>
  )
}

const ReplyIcon = (
  <svg viewBox="0 0 20 20" className="h-4 w-4" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
    <path d="M3.5 4.5h13v8.5H9l-4 3v-3H3.5z" />
  </svg>
)
const EditIcon = (
  <svg viewBox="0 0 20 20" className="h-4 w-4" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
    <path d="M12.8 3.7l3.5 3.5L7.5 16H4v-3.5z" /><path d="M11 5.5l3.5 3.5" />
  </svg>
)
const ResendIcon = (
  <svg viewBox="0 0 20 20" className="h-4 w-4" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
    <path d="M15.5 10a5.5 5.5 0 1 1-1.6-3.9" /><path d="M16 3.5v3.6h-3.6" />
  </svg>
)
const LinkIcon = (
  <svg viewBox="0 0 20 20" className="h-4 w-4" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
    <path d="M8.5 11.5a3.2 3.2 0 0 0 4.5 0l2.5-2.5A3.2 3.2 0 0 0 11 4.5l-.8.8" /><path d="M11.5 8.5a3.2 3.2 0 0 0-4.5 0L4.5 11A3.2 3.2 0 0 0 9 15.5l.8-.8" />
  </svg>
)
const TaskIcon = (
  <svg viewBox="0 0 20 20" className="h-4 w-4" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
    <rect x="3.5" y="3.5" width="13" height="13" rx="2.5" /><path d="M7 10.2l2.2 2.2L13.2 8" />
  </svg>
)
const CopyIcon = (
  <svg viewBox="0 0 20 20" className="h-4 w-4" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
    <rect x="7" y="7" width="9.5" height="9.5" rx="1.8" /><path d="M13 7V5.3a1.8 1.8 0 0 0-1.8-1.8H5.3a1.8 1.8 0 0 0-1.8 1.8v5.9A1.8 1.8 0 0 0 5.3 13H7" />
  </svg>
)

function Line({ m, selfID, compact, task, active, grouped, onThread, onOpenTask }: {
  m: ChannelMessage; selfID: string; compact?: boolean
  /** The task this message is about, when it is one of the room's. */
  task?: Task
  /** Its thread is the one open on the right. */
  active?: boolean
  /** Continues the line above: no avatar or name, just the text. */
  grouped?: boolean
  onThread?: () => void; onOpenTask?: (taskID: string) => void
}) {
  const mine = m.author_kind === 'user'
  const people = usePeople(s => s.people)
  const meID = usePeople(s => s.meID)
  const progress = isProgressLine(m.body) ? parseProgress(m.body) : null
  const posted = splitAttachments(m.body)
  const claim = m.task_id ? claimParts(posted.text) : null
  // A card for a task is about the task: its title leads, the sentence that
  // announced it is gone, and the id shrinks to a handle you can click.
  const asTask = !!m.task_id && (claim !== null || !!task) && !progress && !compact
  const title = task?.title ?? claim?.title
  const worker = task?.claimed_by || task?.assigned_to || (claim ? m.author_id : '')
  const by = task?.created_by ?? claim?.by
  const name = mine ? personName(m.author_id, people, meID) : m.author_id
  // A message that names you is the one thing in a room you owe an answer to.
  const mentionsMe = (!mine || m.author_id !== meID)
    && !!m.mentions?.some(w => w === meID || w === people[meID]?.username)
  const unlisted = (m.mentions ?? []).filter(w => !posted.text.toLowerCase().includes('@' + (people[w]?.username ?? w).toLowerCase()))
  const actions = useContext(MsgActionsCtx)
  // Your own line can be changed and asked again; one that named an agent
  // is answered again by it (gateway/threadcontrol.go).
  const own = !!actions && mine && m.author_id === actions.meID && !progress
  const asksAgent = own && !!m.mentions?.some(w => actions!.agents.includes(w))
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState('')
  const [busy, setBusy] = useState(false)
  const [actErr, setActErr] = useState<string | null>(null)
  const startEdit = () => { setDraft(posted.text); setActErr(null); setEditing(true) }
  const saveEdit = async (resend: boolean) => {
    const text = draft.trim()
    if (!text || !actions) return
    setBusy(true)
    // The files under the line stay as they were: only the words change.
    const fail = await actions.edit(m.id, text + m.body.slice(posted.text.length), resend)
    setBusy(false)
    setActErr(fail)
    if (!fail) setEditing(false)
  }
  const resend = async () => {
    if (!actions) return
    setBusy(true)
    setActErr(await actions.resend(m.id))
    setBusy(false)
  }
  // On a phone a tap opens the thread and holding the line opens what can be
  // done with it, as in Slack's app: there is no hover to hang a toolbar on.
  const phone = usePhone()
  const [sheet, setSheet] = useState(false)
  const hold = useRef<{ t: number; x: number; y: number } | null>(null)
  const held = useRef(false)
  const letGo = () => { if (hold.current) { clearTimeout(hold.current.t); hold.current = null } }
  useEffect(() => letGo, [])
  const openSheet = () => { letGo(); held.current = true; navigator.vibrate?.(8); setSheet(true) }
  const native = (t: EventTarget) => !!(t as HTMLElement).closest?.('a, button, input, textarea, select, summary, img, video, audio, iframe, [role="button"]')
  const touch = phone && !editing ? {
    onTouchStart: (e: React.TouchEvent) => {
      letGo()
      held.current = false
      // A link or a picture keeps the phone's own hold menu.
      if (e.touches.length > 1 || (e.target as HTMLElement).closest('a, img, textarea, input')) return
      const { clientX: x, clientY: y } = e.touches[0]
      hold.current = { t: window.setTimeout(openSheet, 420), x, y }
    },
    onTouchMove: (e: React.TouchEvent) => {
      const h = hold.current
      if (h && Math.hypot(e.touches[0].clientX - h.x, e.touches[0].clientY - h.y) > 10) letGo()
    },
    // Lifting the finger that opened the sheet must not click what is under it.
    onTouchEnd: (e: React.TouchEvent) => { letGo(); if (held.current && e.cancelable) e.preventDefault() },
    onTouchCancel: letGo,
    onContextMenu: (e: React.MouseEvent) => {
      if ((e.target as HTMLElement).closest('a, img')) return
      e.preventDefault()
      if (!held.current) openSheet()
    },
    onClick: (e: React.MouseEvent) => {
      if (held.current) { held.current = false; return }
      if (!compact && !native(e.target)) onThread?.()
    },
  } : {}
  const [copied, setCopied] = useState(false)
  const copy = () => {
    navigator.clipboard?.writeText(posted.text).then(() => { setCopied(true); setTimeout(() => setCopied(false), 1200) }).catch(() => {})
  }
  const time = (
    <time dateTime={m.created_at} title={`${ago(m.created_at)} · ${clock(m.created_at)}`}>{hm(m.created_at)}</time>
  )

  const doing = asTask && task && task.kind !== 'mention'
  const act = (fn: () => void) => () => { held.current = false; setSheet(false); fn() }
  return (<>
    <div
      data-msg={m.id}
      {...touch}
      className={`${editing ? '' : 'msg-hold'} group relative flex gap-3 px-4 transition-colors ${grouped ? 'py-0.5' : 'pb-1 pt-2'} ${
        active ? 'bg-surface-hover shadow-[inset_2px_0_0_var(--c-accent)]' : mentionsMe ? 'bg-mention-me' : 'hover:bg-surface-raised'
      } ${mentionsMe ? 'border-l-[3px] border-mention-bar pl-[13px]' : ''}`}
    >
      {/* gutter: the avatar, or the time on hover for a continuation */}
      <div className="w-9 shrink-0">
        {grouped
          ? <span className="invisible block pt-px text-right text-[12px] leading-[22px] text-fg-subtle group-hover:visible">{time}</span>
          : <AgentAvatar id={m.author_id} person={mine} size="lg" />}
      </div>

      <div className="min-w-0 flex-1">
        {!grouped && (
          <div className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5 leading-snug">
            <span className="truncate text-[15px] font-bold text-fg">{name}</span>
            {!mine && (
              <span className="self-center rounded border border-line bg-surface-sunken px-1 text-[11px] font-semibold uppercase tracking-wide text-fg-muted">bot</span>
            )}
            <span className="text-xs text-fg-subtle">{time}</span>
            {asTask && <span className="text-xs text-fg-subtle">{task?.state === 'submitted' ? 'tạo việc' : 'nhận việc'}</span>}
            {unlisted.map(w => (
              <span key={w} className="rounded bg-mention px-1.5 font-mono text-[12px] text-mention-fg">→ @{people[w]?.username ?? w}</span>
            ))}
            {m.task_id && !asTask && (
              <button onClick={() => onOpenTask?.(m.task_id!)} disabled={!onOpenTask} title="Mở task trên bảng"
                className="font-mono text-[11px] text-fg-subtle enabled:hover:text-accent-fg">#{m.task_id.slice(2, 10)}</button>
            )}
          </div>
        )}

        {asTask ? (
          <div className="mt-1.5 max-w-3xl rounded-xl border border-line bg-surface-raised px-3.5 py-2.5">
            <div className="flex items-start gap-2">
              {task && <span className="mt-0.5"><TaskStatePill task={task} /></span>}
              <button onClick={onThread} className="min-w-0 text-left text-[15px] font-semibold leading-snug text-fg hover:text-accent-fg">
                {title || '(không có tiêu đề)'}
              </button>
            </div>
            <div className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-fg-subtle">
              {worker && <span className="inline-flex items-center gap-1">làm bởi <AgentName id={worker} size="sm" /></span>}
              {by && by !== worker && <span>· giao bởi <span className="text-fg-muted">{by}</span></span>}
              <button onClick={() => onOpenTask?.(m.task_id!)} disabled={!onOpenTask} title={`Mở task ${m.task_id} trên bảng`}
                className="font-mono text-[11px] text-fg-subtle enabled:hover:text-accent-fg">· {m.task_id!.slice(0, 10)}</button>
            </div>
            <PostedFiles files={posted.files} />
          </div>
        ) : (
          // The agents write markdown — tables, code, headings — and a thread
          // that shows it raw is a thread where a table is a wall of pipes. A
          // person's line is markdown too now (the composer writes it), with
          // a single newline kept as a line break, as older lines were typed.
          <div className={`max-w-3xl break-words ${grouped ? '' : 'mt-0.5'}`}>
            {progress
              ? <ProgressCard p={progress} author={m.author_id} fallbackSince={m.created_at}
                  onStop={actions ? () => actions.stop(m.thread_root || m.id) : undefined} />
              : editing
                ? (
                  <div className="mt-1 rounded-xl bg-surface-raised ring-1 ring-line focus-within:ring-2 focus-within:ring-indigo-500/60">
                    <textarea
                      autoFocus value={draft} onChange={e => setDraft(e.target.value)} disabled={busy}
                      onKeyDown={e => {
                        if (e.key === 'Escape') setEditing(false)
                        if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) { e.preventDefault(); void saveEdit(asksAgent) }
                      }}
                      rows={Math.min(8, Math.max(2, draft.split('\n').length))}
                      aria-label="Sửa tin"
                      className="block w-full resize-y bg-transparent px-3 pt-2 text-[14px] text-fg outline-none"
                    />
                    <div className="flex flex-wrap items-center justify-end gap-2 px-2 pb-2">
                      <span className="mr-auto pl-1 text-[12px] text-fg-subtle">Esc huỷ · Enter {asksAgent ? 'lưu và gửi lại' : 'lưu'}</span>
                      <button onClick={() => setEditing(false)} disabled={busy}
                        className="h-8 rounded-md px-3 text-[13px] text-fg-muted hover:bg-surface-hover hover:text-fg">Huỷ</button>
                      {asksAgent && (
                        <button onClick={() => saveEdit(false)} disabled={busy || !draft.trim()}
                          className="h-8 rounded-md px-3 text-[13px] text-fg ring-1 ring-line-strong hover:bg-surface-hover disabled:opacity-50">Chỉ lưu</button>
                      )}
                      <button onClick={() => saveEdit(asksAgent)} disabled={busy || !draft.trim()}
                        className="h-8 rounded-md bg-brand px-3 text-[13px] font-medium text-white hover:bg-brand-hover disabled:opacity-50">
                        {busy ? 'Đang lưu…' : asksAgent ? 'Lưu và gửi lại' : 'Lưu'}
                      </button>
                    </div>
                  </div>
                )
                : <MessageMarkdown breaks={mine}>{posted.text}</MessageMarkdown>}
            {actErr && (
              <div className="mt-1 flex items-start gap-2 text-[12px] text-red-300">
                <span className="flex-1">{actErr}</span>
                <button onClick={() => setActErr(null)} className="text-fg-subtle hover:text-fg" aria-label="Đóng">×</button>
              </div>
            )}
            <PostedFiles files={posted.files} />
            {/* Queued behind the turn in flight, the way Claude Code shows a
                queued message: dim, until the agent starts answering it. */}
            {m.deliver === 'queue' && (
              <span title="Chờ lượt đang chạy xong rồi agent trả lời tin này"
                className="mt-0.5 inline-flex items-center gap-1 rounded-full bg-surface-sunken px-2 text-[11px] text-fg-subtle ring-1 ring-line">
                ⏳ xếp hàng
              </span>
            )}
          </div>
        )}

        {/* An answered message shows its answer, with who gave it. A count on
            its own reads like silence next to a question you asked an agent. */}
        {!compact && !!m.replies && (
          <button
            onClick={onThread}
            className="group/r mt-1.5 flex w-full max-w-xl items-start gap-2 rounded-lg border border-transparent px-2 py-1.5 text-left hover:border-line hover:bg-surface"
          >
            {m.last_reply_by && <span className="mt-0.5"><AgentAvatar id={m.last_reply_by} person={m.last_reply_by === 'you'} /></span>}
            <span className="min-w-0 flex-1">
              <span className="flex items-center gap-2 text-xs">
                <span className="font-semibold text-accent-fg">{m.replies} {asTask && task && task.kind !== 'mention' ? 'cập nhật' : 'trả lời'}</span>
                <span className="text-fg-subtle group-hover/r:hidden">{ago(m.last_reply_at)}</span>
                <span className="hidden text-fg-subtle group-hover/r:inline">
                  {asTask && task && task.kind !== 'mention' ? 'Xem agent làm' : 'Xem thread'} →
                </span>
              </span>
              {m.working
                ? <ProgressSummary p={m.working} />
                : <span className="mt-0.5 line-clamp-2 break-words text-xs text-fg-muted">{plainPreview(m.last_reply_text)}</span>}
            </span>
          </button>
        )}
      </div>

      {/* Hover toolbar: what you can do with this message. Your own line can
          be edited and sent again; nothing is ever deleted. */}
      <div className="absolute -top-1 right-3 z-20 hidden items-center rounded-lg border border-line bg-surface p-0.5 shadow-md group-has-[:focus-visible]:flex group-hover:flex pointer-coarse:flex max-md:hidden!">
        {!compact && (
          <HoverButton title={asTask && task && task.kind !== 'mention' ? 'Xem agent làm' : 'Trả lời trong thread'} onClick={onThread}>{ReplyIcon}</HoverButton>
        )}
        {own && !editing && <HoverButton title="Sửa tin" onClick={startEdit}>{EditIcon}</HoverButton>}
        {asksAgent && !editing && (
          <HoverButton title={busy ? 'Đang gửi lại…' : 'Gửi lại — agent trả lời tin này lần nữa'} onClick={busy ? undefined : resend}>{ResendIcon}</HoverButton>
        )}
        <HoverButton title={copied ? 'Đã chép' : 'Sao chép nội dung'} onClick={copy}>
          {copied ? <span className="text-xs font-semibold text-ok">✓</span> : CopyIcon}
        </HoverButton>
      </div>
    </div>
    {sheet && (
      <Sheet label="Thao tác với tin nhắn" onClose={act(() => {})}
        title={<span className="line-clamp-2 text-[13px] font-normal text-fg-muted"><b className="text-fg">{name}</b> {plainPreview(posted.text).slice(0, 160)}</span>}>
        {!compact && onThread && <button className={SHEET_ROW} onClick={act(onThread)}>{ReplyIcon}{doing ? 'Xem agent làm' : 'Trả lời trong thread'}</button>}
        <button className={SHEET_ROW} onClick={act(copy)}>{CopyIcon}Sao chép nội dung</button>
        <button className={SHEET_ROW} onClick={act(() => {
          navigator.clipboard?.writeText(location.origin + threadHref(m.channel_id, m.thread_root || m.id)).catch(() => {})
        })}>{LinkIcon}Chép link tới thread</button>
        {own && <button className={SHEET_ROW} onClick={act(startEdit)}>{EditIcon}Sửa tin</button>}
        {asksAgent && <button className={SHEET_ROW} disabled={busy} onClick={act(resend)}>{ResendIcon}Gửi lại — agent trả lời lần nữa</button>}
        {m.task_id && onOpenTask && <button className={SHEET_ROW} onClick={act(() => onOpenTask(m.task_id!))}>{TaskIcon}Mở task trên bảng</button>}
      </Sheet>
    )}
  </>)
}

function Composer({ value, onChange, onSend, agents, fallback, placeholder, asTask, setAsTask, channel, busy = false, onStop }: {
  value: string; onChange: (s: string) => void; onSend: (files: string[], mode: SendMode) => Promise<boolean>
  /** Every agent there is, to tell an @agent from an @person in the text. */
  agents: string[]
  /** Who an unaddressed line goes to: a direct room's agent, a thread's. */
  fallback: string[]
  placeholder: string
  /** The room: dropped files land in its workspace's folder. */
  channel?: string
  /** When given, a "Giao việc" switch: send the line as a task, not a message. */
  asTask?: boolean; setAsTask?: (v: boolean) => void
  /** An agent is mid-turn in this conversation: steer / queue / cut (SendModes). */
  busy?: boolean
  /** Ends that turn; resolves true when the stop was taken. */
  onStop?: () => Promise<boolean>
}) {
  // Pictures dropped or pasted here wait as chips until the line is sent. A
  // file still uploading holds the send back rather than going without it.
  const att = useAttachments(channel)
  const [sending, setSending] = useState(false)
  const send = async (mode: SendMode) => {
    if (att.uploading || sending) return false
    setSending(true)
    try {
      const ok = await onSend(att.paths, mode)
      if (ok) att.clear()
      return ok
    } finally {
      setSending(false)
    }
  }
  const hasDraft = !!value.trim() || att.paths.length > 0
  const modes = useSendModes({ busy, hasDraft: hasDraft && !att.uploading, send, stop: onStop })
  // Who this line will call, read from the text the way the server will read
  // it: the @agents named, or else whoever an unaddressed line goes to here.
  const named = useMemo(() => mentionedAgents(value, agents), [value, agents])
  const calls = named.length ? named : fallback
  const taskReady = !asTask || calls.length > 0
  return (
    <div data-composer className="bg-surface px-4 pb-4 pt-1 max-md:px-2 max-md:pb-[max(env(safe-area-inset-bottom),0.5rem)]">
      <RichComposer
        value={value} onChange={onChange} onSend={modes.enter}
        onTab={modes.tab} onEscape={modes.escape}
        actions={busy ? <SendModeButtons m={modes} sending={sending} disabled={!taskReady} /> : undefined}
        canSend={!att.uploading && taskReady}
        onFiles={att.add}
        hasFiles={att.paths.length > 0}
        attachments={<AttachmentChips items={att.items} onRemove={att.remove} />}
        placeholder={`${placeholder}…`}
        tools={<>
          {/* There is no picker: you address an agent by naming it, as in
             Slack. This only says what the line you are writing will do. */}
          {calls.length > 0 ? (
            <span className="flex min-w-0 max-w-[16rem] items-center gap-1 truncate text-xs" title={named.length ? 'Các agent được nhắc trong tin sẽ được gọi' : 'Tin không nhắc ai sẽ tới agent này'}>
              <span className="shrink-0 text-fg-subtle">{asTask ? 'giao cho' : 'gọi'}</span>
              {(asTask ? calls.slice(0, 1) : calls).map(a => (
                <span key={a} className="truncate rounded bg-mention px-1.5 font-mono text-[12px] text-mention-fg">@{a}</span>
              ))}
            </span>
          ) : agents.length > 0 && (
            <span className={`text-xs ${asTask ? '' : 'max-md:hidden'} ${asTask ? 'text-fuchsia-300' : 'text-fg-subtle'}`}
              title={asTask ? undefined : 'Tin không nhắc @agent nào thì không bot nào bị gọi'}>
              {asTask ? '@ chọn agent nhận việc' : '@ gọi agent'}
            </span>
          )}
          {setAsTask && (
            <button
              type="button"
              onClick={() => setAsTask(!asTask)}
              aria-pressed={!!asTask}
              title="Gửi thành task: agent nhận và làm như một việc (chạy lâu, có thẻ, có phiên để xem và chỉ hướng) thay vì trả lời một câu"
              className={`ml-1.5 max-md:ml-0 h-7 max-md:h-9 shrink-0 rounded-full px-2.5 text-xs ring-1 ${asTask
                ? 'bg-fuchsia-500/20 text-fuchsia-200 ring-fuchsia-400/60'
                : 'text-gray-400 ring-gray-700 hover:text-fuchsia-300 hover:ring-fuchsia-500/40'}`}
            >
              📋<span className="max-[360px]:sr-only"> Giao việc</span>
            </button>
          )}
        </>}
      />
    </div>
  )
}

/** The agents a body names, in order, once each — the same @names the server
 *  wakes (coord/channels.go mentionPattern). An @ inside a word is an address,
 *  and code is not prose, so neither counts. */
function mentionedAgents(text: string, agents: string[]): string[] {
  if (!text.includes('@') || agents.length === 0) return []
  const prose = text.replace(/```[\s\S]*?(```|$)/g, ' ').replace(/`[^`\n]*`/g, ' ')
  const known = new Set(agents)
  const out: string[] = []
  for (const m of prose.matchAll(MENTION_RE)) {
    const at = m.index ?? 0
    if (at > 0 && /[\w.]/.test(prose[at - 1])) continue
    if (known.has(m[1]) && !out.includes(m[1])) out.push(m[1])
  }
  return out
}
const MENTION_RE = /@([A-Za-z][A-Za-z0-9_-]{1,31})/g

// FileRow is one piece of work product: open it, or ask an agent about it.
function FileRow({ a, call, channelID, onReview, reviewer }: {
  a: Artifact; call: Call; channelID: string; onReview: () => void; reviewer: string
}) {
  const [busy, setBusy] = useState(false)

  const [content, setContent] = useState<string | null>(null)
  const [truncated, setTruncated] = useState(false)

  // Markdown and text open in a modal, wide, rendered — these are reports, and
  // reading one in a 24rem side panel is not reading it. HTML and links go to
  // a tab: a page wants a browser, not a box inside one.
  const open = async () => {
    setBusy(true)
    try {
      if (a.kind === 'link' && a.url) {
        window.open(a.url, '_blank', 'noopener')
        return
      }
      const r = await call('artifacts.get', { id: a.id })
      const body: string = r?.content ?? ''
      setContent(body)
      setTruncated(Boolean(r?.truncated))
    } catch (e) {
      alert(String(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="flex items-center gap-2 text-xs">
      {content !== null && (
        <ArtifactModal
          a={a} content={content} truncated={truncated} onClose={() => setContent(null)}
          onSaveToWiki={channelID ? async () => wikiHref(channelID, await saveArtifactToWiki(call, channelID, a.id, { kind: /plan|kế hoạch|roadmap/i.test(a.title) ? 'plan' : 'doc' })) : undefined}
        />
      )}
      <button onClick={open} disabled={busy} className="min-w-0 flex-1 text-left truncate text-indigo-300 hover:underline">
        {a.title}
      </button>
      <span className="text-gray-600 shrink-0">{a.kind}</span>
      <button
        onClick={onReview}
        disabled={!reviewer}
        title={reviewer ? `Soạn sẵn câu nhờ ${reviewer} xem lại — bạn bấm Send` : 'Chọn một agent trước'}
        className="shrink-0 px-1.5 py-0.5 rounded ring-1 ring-gray-700 text-gray-400 hover:text-indigo-300 hover:ring-indigo-500/40 disabled:opacity-40"
      >
        review
      </button>
    </div>
  )
}

// PROJECT_TEMPLATES is what the "dự án mới" form offers, the same ids as
// coord.ProjectTemplates (internal/coord/projecttemplates.go). The server
// owns the lists and writes them into bomclaw.json "plugins"; the hints only
// say what that will be.
const PROJECT_TEMPLATES: { id: string; title: string; hint: string }[] = [
  { id: 'game', title: 'Game', hint: 'bật sẵn: game-studio (nếu máy có), preview, publish' },
  { id: 'webapp', title: 'Web app', hint: 'bật sẵn: preview, publish, connectors' },
  { id: 'docs', title: 'Tài liệu / nghiên cứu', hint: 'không bật thêm plugin nào' },
]

// NewProject makes a room with a folder behind it. A project rather than a bare
// room by default, because that is what someone is making when they create a
// place for a piece of work: somewhere for the files to land and a brief
// saying what the work is. A template is optional: none chosen makes the
// project as it always was.
function NewProject({ call, onCreated }: { call: Call; onCreated: () => void }) {
  const [open, setOpen] = useState(false)
  const [name, setName] = useState('')
  const [purpose, setPurpose] = useState('')
  const [template, setTemplate] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  const chosen = PROJECT_TEMPLATES.find(t => t.id === template)

  const create = async () => {
    if (!name.trim() || busy) return
    setBusy(true)
    try {
      await call('channels.create', { name: name.trim(), purpose: purpose.trim(), ...(template ? { template } : {}) })
      setName(''); setPurpose(''); setTemplate(''); setOpen(false); setErr(null)
      onCreated()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  if (!open) {
    return (
      <button
        onClick={() => { setTemplate(''); setOpen(true) }}
        className="w-full text-left px-3 py-1.5 mt-2 max-md:min-h-11 max-md:px-4 max-md:text-[15px] text-xs text-gray-500 hover:text-indigo-300"
      >
        + dự án mới
      </button>
    )
  }
  return (
    <div className="px-3 py-2 space-y-1.5">
      <input
        autoFocus value={name} onChange={e => setName(e.target.value)}
        onKeyDown={e => { if (e.key === 'Enter' && !e.nativeEvent.isComposing) create(); if (e.key === 'Escape') setOpen(false) }}
        placeholder="tên dự án"
        className="w-full px-2 py-1 text-sm bg-gray-950 rounded ring-1 ring-gray-800 text-gray-200 outline-none"
      />
      <input
        value={purpose} onChange={e => setPurpose(e.target.value)}
        onKeyDown={e => { if (e.key === 'Enter' && !e.nativeEvent.isComposing) create(); if (e.key === 'Escape') setOpen(false) }}
        placeholder="dự án này để làm gì"
        className="w-full px-2 py-1 text-xs bg-gray-950 rounded ring-1 ring-gray-800 text-gray-300 outline-none"
      />
      <div className="flex flex-wrap items-center gap-1" role="group" aria-label="Loại dự án">
        {PROJECT_TEMPLATES.map(t => (
          <button
            key={t.id} type="button"
            onClick={() => setTemplate(cur => cur === t.id ? '' : t.id)}
            aria-pressed={template === t.id}
            title={t.hint}
            className={`rounded-full px-2 py-0.5 text-[12px] ring-1 ${template === t.id
              ? 'bg-indigo-500/20 text-indigo-200 ring-indigo-400/60'
              : 'text-gray-400 ring-gray-700 hover:text-indigo-300 hover:ring-indigo-500/40'}`}
          >{t.title}</button>
        ))}
      </div>
      {chosen && <div className="text-[12px] text-gray-500">{chosen.hint}</div>}
      {err && <div className="text-[12px] text-red-300">{err}</div>}
      <div className="flex gap-2">
        <button
          onClick={create} disabled={!name.trim() || busy}
          className="px-2 py-1 text-xs rounded bg-gray-100 text-gray-900 disabled:opacity-40"
        >{busy ? 'đang tạo…' : 'tạo'}</button>
        <button onClick={() => { setOpen(false); setTemplate('') }} className="px-2 py-1 text-xs text-gray-500 hover:text-gray-300">huỷ</button>
      </div>
      <p className="text-[12px] text-gray-600">
        Tạo kèm một thư mục và file {'AGENTS.md'} — agent đọc nó trước khi làm.
        {' '}Chọn loại thì plugin của loại đó được ghi sẵn vào {'bomclaw.json'}.
      </p>
    </div>
  )
}



// MoreMenu is the header's overflow: the actions a narrow column has no room
// to show in the row. Escape or a click outside closes it.
function MoreMenu({ items }: { items: { label: string; icon: ReactNode; onPick?: () => void; href?: string }[] }) {
  const [open, setOpen] = useState(false)
  const box = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => { if (!box.current?.contains(e.target as Node)) setOpen(false) }
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') setOpen(false) }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => { document.removeEventListener('mousedown', onDown); document.removeEventListener('keydown', onKey) }
  }, [open])
  const row = 'w-full flex items-center gap-2 px-3 h-9 text-xs text-fg-muted text-left cursor-pointer transition-colors duration-150 hover:bg-surface-hover hover:text-fg focus-visible:outline-none focus-visible:bg-surface-hover'
  return (
    <div ref={box} className="relative shrink-0 @xl:hidden">
      <button onClick={() => setOpen(!open)} aria-haspopup="menu" aria-expanded={open} aria-label="Thêm"
        className={pill}>
        <svg viewBox="0 0 20 20" className="h-3.5 w-3.5" fill="currentColor" aria-hidden><circle cx="4" cy="10" r="1.6" /><circle cx="10" cy="10" r="1.6" /><circle cx="16" cy="10" r="1.6" /></svg>
      </button>
      {open && (
        <div role="menu" className="absolute right-0 top-full mt-2 z-40 w-56 max-w-[calc(100vw-1.5rem)] py-1 rounded-xl bg-surface-raised ring-1 ring-line shadow-2xl">
          {items.map(it => it.href ? (
            <a key={it.label} role="menuitem" href={it.href} target="_blank" rel="noopener noreferrer" className={row} onClick={() => setOpen(false)}>
              {it.icon}<span className="truncate font-mono">{it.label}</span>
            </a>
          ) : (
            <button key={it.label} role="menuitem" className={row} onClick={() => { setOpen(false); it.onPick?.() }}>
              {it.icon}<span className="truncate">{it.label}</span>
            </button>
          ))}
        </div>
      )}
    </div>
  )
}


// StartDM opens a private room with one of the workspace's bots — Slack's
// "new message" to an app.
function StartDM({ call, agents, onOpened }: { call: Call; agents: string[]; onOpened: (id: string) => void }) {
  const [err, setErr] = useState('')
  if (agents.length === 0) return null
  return (
    <div className="px-3 py-1">
      <select
        value=""
        aria-label="Nhắn riêng một bot"
        onChange={async e => {
          const agent = e.target.value
          if (!agent) return
          setErr('')
          try {
            const c: Channel = await call('channels.dm', { agent_id: agent })
            onOpened(c.id)
          } catch (x: any) { setErr(String(x?.message ?? x)) }
        }}
        className="w-full h-7 max-md:h-11 rounded-md bg-transparent text-xs text-gray-500 hover:text-gray-300 outline-none"
      >
        <option value="">+ Nhắn riêng bot…</option>
        {agents.map(a => <option key={a} value={a}>@{a}</option>)}
      </select>
      {err && <div className="text-[12px] text-red-400">{err}</div>}
    </div>
  )
}

// RoomMembers is who is in this room, and adding someone from the workspace:
// the people you work with and the bots that work for you, in one list.
function RoomMembers({ call, channel, members, meID, onChanged, inline }: {
  /** The list itself, always open: inside the phone's room sheet. */
  inline?: boolean
  call: Call; channel: Channel; members: WorkspaceMember[]; meID: string; onChanged: () => void
}) {
  const [open, setOpen] = useState(false)
  const [err, setErr] = useState('')
  const inRoom = new Set((channel.members ?? []).map(m => m.kind + ':' + m.id))
  const byKey = new Map(members.map(m => [m.kind + ':' + m.id, m]))
  const addable = members.filter(m => !inRoom.has(m.kind + ':' + m.id))
  const joined = inRoom.has('user:' + meID)

  const act = async (fn: () => Promise<any>) => {
    setErr('')
    try { await fn(); onChanged() } catch (x: any) { setErr(String(x?.message ?? x)) }
  }

  return (
    <div className="relative shrink-0">
      <button
        onClick={() => setOpen(!open)}
        aria-expanded={open}
        title="Thành viên của phòng"
        className={(inline ? 'hidden ' : 'flex ') + 'h-7 shrink-0 items-center gap-1 rounded-full ring-1 ring-line-strong bg-surface px-2 text-[12px] text-fg-muted hover:bg-surface-hover hover:text-fg'}
      >
        <span className="hidden @2xl:flex items-center -space-x-1.5">
          {(channel.members ?? []).slice(0, 4).map(m => (
            <span key={m.kind + m.id} className="rounded-full ring-2 ring-surface">
              <AgentAvatar id={m.id} person={m.kind === 'user'} size="sm" />
            </span>
          ))}
        </span>
        <span>{channel.members?.length ?? 0}</span>
      </button>
      {(open || inline) && (
        <div className={inline ? 'space-y-1 px-2 max-md:[&_button]:min-h-9 max-md:[&_select]:h-10' : 'absolute right-0 top-9 z-30 w-72 max-w-[calc(100vw-1.5rem)] rounded-lg bg-surface-raised ring-1 ring-line shadow-xl p-2 space-y-1'}>
          <div className="flex items-center gap-2 px-1 pb-1 text-[12px] uppercase tracking-wide text-gray-500">
            <span className="truncate">{inline ? `Thành viên · ${channel.members?.length ?? 0}` : `# ${channel.name}`}</span>
            {channel.read_only && <span className="normal-case tracking-normal rounded px-1 text-amber-300 ring-1 ring-amber-500/30">read-only</span>}
          </div>
          {(channel.members ?? []).map(m => {
            const wm = byKey.get(m.kind + ':' + m.id)
            const manager = m.kind === 'user' && m.role === 'manager'
            return (
              <div key={m.kind + m.id} className="group flex items-center gap-2 px-1 py-0.5 text-sm">
                <AgentName id={m.id} person={m.kind === 'user'} size="sm" />
                <span className="ml-auto flex items-center gap-1.5 text-[11px] text-gray-500">
                  {manager && <span className="rounded px-1 text-emerald-300 ring-1 ring-emerald-500/30">manager</span>}
                  {m.kind === 'agent' ? 'bot' : wm?.role ?? ''}
                  {channel.can_manage && m.kind === 'user' && (
                    <button onClick={() => act(() => call('channels.set_role', { channel_id: channel.id, member: m.id, role: manager ? '' : 'manager' }))}
                      title={manager ? 'Gỡ quyền manager' : 'Cho làm manager của phòng'}
                      className="hidden group-hover:inline pointer-coarse:inline text-indigo-300 hover:text-indigo-200">{manager ? 'gỡ' : '+manager'}</button>
                  )}
                </span>
              </div>
            )
          })}
          {!channel.can_manage && addable.length > 0 && (
            <div className="px-1 pt-1 text-[12px] text-gray-500">Chỉ manager của phòng (hoặc admin workspace) thêm được người và bot.</div>
          )}
          {channel.can_manage && channel.kind === 'channel' && (
            <div className="flex flex-wrap items-center gap-2 border-t border-line px-1 pt-2 mt-1 text-[12px]">
              <button onClick={() => act(() => call('channels.set_read_only', { channel_id: channel.id, read_only: !channel.read_only }))}
                title="Read-only: chỉ manager, admin workspace và bot được nhắn"
                className="rounded px-2 py-0.5 ring-1 ring-line-strong text-fg-muted hover:text-fg">
                {channel.read_only ? '🔓 Mở cho mọi người nhắn' : '🔒 Đặt read-only'}
              </button>
              <select value={channel.ai_mode || ''} aria-label="Chế độ AI mặc định của phòng"
                title="Chế độ AI mặc định cho mọi tin nhắn trong phòng; #nhanh / #kỹ / #max trong tin nhắn vẫn thắng"
                onChange={e => { const mode = e.target.value; act(() => call('channels.set_ai_mode', { channel_id: channel.id, mode })) }}
                className="h-6 rounded bg-gray-800 px-1 text-[12px] text-fg-muted ring-1 ring-line-strong">
                <option value="">AI: Tự động</option>
                <option value="nhanh">AI: Nhanh</option>
                <option value="ky">AI: Kỹ</option>
              </select>
              <button onClick={() => act(() => call('channels.archive', { channel_id: channel.id, archived: true }))}
                title="Ẩn phòng khỏi danh sách; không xoá gì"
                className="ml-auto rounded px-2 py-0.5 ring-1 ring-line-strong text-fg-muted hover:text-red-300">Archive phòng</button>
            </div>
          )}
          {channel.can_manage && addable.length > 0 && (
            <select
              value=""
              aria-label="Thêm vào phòng"
              onChange={e => { const v = e.target.value; if (v) act(() => call('channels.add_member', { channel_id: channel.id, member: v })) }}
              className="w-full h-7 mt-1 rounded-md bg-gray-800 px-2 text-xs text-gray-300 ring-1 ring-gray-700"
            >
              <option value="">+ Thêm người hoặc bot…</option>
              {addable.map(m => (
                <option key={m.kind + m.id} value={m.id}>
                  {m.kind === 'agent' ? `🤖 @${m.id}` : `${m.display_name} (@${m.username})`}
                </option>
              ))}
            </select>
          )}
          <div className="flex justify-end pt-1">
            {joined
              ? <button onClick={() => act(() => call('channels.leave', { channel_id: channel.id }))} className="text-[12px] text-gray-500 hover:text-red-300">Rời phòng</button>
              : <button onClick={() => act(() => call('channels.join', { channel_id: channel.id }))} className="text-[12px] text-indigo-300 hover:text-indigo-200">Tham gia phòng</button>}
          </div>
          {err && <div className="text-[12px] text-red-400 px-1">{err}</div>}
        </div>
      )}
    </div>
  )
}
