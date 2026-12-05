import { useEffect } from 'react'
import { create } from 'zustand'

// How much of the screen the chrome takes, per viewer.
//
// Two sidebars sit left of a wiki page — the rooms, then the page tree — and
// together they took a third of a laptop screen from a page that is often a
// full HTML report. Each can be folded away and stays folded (remembered in
// this browser); "full page" folds both and the page's own byline, for as
// long as you are reading, and Esc brings everything back.

const read = (k: string) => { try { return localStorage.getItem(k) === '1' } catch { return false } }
const write = (k: string, v: boolean) => { try { localStorage.setItem(k, v ? '1' : '0') } catch { /* private window: not remembered */ } }

type Layout = {
  /** The rooms sidebar is folded (desktop). */
  railHidden: boolean
  /** A wiki's page tree is folded (desktop). */
  wikiNavHidden: boolean
  /** Full page: both sidebars and the page header out of the way. */
  focus: boolean
  setRailHidden: (v: boolean) => void
  setWikiNavHidden: (v: boolean) => void
  setFocus: (v: boolean) => void
}

export const useLayout = create<Layout>(set => ({
  railHidden: read('bomclaw.railHidden'),
  wikiNavHidden: read('bomclaw.wikiNavHidden'),
  focus: false,
  setRailHidden: v => { write('bomclaw.railHidden', v); set({ railHidden: v }) },
  setWikiNavHidden: v => { write('bomclaw.wikiNavHidden', v); set({ wikiNavHidden: v }) },
  setFocus: v => set({ focus: v }),
}))

/** ⌘\ (Ctrl+\) folds or unfolds the rooms sidebar; Esc leaves full page.
 *  Mounted once, by the shell that draws the sidebar. */
export function useLayoutKeys() {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const s = useLayout.getState()
      if (e.key === '\\' && (e.metaKey || e.ctrlKey)) {
        e.preventDefault()
        if (s.focus) s.setFocus(false)
        else s.setRailHidden(!s.railHidden)
      } else if (e.key === 'Escape' && s.focus) {
        // Not while typing: Esc there belongs to the field (or the editor).
        const t = e.target as HTMLElement | null
        if (t && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName))) return
        s.setFocus(false)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])
}
