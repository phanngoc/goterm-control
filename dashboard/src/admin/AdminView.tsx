import { useEffect, useState } from 'react'
import type { Overview as OverviewData } from './types'
import Overview from './Overview'
import TraceExplorer from './TraceExplorer'
import TaskBoard from './TaskBoard'
import ChannelView from './ChannelView'
import NotesPane from './NotesPane'
import InboxPane from './InboxPane'
import SettingsPane from './SettingsPane'
import SchedulesPane from './SchedulesPane'
import PluginsPane from './PluginsPane'
import AccountsPane from './AccountsPane'
import EconomicsPane from './EconomicsPane'
import BurnPane from './BurnPane'
import AccessPane from './AccessPane'
import InfraPane from './InfraPane'
import ConnectionsPane from './ConnectionsPane'
import WorkspacePane from './WorkspacePane'
import NetworkPane from './NetworkPane'
import AgentsPane from './AgentsPane'
import BusinessPane from './business/BusinessPane'
import WikiPane from './wiki/WikiPane'
import { canManage, isOperator, usePeople, type Me, type WorkspaceMember } from '../lib/session'
import { ConnectorsModal, useConnectors } from './Connectors'
import StatusBar from '../components/StatusBar'
import { type AdminPane as Pane } from '../lib/route'
import type { ReactNode } from 'react'

type Call = (method: string, params?: any) => Promise<any>

// Keyed by Pane rather than listed, so a pane added to the route table cannot
// reach the address bar without also getting an entry to click.
const LABELS: Record<Pane, string> = {
  messages: 'Messages',
  inbox: 'Chờ bạn',
  workspace: 'Workspace',
  agents: 'Agents',
  network: 'Bảo mật Internet',
  business: 'Business',
  wiki: 'Wiki',
  tasks: 'Tasks',
  schedules: 'Schedules',
  overview: 'Status',
  traces: 'Traces',
  economics: 'Economics',
  burn: 'Token burn',
  access: 'Phân quyền',
  notes: 'Notes',
  plugins: 'Plugins',
  accounts: 'Accounts',
  connections: 'Kết nối',
  connectors: 'Connectors',
  infra: 'Infra',
  settings: 'Settings',
}

// The sidebar's System section, in the order work reaches for them: what is
// being done, what will run, how the machine is, then configuration.
const TOOL_ORDER: Pane[] = ['inbox', 'workspace', 'agents', 'network', 'business', 'wiki', 'tasks', 'schedules', 'overview', 'traces', 'economics', 'burn', 'access', 'notes', 'plugins', 'accounts', 'connections', 'connectors', 'infra', 'settings']

// The whole dashboard is one screen: rooms, threads and messages, with every
// other page a tool in the same sidebar. It used to be four apps in a top bar
// (Messages, Chat, Status, Admin) and a second bar of panes under Admin, while
// the work itself had moved into channel > thread > message.
export default function AdminView({ call, me, pane, onPane, taskId, onTaskId, channelId, onChannelId, recordId, onRecordId, wikiChannel, wikiPath, onWiki, brand, footer }: {
  call: Call; me: Me; pane: Pane; onPane: (p: Pane) => void
  /** taskId is the task whose detail is open, owned by the address bar. */
  taskId: string; onTaskId: (id: string) => void
  /** recordId is the business record whose drawer is open, owned by the
   *  address bar like taskId. */
  recordId: string; onRecordId: (id: string) => void
  /** channelId is the room the Messages pane is showing, owned by the address
   *  bar the same way. */
  channelId: string; onChannelId: (id: string) => void
  /** The wiki on the Wiki pane, owned by the address bar: a room's ('' =
   *  every room's) and one of its pages ('' = the room's overview). */
  wikiChannel: string; wikiPath: string; onWiki: (channelID: string, path?: string) => void
  brand?: ReactNode; footer?: ReactNode
}) {
  const [data, setData] = useState<OverviewData | null>(null)
  const [err, setErr] = useState<string | null>(null)
  // Work and the conversation it came out of live in two panes. A thread the
  // room should open is carried here and cleared once handed over, so returning
  // to a pane later does not reopen what you already closed. The task the board
  // should open is not: that one is the address bar's, so it can be linked.
  const [openThread, setOpenThread] = useState<string>('')
  // And a project whose folder the board wants opened: "where did this task's
  // work land" is one click from the task, not a hunt through the rooms.

  // A workspace member who is not the operator sees the rooms and the
  // workspace; everything about the machine stays with the operator.
  const operator = isOperator(me)
  // Who is in this workspace — the people whose names a message shows, and
  // the bots a line can be addressed to.
  const [members, setMembersState] = useState<WorkspaceMember[]>([])
  const setMembers = usePeople(s => s.setMembers)
  const setMeID = usePeople(s => s.setMe)
  useEffect(() => { setMeID(me.account?.id ?? 'owner') }, [me, setMeID])
  useEffect(() => {
    let cancelled = false
    const load = async () => {
      try {
        const list: WorkspaceMember[] = (await call('workspace.members')) || []
        if (!cancelled) { setMembersState(list); setMembers(list) }
      } catch { /* no coord: the rooms say so themselves */ }
    }
    load()
    const id = setInterval(load, 30000)
    return () => { cancelled = true; clearInterval(id) }
  }, [call, setMembers])

  // The overview drives the agent list every other pane filters by, so it is
  // refreshed regardless of which pane is showing.
  useEffect(() => {
    if (!operator) return
    let cancelled = false
    const load = async () => {
      try {
        const d = await call('admin.overview')
        if (!cancelled) { setData(d); setErr(null) }
      } catch (e: any) {
        if (!cancelled) setErr(String(e?.message ?? e))
      }
    }
    load()
    const id = setInterval(load, 8000)
    return () => { cancelled = true; clearInterval(id) }
  }, [call, operator])

  if (err && operator) {
    return (
      <div className="p-6">
        <div className="rounded-lg bg-red-500/10 ring-1 ring-red-500/30 p-4">
          <div className="text-sm text-red-300 font-medium">Coordination unavailable</div>
          <div className="mt-1 text-xs text-red-300/80">{err}</div>
          <div className="mt-3 text-xs text-gray-400">
            Traces, tasks and inter-agent messages live in the shared database. Set
            <code className="mx-1 font-mono text-gray-300">coord.enabled: true</code>
            in the gateway config and restart it.
          </div>
        </div>
      </div>
    )
  }

  const agentIDs = data?.agents.map(a => a.id) ?? []
  // Each agent answers on its own Telegram bot, so a direct room links to a
  // different chat per agent.
  const bots: Record<string, string> = {}
  for (const a of data?.agents ?? []) {
    if (a.telegram_bot) bots[a.id] = a.telegram_bot
  }
  const selfID = data?.agent_id ?? ''

  // The bots this workspace has: who a line in its rooms can be addressed to.
  // Falls back to every agent before the member list arrives.
  const wsBots = members.filter(m => m.kind === 'agent').map(m => m.id)
  const roomAgents = members.length ? wsBots : (operator ? agentIDs : [])

  // Business is the workspace's own data: every member has it. So is the
  // board of its rooms' work, and what each agent is doing on it.
  const tools = (operator ? TOOL_ORDER : ['inbox', 'tasks', 'workspace', 'agents', 'network', 'business', 'wiki'] as Pane[]).map(key => ({
    key, label: LABELS[key],
    badge: key === 'tasks' ? data?.stats.open_tasks || undefined
      : key === 'inbox' ? data?.stats.waiting_on_person || undefined
      : undefined,
  }))

  const toolPane = (
    <div className="h-full min-h-0">
      {pane === 'workspace' && <WorkspacePane call={call} me={me} />}
      {pane === 'network' && <NetworkPane call={call} />}
      {pane === 'agents' && <AgentsPane call={call} />}
      {pane === 'wiki' && <WikiPane call={call} channelID={wikiChannel} path={wikiPath} />}
      {pane === 'business' && <BusinessPane call={call} canManage={canManage(me)}
        openID={recordId} onOpenID={onRecordId}
        onOpenRoom={id => { onChannelId(id); onPane('messages') }}
        onOpenTask={id => { onTaskId(id); onPane('tasks') }} />}
      {operator && pane === 'overview' && (
        <div className="h-full overflow-y-auto">
          <Overview data={data} />
          <StatusBar />
        </div>
      )}
      {pane === 'inbox' && (
        <InboxPane call={call}
          onOpenTask={id => { onTaskId(id); onPane('tasks') }}
          onOpenThread={rootID => { setOpenThread(rootID); onPane('messages') }} />
      )}
      {operator && pane === 'economics' && <EconomicsPane call={call} agents={agentIDs} />}
      {operator && pane === 'burn' && <BurnPane call={call} />}
      {operator && pane === 'access' && <AccessPane call={call} meID={me.account?.id ?? 'owner'} />}
      {operator && pane === 'traces' && <TraceExplorer call={call} agents={agentIDs} />}
      {pane === 'tasks' && (
        <TaskBoard
          // A member's board is their workspace's rooms, and its bots.
          call={call} agents={operator ? agentIDs : roomAgents} operator={operator}
          openTaskID={taskId} onOpenTask={onTaskId}
          onOpenThread={rootID => { setOpenThread(rootID); onPane('messages') }}
          onOpenChannel={id => { onChannelId(id); onPane('messages') }}
          // The project's editor page, with the running project beside it.
          onOpenFiles={operator ? (channelID => window.open(`/app/files/${encodeURIComponent(channelID)}?preview=1`, '_blank', 'noopener')) : undefined}
        />
      )}
      {operator && pane === 'schedules' && <SchedulesPane call={call} agents={agentIDs} />}
      {operator && pane === 'notes' && <NotesPane call={call} />}
      {operator && pane === 'plugins' && <PluginsPane call={call} />}
      {operator && pane === 'accounts' && <AccountsPane call={call} />}
      {operator && pane === 'connections' && <ConnectionsPane call={call} />}
      {operator && pane === 'connectors' && <ConnectorsPage call={call} />}
      {operator && pane === 'infra' && <InfraPane call={call} />}
      {operator && pane === 'settings' && <SettingsPane call={call} />}
    </div>
  )

  return (
    <ChannelView
      call={call} agents={roomAgents} selfID={selfID} bots={operator ? bots : {}}
      operator={operator} meID={me.account?.id ?? 'owner'} members={members}
      channelID={channelId} onChannel={onChannelId}
      openThreadID={openThread} onOpenedThread={() => setOpenThread('')}
      onOpenTask={taskID => { onTaskId(taskID); onPane('tasks') }}
      onOpenWiki={id => onWiki(id)}
      tools={tools}
      tool={pane === 'messages' ? '' : pane}
      onTool={key => onPane((key || 'messages') as Pane)}
      toolPane={toolPane}
      brand={brand} footer={footer}
    />
  )
}

// Connectors for the machine: connect a service once; each project enables
// the ones it uses from its own Connectors button.
function ConnectorsPage({ call }: { call: Call }) {
  const { data, err, reload } = useConnectors(call)
  return <ConnectorsModal call={call} data={data} err={err} reload={reload} inline />
}
