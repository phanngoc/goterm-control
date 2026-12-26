import { useCallback, useEffect, useState } from 'react'
import { ago } from './format'

type Call = (method: string, params?: any) => Promise<any>

// A workspace's own agents (internal/coord/hostedagents.go). Each one is a
// row, not a process: its owners and admins add, change and delete it here,
// choose the core it runs on and the model, and write its instructions. A
// gateway of the machine carries all of them, each speaking as itself, with
// its own folder in the workspace's tree (agents/<id>/).
//
// Every member sees who the agents are and how to @ them; only owners and
// admins see their instructions (owner decision, 2026-12-10). Turns are paid
// from the workspace's credit; it holds no API keys of its own.

interface CoreModel { id: string; label: string }
interface Core {
  id: string; name: string; vendor: string; ready: boolean
  reason?: string; models: CoreModel[]; docs?: string
}
interface Agent {
  id: string; workspace_id: string; handle: string; name: string
  core: string; model: string; system_prompt?: string; is_default: boolean
  created_at: string; deleted_at?: string; purge_at?: string
  paused?: string; last_seen?: string
}
interface View {
  agents: Agent[]; cores: Core[]; can_manage: boolean
  runner: string; used: number; max: number; plan: string
}

interface Draft { id: string; name: string; core: string; model: string; system_prompt: string }

const btn = 'px-2.5 py-1 rounded-md text-xs ring-1 ring-gray-700 hover:bg-gray-800 disabled:opacity-50'
const input = 'w-full px-2.5 py-1.5 bg-gray-800 rounded-md border border-gray-700 focus:border-gray-500 focus:outline-none text-sm disabled:opacity-60'

function online(a: Agent): boolean {
  if (!a.last_seen) return false
  return Date.now() - new Date(a.last_seen).getTime() < 2 * 60 * 1000
}

export default function AgentsPane({ call }: { call: Call }) {
  const [view, setView] = useState<View | null>(null)
  const [err, setErr] = useState<string | null>(null)
  const [draft, setDraft] = useState<Draft | null>(null)
  const [busy, setBusy] = useState(false)
  const [confirm, setConfirm] = useState<string>('')

  const load = useCallback(async () => {
    try {
      setView(await call('workspace.agents'))
      setErr(null)
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    }
  }, [call])
  useEffect(() => {
    load()
    const id = setInterval(load, 15000)
    return () => clearInterval(id)
  }, [load])

  const act = async (method: string, params: any, after?: () => void) => {
    setBusy(true)
    try {
      const r = await call(method, params)
      if (r && Array.isArray(r.agents)) setView(r)
      else await load()
      setErr(null)
      after?.()
    } catch (e: any) {
      setErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  if (!view) return <div className="p-6 text-sm text-gray-500">{err || 'Đang tải…'}</div>

  const cores = Object.fromEntries(view.cores.map(c => [c.id, c]))
  const live = view.agents.filter(a => !a.deleted_at)
  const bin = view.agents.filter(a => a.deleted_at)
  const full = view.max !== -1 && view.used >= view.max
  const draftCore = draft ? cores[draft.core] : undefined

  return (
    <div className="h-full overflow-y-auto">
      <div className="max-w-3xl mx-auto px-4 py-4 md:p-6 space-y-6">
        <header className="flex items-start justify-between gap-4">
          <div>
            <h1 className="text-lg font-semibold text-gray-100 max-md:hidden">Agents</h1>
            <p className="mt-1 text-sm text-gray-400">
              Agent riêng của workspace. Gọi trong phòng bằng <code>@handle</code>. Mỗi agent có lõi, model, hướng dẫn và
              bộ nhớ riêng, nằm trong thư mục của workspace. Chi phí trừ vào credit AI của workspace.
            </p>
          </div>
          {view.can_manage && (
            <button type="button" className="shrink-0 px-3 py-1.5 rounded-md text-sm bg-brand hover:bg-brand-hover text-white disabled:opacity-50"
              disabled={full || !!draft}
              title={full ? `Gói ${view.plan} cho tối đa ${view.max} agent thêm` : undefined}
              onClick={() => setDraft({ id: '', name: '', core: 'claude-code', model: '', system_prompt: '' })}>
              + Thêm agent
            </button>
          )}
        </header>

        <div className="text-xs text-gray-500">
          Gói <b className="text-gray-300">{view.plan}</b>: {view.used}/{view.max === -1 ? '∞' : view.max} agent thêm
          (agent mặc định không tính).
          {!view.runner && ' · Chưa có gateway nào đang chạy các agent — chúng sẽ trả lời khi có.'}
        </div>
        {err && <div role="alert" className="rounded-md bg-red-500/10 ring-1 ring-red-500/30 px-3 py-2 text-sm text-red-300">{err}</div>}

        {draft && (
          <section aria-label="Sửa agent" className="rounded-lg ring-1 ring-indigo-500/40 bg-indigo-500/5 p-4 space-y-3">
            <h2 className="text-sm font-semibold text-gray-200">{draft.id ? 'Sửa agent' : 'Agent mới'}</h2>
            <label className="block space-y-1">
              <span className="text-xs text-gray-400">Tên</span>
              <input className={input} value={draft.name} maxLength={40} autoFocus
                onChange={e => setDraft({ ...draft, name: e.target.value })} placeholder="VD: Dev, Trợ lý QA" />
            </label>
            <fieldset className="space-y-1">
              <legend className="text-xs text-gray-400">Lõi</legend>
              <div className="grid sm:grid-cols-2 gap-2">
                {view.cores.map(c => (
                  <label key={c.id} title={c.reason}
                    className={`flex gap-2 rounded-md p-2 ring-1 ${draft.core === c.id ? 'ring-indigo-500/60 bg-indigo-500/10' : 'ring-gray-800'} ${c.ready ? 'cursor-pointer' : 'opacity-50 cursor-not-allowed'}`}>
                    <input type="radio" name="core" value={c.id} checked={draft.core === c.id} disabled={!c.ready}
                      onChange={() => setDraft({ ...draft, core: c.id, model: '' })} className="mt-0.5 accent-indigo-500" />
                    <span className="min-w-0">
                      <span className="block text-sm text-gray-100">{c.name} <span className="text-xs text-gray-500">· {c.vendor}</span></span>
                      {!c.ready && <span className="block text-[12px] text-amber-300/80">Chưa sẵn sàng: {c.reason}</span>}
                    </span>
                  </label>
                ))}
              </div>
            </fieldset>
            <label className="block space-y-1">
              <span className="text-xs text-gray-400">Model</span>
              <select className={input} value={draft.model} onChange={e => setDraft({ ...draft, model: e.target.value })}>
                {(draftCore?.models ?? []).map(m => <option key={m.id} value={m.id}>{m.label}</option>)}
              </select>
            </label>
            <label className="block space-y-1">
              <span className="text-xs text-gray-400">Hướng dẫn (chỉ owner/admin thấy)</span>
              <textarea className={`${input} min-h-[8rem] font-mono`} value={draft.system_prompt} maxLength={20000}
                onChange={e => setDraft({ ...draft, system_prompt: e.target.value })}
                placeholder="Agent này làm gì, theo quy ước nào, trả lời ra sao…" />
            </label>
            <div className="flex gap-2">
              <button type="button" disabled={busy || !draft.name.trim()}
                className="px-3 py-1.5 rounded-md text-sm bg-brand hover:bg-brand-hover text-white disabled:opacity-50"
                onClick={() => act('workspace.agent_save', draft, () => setDraft(null))}>
                {busy ? 'Đang lưu…' : 'Lưu'}
              </button>
              <button type="button" className={btn} onClick={() => setDraft(null)}>Huỷ</button>
            </div>
          </section>
        )}

        <ul className="space-y-2">
          {live.map(a => {
            const core = cores[a.core]
            const model = core?.models.find(m => m.id === a.model)?.label || a.model || 'mặc định'
            return (
              <li key={a.id} className="rounded-lg ring-1 ring-gray-800 bg-gray-900/40 p-3">
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="flex items-center gap-2 flex-wrap">
                      <span className={`h-2 w-2 rounded-full ${online(a) ? 'bg-emerald-400' : 'bg-gray-600'}`}
                        aria-label={online(a) ? 'đang chạy' : 'chưa chạy'} />
                      <span className="text-sm font-medium text-gray-100">{a.name}</span>
                      <code className="text-xs text-indigo-300">@{a.handle}</code>
                      {a.is_default && <span className="text-[11px] uppercase tracking-wide rounded bg-gray-800 px-1.5 py-0.5 text-gray-400">mặc định</span>}
                      {a.paused === 'over_plan' && <span className="text-[11px] rounded bg-amber-500/15 px-1.5 py-0.5 text-amber-300">tạm dừng · vượt gói</span>}
                      {core && !core.ready && <span className="text-[11px] rounded bg-amber-500/15 px-1.5 py-0.5 text-amber-300">lõi chưa sẵn sàng</span>}
                    </div>
                    <div className="mt-1 text-xs text-gray-500">
                      {core?.name || a.core} · {model} · id <code>{a.id}</code>
                    </div>
                    {view.can_manage && a.system_prompt && (
                      <p className="mt-2 text-xs text-gray-400 whitespace-pre-wrap line-clamp-3">{a.system_prompt}</p>
                    )}
                  </div>
                  {view.can_manage && (
                    <div className="flex gap-1.5 shrink-0">
                      <button type="button" className={btn} disabled={busy || !!draft}
                        onClick={() => setDraft({ id: a.id, name: a.name, core: a.core, model: a.model, system_prompt: a.system_prompt || '' })}>
                        Sửa
                      </button>
                      {confirm === a.id ? (
                        <>
                          <button type="button" className={`${btn} text-red-300 ring-red-500/40`} disabled={busy}
                            onClick={() => act('workspace.agent_delete', { id: a.id }, () => setConfirm(''))}>Xoá thật</button>
                          <button type="button" className={btn} onClick={() => setConfirm('')}>Không</button>
                        </>
                      ) : (
                        <button type="button" className={btn} disabled={busy || live.length <= 1}
                          title={live.length <= 1 ? 'Workspace cần ít nhất một agent' : undefined}
                          onClick={() => setConfirm(a.id)}>Xoá</button>
                      )}
                    </div>
                  )}
                </div>
              </li>
            )
          })}
        </ul>

        {view.can_manage && bin.length > 0 && (
          <section className="space-y-2">
            <h2 className="text-sm font-semibold text-gray-300">Thùng rác</h2>
            <p className="text-xs text-gray-500">Agent đã xoá còn khôi phục được trong 7 ngày; sau đó thư mục, bộ nhớ và lịch sử phiên của nó bị xoá hẳn.</p>
            <ul className="space-y-2">
              {bin.map(a => (
                <li key={a.id} className="flex items-center justify-between gap-3 rounded-lg ring-1 ring-gray-800 p-3 opacity-80">
                  <div className="text-sm text-gray-300">
                    {a.name} <code className="text-xs text-gray-500">@{a.handle}</code>
                    <span className="ml-2 text-xs text-gray-500">xoá {ago(a.deleted_at!)}{a.purge_at && ` · xoá hẳn ${new Date(a.purge_at).toLocaleDateString('vi-VN')}`}</span>
                  </div>
                  <div className="flex gap-1.5">
                    <button type="button" className={btn} disabled={busy} onClick={() => act('workspace.agent_restore', { id: a.id })}>Khôi phục</button>
                    <button type="button" className={`${btn} text-red-300`} disabled={busy}
                      onClick={() => { if (window.confirm(`Xoá hẳn ${a.name}? Bộ nhớ và dữ liệu của agent sẽ mất, không khôi phục được.`)) act('workspace.agent_purge', { id: a.id }) }}>
                      Xoá hẳn
                    </button>
                  </div>
                </li>
              ))}
            </ul>
          </section>
        )}
      </div>
    </div>
  )
}
