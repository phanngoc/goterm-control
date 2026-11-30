// One status pill for the whole room view: the card in the chat and the
// session panel both draw "xong" / "lỗi" from here, so a state has one look.
// Colours are the semantic tokens of editor-theme.css (AA-checked there), so
// light and dark both follow; red is only ever for an actual failure.
export const PILL_BASE = 'inline-flex items-center gap-1 shrink-0 whitespace-nowrap px-1.5 py-px rounded-full ring-1 text-[10px] font-medium'

export const PILL_TONE = {
  neutral: 'text-fg-muted bg-surface-sunken ring-line-strong',
  ok: 'text-ok bg-ok/10 ring-ok/40',
  warn: 'text-warn bg-warn/10 ring-warn/40',
  danger: 'text-danger bg-danger/10 ring-danger/40',
  accent: 'text-accent-fg bg-accent-soft ring-accent-fg/30',
} as const
