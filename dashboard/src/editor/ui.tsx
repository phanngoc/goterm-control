import type { ReactNode } from 'react'

// Toolbar pieces shared by the chat composer and the wiki editor.

export function ToolButton({ title, active, disabled, onClick, children, className = '' }: {
  title: string; active?: boolean; disabled?: boolean; onClick: () => void; children: ReactNode; className?: string
}) {
  return (
    <button
      type="button" title={title} aria-label={title} aria-pressed={active} disabled={disabled}
      // mousedown, not click, keeps the editor's selection: a button that
      // takes focus first would collapse what you meant to format.
      onMouseDown={e => e.preventDefault()}
      onClick={onClick}
      className={`grid h-7 min-w-7 shrink-0 cursor-pointer place-items-center rounded-md px-1 text-[13px] transition-colors duration-150 focus-visible:outline-2 focus-visible:outline-accent-fg disabled:cursor-not-allowed disabled:opacity-40 ${
        active ? 'bg-accent-soft text-accent-fg' : 'text-fg-muted hover:bg-surface-hover hover:text-fg'
      } ${className}`}
    >
      {children}
    </button>
  )
}

export function Sep() {
  return <span className="mx-1 h-4 w-px shrink-0 bg-line" aria-hidden />
}

const svg = (d: ReactNode) => (
  <svg viewBox="0 0 20 20" className="h-4 w-4" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden>{d}</svg>
)

export const I = {
  bold: <span className="font-bold">B</span>,
  italic: <span className="font-serif italic">I</span>,
  strike: <span className="line-through">S</span>,
  code: svg(<><path d="m7 6-4 4 4 4" /><path d="m13 6 4 4-4 4" /></>),
  link: svg(<><path d="M8.5 11.5a3.2 3.2 0 0 0 4.5 0l2.5-2.5a3.2 3.2 0 0 0-4.5-4.5l-.8.8" /><path d="M11.5 8.5a3.2 3.2 0 0 0-4.5 0L4.500 11a3.2 3.2 0 0 0 4.5 4.500l.8-.8" /></>),
  bullets: svg(<><path d="M8 5h9M8 10h9M8 15h9" /><circle cx="3.800" cy="5" r=".6" fill="currentColor" /><circle cx="3.800" cy="10" r=".6" fill="currentColor" /><circle cx="3.800" cy="15" r=".6" fill="currentColor" /></>),
  numbers: svg(<><path d="M9 5h8M9 10h8M9 15h8" /><path d="M3.500 4.200 4.600 3.600V7M3.400 12.500c0-.9 1.700-.9 1.700.1 0 .9-1.800 1.300-1.800 2.400h1.900" strokeWidth="1.200" /></>),
  tasks: svg(<><rect x="2.500" y="3" width="4" height="4" rx=".8" /><path d="m3.300 5 .8.8 1.400-1.600" /><path d="M9.500 5h7.500M9.500 15h7.500" /><rect x="2.500" y="13" width="4" height="4" rx=".8" /></>),
  quote: svg(<><path d="M4 6v8" strokeWidth="2.200" /><path d="M8 7h9M8 10h9M8 13h6" /></>),
  codeBlock: svg(<><rect x="2.500" y="3.500" width="15" height="13" rx="2" /><path d="m7.500 8-2 2 2 2M12.500 8l2 2-2 2" /></>),
  table: svg(<><rect x="2.500" y="3.500" width="15" height="13" rx="2" /><path d="M2.500 8h15M2.500 12h15M8 3.500v13" /></>),
  info: svg(<><circle cx="10" cy="10" r="7.500" /><path d="M10 9v4.500" /><circle cx="10" cy="6.400" r=".5" fill="currentColor" /></>),
  rule: svg(<path d="M3 10h14" strokeWidth="2" />),
  undo: svg(<><path d="M5 8h7a4 4 0 0 1 0 8H8" /><path d="m8 4.500-3.500 3.500L8 11.500" /></>),
  redo: svg(<><path d="M15 8H8a4 4 0 0 0 0 8h4" /><path d="m12 4.500 3.500 3.500-3.500 3.500" /></>),
  h1: <span className="text-[12px] font-bold">H1</span>,
  h2: <span className="text-[12px] font-bold">H2</span>,
  h3: <span className="text-[12px] font-bold">H3</span>,
  text: <span className="text-[13px] font-semibold">¶</span>,
}
