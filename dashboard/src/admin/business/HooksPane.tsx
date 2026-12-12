import { useCallback, useEffect, useState } from 'react'
import { Chip, ago, btn, btnPrimary, field } from './fields'
import { errText, type Call, type Schema } from './types'

// Inbound webhooks: a URL + secret per object. Anything that can POST — a web
// form, Shopee/SePay, GitHub, n8n — creates or updates records through it, as
// actor hook:<slug>, so rules fire on it like on any other change.

export interface HookT {
  id: string; slug: string; name?: string; object: string; upsert_by?: string; enabled: boolean
  created_by: string; created_at: string; last_at?: string; last_error?: string; calls: number; secret?: string
}

export default function HooksPane({ call, schema }: { call: Call; schema: Schema }) {
  const [hooks, setHooks] = useState<HookT[]>([])
  const [err, setErr] = useState('')
  const [fresh, setFresh] = useState<HookT | null>(null)
  const [form, setForm] = useState({ slug: '', name: '', object: schema.objects[0]?.slug ?? '', upsert_by: '' })

  const load = useCallback(async () => {
    try { setHooks((await call('bop.hooks.list')) ?? []); setErr('') } catch (e) { setErr(errText(e)) }
  }, [call])
  useEffect(() => { load() }, [load])

  const url = (h: HookT) => `${location.origin}/bop/hooks/${h.id}`
  const define = async (spec: Record<string, any>) => {
    setErr('')
    try {
      const h: HookT = await call('bop.hooks.define', { spec })
      if (h.secret) setFresh(h)
      await load()
      return true
    } catch (e) { setErr(errText(e)); return false }
  }
  const obj = schema.objects.find(o => o.slug === form.object)

  return (
    <div className="space-y-4">
      <p className="text-sm text-gray-400 max-w-3xl">
        Webhook nhận dữ liệu từ ngoài vào: form trên web, Shopee/SePay, GitHub, n8n/Zapier… gửi <code>POST</code> JSON (hoặc form HTML) tới URL,
        kèm secret trong header <code>X-Bop-Secret</code>. Mỗi lần gọi tạo một record, hoặc cập nhật record trùng theo trường đã chọn. Rule automation chạy như khi người sửa.
      </p>
      {err && <div role="alert" className="rounded-md bg-red-500/10 ring-1 ring-red-500/30 px-3 py-2 text-sm text-red-300">{err}</div>}

      {fresh && (
        <div className="rounded-lg ring-1 ring-amber-500/40 bg-amber-500/5 p-3 space-y-2 text-sm" data-testid="hook-secret">
          <div className="text-amber-200">Secret chỉ hiện một lần, hãy chép lại ngay:</div>
          <code className="block break-all text-xs text-gray-100">{fresh.secret}</code>
          <pre className="rounded bg-black/40 p-2 text-[12px] text-gray-300 whitespace-pre-wrap break-all">{`curl -X POST ${url(fresh)} \\
  -H 'X-Bop-Secret: ${fresh.secret}' -H 'Content-Type: application/json' \\
  -d '${JSON.stringify(Object.fromEntries((schema.objects.find(o => o.slug === fresh.object)?.attributes ?? []).filter(a => !a.config.workflow).slice(0, 3).map(a => [a.slug, '…'])))}'`}</pre>
          <button type="button" className={btn} onClick={() => setFresh(null)}>Đã chép</button>
        </div>
      )}

      <form className="rounded-lg ring-1 ring-gray-800 p-3 grid gap-2 sm:grid-cols-5 items-end" onSubmit={async e => {
        e.preventDefault()
        if (await define({ ...form, upsert_by: form.upsert_by || undefined })) setForm(f => ({ ...f, slug: '', name: '' }))
      }}>
        <label className="text-xs text-gray-400 space-y-1">Mã (slug)<input id="hook-slug" required pattern="[a-z][a-z0-9_]*" className={field} value={form.slug} onChange={e => setForm({ ...form, slug: e.target.value })} placeholder="form_lien_he" /></label>
        <label className="text-xs text-gray-400 space-y-1">Tên<input id="hook-name" className={field} value={form.name} onChange={e => setForm({ ...form, name: e.target.value })} placeholder="Form liên hệ" /></label>
        <label className="text-xs text-gray-400 space-y-1">Tạo vào<select id="hook-object" className={field} value={form.object} onChange={e => setForm({ ...form, object: e.target.value, upsert_by: '' })}>
          {schema.objects.map(o => <option key={o.slug} value={o.slug}>{o.plural}</option>)}</select></label>
        <label className="text-xs text-gray-400 space-y-1">Trùng theo<select id="hook-upsert" className={field} value={form.upsert_by} onChange={e => setForm({ ...form, upsert_by: e.target.value })}>
          <option value="">— luôn tạo mới —</option>
          {obj?.attributes.filter(a => !a.config.workflow).map(a => <option key={a.slug} value={a.slug}>{a.name}</option>)}</select></label>
        <button type="submit" className={btnPrimary}>+ Webhook</button>
      </form>

      <ul className="space-y-2">
        {hooks.length === 0 && <li className="text-sm text-gray-500">Chưa có webhook nào.</li>}
        {hooks.map(h => (
          <li key={h.id} className={`rounded-lg ring-1 ring-gray-800 p-3 space-y-1.5 ${h.enabled ? '' : 'opacity-60'}`}>
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-medium text-gray-100">{h.name || h.slug}</span>
              <span className="text-xs text-gray-500">→ {schema.objects.find(o => o.slug === h.object)?.plural ?? h.object}{h.upsert_by ? ` · trùng theo ${h.upsert_by}` : ''}</span>
              {!h.enabled && <Chip text="tắt" />}
              <span className="ml-auto flex gap-1.5">
                <button type="button" className={btn} onClick={() => navigator.clipboard?.writeText(url(h))}>Chép URL</button>
                <button type="button" className={btn} onClick={() => define({ slug: h.slug, name: h.name, object: h.object, upsert_by: h.upsert_by, disabled: h.enabled })}>{h.enabled ? 'Tắt' : 'Bật'}</button>
                <button type="button" className={btn} onClick={() => { if (window.confirm?.('Đổi secret? Secret cũ ngừng hoạt động ngay.') !== false) define({ slug: h.slug, name: h.name, object: h.object, upsert_by: h.upsert_by, disabled: !h.enabled, rotate: true }) }}>Đổi secret</button>
                <button type="button" className={btn + ' text-red-300'} onClick={async () => {
                  if (window.confirm?.(`Xoá webhook ${h.slug}?`) === false) return
                  try { await call('bop.hooks.delete', { slug: h.slug }); await load() } catch (e) { setErr(errText(e)) }
                }}>Xoá</button>
              </span>
            </div>
            <code className="block text-xs text-gray-400 break-all">{url(h)}</code>
            <div className="text-xs text-gray-500">{h.calls} lần gọi{h.last_at ? ` · gần nhất ${ago(h.last_at)}` : ''}{h.last_error && <span className="text-red-300"> · lỗi: {h.last_error}</span>}</div>
          </li>
        ))}
      </ul>
    </div>
  )
}
