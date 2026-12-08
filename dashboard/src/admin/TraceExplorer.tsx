// The trace viewer moved to ./trace/ (list, tree / timeline / log, detail
// panel, session view and the Tối ưu stats page). This stays as the import
// AdminView already uses.
import TracesPane from './trace/TracesPane'

export default function TraceExplorer(props: { call: (method: string, params?: any) => Promise<any>; agents: string[] }) {
  return <TracesPane {...props} />
}
