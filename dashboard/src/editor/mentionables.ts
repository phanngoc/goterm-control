import { create } from 'zustand'

// Who can be @-mentioned: the workspace's agents and people. The server wakes
// an agent when a message body contains @its-id, so mentioning is nothing but
// text; this list only feeds the composer's autocomplete and the chip a known
// @name gets when it is shown.

export interface Mentionable {
  /** What follows the @ — an agent id or a person's username. */
  id: string
  kind: 'agent' | 'user'
  /** What the person is called, when that is not the id. */
  label?: string
  /** The person's account id, when it differs from the username; for the avatar. */
  uid?: string
}

// The server only treats @name as a mention if it looks like this.
const VALID = /^[A-Za-z][A-Za-z0-9_-]{1,31}$/

/** A business record, found by the Business Object Platform's search. */
export interface RecordHit { id: string; object?: string; title: string; snippet?: string }

interface State {
  /** Looks records up for the @ list; absent when there is no business platform. */
  searchRecords?: (q: string, signal: AbortSignal) => Promise<RecordHit[]>
  setSearch: (f?: State['searchRecords']) => void
  items: Mentionable[]
  names: ReadonlySet<string>
  set: (items: Mentionable[]) => void
}

export const useMentionables = create<State>(set => ({
  items: [],
  names: new Set(),
  setSearch: searchRecords => set({ searchRecords }),
  set: items => {
    const ok = items.filter(i => VALID.test(i.id))
    set({ items: ok, names: new Set(ok.map(i => i.id.toLowerCase())) })
  },
}))
