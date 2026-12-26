import { useCallback, useEffect, useState } from 'react'
import { goBack, isPhone, pushEntry } from '../../lib/phone'
import OptimizePane from './OptimizePane'
import TraceList, { DEFAULT_FILTERS, type ListFilters } from './TraceList'
import TraceView, { type ViewKind } from './TraceView'
import { readParam, writeParams } from './hooks/useUrlParams'
import { FOCUS } from './lib/style'

type Call = (method: string, params?: any) => Promise<any>
type Tab = 'traces' | 'optimize'

/** The Traces pane: a list and a stats page under two tabs. The open trace is
 *  addressed by ?trace=&obs=&view= (and ?tab=optimize for the stats page),
 *  written with replaceState so a copied address reopens the same place. */
export default function TracesPane({ call, agents }: { call: Call; agents: string[] }) {
  const [tab, setTab] = useState<Tab>(() => (readParam('tab') === 'optimize' ? 'optimize' : 'traces'))
  const [traceId, setTraceId] = useState(() => readParam('trace'))
  const [obs, setObs] = useState(() => readParam('obs'))
  const urlView = (): ViewKind => (['timeline', 'log'].includes(readParam('view')) ? readParam('view') : 'tree') as ViewKind
  const [filters, setFilters] = useState<ListFilters>(DEFAULT_FILTERS)

  const openTrace = useCallback((id: string) => {
    setObs(''); setTraceId(id); setTab('traces')
    // On a phone a trace is a screen of its own: Back leaves it for the list.
    if (isPhone() && readParam('trace') !== id) pushEntry(location.pathname + location.search)
    writeParams({ trace: id, obs: null, tab: null })
  }, [])
  const back = useCallback(() => {
    const up = () => { setTraceId(''); writeParams({ trace: null, obs: null }) }
    if (isPhone()) goBack(up); else up()
  }, [])
  useEffect(() => {
    const read = () => { setTraceId(readParam('trace')); setObs(readParam('obs')) }
    window.addEventListener('popstate', read)
    return () => window.removeEventListener('popstate', read)
  }, [])
  const goTab = (t: Tab) => { setTab(t); writeParams({ tab: t === 'optimize' ? 'optimize' : null }) }
  // A tag click becomes a search over the list, as in the old viewer.
  const tagSearch = useCallback((q: string) => {
    setFilters(f => ({ ...f, search: q }))
    setTab('traces'); setTraceId('')
    writeParams({ trace: null, obs: null, tab: null })
  }, [])

  const tabBtn = (t: Tab, label: string) => (
    <button type="button" role="tab" aria-selected={tab === t} onClick={() => goTab(t)}
      className={`px-4 py-2 text-sm -mb-px border-b-2 ${FOCUS} ${tab === t ? 'border-indigo-400 text-indigo-200' : 'border-transparent text-gray-500 hover:text-gray-300'}`}>{label}</button>
  )

  return (
    <div className="h-full flex flex-col min-h-0">
      <div role="tablist" className="flex border-b border-gray-800 shrink-0 px-2">
        {tabBtn('traces', 'Traces')}
        {tabBtn('optimize', 'Tối ưu')}
      </div>
      <div className="flex-1 min-h-0 relative">
        <div className={`h-full ${tab === 'traces' ? '' : 'hidden'}`}>
          <TraceList call={call} agents={agents} filters={filters} onFilters={setFilters}
            active={tab === 'traces' && !traceId} selectedId={traceId} onOpen={openTrace} />
          {traceId && tab === 'traces' && (
            <div className="absolute inset-0 bg-gray-950">
              <TraceView key={traceId} call={call} traceId={traceId} initialObs={obs} initialView={urlView()}
                onBack={back} onOpenTrace={openTrace} onTagSearch={tagSearch} />
            </div>
          )}
        </div>
        {tab === 'optimize' && <OptimizePane call={call} agents={agents} onOpenTrace={openTrace} />}
      </div>
    </div>
  )
}
