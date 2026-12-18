import { useState } from 'react'
import { tokens } from '../format'
import { PluginsOrIO } from './PluginsView'
import type { TraceIO } from './hooks/useTraceIO'
import { dur, usd } from './lib/fmt'
import { summarise } from './lib/payload'
import { FOCUS, LEVEL_CHIP, typeStyle } from './lib/style'
import { runDuration, runStart, type Bounds, type TNode, type Tree } from './lib/tree'

interface Props {
  tree: Tree
  selectedId: string
  matches: Set<string> | null
  bounds: Bounds
  io: TraceIO
  now: number
  onSelect: (id: string) => void
}

export default function TraceLog({ tree, selectedId, matches, bounds, io, now, onSelect }: Props) {
  const [chrono, setChrono] = useState(true)
  const [open, setOpen] = useState<Set<string>>(new Set())
  const list: TNode[] = chrono
    ? [...tree.order].sort((a, b) => runStart(a.run) - runStart(b.run))
    : tree.order

  const toggle = (id: string) => {
    setOpen(s => { const n = new Set(s); n.has(id) ? n.delete(id) : n.add(id); return n })
    io.request([id])
  }

  return (
    <div className="h-full flex flex-col min-h-0">
      <div className="flex items-center gap-2 px-2 py-1 border-b border-gray-800 text-xs shrink-0">
        <span className="text-gray-500">Thứ tự</span>
        {(['time', 'tree'] as const).map(k => (
          <button key={k} type="button" onClick={() => setChrono(k === 'time')} aria-pressed={chrono === (k === 'time')}
            className={`px-2 py-0.5 rounded ring-1 ${FOCUS} ${chrono === (k === 'time') ? 'ring-indigo-500/50 bg-indigo-500/10 text-indigo-200' : 'ring-gray-700 text-gray-400'}`}>
            {k === 'time' ? 'Thời gian' : 'Cây'}
          </button>
        ))}
        <span className="ml-auto text-gray-600">{list.length} dòng</span>
      </div>
      <div className="flex-1 min-h-0 overflow-auto">
        {list.map(n => {
          const r = n.run
          const ts = typeStyle(r.run_type)
          const isOpen = open.has(r.id)
          const sum = r.run_type === 'tool' ? summarise(r, io.get(r.id)?.inputs) : null
          const matched = !!matches?.has(r.id)
          const dim = !!matches && matches.size > 0 && !matched
          return (
            <div key={r.id} className={`border-b border-gray-800/50 ${r.id === selectedId ? 'bg-indigo-500/10' : ''} ${matched ? 'bg-yellow-500/10' : ''} ${dim ? 'opacity-40' : ''}`}>
              <div className="flex items-center gap-2 px-2 py-1 text-xs">
                <button type="button" aria-expanded={isOpen} aria-label="Xem IO" onClick={() => toggle(r.id)}
                  className={`w-4 text-gray-500 hover:text-gray-200 ${FOCUS}`}>{isOpen ? '▾' : '▸'}</button>
                <span className="font-mono text-gray-500 w-16 shrink-0 text-right">+{dur(Math.max(0, runStart(r) - bounds.t0))}</span>
                <span className={`text-[11px] px-1 rounded ring-1 shrink-0 ${ts.chip}`}>{r.run_type}</span>
                <button type="button" onClick={() => onSelect(r.id)} className={`text-left truncate min-w-0 flex-1 text-gray-200 hover:underline ${FOCUS}`}
                  style={chrono ? undefined : { paddingLeft: n.depth * 10 }}>
                  {r.name}{sum && <span className="text-gray-500 font-mono ml-2">{sum}</span>}
                </button>
                {n.level !== 'DEFAULT' && <span className={`text-[9px] px-1 rounded ring-1 ${LEVEL_CHIP[n.level]}`}>{n.level}</span>}
                <span className="font-mono text-gray-400 w-14 text-right shrink-0">{dur(runDuration(r, now))}</span>
                <span className="font-mono text-gray-500 w-14 text-right shrink-0">{r.cost_usd > 0 ? usd(r.cost_usd) : r.input_tokens + r.output_tokens > 0 ? tokens(r.input_tokens + r.output_tokens) : ''}</span>
              </div>
              {isOpen && (
                <div className="px-3 pb-3 pl-8">
                  <PluginsOrIO run={r} io={io.get(r.id)} error={io.error(r.id)} onRetry={() => io.retry(r.id)} />
                </div>
              )}
            </div>
          )
        })}
      </div>
    </div>
  )
}
