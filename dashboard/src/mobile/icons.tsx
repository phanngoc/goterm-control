import type { ReactNode } from 'react'

// One stroke icon per page, for the tab bar and the "Thêm" list.
const svg = (d: ReactNode) => (
  <svg viewBox="0 0 24 24" className="h-6 w-6" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round" aria-hidden>{d}</svg>
)

export const PAGE_ICON: Record<string, ReactNode> = {
  home: svg(<path d="M4 11l8-7 8 7v8a1.500 1.500 0 0 1-1.500 1.500H15V15H9v5.500H5.500A1.500 1.500 0 0 1 4 19z" />),
  dms: svg(<path d="M4 5h16v11h-8l-4.500 4v-4H4z" />),
  inbox: svg(<path d="M6 10a6 6 0 0 1 12 0c0 5 2 6 2 7H4c0-1 2-2 2-7zM10 20.500h4" />),
  tasks: svg(<><rect x="4" y="4" width="16" height="16" rx="3" /><path d="M8 12.200l2.800 2.800L16 9.500" /></>),
  more: svg(<><circle cx="5.500" cy="12" r="1.300" fill="currentColor" /><circle cx="12" cy="12" r="1.300" fill="currentColor" /><circle cx="18.500" cy="12" r="1.300" fill="currentColor" /></>),
  workspace: svg(<><rect x="5" y="3.500" width="14" height="17" rx="2" /><path d="M9 8h2M13 8h2M9 12h2M13 12h2M10 20.500V16h4v4.500" /></>),
  agents: svg(<><rect x="4.500" y="8" width="15" height="11" rx="3" /><path d="M12 8V4.500M9 13v1M15 13v1" /></>),
  network: svg(<path d="M12 3.500l7.500 3v5c0 4.500-3 7.500-7.500 9-4.500-1.500-7.500-4.500-7.500-9v-5z" />),
  business: svg(<><rect x="3.500" y="8" width="17" height="11.500" rx="2" /><path d="M9 8V5h6v3M3.500 13h17" /></>),
  wiki: svg(<path d="M5 5.500A2 2 0 0 1 7 3.500h12v14H7a2 2 0 0 0-2 2zM5 19.500a1.500 1.500 0 0 0 1.500 1H19" />),
  schedules: svg(<><circle cx="12" cy="12" r="8.500" /><path d="M12 7.500V12l3 2" /></>),
  infra: svg(<><rect x="4" y="4.500" width="16" height="6" rx="1.500" /><rect x="4" y="13.500" width="16" height="6" rx="1.500" /><path d="M7.500 7.500h.01M7.500 16.500h.01" /></>),
  traces: svg(<path d="M3.500 12.500h4l2.500-7 4 13 2.500-6h4" />),
  access: svg(<><circle cx="8" cy="12" r="4" /><path d="M12 12h8.500M17 12v3" /></>),
  notes: svg(<path d="M5 4h14v11l-5 5H5zM14 20v-5h5M8.500 8.500h7M8.500 12h4" />),
  plugins: svg(<path d="M9 5a2 2 0 0 1 4 0v2h5v4.500a2 2 0 0 1 0 4V20H5v-4.500a2 2 0 0 0 0-4V7h4z" />),
  accounts: svg(<><circle cx="12" cy="8" r="3.800" /><path d="M4.500 20c.8-4 3.800-6 7.500-6s6.700 2 7.500 6" /></>),
  connectors: svg(<path d="M9 3.500v5M15 3.500v5M6.500 8.500h11V12a5.500 5.500 0 0 1-11 0zM12 17.500v3" />),
  settings: svg(<><path d="M4 7h9M17 7h3M4 17h3M11 17h9" /><circle cx="15" cy="7" r="2" /><circle cx="9" cy="17" r="2" /></>),
}
