import type { CSSProperties } from 'react'
import { personName, usePeople } from '../lib/session'

// Who is talking, at a glance. Three agents and a person share every room,
// and a monospace name in gray made them one voice: each gets a color and a
// round badge, the same everywhere it appears.

// One palette: every color is the same lightness and chroma, only the hue
// moves (see .av-badge / .av-name in editor-theme.css, checked for AA by
// `npm run check:contrast`). People are a calm neutral circle, agents a hued
// rounded square — the shape and the BOT tag say who is who, the hue says
// which one.
type Look = { h: number; c: number }

const LOOKS: Record<string, Look> = {
  bomclaw: { h: 240, c: 0.11 },
  bomclaw2: { h: 165, c: 0.1 },
  bomclaw3: { h: 295, c: 0.11 },
}
const PERSON: Look = { h: 260, c: 0.03 }
const OTHERS: Look[] = [
  { h: 60, c: 0.1 },
  { h: 205, c: 0.1 },
  { h: 330, c: 0.1 },
]

const PEOPLE = new Set(['owner', 'you', 'bạn', 'user'])

// Other people get a faint hue of their own: with several people in a room,
// one neutral for everyone made every human the same voice again.
const FOLKS: Look[] = [
  { h: 190, c: 0.045 },
  { h: 150, c: 0.045 },
  { h: 320, c: 0.045 },
  { h: 80, c: 0.045 },
]

function hash(id: string): number {
  let h = 0
  for (const c of id) h = (h * 31 + c.charCodeAt(0)) >>> 0
  return h
}

/** The look of an author. You are the neutral one; other people a faint hue each. */
export function agentLook(id: string, isPerson = false): Look {
  if (isPerson || PEOPLE.has(id)) {
    const me = usePeople.getState().meID
    if (id === me || (PEOPLE.has(id) && id !== 'owner')) return PERSON
    return FOLKS[hash(id) % FOLKS.length]
  }
  if (LOOKS[id]) return LOOKS[id]
  return OTHERS[hash(id) % OTHERS.length]
}

/** What the badge says: "1", "2", "3" for the numbered agents, else initials. */
function mark(id: string, isPerson: boolean, name = ''): string {
  if (isPerson || PEOPLE.has(id)) {
    const words = name.trim().split(/\s+/).filter(Boolean)
    if (name && name !== 'bạn' && words.length) {
      return (words.length > 1 ? words[0][0] + words[words.length - 1][0] : words[0].slice(0, 2)).toUpperCase()
    }
    return 'B'
  }
  const n = id.match(/(\d+)$/)
  if (/^bomclaw\d*$/.test(id)) return n ? n[1] : '1'
  return id.replace(/[^A-Za-z0-9]/g, '').slice(0, 2).toUpperCase() || '?'
}

export function AgentAvatar({ id, person = false, size = 'md' }: { id: string; person?: boolean; size?: 'sm' | 'md' | 'lg' }) {
  const people = usePeople(s => s.people)
  const meID = usePeople(s => s.meID)
  const l = agentLook(id, person)
  // lg is the chat's message avatar: a person is a circle, an agent a rounded
  // square, so who is a bot reads from the shape before the name is read.
  const dim = size === 'sm' ? 'w-4 h-4 text-[9px]' : size === 'lg' ? `w-9 h-9 text-sm ${person || PEOPLE.has(id) ? 'rounded-full' : 'rounded-lg'}` : 'w-6 h-6 text-[12px]'
  const name = person ? personName(id, people, meID) : id
  const full = person && people[id] ? people[id].display_name || people[id].username || id : name
  return (
    <span title={name}
      style={{ '--av-h': l.h, '--av-c': l.c } as CSSProperties}
      className={`av-badge inline-grid place-items-center shrink-0 font-semibold ${size === 'lg' ? '' : person || PEOPLE.has(id) ? 'rounded-full' : 'rounded-md'} ${dim}`}>
      {mark(id, person, full)}
    </span>
  )
}

/** Avatar and name, colored. */
export function AgentName({ id, person = false, size = 'md' }: { id: string; person?: boolean; size?: 'sm' | 'md' }) {
  const people = usePeople(s => s.people)
  const meID = usePeople(s => s.meID)
  const l = agentLook(id, person)
  return (
    <span className="inline-flex items-center gap-1.5 min-w-0">
      <AgentAvatar id={id} person={person} size={size} />
      <span style={{ '--av-h': l.h, '--av-c': l.c } as CSSProperties}
        className={`av-name truncate font-semibold ${size === 'sm' ? 'text-[12px]' : 'text-[13px]'}`}>
        {person ? personName(id, people, meID) : id}
      </span>
    </span>
  )
}
