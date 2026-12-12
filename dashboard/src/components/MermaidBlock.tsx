import { useEffect, useId, useState } from 'react'
import { getTheme } from '../lib/theme'

// A ```mermaid block in a wiki page, drawn as a diagram. The library is large,
// so it is imported the first time a page has one — chat and pages without a
// diagram never load it. securityLevel 'strict' keeps the diagram's labels
// from carrying script or clickable javascript: links.

type Mermaid = typeof import('mermaid').default
let loading: Promise<Mermaid> | null = null
let themed = ''

// The dashboard is dark unless <html> has the `light` class (lib/theme.ts).
const dark = () => getTheme() === 'dark'

async function load(): Promise<Mermaid> {
  loading ??= import('mermaid').then(m => m.default)
  const m = await loading
  const theme = dark() ? 'dark' : 'default'
  if (themed !== theme) {
    m.initialize({ startOnLoad: false, securityLevel: 'strict', theme, fontFamily: 'inherit' })
    themed = theme
  }
  return m
}

export default function MermaidBlock({ code }: { code: string }) {
  const id = 'mmd-' + useId().replace(/[^a-zA-Z0-9]/g, '')
  const [svg, setSvg] = useState('')
  const [err, setErr] = useState('')
  const [theme, setThemeState] = useState(getTheme())
  useEffect(() => {
    const on = () => setThemeState(getTheme())
    window.addEventListener('bomclaw-theme', on)
    return () => window.removeEventListener('bomclaw-theme', on)
  }, [])

  useEffect(() => {
    let cancelled = false
    setErr('')
    load()
      .then(m => m.render(id, code))
      .then(r => { if (!cancelled) setSvg(r.svg) })
      .catch(e => {
        if (cancelled) return
        setSvg('')
        setErr(String(e?.message ?? e).split('\n').slice(0, 3).join('\n'))
        document.getElementById('d' + id)?.remove() // mermaid leaves its error box in <body>
      })
    return () => { cancelled = true }
  }, [id, code, theme])

  if (err) return (
    <div className="my-3 rounded-lg ring-1 ring-red-500/40">
      <div className="border-b border-red-500/30 bg-red-950/30 px-3 py-1 text-[12px] text-red-300">Sơ đồ Mermaid lỗi cú pháp: {err}</div>
      <pre className="m-0 overflow-x-auto px-3 py-2 font-mono text-xs"><code>{code}</code></pre>
    </div>
  )
  if (!svg) return <div className="my-3 rounded-lg px-3 py-6 text-center text-xs text-fg-subtle ring-1 ring-line">Đang vẽ sơ đồ…</div>
  return <div className="mermaid-block my-4 overflow-x-auto rounded-lg bg-surface-raised p-3 ring-1 ring-line [&_svg]:mx-auto [&_svg]:h-auto [&_svg]:max-w-full"
    dangerouslySetInnerHTML={{ __html: svg }} />
}
