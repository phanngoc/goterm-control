import { lazy, Suspense, useCallback, useEffect, useMemo, useState } from 'react'
import type { AgentPlugins, Channel, HubPlugin, HubSetting, PluginSkill, PluginStatus } from './types'

type Call = (method: string, params?: any) => Promise<any>

// Monaco is heavy; the file browser loads only when a plugin is opened.
const PluginFiles = lazy(() => import('./PluginFiles'))
// Skills are read and edited where they live: inside their plugin.
const SkillModal = lazy(() => import('./SkillModal'))

// The plugins hub.
//
// Every row is computed by the same plugins.Load a turn calls, so the status
// and the reason on screen are what the agent is acting under — "why is that
// plugin not doing anything" is answered by looking, not by reading logs.
// Everything here takes effect on the agent's next turn, with no restart.
//
// Laid out by agent, like the skills hub: the question people bring is "what
// can this one do", and copying a plugin across is a control on the row.

export const STATUS_STYLE: Record<PluginStatus, string> = {
  active: 'ring-emerald-500/30 bg-emerald-500/10 text-emerald-300',
  pending: 'ring-amber-500/30 bg-amber-500/10 text-amber-300',
  disabled: 'ring-gray-700 text-gray-500',
  broken: 'ring-red-500/30 bg-red-500/10 text-red-300',
  elsewhere: 'ring-gray-700 text-gray-500',
  available: 'ring-gray-700 text-gray-500',
}

export const STATUS_LABEL: Record<PluginStatus, string> = {
  active: 'đang chạy',
  pending: 'đang chờ',
  disabled: 'đã tắt',
  broken: 'hỏng',
  elsewhere: 'ngoài phạm vi',
  available: 'trong thư viện',
}

const SCOPE_TITLE: Record<HubPlugin['scope'], string> = {
  agent: 'Plugin của chính agent này',
  installed: 'Cài từ nguồn ngoài — code của người khác',
  project: 'Đi kèm một repo — code của người khác',
}

export function Chip({ children, title, tone = 'gray' }: { children: React.ReactNode; title?: string; tone?: 'gray' | 'sky' | 'amber' }) {
  const tones = {
    gray: 'ring-gray-700 text-gray-400',
    sky: 'ring-indigo-500/30 bg-indigo-500/10 text-indigo-300',
    amber: 'ring-amber-500/30 bg-amber-500/10 text-amber-300',
  }
  return (
    <span title={title} className={`text-[11px] px-1.5 py-0.5 rounded ring-1 ${tones[tone]}`}>{children}</span>
  )
}

// What a plugin brings, as chips. A bare skill brings itself and nothing else,
// so it gets no chips: the kind badge already says so.
export function Contributions({ p }: { p: Pick<HubPlugin, 'kind' | 'commands' | 'mcp' | 'hooks' | 'prompt' | 'provides' | 'injects'> }) {
  if (p.kind === 'skill') return null
  const items: [string, string | undefined][] = []
  // Skills are listed under the row, so a chip for them would say it twice.
  if (p.commands?.length) items.push([`${p.commands.length} lệnh`, p.commands.join(', ')])
  if (p.mcp?.length) items.push([`${p.mcp.length} MCP`, p.mcp.join(', ')])
  if (p.hooks?.length) items.push([`${p.hooks.length} hook`, p.hooks.join('\n')])
  if (p.prompt) items.push(['prompt', p.prompt])
  if (items.length === 0 && !p.provides?.length && !p.injects?.length) return null
  return (
    <div className="mt-1 flex flex-wrap gap-1">
      {items.map(([label, title]) => <Chip key={label} title={title} tone="sky">{label}</Chip>)}
      {p.provides?.map(c => <Chip key={'p' + c} title="Năng lực plugin này cung cấp cho plugin khác">cung cấp {c}</Chip>)}
      {p.injects?.map(c => <Chip key={'i' + c} title="Cần từ plugin khác (? = không bắt buộc)">cần {c}</Chip>)}
    </div>
  )
}

// SettingsForm edits a plugin's config against its schema. Only fields the
// person touched are sent; a secret is never shown, only whether it is set.
export function SettingsForm({ settings, onSave, busy }: {
  settings: HubSetting[]; busy: boolean
  /** false (or a promise of it): not saved — the draft stays, so nothing typed is lost. */
  onSave: (values: Record<string, string>) => void | boolean | Promise<boolean | void>
}) {
  const [draft, setDraft] = useState<Record<string, string>>({})
  const changed = Object.keys(draft).length > 0
  const set = (key: string, v: string) => setDraft(d => ({ ...d, [key]: v }))

  return (
    <div className="mt-2 rounded bg-gray-950/60 ring-1 ring-gray-800 p-2 space-y-2" onClick={e => e.stopPropagation()}>
      {settings.map(s => {
        const value = draft[s.key] ?? (s.secret ? '' : s.value ?? '')
        const placeholder = s.secret
          ? (s.set ? '•••• đã đặt — nhập để thay' : (s.env ? `chưa đặt — hoặc lấy từ $${s.env}` : 'chưa đặt'))
          : (s.default ? `mặc định: ${s.default}` : s.env ? `hoặc lấy từ $${s.env}` : '')
        return (
          <label key={s.key} className="block">
            <div className="flex items-baseline gap-2">
              <span className="text-xs text-gray-200 font-mono">{s.key}</span>
              {s.required && <span className="text-[11px] text-amber-300">bắt buộc</span>}
              {s.secret && <span className="text-[11px] text-gray-500">bí mật</span>}
              <span className="ml-auto text-[11px] text-gray-600 font-mono" title="Tên biến mà code của plugin đọc">${s.var}</span>
            </div>
            {s.description && <div className="text-[12px] text-gray-500">{s.description}</div>}
            <div className="mt-1 flex gap-1.5">
              {s.enum?.length ? (
                <select
                  value={value}
                  onChange={e => set(s.key, e.target.value)}
                  className="flex-1 px-2 py-1 text-xs bg-gray-900 rounded ring-1 ring-gray-800 text-gray-200 outline-none"
                >
                  <option value="">{s.default ? `(mặc định: ${s.default})` : '(chưa chọn)'}</option>
                  {s.enum.map(v => <option key={v} value={v}>{v}</option>)}
                </select>
              ) : (
                <input
                  type={s.secret ? 'password' : 'text'}
                  value={value}
                  placeholder={placeholder}
                  autoComplete="off"
                  onChange={e => set(s.key, e.target.value)}
                  className="flex-1 px-2 py-1 text-xs bg-gray-900 rounded ring-1 ring-gray-800 focus:ring-gray-600 text-gray-200 outline-none font-mono"
                />
              )}
              {s.configured && draft[s.key] !== '' && (
                <button
                  type="button"
                  onClick={() => set(s.key, '')}
                  title="Xoá giá trị đã đặt — dùng lại mặc định hoặc biến môi trường"
                  className="px-1.5 text-[12px] rounded ring-1 ring-gray-800 text-gray-500 hover:text-red-300"
                >
                  xoá
                </button>
              )}
            </div>
          </label>
        )
      })}
      <div className="flex items-center gap-2 pt-1">
        <button
          disabled={!changed || busy}
          onClick={async () => { const sent = draft; if (await onSave(sent) !== false) setDraft(d => (d === sent ? {} : d)) }}
          className="px-2.5 py-1 text-xs rounded bg-gray-100 text-gray-900 font-medium hover:bg-white disabled:opacity-40"
        >
          Lưu
        </button>
        {changed && (
          <button onClick={() => setDraft({})} className="text-xs text-gray-500 hover:text-gray-300">huỷ</button>
        )}
      </div>
    </div>
  )
}

// SkillList is a plugin's skills, each opening its SKILL.md to read or edit.
// Most plugins carry exactly one, named like the plugin: then the row already
// says the name, and only the description and marks are worth a line.
function SkillList({ skills, plugin, onOpen }: {
  skills: PluginSkill[]; plugin: string; onOpen: (name: string) => void
}) {
  return (
    <ul className="mt-1 space-y-0.5">
      {skills.map(s => (
        <li key={s.name}>
          <button
            onClick={() => onOpen(s.name)}
            title="Đọc hoặc sửa SKILL.md — có hiệu lực ở lượt kế tiếp"
            className="group w-full text-left rounded px-1.5 py-1 -mx-1.5 hover:bg-gray-800/50"
          >
            <span className="flex items-baseline gap-1.5">
              <span className="text-[11px] text-indigo-400/80">skill</span>
              {s.name !== plugin && <span className="text-xs text-gray-200 group-hover:text-indigo-300">{s.name}</span>}
              {s.edited && (
                <span
                  title="Bản của agent này đã khác bản gốc — nó học được điều gì đó các con khác chưa có"
                  className="text-[11px] px-1 rounded ring-1 ring-amber-500/30 bg-amber-500/10 text-amber-300"
                >
                  đã sửa
                </span>
              )}
              <span className="text-[11px] text-indigo-300/0 group-hover:text-indigo-300/80">đọc / sửa</span>
            </span>
            {s.description && (
              <span className="block text-[12px] text-gray-500 leading-snug line-clamp-2">{s.description}</span>
            )}
          </button>
        </li>
      ))}
    </ul>
  )
}

// Scope: where a plugin is loaded. Global plugins ride along on every turn of
// the agent, whatever the room; a toolkit is attention, so the film kit in a
// trading room is a cost on every one of its turns. Pinning one to projects
// keeps it out of the rest. (A plugin in a project's own repo is per project
// already — it is listed under that project.)
function ScopeEditor({ p, agent, projects, busy, act, onDone }: {
  p: HubPlugin; agent: string; projects: Channel[]; busy: boolean
  act: (method: string, params: any) => Promise<void>
  onDone: () => void
}) {
  const [picked, setPicked] = useState<string[]>(() => (p.only ?? []).map(o => o.channel_id ?? '').filter(Boolean))
  const toggle = (id: string) => setPicked(l => l.includes(id) ? l.filter(x => x !== id) : [...l, id])
  const save = async (ids: string[]) => {
    await act('plugins.set', { agent_id: agent, name: p.name, projects: ids })
    onDone()
  }
  return (
    <div className="mt-1.5 rounded ring-1 ring-gray-800 bg-gray-950/50 p-2 text-[12px]">
      <div className="text-gray-400 mb-1">Chỉ nạp khi agent làm việc trong:</div>
      {projects.length === 0 && <div className="text-gray-600">chưa có dự án nào có thư mục</div>}
      <div className="flex flex-wrap gap-x-3 gap-y-1">
        {projects.map(c => (
          <label key={c.id} className="flex items-center gap-1 text-gray-300">
            <input type="checkbox" checked={picked.includes(c.id)} onChange={() => toggle(c.id)} />
            #{c.name}
          </label>
        ))}
      </div>
      <div className="mt-2 flex gap-1.5">
        <button disabled={busy || picked.length === 0} onClick={() => save(picked)}
          className="px-1.5 py-0.5 rounded ring-1 ring-indigo-500/40 text-indigo-300 disabled:opacity-40">chỉ các dự án đã chọn</button>
        <button disabled={busy} onClick={() => save([])}
          className="px-1.5 py-0.5 rounded ring-1 ring-gray-800 text-gray-400 hover:text-gray-200">global (mọi nơi)</button>
        <button onClick={onDone} className="ml-auto px-1.5 py-0.5 text-gray-500 hover:text-gray-300">đóng</button>
      </div>
    </div>
  )
}

function PluginRow({ p, agent, peers, projects, busy, act, onBrowse, onSkill }: {
  p: HubPlugin; agent: string; peers: string[]; projects: Channel[]; busy: boolean
  act: (method: string, params: any, confirmText?: string) => Promise<void>
  onBrowse: () => void
  onSkill: (name: string) => void
}) {
  const [open, setOpen] = useState(false)
  const [scoping, setScoping] = useState(false)
  const enabled = p.status !== 'disabled'
  const removable = p.kind === 'plugin' && p.scope !== 'project'
  const base = { agent_id: agent, name: p.name }

  return (
    <li className="border-b border-gray-800/60 last:border-0 py-2">
      <div className="flex items-baseline gap-2 flex-wrap">
        <button
          onClick={() => setOpen(o => !o)}
          className="text-sm text-gray-100 hover:text-indigo-300 text-left"
          title="Xem chi tiết"
        >
          {p.name}
        </button>
        <span className={`text-[11px] px-1.5 py-0.5 rounded ring-1 ${STATUS_STYLE[p.status]}`}>{STATUS_LABEL[p.status]}</span>
        {p.kind === 'skill' && <Chip title="Một thư mục skill trơn — cũng là plugin, chỉ đóng góp chính skill đó">skill</Chip>}
        {p.scope !== 'agent' && <Chip title={SCOPE_TITLE[p.scope]} tone="amber">{p.scope === 'installed' ? 'cài ngoài' : 'repo'}</Chip>}
        {!p.project && (p.only?.length
          ? <Chip tone="sky" title="Chỉ nạp cho lượt chạy trong các dự án này">chỉ {p.only.map(o => '#' + o.name).join(', ')}</Chip>
          : <Chip title="Nạp ở mọi lượt của agent, trong mọi channel">global</Chip>)}
        {p.version && <span className="text-[11px] text-gray-600 font-mono">v{p.version}</span>}

        <div className="ml-auto flex items-center gap-1.5">
          {!p.project && (
            <button
              onClick={() => setScoping(s => !s)}
              title="Plugin này nạp ở đâu: mọi nơi, hay chỉ trong vài dự án"
              className="px-1.5 py-0.5 text-[12px] rounded ring-1 ring-gray-800 text-gray-400 hover:text-indigo-300 hover:ring-indigo-500/40"
            >
              phạm vi
            </button>
          )}
          <button
            onClick={onBrowse}
            title="Xem plugin gồm những file gì và đọc nội dung từng file"
            className="px-1.5 py-0.5 text-[12px] rounded ring-1 ring-gray-800 text-gray-400 hover:text-indigo-300 hover:ring-indigo-500/40"
          >
            file
          </button>
          {p.needs_trust && (
            <button
              disabled={busy}
              onClick={() => act('plugins.set', { ...base, trusted: !p.trusted },
                p.trusted ? undefined
                  : `Tin cậy "${p.name}" trên ${agent}?\n\nLệnh, biến môi trường, MCP server và hook của nó sẽ chạy ở mọi lượt kế tiếp của agent${p.hooks?.length ? ' — hook chạy trước MỌI lần agent gọi tool khớp' : ''}. Đây là code của người khác — hãy bấm "file" để đọc nó trước.\n\n${p.dir}`)}
              className={`px-1.5 py-0.5 text-[12px] rounded ring-1 ${p.trusted
                ? 'ring-gray-800 text-gray-500 hover:text-amber-300'
                : 'ring-amber-500/40 text-amber-300 hover:bg-amber-500/10'}`}
            >
              {p.trusted ? 'bỏ tin cậy' : 'tin cậy'}
            </button>
          )}
          <button
            disabled={busy || p.status === 'broken'}
            onClick={() => act('plugins.set', { ...base, enabled: !enabled })}
            title={enabled ? 'Tắt — agent không thấy plugin này từ lượt sau' : 'Bật lại'}
            className={`px-1.5 py-0.5 text-[12px] rounded ring-1 ring-gray-800 ${enabled ? 'text-gray-400 hover:text-gray-200' : 'text-emerald-300'}`}
          >
            {enabled ? 'tắt' : 'bật'}
          </button>
        </div>
      </div>

      {scoping && <ScopeEditor p={p} agent={agent} projects={projects} busy={busy} act={act} onDone={() => setScoping(false)} />}

      {p.description && !(p.skills?.length === 1 && p.skills[0].name === p.name && p.skills[0].description === p.description) && (
        <p className="mt-0.5 text-xs text-gray-500 leading-snug">{p.description}</p>
      )}
      {p.skills?.length ? <SkillList skills={p.skills} plugin={p.name} onOpen={onSkill} /> : null}

      {p.status !== 'active' && p.status !== 'disabled' && p.reasons?.map(r => (
        <p key={r} className={`mt-0.5 text-[12px] ${p.status === 'broken' ? 'text-red-300' : 'text-amber-300'}`}>• {r}</p>
      ))}
      {p.untrusted && (
        <p className="mt-0.5 text-[12px] text-amber-300/80">
          • chưa tin cậy: skill và prompt đã dùng được; lệnh, env và MCP đang tắt
        </p>
      )}

      <Contributions p={p} />

      {open && (
        <div className="mt-2 space-y-1.5">
          <p className="text-[11px] text-gray-600 font-mono break-all">{p.dir}</p>
          {p.source && (
            <p className="text-[12px] text-gray-500">
              nguồn: <span className="font-mono text-gray-400 break-all">{p.source.url}</span>
              {p.source.ref && <> @ <span className="font-mono">{p.source.ref}</span></>}
              {p.source.path && <> / <span className="font-mono">{p.source.path}</span></>}
              {p.source.commit && <> · <span className="font-mono">{p.source.commit.slice(0, 12)}</span></>}
            </p>
          )}
          {p.commands?.length ? <p className="text-[12px] text-gray-500">lệnh: <span className="font-mono text-gray-400">{p.commands.join(' ')}</span></p> : null}
          {p.mcp?.length ? <p className="text-[12px] text-gray-500">MCP: <span className="font-mono text-gray-400">{p.mcp.join(', ')}</span></p> : null}
          {p.hooks?.length ? (
            <p className="text-[12px] text-gray-500" title="Chạy quanh mỗi lần agent gọi tool khớp">
              hook: <span className="font-mono text-gray-400">{p.hooks.join(' · ')}</span>
            </p>
          ) : null}
          {p.prompt && <pre className="text-[12px] text-gray-400 whitespace-pre-wrap bg-gray-950/60 rounded p-2 ring-1 ring-gray-800">{p.prompt}</pre>}

          {p.settings?.length ? (
            <SettingsForm
              settings={p.settings}
              busy={busy}
              onSave={values => act('plugins.config', { ...base, values })}
            />
          ) : null}

          <div className="flex items-center gap-1.5 pt-1">
            {p.source && (
              <button
                disabled={busy}
                onClick={() => act('plugins.update', base,
                  `Cập nhật "${p.name}" từ ${p.source!.url}?\n\nCode mới sẽ ở trạng thái chưa tin cậy cho tới khi bạn tin cậy lại.`)}
                className="px-1.5 py-0.5 text-[12px] rounded ring-1 ring-gray-800 text-gray-400 hover:text-indigo-300"
              >
                cập nhật
              </button>
            )}
            {removable && peers.length > 0 && (
              <select
                value=""
                disabled={busy}
                onChange={e => {
                  const to = e.target.value
                  if (to) act('plugins.copy', { from: agent, agent_id: to, name: p.name },
                    `Chép "${p.name}" của ${agent} sang ${to}?\n\nBản hiện có trên ${to} (nếu có) sẽ bị thay, và ${to} phải tin cậy lại.`)
                }}
                className="px-1.5 py-0.5 text-[12px] bg-gray-950 rounded ring-1 ring-gray-800 text-gray-400 outline-none"
              >
                <option value="">chép sang…</option>
                {peers.map(a => <option key={a} value={a}>{a}</option>)}
              </select>
            )}
            {removable && (
              <button
                disabled={busy}
                onClick={() => act('plugins.uninstall', base,
                  `Gỡ "${p.name}" khỏi ${agent}?\n\nThư mục và các cấu hình của nó sẽ bị xoá.`)}
                className="ml-auto px-1.5 py-0.5 text-[12px] rounded ring-1 ring-gray-800 text-gray-500 hover:text-red-300 hover:ring-red-500/40"
              >
                gỡ
              </button>
            )}
          </div>
        </div>
      )}
    </li>
  )
}

// InstallBar fetches a plugin from a git URL (or a folder on this machine)
// into one agent. Untrusted by default: trusting is a separate, deliberate
// click once someone has read what arrived.
function InstallBar({ agents, busy, onInstall }: {
  agents: string[]; busy: boolean
  onInstall: (params: Record<string, any>) => Promise<void>
}) {
  const [agent, setAgent] = useState('')
  const [url, setUrl] = useState('')
  const [ref, setRef] = useState('')
  const [path, setPath] = useState('')
  const [more, setMore] = useState(false)
  const target = agent || agents[0] || ''

  const submit = async () => {
    if (!url.trim() || !target) return
    await onInstall({ agent_id: target, url: url.trim(), ref: ref.trim(), path: path.trim() })
    setUrl(''); setRef(''); setPath('')
  }

  return (
    <div className="mb-4 max-w-3xl rounded-lg ring-1 ring-gray-800 bg-gray-900/40 p-3">
      <div className="flex flex-wrap gap-2 items-center">
        <span className="text-xs text-gray-400">Cài plugin</span>
        <input
          value={url}
          onChange={e => setUrl(e.target.value)}
          onKeyDown={e => { if (e.key === 'Enter') submit() }}
          placeholder="https://github.com/owner/repo.git — hoặc một thư mục trên máy"
          className="flex-1 min-w-[16rem] px-2 py-1 text-xs bg-gray-950 rounded ring-1 ring-gray-800 focus:ring-gray-600 text-gray-200 outline-none font-mono"
        />
        <select
          value={target}
          onChange={e => setAgent(e.target.value)}
          className="px-2 py-1 text-xs bg-gray-950 rounded ring-1 ring-gray-800 text-gray-300 outline-none"
        >
          {agents.map(a => <option key={a} value={a}>{a}</option>)}
        </select>
        <button onClick={() => setMore(m => !m)} className="text-[12px] text-gray-500 hover:text-gray-300">
          {more ? 'bớt' : 'tuỳ chọn'}
        </button>
        <button
          disabled={busy || !url.trim() || !target}
          onClick={submit}
          className="px-2.5 py-1 text-xs rounded bg-gray-100 text-gray-900 font-medium hover:bg-white disabled:opacity-40"
        >
          {busy ? 'Đang cài…' : 'Cài'}
        </button>
      </div>
      {more && (
        <div className="mt-2 flex flex-wrap gap-2">
          <input value={ref} onChange={e => setRef(e.target.value)} placeholder="branch / tag"
            className="w-40 px-2 py-1 text-xs bg-gray-950 rounded ring-1 ring-gray-800 text-gray-200 outline-none font-mono" />
          <input value={path} onChange={e => setPath(e.target.value)} placeholder="thư mục con trong repo, vd plugins/forge"
            className="flex-1 min-w-[14rem] px-2 py-1 text-xs bg-gray-950 rounded ring-1 ring-gray-800 text-gray-200 outline-none font-mono" />
        </div>
      )}
      <p className="mt-1.5 text-[12px] text-gray-600">
        Cài xong ở trạng thái <span className="text-amber-300">chưa tin cậy</span>: skill và prompt dùng được ngay,
        lệnh và MCP chỉ chạy sau khi bạn bấm <em>tin cậy</em>.
      </p>
    </div>
  )
}

type Filter = 'all' | 'plugin' | 'skill' | 'attention'

export default function PluginsPane({ call }: { call: Call }) {
  const [rows, setRows] = useState<AgentPlugins[]>([])
  const [err, setErr] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [filter, setFilter] = useState<Filter>('all')
  // Which plugin's files are open in the browser.
  const [browsing, setBrowsing] = useState<{ agent: string; name: string } | null>(null)
  // Which skill's SKILL.md is open.
  const [skill, setSkill] = useState<{ agent: string; name: string } | null>(null)

  const [projects, setProjects] = useState<Channel[]>([])
  useEffect(() => {
    call('channels.list').then((l: Channel[]) => setProjects((l || []).filter(c => c.workspace))).catch(() => {})
  }, [call])

  const load = useCallback(async () => {
    try {
      setRows((await call('plugins.list')) || [])
      setErr(null)
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
  }, [call])

  useEffect(() => { load() }, [load])

  const act = useCallback(async (method: string, params: any, confirmText?: string) => {
    if (confirmText && !confirm(confirmText)) return
    setBusy(true)
    try {
      await call(method, params)
      setErr(null)
      await load()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }, [call, load])

  const agentIDs = rows.map(r => r.agent_id)
  const shown = useMemo(() => (list: HubPlugin[]) => list.filter(p => {
    switch (filter) {
      case 'plugin': return p.kind === 'plugin'
      case 'skill': return (p.skills?.length ?? 0) > 0
      case 'attention': return p.status === 'pending' || p.status === 'broken' || p.untrusted
      default: return true
    }
  }), [filter])

  const attention = rows.reduce((n, r) =>
    n + r.plugins.filter(p => p.status === 'pending' || p.status === 'broken' || p.untrusted).length, 0)

  return (
    <div className="h-full overflow-y-auto p-4">
      <div className="mb-4 max-w-2xl">
        <h2 className="text-sm text-gray-200 font-medium">Plugins</h2>
        <p className="mt-1 text-xs text-gray-500 leading-relaxed">
          Mọi thứ agent làm được ngoài công cụ có sẵn của CLI đều là plugin: lệnh, MCP server, hook, cấu hình,
          prompt — và skill. Bấm vào một skill để đọc hoặc sửa; mỗi agent giữ bản riêng, dấu{' '}
          <span className="text-amber-300">đã sửa</span> là chỗ nó tự học khác bản gốc. Plugin thiếu thứ gì thì ở trạng thái <span className="text-amber-300">đang chờ</span>{' '}
          kèm lý do, và tự chạy khi thứ đó có.
        </p>
        <p className="mt-1 text-xs text-gray-600">Mọi thay đổi có hiệu lực ở lượt kế tiếp của agent, không cần restart.</p>
      </div>

      <InstallBar agents={agentIDs} busy={busy} onInstall={params => act('plugins.install', params)} />

      <div className="mb-3 flex items-center gap-1.5">
        {([['all', 'tất cả'], ['plugin', 'plugin'], ['skill', 'skill'], ['attention', `cần xem${attention ? ` (${attention})` : ''}`]] as [Filter, string][]).map(([k, label]) => (
          <button
            key={k}
            onClick={() => setFilter(k)}
            className={`px-2 py-0.5 text-[12px] rounded ring-1 ${filter === k
              ? 'ring-indigo-500/40 bg-indigo-500/10 text-indigo-300'
              : 'ring-gray-800 text-gray-500 hover:text-gray-300'}`}
          >
            {label}
          </button>
        ))}
      </div>

      {err && <div className="mb-3 text-xs text-red-300 bg-red-500/10 ring-1 ring-red-500/30 rounded p-2 whitespace-pre-wrap">{err}</div>}

      <div className="grid grid-cols-1 lg:grid-cols-3 gap-4">
        {rows.map(r => {
          const list = shown(r.plugins)
          return (
            <section key={r.agent_id} className="rounded-lg ring-1 ring-gray-800 bg-gray-900/40 p-3">
              <header className="flex items-baseline gap-2 pb-2 border-b border-gray-800">
                <span className="font-mono text-sm text-gray-100">{r.agent_id}</span>
                {r.provider && <span className="text-[12px] text-gray-500">{r.provider}</span>}
                <span className={`ml-auto text-[11px] px-1.5 py-0.5 rounded ring-1 ${r.online
                  ? 'ring-emerald-500/30 bg-emerald-500/10 text-emerald-300'
                  : 'ring-gray-700 text-gray-500'}`}>
                  {r.online ? 'online' : 'offline'}
                </span>
              </header>
              {r.error ? (
                <p className="pt-2 text-xs text-red-300">{r.error}</p>
              ) : (
                <>
                  <ul className="pt-1">
                    {list.filter(p => !p.project).length === 0 && <li className="py-3 text-xs text-gray-600">không có gì ở đây</li>}
                    {list.filter(p => !p.project).map(p => (
                      <PluginRow
                        key={p.name} p={p} agent={r.agent_id} busy={busy} act={act} projects={projects}
                        onBrowse={() => setBrowsing({ agent: r.agent_id, name: p.name })}
                        onSkill={name => setSkill({ agent: r.agent_id, name })}
                        peers={agentIDs.filter(a => a !== r.agent_id)}
                      />
                    ))}
                  </ul>
                  {/* A project's own plugins: they come with its repo and load
                      only for turns inside it, so they are grouped by project.
                      Their files are the project's — opened in its editor. */}
                  {[...new Set(list.filter(p => p.project).map(p => p.project!.dir))].map(dir => {
                    const group = list.filter(p => p.project?.dir === dir)
                    const ref = group[0].project!
                    const openFiles = () => ref.channel_id && window.open(`/app/files/${encodeURIComponent(ref.channel_id)}`, '_blank', 'noopener')
                    return (
                      <div key={dir} className="pt-2 mt-1 border-t border-gray-800">
                        <div className="text-[11px] uppercase tracking-wider text-gray-600" title={dir}>
                          đi kèm dự án #{ref.name} — chỉ nạp trong dự án này
                        </div>
                        <ul>
                          {group.map(p => (
                            <PluginRow
                              key={dir + p.name} p={p} agent={r.agent_id} busy={busy} act={act} projects={projects}
                              onBrowse={openFiles} onSkill={openFiles}
                              peers={[]}
                            />
                          ))}
                        </ul>
                      </div>
                    )
                  })}
                </>
              )}
              {(r.missing?.length ?? 0) > 0 && (
                <div className="pt-2 mt-1 border-t border-gray-800">
                  <div className="text-[11px] uppercase tracking-wider text-gray-600 mb-1">mặc định chưa có</div>
                  <div className="flex flex-wrap gap-1.5">
                    {r.missing!.map(n => (
                      <button
                        key={n}
                        disabled={busy}
                        onClick={() => act('skills.install', { agent_id: r.agent_id, name: n })}
                        title="Cài lại plugin mặc định đi kèm"
                        className="px-1.5 py-0.5 text-[12px] rounded ring-1 ring-gray-800 text-gray-400 hover:text-indigo-300 hover:ring-indigo-500/40"
                      >
                        + {n}
                      </button>
                    ))}
                  </div>
                </div>
              )}
              {r.warnings?.map(w => <p key={w} className="pt-1 text-[12px] text-amber-300/80">⚠ {w}</p>)}
            </section>
          )
        })}
      </div>

      {skill && (
        <Suspense fallback={null}>
          <SkillModal call={call} agent={skill.agent} name={skill.name} onClose={() => setSkill(null)} onSaved={load} />
        </Suspense>
      )}

      {browsing && (
        <Suspense fallback={<div className="fixed inset-0 z-50 bg-black/70 flex items-center justify-center text-sm text-gray-400">Đang mở…</div>}>
          <PluginFiles call={call} agent={browsing.agent} name={browsing.name} onClose={() => setBrowsing(null)} />
        </Suspense>
      )}
    </div>
  )
}
