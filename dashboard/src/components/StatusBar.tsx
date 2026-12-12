import { useStore } from '../stores/store'

// What the old Status tab showed — this gateway, its sessions in total, the
// browser bridge — now under Status in the sidebar, below the agents' overview.
// The per-session table went: conversations are read in their rooms.
export default function StatusBar() {
  const status = useStore(s => s.status)
  const connected = useStore(s => s.connected)
  const sessions = useStore(s => s.sessions)

  const totalTokens = sessions.reduce((sum, s) => sum + s.input_tokens + s.output_tokens, 0)
  const totalTurns = sessions.reduce((sum, s) => sum + s.message_count, 0)

  return (
    <div className="px-6 py-6">
      <h3 className="text-sm font-medium text-gray-400 mb-2">Gateway</h3>

      <div className="grid grid-cols-2 md:grid-cols-4 gap-3 mb-6">
        <StatCard
          label="Gateway"
          value={connected ? 'Online' : 'Offline'}
          color={connected ? 'text-green-400' : 'text-red-400'}
        />
        <StatCard label="Uptime" value={status?.uptime || '—'} />
        <StatCard label="Sessions" value={String(sessions.length)} />
        <StatCard label="Model" value={status?.default_model || '—'} />
      </div>

      <div className="grid grid-cols-2 gap-3 mb-6">
        <StatCard label="Total Turns" value={String(totalTurns)} />
        <StatCard label="Total Tokens" value={totalTokens.toLocaleString()} />
      </div>

      <Goals goals={status?.goals} />

      <BrowserBridge browser={status?.browser} />

      <h3 className="text-sm font-medium text-gray-400 mb-2">Channels</h3>
      <div className="flex gap-2">
        {(status?.channels || []).map((ch: string) => (
          <span key={ch} className="px-2 py-1 bg-gray-800 rounded text-xs text-gray-300">
            {ch}
          </span>
        ))}
      </div>

    </div>
  )
}

// BrowserBridge reports the Chrome extension that lets this agent drive the
// user's own logged-in browser. Absent when the bridge is disabled in config;
// "not connected" is a normal state, not a fault, so it reads as a status
// rather than an error.
function BrowserBridge({ browser }: { browser?: any }) {
  if (!browser) return null
  const on = !!browser.connected

  return (
    <>
      <h3 className="text-sm font-medium text-gray-400 mb-2">Browser Bridge</h3>
      <div className="bg-gray-900 rounded-lg border border-gray-800 p-3 mb-6">
        <div className="flex items-center gap-2">
          <span className={`w-2 h-2 rounded-full ${on ? 'bg-green-400' : 'bg-gray-600'}`} />
          <span className={`text-sm ${on ? 'text-gray-200' : 'text-gray-500'}`}>
            {on ? browser.browser_name || 'browser connected' : 'no browser connected'}
          </span>
          {browser.agent_name && (
            <span className="text-xs text-gray-500 ml-auto">{browser.agent_name}</span>
          )}
        </div>

        {on ? (
          <div className="text-xs text-gray-500 mt-2 space-y-0.5">
            <div>
              {browser.actions ?? 0} action{browser.actions === 1 ? '' : 's'}
              {browser.last_action && <> · last: <span className="text-gray-400">{browser.last_action}</span></>}
              {browser.last_action_at && <> · {new Date(browser.last_action_at).toLocaleTimeString()}</>}
            </div>
            {browser.connected_at && (
              <div>connected since {new Date(browser.connected_at).toLocaleTimeString()}</div>
            )}
            {browser.last_error && (
              <div className="text-red-400/80">last error: {browser.last_error}</div>
            )}
          </div>
        ) : (
          <div className="text-xs text-gray-500 mt-2">
            Pair the BomClaw Browser Bridge extension with{' '}
            <code className="text-gray-400">bomclaw browser token</code> to let this agent
            work in your logged-in tabs.
          </div>
        )}
      </div>
    </>
  )
}

function StatCard({ label, value, color }: { label: string; value: string; color?: string }) {
  return (
    <div className="bg-gray-900 rounded-lg border border-gray-800 p-3">
      <div className="text-xs text-gray-500">{label}</div>
      <div className={`text-lg font-semibold mt-0.5 ${color || 'text-gray-200'}`}>{value}</div>
    </div>
  )
}

// Goals are this agent's /goals: a condition the agent works toward turn after
// turn while a judge checks it. One line each says what it is, where it stands
// and why — enough to answer "what is it doing and how far along".
const goalState: Record<string, { text: string; color: string }> = {
  running: { text: 'đang chạy', color: 'text-indigo-400' },
  met: { text: 'đạt', color: 'text-green-400' },
  stopped: { text: 'dừng, chờ bạn', color: 'text-amber-400' },
  capped: { text: 'chạm trần, chờ bạn', color: 'text-amber-400' },
  cleared: { text: 'đã xoá', color: 'text-gray-500' },
  interrupted: { text: 'bị cắt ngang — /goal resume', color: 'text-amber-400' },
  paused: { text: 'tạm dừng — /goal resume', color: 'text-amber-400' },
}

function Goals({ goals }: { goals?: any[] }) {
  if (!goals || goals.length === 0) return null
  return (
    <>
      <h3 className="text-sm font-medium text-gray-400 mb-2">Goals</h3>
      <div className="space-y-2 mb-6">
        {goals.map((g: any) => {
          const st = goalState[g.state] || { text: g.state, color: 'text-gray-400' }
          return (
            <div key={g.session_id} className="bg-gray-900 rounded-lg border border-gray-800 p-3">
              <div className="text-sm text-gray-200 break-words">{g.condition}</div>
              <div className="text-xs mt-1 flex flex-wrap gap-x-3 gap-y-0.5">
                <span className={st.color}>{st.text}</span>
                <span className="text-gray-500">{g.verdicts}/{g.max_turns} lần chấm chưa đạt</span>
                {g.channel && <span className="text-gray-500">#{g.channel}</span>}
                {(g.judge_in || g.judge_out) ? (
                  <span className="text-gray-500">judge {Number(g.judge_in || 0).toLocaleString()} / {Number(g.judge_out || 0).toLocaleString()} token</span>
                ) : null}
                {g.task_id && <span className="text-gray-500">Chờ bạn: {g.task_id}</span>}
              </div>
              {g.last_reason && (
                <div className="text-xs text-gray-500 mt-1 line-clamp-2">{g.last_reason}</div>
              )}
            </div>
          )
        })}
      </div>
    </>
  )
}
