import { useMemo, useState } from 'react'
import { btn, btnPrimary, field } from './fields'
import { errText, type BObject, type Call } from './types'

// Import a CSV into an object — Attio's way into a new workspace. The file is
// parsed here (nothing is uploaded but the rows), columns are matched to
// attributes by slug or name and can be re-mapped, "Kiểm tra" runs the whole
// import as a dry run, and only "Nhập" writes. Values are converted by type on
// the server (1.234.567 ₫, 05/11/2026, "vip; late"), the same code a webhook uses.

/** RFC 4180-ish: quotes, "" escapes, newlines inside quotes; , or ; separator. */
export function parseCSV(text: string): string[][] {
  text = text.replace(/^﻿/, '')
  const first = text.split('\n', 1)[0] ?? ''
  const sep = (first.match(/;/g)?.length ?? 0) > (first.match(/,/g)?.length ?? 0) ? ';'
    : (first.match(/\t/g)?.length ?? 0) > (first.match(/,/g)?.length ?? 0) ? '\t' : ','
  const rows: string[][] = []
  let row: string[] = [], cell = '', q = false
  for (let i = 0; i < text.length; i++) {
    const c = text[i]
    if (q) {
      if (c === '"') { if (text[i + 1] === '"') { cell += '"'; i++ } else q = false }
      else cell += c
    } else if (c === '"' && cell === '') q = true
    else if (c === sep) { row.push(cell); cell = '' }
    else if (c === '\n' || c === '\r') {
      if (c === '\r' && text[i + 1] === '\n') i++
      row.push(cell); cell = ''
      if (row.some(x => x !== '')) rows.push(row)
      row = []
    } else cell += c
  }
  row.push(cell)
  if (row.some(x => x !== '')) rows.push(row)
  return rows
}

type Report = { created: number; updated: number; skipped: number; errors?: { row: number; error: string }[]; ignored?: string[] }

const norm = (s: string) => s.trim().toLowerCase().replace(/[\s-]+/g, '_')

export default function ImportDialog({ call, obj, onDone, onClose }: {
  call: Call; obj: BObject; onDone: () => void; onClose: () => void
}) {
  const [text, setText] = useState('')
  const [map, setMap] = useState<Record<string, string>>({})
  const [upsert, setUpsert] = useState('')
  const [report, setReport] = useState<(Report & { dry: boolean }) | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')

  const writable = obj.attributes.filter(a => !a.config.workflow)
  const table = useMemo(() => parseCSV(text), [text])
  const head = table[0] ?? []
  const body = table.slice(1)
  // Auto-match a header to an attribute by slug or name, unless re-mapped.
  const target = (h: string) => map[h] ?? writable.find(a => a.slug === norm(h) || a.name.toLowerCase() === h.trim().toLowerCase())?.slug ?? ''
  const uniqueAttrs = writable.filter(a => a.unique || ['email', 'phone', 'url', 'text'].includes(a.type))

  const rows = () => body.map(r => {
    const o: Record<string, string> = {}
    head.forEach((h, i) => { const t = target(h); if (t && r[i] !== undefined) o[t] = r[i] })
    return o
  })

  const run = async (dry: boolean) => {
    setBusy(true); setErr('')
    try {
      const r: Report = await call('bop.records.import', { object: obj.slug, rows: rows(), import: { upsert_by: upsert || undefined, dry_run: dry } })
      setReport({ ...r, dry })
      if (!dry) onDone()
    } catch (e) { setErr(errText(e)) } finally { setBusy(false) }
  }

  const readFile = (f?: File) => {
    if (!f) return
    const rd = new FileReader()
    rd.onload = () => { setText(String(rd.result ?? '')); setMap({}); setReport(null) }
    rd.readAsText(f)
  }

  return (
    <div className="space-y-3 text-sm">
      <p className="text-gray-400">Dòng đầu là tên cột. Cột được ghép với trường của {obj.singular} theo tên. Số kiểu <code>1.234.567</code>, ngày <code>05/11/2026</code>, nhiều giá trị cách nhau bằng <code>;</code> đều đọc được.</p>
      <div className="flex flex-wrap items-center gap-2">
        <input id="bop-import-file" type="file" accept=".csv,text/csv,.tsv,text/plain" className="text-xs" onChange={e => readFile(e.target.files?.[0])} />
        <span className="text-xs text-gray-500">hoặc dán vào ô dưới</span>
      </div>
      <textarea id="bop-import-text" aria-label="CSV" className={field + ' font-mono text-xs min-h-28'} value={text}
        placeholder={`${writable.slice(0, 4).map(a => a.slug).join(',')}\n…`} onChange={e => { setText(e.target.value); setReport(null) }} />

      {head.length > 0 && <>
        <div className="text-xs text-gray-400">{body.length} dòng · ghép cột:</div>
        <div className="max-h-56 overflow-y-auto rounded-md ring-1 ring-gray-800 divide-y divide-gray-800">
          {head.map((h, i) => (
            <div key={h + i} className="grid grid-cols-[1fr_auto_1fr] items-center gap-2 px-2 py-1">
              <span className="truncate text-gray-200" title={body[0]?.[i]}>{h} <span className="text-gray-500">{body[0]?.[i] ? `· ${body[0][i].slice(0, 24)}` : ''}</span></span>
              <span className="text-gray-600">→</span>
              <select aria-label={`Cột ${h}`} className={field + ' py-0.5 text-xs'} value={target(h)} onChange={e => { setMap(m => ({ ...m, [h]: e.target.value })); setReport(null) }}>
                <option value="">— bỏ qua —</option>
                {writable.map(a => <option key={a.slug} value={a.slug}>{a.name} ({a.type})</option>)}
              </select>
            </div>
          ))}
        </div>
        <label className="flex items-center gap-2 text-xs text-gray-400">
          Trùng thì cập nhật theo
          <select id="bop-import-upsert" className={field + ' w-auto py-0.5 text-xs'} value={upsert} onChange={e => { setUpsert(e.target.value); setReport(null) }}>
            <option value="">— luôn tạo mới —</option>
            {uniqueAttrs.map(a => <option key={a.slug} value={a.slug}>{a.name}</option>)}
          </select>
        </label>
      </>}

      {err && <div role="alert" className="rounded-md bg-red-500/10 ring-1 ring-red-500/30 px-3 py-2 text-red-300 whitespace-pre-wrap">{err}</div>}
      {report && (
        <div className="rounded-md ring-1 ring-gray-800 px-3 py-2 space-y-1" data-testid="import-report">
          <div className="text-gray-200">{report.dry ? 'Kiểm tra (chưa ghi): ' : 'Đã nhập: '}
            <b className="text-emerald-300">{report.created}</b> tạo mới · <b className="text-indigo-300">{report.updated}</b> cập nhật · {report.skipped} dòng trống
            {!!report.errors?.length && <> · <b className="text-red-300">{report.errors.length}</b> lỗi</>}</div>
          {!!report.ignored?.length && <div className="text-xs text-gray-500">Bỏ qua cột: {report.ignored.join(', ')}</div>}
          {report.errors?.slice(0, 8).map(e => <div key={e.row} className="text-xs text-red-300">Dòng {e.row}: {e.error}</div>)}
        </div>
      )}
      <div className="flex gap-2">
        <button type="button" className={btn} disabled={busy || !body.length} onClick={() => run(true)}>Kiểm tra</button>
        <button type="button" className={btnPrimary} disabled={busy || !body.length} onClick={() => run(false)}>{busy ? 'Đang nhập…' : `Nhập ${body.length} dòng`}</button>
        <button type="button" className={btn + ' ml-auto'} onClick={onClose}>Đóng</button>
      </div>
    </div>
  )
}
