import { create } from 'zustand'

// Who is signed in, which workspace they are looking at, and the names of the
// people they share it with.
//
// Until workspaces the dashboard had one human, "owner", and every person-
// authored line was "bạn". With several people in a room a line needs a real
// name, and the components that draw one (AgentName, deep in every message)
// should not need it threaded through ten props — so it lives here.

export type Role = 'owner' | 'admin' | 'member'

export interface Workspace {
  id: string
  slug: string
  name: string
  created_by: string
  created_at: string
  role?: Role
}

export interface Account {
  id: string
  username: string
  email?: string
  display_name: string
  platform_admin: boolean
  workspace_id: string
  role: Role | ''
  totp_enabled?: boolean
}

/** What /api/me answers. */
export interface Me {
  enabled: boolean
  username: string
  account?: Account
  workspace?: Workspace
  workspaces: Workspace[]
  signup: 'closed' | 'invite' | 'open'
  recovery_codes_left?: number
}

/** What /api/auth/config answers, before anyone signs in. */
export interface AuthConfig {
  enabled: boolean
  signup: 'closed' | 'invite' | 'open'
  /** Anyone may sign up with an email; the account waits for the superadmin to approve it. */
  email_signup?: boolean
  /** After signing up, a person creates their own workspace. */
  self_serve?: boolean

  bootstrap: boolean
  accounts: boolean
  /** "Forgot password" emails a link; otherwise the operator makes one. */
  reset_by_email?: boolean
  /** "Sign in with Google" is offered. */
  google?: boolean
}

export interface WorkspaceMember {
  kind: 'user' | 'agent'
  id: string
  role: Role
  joined_at: string
  username?: string
  email?: string
  display_name: string
  online?: boolean
}

/** isOperator: the person who runs this machine. Without auth (a local
 *  install) that is whoever is at the browser. */
export function isOperator(me: Me): boolean {
  return !me.enabled || !!me.account?.platform_admin
}

/** canManage: may invite, remove and re-role people in this workspace. */
export function canManage(me: Me): boolean {
  return isOperator(me) || me.account?.role === 'owner' || me.account?.role === 'admin'
}

interface PeopleState {
  meID: string
  people: Record<string, WorkspaceMember>
  setMe: (id: string) => void
  setMembers: (list: WorkspaceMember[]) => void
}

export const usePeople = create<PeopleState>(set => ({
  meID: 'owner',
  people: {},
  setMe: meID => set({ meID }),
  setMembers: list => set({
    people: Object.fromEntries(list.filter(m => m.kind === 'user').map(m => [m.id, m])),
  }),
}))

/** personName is what a person is called on screen; "bạn" for yourself. */
export function personName(id: string, people: Record<string, WorkspaceMember>, meID: string): string {
  if (id === meID || id === 'you') return 'bạn'
  const p = people[id]
  if (p) return p.display_name || p.username || id
  if (id === 'owner' || id === 'user') return 'owner'
  return id
}

/** APIError keeps the server's JSON, so a caller can see e.g. totp_required. */
export class APIError extends Error {
  data: any
  constructor(msg: string, data: any) { super(msg); this.data = data }
}

export async function postJSON<T = any>(path: string, body: unknown): Promise<T> {
  const r = await fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
  const data = await r.json().catch(() => ({}))
  if (!r.ok) {
    if (r.status === 429) throw new APIError('Thử quá nhiều lần — đợi một phút rồi thử lại', data)
    throw new APIError(data?.error || `HTTP ${r.status}`, data)
  }
  return data as T
}

/** switchWorkspace moves the session and reloads: the socket's identity is
 *  read at the handshake, so a clean start is the honest way to change it. */
export async function switchWorkspace(id: string) {
  await postJSON('/api/workspace/switch', { workspace_id: id })
  location.href = '/app/'
}
