import { useEffect, useState, type KeyboardEvent } from 'react'

// How a line reaches an agent that is in the middle of a turn: what Claude
// Code and Codex let you do while the model works.
//
//   Enter        steer: read at the agent's next step, nothing is stopped
//   Tab          queue: answered after this turn, as a turn of its own
//   Esc          stop the turn; the draft stays, and Enter then sends it to
//                be answered right after the stop
//   ■ Cắt ngang  stop and send in one press (with no draft, just stop)
//
// When the agent is idle, a line is just sent and none of this shows.

export type SendMode = 'send' | 'steer' | 'queue' | 'interrupt'

export interface SendModes {
  busy: boolean
  stopping: boolean
  hasDraft: boolean
  canStop: boolean
  /** The mode Enter sends with now. */
  enterMode: SendMode
  enter: () => void
  /** Tab. False when it was not taken, so Tab keeps its usual job. */
  tab: () => boolean
  /** Esc. False when it was not taken. */
  escape: () => boolean
  queue: () => void
  /** End the turn, nothing said (a Dừng button elsewhere on the screen). */
  stop: () => void
  /** ■ Cắt ngang: stop and send, or only stop when there is nothing to send. */
  interrupt: () => void
}

export function useSendModes({ busy, hasDraft, send, stop }: {
  /** An agent is mid-turn in this conversation. */
  busy: boolean
  hasDraft: boolean
  /** Sends the draft; resolves true once it is posted. */
  send: (mode: SendMode) => Promise<boolean>
  /** Ends the turn with nothing said; resolves true when the stop was taken.
   *  Absent where a stop would do more than end a turn (it cancels a task
   *  run): Esc then does nothing and ■ needs a draft. */
  stop?: () => Promise<boolean>
}): SendModes {
  const [stopping, setStopping] = useState(false)
  // The turn is gone: the next line is an ordinary one again.
  useEffect(() => { if (!busy) setStopping(false) }, [busy])
  // A stop the turn never honoured should not hold the box forever.
  useEffect(() => {
    if (!stopping) return
    const t = setTimeout(() => setStopping(false), 20000)
    return () => clearTimeout(t)
  }, [stopping])

  // While a turn is being stopped, a steered line would land in a turn that
  // is about to die: it waits for the stop instead and is answered next.
  const enterMode: SendMode = !busy ? 'send' : stopping ? 'queue' : 'steer'

  const doStop = async () => {
    if (!stop || stopping) return
    setStopping(true)
    if (!(await stop().catch(() => false))) setStopping(false)
  }
  const doSend = async (mode: SendMode) => {
    const ok = await send(mode)
    // A conversation turn cut this way is on its way out: what is typed next
    // waits for it. A task's run is followed by the next run at once, which
    // reads whatever is queued, so nothing needs holding there.
    if (ok && mode === 'interrupt' && stop) setStopping(true)
  }

  return {
    busy, stopping, hasDraft, canStop: !!stop, enterMode,
    enter: () => { void doSend(enterMode) },
    tab: () => {
      if (!busy || !hasDraft) return false
      void doSend('queue')
      return true
    },
    escape: () => {
      if (!busy || !stop || stopping) return false
      void doStop()
      return true
    },
    queue: () => { if (hasDraft) void doSend(busy ? 'queue' : 'send') },
    stop: () => { void doStop() },
    interrupt: () => {
      if (hasDraft) void doSend(stopping ? 'queue' : 'interrupt')
      else void doStop()
    },
  }
}

const btn = 'h-7 max-md:h-10 shrink-0 inline-flex items-center gap-1 rounded-md px-2.5 text-xs font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-40'
const kbd = 'max-sm:hidden font-mono text-[11px] opacity-70'

/** The buttons for a busy agent: ■ Cắt ngang · Xếp hàng · Gửi vào lượt. */
export function SendModeButtons({ m, sending, disabled }: { m: SendModes; sending?: boolean; disabled?: boolean }) {
  const off = disabled || sending
  if (m.stopping) {
    return (
      <div className="flex shrink-0 flex-wrap items-center justify-end gap-1.5">
        <span className={`${btn} text-amber-200 ring-1 ring-amber-500/40 bg-amber-500/10`} aria-live="polite">Đang dừng…</span>
        <button type="button" onClick={m.enter} disabled={off || !m.hasDraft}
          title="Trả lời ngay khi lượt này dừng (Enter)"
          className={`${btn} bg-brand text-white hover:bg-brand-hover`}>
          {sending ? 'Đang gửi…' : 'Gửi'} <span className={kbd}>↵</span>
        </button>
      </div>
    )
  }
  return (
    <div className="flex shrink-0 flex-wrap items-center justify-end gap-1.5">
      <button type="button" onClick={m.interrupt} disabled={off || (!m.hasDraft && !m.canStop)}
        title={m.hasDraft ? 'Dừng lượt đang chạy, trả lời tin này ngay' : 'Dừng lượt đang chạy (Esc)'}
        className={`${btn} text-amber-200 ring-1 ring-amber-500/50 bg-amber-500/10 hover:bg-amber-500/20`}>
        <span className="inline-block h-2 w-2 rounded-[2px] bg-current" />Cắt ngang
      </button>
      <button type="button" onClick={m.queue} disabled={off || !m.hasDraft}
        title="Chờ lượt này xong rồi trả lời, thành lượt riêng (Tab)"
        className={`${btn} text-fg-muted ring-1 ring-line-strong hover:bg-surface-hover hover:text-fg`}>
        Xếp hàng <span className={kbd}>⇥</span>
      </button>
      <button type="button" onClick={m.enter} disabled={off || !m.hasDraft}
        title="Agent đọc ở bước kế tiếp, không dừng việc đang làm (Enter)"
        className={`${btn} bg-brand text-white hover:bg-brand-hover`}>
        {sending ? 'Đang gửi…' : 'Gửi vào lượt'} <span className={kbd}>↵</span>
      </button>
    </div>
  )
}

/** Key handling for a plain textarea: Enter / Tab / Esc as above,
 *  Shift+Enter a new line, IME composition never a send. */
export function textareaKeys(m: SendModes) {
  return (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.nativeEvent.isComposing) return
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault()
      m.enter()
    } else if (e.key === 'Tab' && !e.shiftKey && m.tab()) {
      e.preventDefault()
    } else if (e.key === 'Escape' && m.escape()) {
      e.preventDefault()
    }
  }
}
