import { personName, usePeople } from '../lib/session'

// Who is talking, at a glance. Three agents and a person share every room,
// and a monospace name in gray made them one voice: each gets a color and a
// round badge, the same everywhere it appears.

type Look = { badge: string; name: string; ring: string; soft: string }

const LOOKS: Record<string, Look> = {
  bomclaw: { badge: 'bg-sky-500 text-white', name: 'text-sky-300', ring: 'ring-sky-500/40', soft: 'bg-sky-500/10' },
  bomclaw2: { badge: 'bg-emerald-500 text-white', name: 'text-emerald-300', ring: 'ring-emerald-500/40', soft: 'bg-emerald-500/10' },
  bomclaw3: { badge: 'bg-violet-500 text-white', name: 'text-violet-300', ring: 'ring-violet-500/40', soft: 'bg-violet-500/10' },
}
const PERSON: Look = { badge: 'bg-amber-500 text-white', name: 'text-amber-300', ring: 'ring-amber-500/40', soft: 'bg-amber-500/10' }
const OTHERS: Look[] = [
  { badge: 'bg-orange-500 text-white', name: 'text-orange-300', ring: 'ring-orange-500/40', soft: 'bg-orange-500/10' },
  { badge: 'bg-blue-500 text-white', name: 'text-blue-300', ring: 'ring-blue-500/40', soft: 'bg-blue-500/10' },
  { badge: 'bg-red-500 text-white', name: 'text-red-300', ring: 'ring-red-500/40', soft: 'bg-red-500/10' },
]

const PEOPLE = new Set(['owner', 'you', 'bạn', 'user'])

// Other people get colors of their own: with several people in a room, one
// amber for everyone made every human the same voice again.
const FOLKS: Look[] = [
  { badge: 'bg-teal-500 text-white', name: 'text-teal-300', ring: 'ring-teal-500/40', soft: 'bg-teal-500/10' },
  { badge: 'bg-pink-500 text-white', name: 'text-pink-300', ring: 'ring-pink-500/40', soft: 'bg-pink-500/10' },
  { badge: 'bg-lime-600 text-white', name: 'text-lime-300', ring: 'ring-lime-500/40', soft: 'bg-lime-500/10' },
  { badge: 'bg-cyan-600 text-white', name: 'text-cyan-300', ring: 'ring-cyan-500/40', soft: 'bg-cyan-500/10' },
]

function hash(id: string): number {
  let h = 0
  for (const c of id) h = (h * 31 + c.charCodeAt(0)) >>> 0
  return h
}

/** The look of an author. You are always amber; other people a color each. */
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
  const dim = size === 'sm' ? 'w-4 h-4 text-[9px]' : size === 'lg' ? `w-9 h-9 text-sm ${person || PEOPLE.has(id) ? 'rounded-full' : 'rounded-lg'}` : 'w-6 h-6 text-[11px]'
  const name = person ? personName(id, people, meID) : id
  const full = person && people[id] ? people[id].display_name || people[id].username || id : name
  return (
    <span title={name}
      className={`inline-grid place-items-center shrink-0 font-semibold ${size === 'lg' ? '' : 'rounded-full'} ${dim} ${l.badge}`}>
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
      <span className={`truncate font-semibold ${size === 'sm' ? 'text-[11px]' : 'text-[13px]'} ${l.name}`}>
        {person ? personName(id, people, meID) : id}
      </span>
    </span>
  )
}
