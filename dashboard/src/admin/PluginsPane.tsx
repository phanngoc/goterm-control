import { lazy, Suspense, useCallback, useEffect, useMemo, useState } from 'react'
import type {
  AgentPlugins, HubPlugin, HubSetting, LibraryAgentStatus, LibraryCopy, LibraryPlugin, LibraryTier,
  LibraryUse, PluginLibrary, PluginSkill, PluginStatus,
} from './types'

type Call = (method: string, params?: any) => Promise<any>
// One RPC, or several run in turn (install into every agent, update every copy).
type Act = (calls: [string, any] | [string, any][], confirmText?: string) => Promise<void>

// Monaco is heavy; the file browser loads only when a plugin is opened.
const PluginFiles = lazy(() => import('./PluginFiles'))
// Skills are read and edited where they live: inside their plugin.
const SkillModal = lazy(() => import('./SkillModal'))

// The plugins page.
//
// Two views of the same machine. The library — the default — is laid out by
// plugin: once plugins go with projects, the question people bring is "what
// is there, which projects use it, whose copy has drifted"
// (plans/plugin-theo-du-an.md §4.2). "Theo agent" is the old layout, kept for
// debugging: what one agent's standing kit holds.
//
// Every status on either view is computed by the same plugins.Load a turn
// calls, so what the page says is what the agent is acting under. Everything
// here takes effect on the agent's next turn, with no restart.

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

// "Khác bản đi kèm" rather than "the agent learned something": a copy is
// never overwritten, so when what ships changes, every agent's copy differs
// from it without anybody having touched it.
const EDITED_TITLE = 'Bản của agent này khác bản đi kèm bomclaw: agent đã tự sửa, hoặc bản đi kèm đã đổi sau khi agent nhận bản sao (bản sao không bao giờ bị ghi đè)'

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
                  title={EDITED_TITLE}
                  className="text-[11px] px-1 rounded ring-1 ring-amber-500/30 bg-amber-500/10 text-amber-300"
                >
                  khác bản gốc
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

// InstallBar fetches a plugin from a git URL (or a folder on this machine)
// into one agent, or into every agent in turn. Untrusted by default: trusting
// is a separate, deliberate click once someone has read what arrived.
function InstallBar({ agents, busy, act }: { agents: string[]; busy: boolean; act: Act }) {
  const [target, setTarget] = useState('*')
  const [url, setUrl] = useState('')
  const [ref, setRef] = useState('')
  const [path, setPath] = useState('')
  const [more, setMore] = useState(false)

  const submit = async () => {
    if (!url.trim() || agents.length === 0) return
    const to = target === '*' ? agents : [target]
    await act(to.map(a => ['plugins.install', { agent_id: a, url: url.trim(), ref: ref.trim(), path: path.trim() }] as [string, any]))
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
          aria-label="Cài cho agent"
          value={target}
          onChange={e => setTarget(e.target.value)}
          className="px-2 py-1 text-xs bg-gray-950 rounded ring-1 ring-gray-800 text-gray-300 outline-none"
        >
          <option value="*">mọi agent</option>
          {agents.map(a => <option key={a} value={a}>{a}</option>)}
        </select>
        <button onClick={() => setMore(m => !m)} className="text-[12px] text-gray-500 hover:text-gray-300">
          {more ? 'bớt' : 'tuỳ chọn'}
        </button>
        <button
          disabled={busy || !url.trim() || agents.length === 0}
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
        lệnh và MCP chỉ chạy sau khi bạn bấm <em>tin cậy</em>. Cài vào thư viện là chưa nạp ở đâu: dự án bật nó trong
        nút <em>Plugins</em> của dự án (bomclaw.json).
      </p>
    </div>
  )
}

const BTN = 'px-1.5 py-0.5 text-[12px] rounded ring-1 ring-gray-800 text-gray-400 hover:text-indigo-300 hover:ring-indigo-500/40 disabled:opacity-40'

// ── Library: by plugin ─────────────────────────────────────────────────────

const TIER: Record<LibraryTier, { title: string; hint: string }> = {
  core: { title: 'Core', hint: 'nạp ở mọi lượt, trong mọi phòng' },
  library: { title: 'Thư viện', hint: 'có trên máy; nạp ở dự án bật nó trong bomclaw.json' },
  project: { title: 'Trong repo dự án', hint: 'đi kèm code của một dự án; chỉ nạp trong dự án đó' },
}

const USE_LABEL: Record<LibraryUse['how'], string> = {
  repo: 'trong repo',
  declared: 'bomclaw.json',
  pinned: 'ghim cũ',
}

const USE_TITLE: Record<LibraryUse['how'], string> = {
  repo: 'Repo của dự án mang theo plugin này: có mặt là dùng',
  declared: 'Dự án bật plugin này trong "plugins" của bomclaw.json',
  pinned: 'Ghim theo đường dẫn trong plugins.yaml của một agent (cách cũ, trước bomclaw.json)',
}

const letter = (v?: number) => (v ? String.fromCharCode(64 + v) : '?')

// safeURL drops the userinfo of a URL — https://user:token@host/… is how a
// private repo is often installed, and this page ends up in screenshots.
export function safeURL(url: string) {
  return url.replace(/^([a-z][a-z0-9+.-]*:\/\/)[^@/]*@/i, '$1')
}

function shortURL(url: string) {
  return safeURL(url).replace(/^[a-z][a-z0-9+.-]*:\/\//i, '').replace(/^git@([^:]+):/, '$1/').replace(/\.git$/, '')
}

// isGitURL: a remote, as opposed to a folder on this machine (also a source,
// and so is file://).
const isGitURL = (url: string) => !/^file:/i.test(url) && (/^[a-z][a-z0-9+.-]*:\/\//i.test(url) || /^[^/\s]+@[^:/\s]+:/.test(url))
const folderOf = (url: string) => url.replace(/^file:\/\//i, '')

// BUNDLED_BACK: what removing a bundled plugin really does.
const BUNDLED_BACK = 'Plugin đi kèm bomclaw: gateway cài lại bản gốc ở lần khởi động tới (mất cấu hình và tin cậy). Muốn một dự án không nạp nó, bỏ nó khỏi "plugins" trong bomclaw.json của dự án.'

// repoPath: a file of a project's repo, as the Files page opens it.
function repoPath(c: LibraryCopy, file?: string) {
  const ch = c.project?.channel_id
  if (!ch) return
  const root = (c.project?.dir ?? '').replace(/\/$/, '')
  const at = file ?? c.dir + '/' + (c.kind === 'skill' ? 'SKILL.md' : 'plugin.yaml')
  const rel = root && at.startsWith(root + '/') ? at.slice(root.length + 1) : ''
  window.open(`/app/files/${encodeURIComponent(ch)}${rel ? '/' + rel.split('/').map(encodeURIComponent).join('/') + '?code=1' : ''}`, '_blank', 'noopener')
}

// Where a plugin came from, as one phrase.
function originOf(p: LibraryPlugin): { label: string; title?: string } {
  const c = p.copies[0]
  if (!c) {
    if (p.bundled) return { label: 'đi kèm bomclaw · không agent nào giữ', title: 'Mọi agent đã gỡ nó; gateway cài lại bản gốc ở lần khởi động tới' }
    const d = p.used_in.find(u => u.source)
    return d
      ? { label: `chưa cài · ${safeURL(d.source!)}${d.ref ? '@' + d.ref : ''}`, title: 'Dự án khai báo nguồn này; máy chưa có bản nào' }
      : { label: 'chưa có trên máy', title: 'Dự án khai báo tên này; không agent nào có plugin tên này' }
  }
  const src = p.copies.find(x => x.source)?.source
  if (src) {
    return {
      label: isGitURL(src.url) ? `git ${shortURL(src.url)}${src.ref ? '@' + src.ref : ''}` : `thư mục ${folderOf(src.url)}`,
      title: `${safeURL(src.url)}${src.path ? ' / ' + src.path : ''}${src.commit ? ' · ' + src.commit.slice(0, 12) : ''}`,
    }
  }
  if (p.tier === 'project') {
    const names = p.copies.map(x => '#' + (x.project?.name ?? '?'))
    return { label: `repo ${names.join(', ')}`, title: p.copies.map(x => x.dir).join('\n') }
  }
  if (p.bundled) return { label: 'đi kèm bomclaw', title: 'Bản gốc nằm trong binary; mỗi agent giữ một bản sao của riêng nó' }
  return { label: 'agent tự viết', title: 'Plugin do agent viết trong workspace của nó' }
}

function dotOf(s: LibraryAgentStatus): [string, string] {
  if (!s.status) return ['ring-1 ring-gray-600', 'không có plugin này']
  if (s.status === 'active' && s.untrusted) return ['bg-amber-400/60', 'đang chạy, chưa tin cậy: skill và prompt có, lệnh/env/MCP tắt']
  if (s.status === 'active') return ['bg-emerald-400', s.trusted_by === 'project' ? 'đang chạy, dự án đã tin cậy' : 'đang chạy']
  if (s.status === 'pending') return ['bg-amber-400', 'đang chờ']
  if (s.status === 'broken') return ['bg-red-400', 'hỏng']
  return ['ring-1 ring-gray-500', STATUS_LABEL[s.status]]
}

// One dot per agent: how a turn of that agent in the project loads it.
function Dots({ list }: { list?: LibraryAgentStatus[] }) {
  if (!list?.length) return null
  return (
    <span className="inline-flex items-center gap-0.5 ml-1">
      {list.map(s => {
        const [cls, label] = dotOf(s)
        const why = [...(s.reasons ?? []), ...(s.untrusted_reason ? [s.untrusted_reason] : [])]
        return (
          <span
            key={s.agent_id}
            data-agent={s.agent_id}
            title={`${s.agent_id}: ${label}${why.length ? '\n' + why.join('\n') : ''}`}
            className={`inline-block w-1.5 h-1.5 rounded-full ${cls}`}
          />
        )
      })}
    </span>
  )
}

// needsLook: drift, something not running, or a project asking for what the
// machine does not have.
function needsLook(p: LibraryPlugin) {
  return p.variants > 1
    || p.copies.length === 0
    || p.copies.some(c => c.status === 'broken' || c.status === 'pending')
    || p.used_in.some(u => u.agents?.some(a => !a.status || a.status === 'pending' || a.status === 'broken' || a.untrusted))
}

function CopyLine({ p, c, agents, busy, act, onBrowse, onSkill }: {
  p: LibraryPlugin; c: LibraryCopy; agents: string[]; busy: boolean; act: Act
  onBrowse: (agent: string, name: string) => void
  onSkill: (agent: string, name: string) => void
}) {
  const agent = c.agent_id
  // A bundled plugin is not removed from here: the gateway seeds it back.
  const removable = !!agent && c.kind === 'plugin' && c.scope !== 'project' && !p.bundled
  const copyable = !!agent && c.kind === 'plugin' && c.scope !== 'project'
  const held = p.copies.some(x => x.agent_id)
  const peers = agents.filter(a => a !== agent)
  const base = { agent_id: agent, name: p.name }
  // "Lấy bản gốc" rewrites the shipped files only (skills.InstallDefault):
  // offered when one of them differs, and it says what it leaves alone.
  const restorable = p.bundled && agent ? (c.changes ?? []).filter(x => !x.startsWith('+')) : []
  const added = (c.changes ?? []).find(x => x.startsWith('+'))
  // Trust is the agent's for its own copies; a repo's copy is trusted by its
  // project, from the project's Plugins panel.
  const trustable = !!agent && c.needs_trust && c.scope !== 'project'
  return (
    <li data-copy={agent || c.project?.name} className="py-1.5 border-b border-gray-800/50 last:border-0">
      <div className="flex items-baseline gap-2 flex-wrap">
        <span className="text-xs text-gray-200 font-mono">{agent || `#${c.project?.name}`}</span>
        {agent && <span className={`text-[11px] px-1.5 py-0.5 rounded ring-1 ${STATUS_STYLE[c.status]}`}
          title="Trong kit thường trực của agent (lượt ngoài dự án)">{STATUS_LABEL[c.status]}</span>}
        {agent && p.variants > 1 && <Chip tone="amber" title="Các bản sao có nội dung khác nhau">bản {letter(c.variant)}</Chip>}
        {!agent && held && (c.variant
          ? <Chip title="Repo mang đúng bản mà agent đang giữ">{p.variants > 1 ? `giống bản ${letter(c.variant)}` : 'giống bản của agent'}</Chip>
          : <Chip tone="sky" title="Repo của dự án mang bản riêng: lượt trong dự án này dùng bản của repo thay cho bản của agent">bản riêng của repo</Chip>)}
        {p.bundled && agent && (c.original
          ? <Chip title="Giống hệt bản đi kèm bomclaw">gốc</Chip>
          : <Chip tone="amber" title={`${EDITED_TITLE}\nKhác: ${(c.changes ?? []).join(', ')}`}>khác bản gốc: {(c.changes ?? []).join(', ')}</Chip>)}
        {c.version && <span className="text-[11px] text-gray-600 font-mono">v{c.version}</span>}
        {c.source?.commit && <span className="text-[11px] text-gray-600 font-mono" title={safeURL(c.source.url)}>{c.source.commit.slice(0, 10)}</span>}
        {c.untrusted && <Chip tone="amber" title={c.untrusted_reason || 'Lệnh, env và MCP đang tắt cho tới khi tin cậy'}>chưa tin cậy</Chip>}

        <div className="ml-auto flex items-center gap-1.5">
          <button className={BTN} onClick={() => agent ? onBrowse(agent, p.name) : repoPath(c)}
            title={agent ? 'Xem plugin gồm những file gì' : 'Mở plugin trong file của dự án'}>file</button>
          {trustable && (
            <button
              disabled={busy}
              onClick={() => act(['plugins.set', { ...base, trusted: !c.trusted }],
                c.trusted ? undefined
                  : `Tin cậy "${p.name}" trên ${agent}?\n\nLệnh, biến môi trường, MCP server và hook của nó sẽ chạy ở mọi lượt kế tiếp của agent${c.hooks?.length ? ' — hook chạy trước MỌI lần agent gọi tool khớp' : ''}. Đây là code của người khác — hãy bấm "file" để đọc nó trước.\n\n${c.dir}`)}
              className={`px-1.5 py-0.5 text-[12px] rounded ring-1 ${c.trusted
                ? 'ring-gray-800 text-gray-500 hover:text-amber-300'
                : 'ring-amber-500/40 text-amber-300 hover:bg-amber-500/10'}`}
            >
              {c.trusted ? 'bỏ tin cậy' : 'tin cậy'}
            </button>
          )}
          {copyable && peers.length > 0 && (
            <select
              value=""
              disabled={busy}
              aria-label={`Chép bản của ${agent}`}
              onChange={e => {
                const to = e.target.value
                if (!to) return
                const targets = to === '*' ? peers : [to]
                act(targets.map(t => ['plugins.copy', { from: agent, agent_id: t, name: p.name }] as [string, any]),
                  `Chép "${p.name}" của ${agent} sang ${targets.join(', ')}?\n\nBản hiện có ở đó (nếu có) sẽ bị thay, và phải tin cậy lại.`)
              }}
              className="px-1.5 py-0.5 text-[12px] bg-gray-950 rounded ring-1 ring-gray-800 text-gray-400 outline-none"
            >
              <option value="">chép sang…</option>
              {peers.length > 1 && <option value="*">mọi agent khác</option>}
              {peers.map(a => <option key={a} value={a}>{a}</option>)}
            </select>
          )}
          {restorable.length > 0 && (
            <button className={BTN} disabled={busy}
              onClick={() => act(['skills.install', { agent_id: agent, name: p.name }],
                `Thay ${restorable.join(' và ')} của "${p.name}" trên ${agent} bằng bản đi kèm bomclaw?\n\nChỗ agent đã đổi trong ${restorable.length > 1 ? 'hai file đó' : 'file đó'} sẽ mất — bấm "file" để đọc trước.${added ? `\nFile agent thêm (${added}) được giữ nguyên.` : ''}`)}
              title={`Thay ${restorable.join(' và ')} bằng bản đi kèm bomclaw`}>lấy bản gốc</button>
          )}
          {c.source && agent && (
            <button className={BTN} disabled={busy}
              onClick={() => act(['plugins.update', base],
                `Cập nhật "${p.name}" trên ${agent} từ ${safeURL(c.source!.url)}?\n\nCode mới sẽ ở trạng thái chưa tin cậy cho tới khi bạn tin cậy lại.`)}>cập nhật</button>
          )}
          {removable && (
            <button disabled={busy}
              onClick={() => act(['plugins.uninstall', base], `Gỡ "${p.name}" khỏi ${agent}?\n\nThư mục và các cấu hình của nó sẽ bị xoá.`)}
              className="px-1.5 py-0.5 text-[12px] rounded ring-1 ring-gray-800 text-gray-500 hover:text-red-300 hover:ring-red-500/40">gỡ</button>
          )}
        </div>
      </div>
      <p className="text-[11px] text-gray-600 font-mono break-all">{c.dir}</p>
      {c.status !== 'active' && c.status !== 'disabled' && c.status !== 'available' && c.reasons?.map(r => (
        <p key={r} className={`text-[12px] ${c.status === 'broken' ? 'text-red-300' : 'text-amber-300'}`}>• {r}</p>
      ))}
      {c.skills?.length ? (
        <SkillList skills={c.skills} plugin={p.name} onOpen={name => agent ? onSkill(agent, name) : repoPath(c, c.skills?.find(k => k.name === name)?.path)} />
      ) : null}
    </li>
  )
}

function UseLine({ u }: { u: LibraryUse }) {
  // Agents whose turns here load it the same way share a line.
  const groups: { cls: string; label: string; why: string[]; agents: string[] }[] = []
  for (const s of u.agents ?? []) {
    const [cls, label] = dotOf(s)
    const why = [...(s.status !== 'active' ? s.reasons ?? [] : []), ...(s.untrusted_reason ? [s.untrusted_reason] : [])]
    const g = groups.find(x => x.label === label && x.why.join('\n') === why.join('\n'))
    if (g) g.agents.push(s.agent_id)
    else groups.push({ cls, label, why, agents: [s.agent_id] })
  }
  return (
    <li className="py-1">
      <div className="flex items-baseline gap-2 flex-wrap text-[12px]">
        <span className="text-gray-200" title={u.project.dir}>#{u.project.name}</span>
        <Chip title={USE_TITLE[u.how]}>{USE_LABEL[u.how]}{u.by ? ` · ${u.by}` : ''}</Chip>
        {u.source && <span className="font-mono text-gray-500">{safeURL(u.source)}{u.ref ? '@' + u.ref : ''}</span>}
        {u.file && !u.file.startsWith(u.project.dir.replace(/\/$/, '') + '/bomclaw.json') && (
          <span className="font-mono text-gray-600" title="Phòng nằm trong repo này: bomclaw.json gần nhất phía trên quyết định">{u.file}</span>
        )}
      </div>
      {groups.map(g => (
        <div key={g.agents.join()} className="ml-3 flex items-baseline gap-1.5 text-[12px]">
          <span className={`inline-block w-1.5 h-1.5 rounded-full shrink-0 ${g.cls}`} />
          <span className="font-mono text-gray-400">{g.agents.join(', ')}</span>
          <span className="text-gray-500">{g.label}</span>
          {g.why.length > 0 && <span className="text-amber-300/80">— {g.why.join('; ')}</span>}
        </div>
      ))}
    </li>
  )
}

function LibraryRow({ p, lib, busy, act, onBrowse, onSkill }: {
  p: LibraryPlugin; lib: PluginLibrary; busy: boolean; act: Act
  onBrowse: (agent: string, name: string) => void
  onSkill: (agent: string, name: string) => void
}) {
  const [open, setOpen] = useState(false)
  const agents = lib.agents.filter(a => !a.error).map(a => a.agent_id)
  const origin = originOf(p)
  const versions = [...new Set(p.copies.map(c => c.version).filter(Boolean))]
  const first = p.copies[0]
  const held = p.copies.filter(c => c.agent_id)
  const removable = p.bundled ? [] : held.filter(c => c.kind === 'plugin' && c.scope !== 'project')
  const updatable = held.filter(c => c.source)
  // What ships and an agent lacks: the gateway seeds it at its next start;
  // this puts it back now.
  const missing = p.bundled ? agents.filter(a => !held.some(c => c.agent_id === a)) : []
  // A project repo carrying a different one of its own.
  const ownRepo = held.length ? p.copies.filter(c => !c.agent_id && !c.variant) : []
  // Every agent holds the same content and none of it is what ships: what
  // ships changed after they took their copies — nobody edited anything.
  const allBehind = p.bundled && held.length > 1 && p.variants === 1 && held.every(c => !c.original)
  const description = p.description || first?.description

  return (
    <li data-plugin={p.name} className="border-b border-gray-800/60 last:border-0 py-2.5">
      <div className="flex items-baseline gap-2 flex-wrap">
        <button onClick={() => setOpen(o => !o)} className="text-sm text-gray-100 hover:text-indigo-300 text-left" title="Xem từng bản và từng dự án">
          {p.name}
        </button>
        {p.kind === 'skill' && <Chip title="Một thư mục skill trơn — cũng là plugin, chỉ đóng góp chính skill đó">skill</Chip>}
        <span className="text-[12px] text-gray-500" title={origin.title}>{origin.label}</span>
        {versions.length > 0 && <span className="text-[11px] text-gray-600 font-mono">{versions.map(v => 'v' + v).join(' / ')}</span>}
        {p.variants > 1 && (
          <Chip tone="amber" title="Các agent đang giữ những bản khác nhau của plugin này — mở ra để xem bản nào của ai">
            lệch · {p.variants} bản
          </Chip>
        )}
        {ownRepo.length > 0 && (
          <Chip tone="sky" title="Repo của dự án mang bản riêng: lượt trong dự án đó dùng bản của repo thay cho bản của agent — cách dự án ghi đè, không phải lệch">
            {ownRepo.map(c => '#' + (c.project?.name ?? '?')).join(', ')} có bản riêng
          </Chip>
        )}
        {allBehind && (
          <Chip title={`Mọi agent giữ cùng một bản, khác bản đi kèm bomclaw hiện tại (${(held[0].changes ?? []).join(', ')}): bản đi kèm đã đổi sau khi các agent nhận bản sao`}>
            khác bản đi kèm
          </Chip>
        )}

        <div className="ml-auto flex items-center gap-1.5">
          {first && (
            <button className={BTN}
              onClick={() => first.agent_id ? onBrowse(first.agent_id, p.name) : repoPath(first)}
              title="Xem plugin gồm những file gì">file</button>
          )}
          {missing.length > 0 && (
            <button className={BTN} disabled={busy}
              onClick={() => act(missing.map(a => ['skills.install', { agent_id: a, name: p.name }] as [string, any]),
                `Cài bản gốc "${p.name}" (đi kèm bomclaw) cho ${missing.join(', ')}?`)}
              title={`Chưa có ở ${missing.join(', ')} — gateway cũng tự cài lại ở lần khởi động tới`}>
              cài bản gốc{held.length ? ` cho ${missing.join(', ')}` : ''}
            </button>
          )}
          {updatable.length > 0 && (
            <button className={BTN} disabled={busy}
              onClick={() => act(updatable.map(c => ['plugins.update', { agent_id: c.agent_id, name: p.name }] as [string, any]),
                `Cập nhật "${p.name}" từ nguồn git cho ${updatable.map(c => c.agent_id).join(', ')}?\n\nCode mới sẽ ở trạng thái chưa tin cậy cho tới khi bạn tin cậy lại.`)}>
              cập nhật
            </button>
          )}
          {removable.length > 0 && (
            <select
              value=""
              disabled={busy}
              aria-label={`Gỡ ${p.name}`}
              onChange={e => {
                const from = e.target.value
                if (!from) return
                const targets = from === '*' ? removable.map(c => c.agent_id!) : [from]
                act(targets.map(a => ['plugins.uninstall', { agent_id: a, name: p.name }] as [string, any]),
                  `Gỡ "${p.name}" khỏi ${targets.join(', ')}?\n\nThư mục và các cấu hình của nó sẽ bị xoá.${p.used_in.length ? `\n\nĐang dùng ở: ${p.used_in.map(u => '#' + u.project.name).join(', ')}.` : ''}`)
              }}
              className="px-1.5 py-0.5 text-[12px] bg-gray-950 rounded ring-1 ring-gray-800 text-gray-500 outline-none hover:text-red-300"
            >
              <option value="">gỡ…</option>
              {removable.length > 1 && <option value="*">khỏi mọi agent</option>}
              {removable.map(c => <option key={c.agent_id} value={c.agent_id}>khỏi {c.agent_id}</option>)}
            </select>
          )}
        </div>
      </div>

      {description && <p className="mt-0.5 text-xs text-gray-500 leading-snug line-clamp-2">{description}</p>}

      <div className="mt-1 flex items-center gap-x-4 gap-y-1 flex-wrap text-[12px]">
        <span className="inline-flex items-center gap-1.5 flex-wrap" data-used-in>
          <span className="text-gray-600">dùng ở:</span>
          {p.tier === 'core' && <Chip title="Core nạp ở mọi lượt, kể cả DM">mọi lượt</Chip>}
          {p.used_in.map((u, i) => (
            <span key={i} title={`${USE_TITLE[u.how]}\n${u.project.dir}`}
              className="inline-flex items-center px-1.5 py-0.5 rounded ring-1 ring-gray-700 text-gray-300">
              #{u.project.name}
              {u.how !== 'declared' && <span className="ml-1 text-gray-500">{USE_LABEL[u.how]}{u.by ? ` · ${u.by}` : ''}</span>}
              <Dots list={u.agents} />
            </span>
          ))}
          {p.tier !== 'core' && p.used_in.length === 0 && <span className="text-gray-600">chưa dự án nào bật</span>}
          {p.global?.length ? <Chip tone="sky" title="Agent đánh dấu global: nạp ở mọi lượt của riêng agent đó">global ở {p.global.join(', ')}</Chip> : null}
        </span>
        {p.tier !== 'project' && (
          <span className="inline-flex items-center gap-1.5 flex-wrap" data-copies>
            <span className="text-gray-600">bản của:</span>
            {agents.map(a => {
              const c = p.copies.find(x => x.agent_id === a)
              if (!c) return <span key={a} className="text-gray-600 font-mono" title="Agent này không có plugin này">{a} —</span>
              const marks = [
                p.variants > 1 ? `bản ${letter(c.variant)}` : '',
                p.bundled && !c.original && !allBehind ? 'khác bản gốc' : '',
                c.status === 'disabled' || c.status === 'broken' ? STATUS_LABEL[c.status] : '',
              ].filter(Boolean)
              return (
                <span key={a} data-agent-copy={a}
                  title={c.changes?.length ? `${EDITED_TITLE}\nKhác: ${c.changes.join(', ')}` : c.dir}
                  className={`font-mono px-1 rounded ${marks.length ? 'text-amber-300 ring-1 ring-amber-500/30' : 'text-gray-400'}`}>
                  {a}{marks.length ? ` · ${marks.join(' · ')}` : ''}
                </span>
              )
            })}
          </span>
        )}
      </div>

      {first && <Contributions p={{ ...first, provides: first.provides?.filter(x => x !== p.name) }} />}

      {open && (
        <div className="mt-2 grid gap-3 lg:grid-cols-2">
          <section className="rounded ring-1 ring-gray-800 bg-gray-950/40 p-2">
            <div className="text-[11px] uppercase tracking-wider text-gray-600 mb-1">Các bản ({p.copies.length})</div>
            {p.copies.length === 0
              ? <p className="text-[12px] text-gray-500">{p.bundled
                ? 'Không agent nào giữ bản sao. Gateway cài lại bản gốc ở lần khởi động tới; bấm "cài bản gốc" để có ngay.'
                : 'Máy chưa có bản nào. Cài từ nguồn ở ô trên cùng, rồi tin cậy.'}</p>
              : (
                <ul>
                  {p.copies.map(c => (
                    <CopyLine key={(c.agent_id || '') + c.dir} p={p} c={c} agents={agents} busy={busy} act={act}
                      onBrowse={onBrowse} onSkill={onSkill} />
                  ))}
                </ul>
              )}
          </section>
          <section className="rounded ring-1 ring-gray-800 bg-gray-950/40 p-2">
            <div className="text-[11px] uppercase tracking-wider text-gray-600 mb-1">Dùng ở</div>
            {p.tier === 'core' && <p className="text-[12px] text-gray-500">Core: nạp ở mọi lượt của mọi agent, không cần dự án bật.</p>}
            {p.used_in.length === 0 && p.tier !== 'core' && (
              <p className="text-[12px] text-gray-500">Chưa dự án nào bật. Bật ở nút <em>Plugins</em> của dự án, hoặc
                <span className="font-mono"> bomclaw plugins enable {p.name} --project &lt;phòng&gt;</span>.</p>
            )}
            <ul>{p.used_in.map((u, i) => <UseLine key={i} u={u} />)}</ul>
            {first?.prompt && <pre className="mt-2 text-[12px] text-gray-400 whitespace-pre-wrap bg-gray-950/60 rounded p-2 ring-1 ring-gray-800">{first.prompt}</pre>}
          </section>
        </div>
      )}
    </li>
  )
}

type LibFilter = 'all' | LibraryTier | 'attention'

function LibraryView({ call, busy, act, reload, onBrowse, onSkill }: {
  call: Call; busy: boolean; act: Act; reload: number
  onBrowse: (agent: string, name: string) => void
  onSkill: (agent: string, name: string) => void
}) {
  const [lib, setLib] = useState<PluginLibrary | null>(null)
  const [err, setErr] = useState<string | null>(null)
  const [filter, setFilter] = useState<LibFilter>('all')
  const [q, setQ] = useState('')

  useEffect(() => {
    let live = true
    call('plugins.library')
      .then((l: PluginLibrary) => { if (live) { setLib(l); setErr(null) } })
      .catch((e: any) => { if (live) setErr(String(e?.message ?? e)) })
    return () => { live = false }
  }, [call, reload])

  const shown = useMemo(() => (lib?.plugins ?? []).filter(p => {
    if (q && !`${p.name} ${p.description ?? ''} ${p.used_in.map(u => u.project.name).join(' ')}`.toLowerCase().includes(q.toLowerCase())) return false
    if (filter === 'attention') return needsLook(p)
    return filter === 'all' || p.tier === filter
  }), [lib, filter, q])

  if (err) return <div className="text-xs text-red-300 bg-red-500/10 ring-1 ring-red-500/30 rounded p-2 whitespace-pre-wrap">{err}</div>
  if (!lib) return <div className="text-xs text-gray-500">Đang đọc thư viện…</div>

  const agents = lib.agents.filter(a => !a.error).map(a => a.agent_id)
  const count = (t: LibraryTier) => lib.plugins.filter(p => p.tier === t).length
  const attention = lib.plugins.filter(needsLook).length
  const filters: [LibFilter, string][] = [
    ['all', `tất cả (${lib.plugins.length})`], ['core', `core (${count('core')})`], ['library', `thư viện (${count('library')})`],
    ['project', `trong repo (${count('project')})`], ['attention', `cần xem${attention ? ` (${attention})` : ''}`],
  ]

  return (
    <>
      {!lib.scoped && (
        <div className="mb-3 max-w-3xl text-[12px] rounded ring-1 ring-amber-500/30 bg-amber-500/5 text-amber-200/90 p-2" data-flag-off>
          Cờ <span className="font-mono">plugins.project_scoped</span> đang tắt: plugin của agent vẫn nạp ở mọi lượt, trừ khi bị ghim.
          Cột <em>dùng ở</em> đọc từ <span className="font-mono">bomclaw.json</span> và repo của dự án — đó là thứ sẽ quyết định nạp gì khi bật cờ.
        </div>
      )}

      <InstallBar agents={agents} busy={busy} act={act} />

      <div className="mb-3 flex items-center gap-1.5 flex-wrap">
        {filters.map(([k, label]) => (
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
        <input value={q} onChange={e => setQ(e.target.value)} placeholder="tìm plugin hoặc dự án…" aria-label="Tìm"
          className="ml-2 w-56 px-2 py-0.5 text-[12px] bg-gray-950 rounded ring-1 ring-gray-800 focus:ring-gray-600 text-gray-200 outline-none" />
      </div>

      {lib.warnings?.map(w => <p key={w} className="mb-1 text-[12px] text-amber-300/80">⚠ {w}</p>)}
      {lib.agents.filter(a => a.error).map(a => (
        <p key={a.agent_id} className="mb-1 text-[12px] text-gray-600">{a.agent_id}: {a.error}</p>
      ))}

      {(['core', 'library', 'project'] as LibraryTier[]).map(t => {
        const rows = shown.filter(p => p.tier === t)
        if (rows.length === 0) return null
        return (
          <section key={t} data-tier={t} className="mb-4 max-w-5xl rounded-lg ring-1 ring-gray-800 bg-gray-900/40 px-3 pt-2 pb-1">
            <header className="flex items-baseline gap-2 pb-1 border-b border-gray-800">
              <span className="text-sm text-gray-100">{TIER[t].title}</span>
              <span className="text-[12px] text-gray-500">{TIER[t].hint}</span>
              <span className="ml-auto text-[12px] text-gray-600">{rows.length}</span>
            </header>
            <ul>
              {rows.map(p => <LibraryRow key={p.name} p={p} lib={lib} busy={busy} act={act} onBrowse={onBrowse} onSkill={onSkill} />)}
            </ul>
          </section>
        )
      })}
      {shown.length === 0 && <p className="text-xs text-gray-600">Không có plugin nào khớp.</p>}
    </>
  )
}

// ── By agent: the old layout, for debugging ────────────────────────────────

function PluginRow({ p, agent, peers, busy, act, onBrowse, onSkill }: {
  p: HubPlugin; agent: string; peers: string[]; busy: boolean; act: Act
  onBrowse: () => void
  onSkill: (name: string) => void
}) {
  const [open, setOpen] = useState(false)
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
        {/* Pins by path are the old way; a project turns a plugin on in its
            bomclaw.json now. They are shown, not edited, until migrated. */}
        {!p.project && (p.only?.length
          ? <Chip tone="sky" title="Ghim theo đường dẫn trong plugins.yaml (cách cũ): chỉ nạp ở các dự án này. Dự án bật plugin bằng bomclaw.json.">ghim cũ: {p.only.map(o => '#' + o.name).join(', ')}</Chip>
          : p.status !== 'available' && <Chip title="Nạp ở mọi lượt của agent, trong mọi channel">global</Chip>)}
        {p.version && <span className="text-[11px] text-gray-600 font-mono">v{p.version}</span>}

        <div className="ml-auto flex items-center gap-1.5">
          <button
            onClick={onBrowse}
            title="Xem plugin gồm những file gì và đọc nội dung từng file"
            className={BTN}
          >
            file
          </button>
          {p.needs_trust && (
            <button
              disabled={busy}
              onClick={() => act(['plugins.set', { ...base, trusted: !p.trusted }],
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
            onClick={() => act(['plugins.set', { ...base, enabled: !enabled }])}
            title={enabled ? 'Tắt — agent không thấy plugin này từ lượt sau' : 'Bật lại'}
            className={`px-1.5 py-0.5 text-[12px] rounded ring-1 ring-gray-800 ${enabled ? 'text-gray-400 hover:text-gray-200' : 'text-emerald-300'}`}
          >
            {enabled ? 'tắt' : 'bật'}
          </button>
        </div>
      </div>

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
          {p.untrusted_reason ? ` — ${p.untrusted_reason}` : ''}
        </p>
      )}

      <Contributions p={p} />

      {open && (
        <div className="mt-2 space-y-1.5">
          <p className="text-[11px] text-gray-600 font-mono break-all">{p.dir}</p>
          {p.source && (
            <p className="text-[12px] text-gray-500">
              nguồn: <span className="font-mono text-gray-400 break-all">{safeURL(p.source.url)}</span>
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
              onSave={values => act(['plugins.config', { ...base, values }])}
            />
          ) : null}

          <div className="flex items-center gap-1.5 pt-1">
            {p.source && (
              <button
                disabled={busy}
                onClick={() => act(['plugins.update', base],
                  `Cập nhật "${p.name}" từ ${safeURL(p.source!.url)}?\n\nCode mới sẽ ở trạng thái chưa tin cậy cho tới khi bạn tin cậy lại.`)}
                className={BTN}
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
                  if (to) act(['plugins.copy', { from: agent, agent_id: to, name: p.name }],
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
                onClick={() => act(['plugins.uninstall', base],
                  `Gỡ "${p.name}" khỏi ${agent}?\n\nThư mục và các cấu hình của nó sẽ bị xoá.${p.skills?.some(k => k.bundled) ? '\n\n' + BUNDLED_BACK : ''}`)}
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

type AgentFilter = 'all' | 'plugin' | 'skill' | 'attention'

function AgentView({ call, busy, act, reload, onBrowse, onSkill }: {
  call: Call; busy: boolean; act: Act; reload: number
  onBrowse: (agent: string, name: string) => void
  onSkill: (agent: string, name: string) => void
}) {
  const [rows, setRows] = useState<AgentPlugins[]>([])
  const [err, setErr] = useState<string | null>(null)
  const [filter, setFilter] = useState<AgentFilter>('all')

  useEffect(() => {
    let live = true
    call('plugins.list')
      .then((l: AgentPlugins[]) => { if (live) { setRows(l || []); setErr(null) } })
      .catch((e: any) => { if (live) setErr(String(e?.message ?? e)) })
    return () => { live = false }
  }, [call, reload])

  const agentIDs = rows.map(r => r.agent_id)
  const shown = useCallback((list: HubPlugin[]) => list.filter(p => {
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
    <>
      <InstallBar agents={agentIDs.filter(a => !rows.find(r => r.agent_id === a)?.error)} busy={busy} act={act} />

      <div className="mb-3 flex items-center gap-1.5">
        {([['all', 'tất cả'], ['plugin', 'plugin'], ['skill', 'skill'], ['attention', `cần xem${attention ? ` (${attention})` : ''}`]] as [AgentFilter, string][]).map(([k, label]) => (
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
            <section key={r.agent_id} data-agent-kit={r.agent_id} className="rounded-lg ring-1 ring-gray-800 bg-gray-900/40 p-3">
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
                        key={p.name} p={p} agent={r.agent_id} busy={busy} act={act}
                        onBrowse={() => onBrowse(r.agent_id, p.name)}
                        onSkill={name => onSkill(r.agent_id, name)}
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
                              key={dir + p.name} p={p} agent={r.agent_id} busy={busy} act={act}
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
                        onClick={() => act(['skills.install', { agent_id: r.agent_id, name: n }])}
                        title="Cài lại plugin mặc định đi kèm"
                        className={BTN}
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
    </>
  )
}

// ── The page ───────────────────────────────────────────────────────────────

type View = 'library' | 'agents'

export default function PluginsPane({ call }: { call: Call }) {
  // The page always opens on the library; "Theo agent" is a debugging aid,
  // not a place to land. (Not in the address: App rewrites it on first load,
  // so a fragment would not survive a reload anyway.)
  const [view, setView] = useState<View>('library')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  // Bumped after every change, so the open view reads the machine again.
  const [reload, setReload] = useState(0)
  // Which plugin's files are open in the browser.
  const [browsing, setBrowsing] = useState<{ agent: string; name: string } | null>(null)
  // Which skill's SKILL.md is open.
  const [skill, setSkill] = useState<{ agent: string; name: string } | null>(null)

  const act: Act = useCallback(async (calls, confirmText) => {
    if (confirmText && !confirm(confirmText)) return
    const list = (typeof calls[0] === 'string' ? [calls] : calls) as [string, any][]
    setBusy(true)
    const failed: string[] = []
    for (const [method, params] of list) {
      try {
        await call(method, params)
      } catch (e: any) {
        failed.push(`${params?.agent_id ? params.agent_id + ': ' : ''}${String(e?.message ?? e)}`)
      }
    }
    setErr(failed.length ? failed.join('\n') : null)
    setBusy(false)
    setReload(n => n + 1)
  }, [call])

  return (
    <div className="h-full overflow-y-auto p-4">
      <div className="mb-3 max-w-3xl">
        <h2 className="text-sm text-gray-200 font-medium">{view === 'library' ? 'Thư viện plugin' : 'Plugins theo agent'}</h2>
        <p className="mt-1 text-xs text-gray-500 leading-relaxed">
          {view === 'library' ? (
            <>
              Mọi plugin trên máy, mỗi plugin một dòng: lấy từ đâu, <em>dùng ở</em> dự án nào (đọc từ bomclaw.json và repo
              của dự án, mỗi chấm là một agent), và <em>bản của</em> từng agent — mỗi agent giữ bản sao riêng, dấu{' '}
              <span className="text-amber-300">lệch</span> là các bản đã khác nhau.
            </>
          ) : (
            <>
              Kit thường trực của từng agent, như một lượt ngoài dự án thấy nó — để debug "con này đang có gì". Plugin thiếu
              thứ gì thì ở trạng thái <span className="text-amber-300">đang chờ</span> kèm lý do, và tự chạy khi thứ đó có.
            </>
          )}
        </p>
        <p className="mt-1 text-xs text-gray-600">Mọi thay đổi có hiệu lực ở lượt kế tiếp của agent, không cần restart.</p>
      </div>

      <div role="tablist" className="mb-4 flex gap-1 border-b border-gray-800">
        {([['library', 'Thư viện'], ['agents', 'Theo agent']] as [View, string][]).map(([v, label]) => (
          <button
            key={v}
            role="tab"
            aria-selected={view === v}
            onClick={() => setView(v)}
            className={`px-3 py-1.5 text-[13px] -mb-px border-b-2 ${view === v
              ? 'border-indigo-400 text-gray-100'
              : 'border-transparent text-gray-500 hover:text-gray-300'}`}
          >
            {label}
          </button>
        ))}
      </div>

      {err && <div className="mb-3 text-xs text-red-300 bg-red-500/10 ring-1 ring-red-500/30 rounded p-2 whitespace-pre-wrap">{err}</div>}

      {view === 'library'
        ? <LibraryView call={call} busy={busy} act={act} reload={reload}
            onBrowse={(agent, name) => setBrowsing({ agent, name })} onSkill={(agent, name) => setSkill({ agent, name })} />
        : <AgentView call={call} busy={busy} act={act} reload={reload}
            onBrowse={(agent, name) => setBrowsing({ agent, name })} onSkill={(agent, name) => setSkill({ agent, name })} />}

      {skill && (
        <Suspense fallback={null}>
          <SkillModal call={call} agent={skill.agent} name={skill.name} onClose={() => setSkill(null)} onSaved={() => setReload(n => n + 1)} />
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
