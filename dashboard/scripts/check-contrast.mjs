// Checks the chat/wiki colour tokens in src/editor-theme.css against WCAG AA.
// Reads the :root (dark) and html.light blocks, so the numbers are the real
// ones. Text pairs need 4.5:1.
import { readFileSync } from 'node:fs'

const css = readFileSync(new URL('../src/editor-theme.css', import.meta.url), 'utf8')
function block(sel) {
  const m = css.match(new RegExp(`${sel}\\s*\\{([^}]*)\\}`))
  return Object.fromEntries([...m[1].matchAll(/--c-([\w-]+):\s*(#[0-9a-fA-F]{6})/g)].map(x => [x[1], x[2]]))
}
const dark = block(':root')
const light = { ...dark, ...block('html\\.light') }

const lum = hex => {
  const c = [1, 3, 5].map(i => parseInt(hex.slice(i, i + 2), 16) / 255)
    .map(v => (v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4))
  return 0.2126 * c[0] + 0.7152 * c[1] + 0.0722 * c[2]
}
const ratio = (a, b) => { const [x, y] = [lum(a), lum(b)].sort((p, q) => q - p); return (x + 0.05) / (y + 0.05) }

// [foreground token, background token, minimum]
const pairs = [
  ['fg', 'surface', 4.5], ['fg', 'surface-raised', 4.5], ['fg', 'surface-hover', 4.5], ['fg', 'surface-sunken', 4.5],
  ['fg-muted', 'surface', 4.5], ['fg-muted', 'surface-raised', 4.5], ['fg-muted', 'surface-sunken', 4.5],
  ['fg-subtle', 'surface', 4.5], ['fg-subtle', 'surface-raised', 4.5],
  ['accent-fg', 'surface', 4.5], ['accent-fg', 'surface-raised', 4.5], ['accent-fg', 'accent-soft', 4.5],
  ['mention-fg', 'mention', 4.5], ['fg', 'mention-me', 4.5],
  ['code-fg', 'surface-sunken', 4.5],
  ['hl-keyword', 'surface-sunken', 4.5], ['hl-string', 'surface-sunken', 4.5], ['hl-number', 'surface-sunken', 4.5],
  ['hl-comment', 'surface-sunken', 4.5], ['hl-title', 'surface-sunken', 4.5], ['hl-attr', 'surface-sunken', 4.5],
  ['ok', 'surface', 4.5], ['warn', 'surface', 4.5], ['danger', 'surface', 4.5],
]
let bad = 0
for (const [name, t] of [['dark', dark], ['light', light]]) {
  for (const [f, b, min] of pairs) {
    const r = ratio(t[f], t[b])
    const ok = r >= min
    if (!ok) bad++
    console.log(`${ok ? 'ok  ' : 'FAIL'} ${name.padEnd(5)} ${f.padEnd(11)} on ${b.padEnd(15)} ${r.toFixed(2)}:1 (min ${min})`)
  }
  // white text on the filled accent button
  const w = ratio('#ffffff', t.accent)
  if (w < 4.5) bad++
  console.log(`${w >= 4.5 ? 'ok  ' : 'FAIL'} ${name.padEnd(5)} white       on accent          ${w.toFixed(2)}:1 (min 4.5)`)
}
process.exit(bad ? 1 : 0)
