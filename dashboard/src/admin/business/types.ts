// Shapes of the Business Object Platform as the bop.* RPC returns them
// (internal/bop). Only the fields the dashboard reads are typed.

export type Call = (method: string, params?: any) => Promise<any>

export interface Option { value: string; label?: string; color?: string }

export interface Attribute {
  id: string; slug: string; name: string; type: string
  required?: boolean; unique?: boolean; multi?: boolean; position: number
  config: { options?: Option[]; target?: string; inverse?: string; max?: number; currency?: string; default?: any; workflow?: string }
}

export interface Access { read?: string; write?: string; create?: string; delete?: string; owner_attrs?: string[] }

export interface BObject {
  id: string; slug: string; singular: string; plural: string; description?: string
  title_attr?: string; access: Access; attributes: Attribute[]
}

export interface State { key: string; name?: string; category: 'todo' | 'in_progress' | 'done'; color?: string }
export interface Workflow { slug: string; object: string; attribute: string; initial: string; states: State[]; transitions: { key: string; name?: string; from?: string[]; to: string; fields?: string[] }[] }
export interface BList { slug: string; name: string; object: string; attributes: Attribute[] }
export interface Pipeline { slug: string; object: string; on: any[]; jobs: Record<string, { needs?: string[]; uses: string }> }

export interface Filter { and?: Filter[]; or?: Filter[]; not?: Filter; attr?: string; op?: string; value?: any }
export interface Query { object?: string; list?: string; filter?: Filter; sort?: { attr: string; dir?: string }[]; limit?: number; offset?: number }
export interface Metric { op: string; attr?: string }
export interface View {
  slug: string; name: string; layout: 'table' | 'board' | 'timeline' | 'dashboard'
  query: Query; config: { columns?: string[]; group_by?: string; start?: string; end?: string; metrics?: Metric[] }
}

export interface Schema {
  objects: BObject[]; workflows?: Workflow[]; lists?: BList[]; pipelines?: Pipeline[]; views?: View[]; rules?: Rule[]; runners?: string[]
}

export interface RecordT {
  id: string; object: string; title: string; data: Record<string, any>
  created_by: string; created_at: string; updated_at: string
}
export interface Entry { id: string; list: string; record: RecordT; data: Record<string, any>; created_at: string }
export interface Result { total: number; records?: RecordT[]; entries?: Entry[] }
export interface Column { key: string; label: string; color?: string; records?: RecordT[]; entries?: Entry[] }
export interface Group { key: any; count: number; values?: Record<string, number> }
export interface ViewResult { view: View; total: number; rows?: Result; columns?: Column[]; groups?: Group[] }

export interface Available { workflow: string; key: string; name?: string; from: string; to: string; fields?: string[]; missing?: string[] }
export interface Note { id: string; record?: string; title: string; body: string; version: number; created_by: string; updated_by: string; updated_at: string }
export interface EventT { id: number; record_id?: string; object?: string; kind: string; actor: string; data?: any; at: string }
export interface Backlink { object: string; attribute: string; record: string; title: string }
export interface Context {
  record: RecordT; object: BObject
  related?: { attribute: string; object: string; records: RecordT[] }[]
  backlinks?: Backlink[]; lists?: Entry[]; notes?: Note[]; mentioned_in?: Note[]
  transitions?: Available[]; activity?: EventT[]
  links?: LinkT[]; automation?: RuleRun[]
}
/** A record's link to a room, task or message, with what coord knows now. */
export interface LinkT {
  record: string; kind: 'room' | 'task' | 'message'; ref: string; title?: string; state?: string
  created_by: string; created_at: string
  name?: string; status?: string; who?: string; text?: string; channel?: string; thread?: string; missing?: boolean
}
export interface When { event?: string; transition?: string; state?: string; attribute?: string; list?: string; pipeline?: string; every?: string }
export interface RuleAction { type: string; id?: string; attribute?: string; value?: any; transition?: string; object?: string; values?: Record<string, any>; pipeline?: string; uses?: string; with?: Record<string, any> }
export interface Rule { slug: string; name?: string; description?: string; object: string; disabled?: boolean; when: When; if?: Filter; do: RuleAction[] }
export interface RuleRun { id: string; rule: string; record: string; trigger: string; event?: Record<string, any>; status: string; log?: string; error?: string; created_by: string; created_at: string; finished_at?: string }
export interface Room { id: string; name: string; kind: string; workspace?: string; archived_at?: string }
export interface JobRun { job: string; uses: string; status: string; outputs?: Record<string, any>; log?: string; error?: string; started_at?: string; finished_at?: string }
export interface Run { id: string; pipeline: string; record: string; trigger: string; status: string; error?: string; created_by: string; created_at: string; finished_at?: string; outputs?: Record<string, any>; jobs?: JobRun[] }
export interface Grant { subject: string; level: 'view' | 'edit' }
export interface Hit { kind: 'record' | 'note'; id: string; object?: string; title: string; snippet: string }
export interface AppT { slug: string; name: string; version: string; description?: string }
export interface Installed { slug: string; version: string; installed_at: string }

export const errText = (e: any) => String(e?.message ?? e)
