import { useEffect, useSyncExternalStore } from 'react'

// The phone layout: below md the dashboard is a stack of full screens with a
// tab bar, as Slack's app is, instead of columns side by side.
//
//   Home → room → thread, each covering the one before it
//
// Every step is a history entry, so the phone's own Back (the edge swipe, the
// Android button) and the ‹ in the header are the same thing.

const PHONE = typeof matchMedia === 'function' ? matchMedia('(max-width: 767.98px)') : null

export const isPhone = () => !!PHONE?.matches

export function usePhone(): boolean {
  return useSyncExternalStore(
    cb => { PHONE?.addEventListener('change', cb); return () => PHONE?.removeEventListener('change', cb) },
    isPhone,
  )
}

/** Typing on glass: Enter makes a new line and the button sends, as in
 *  Slack's app. A narrow desktop window keeps Enter-to-send. */
export const touchTyping = () => isPhone() && matchMedia('(pointer: coarse)').matches

/** pushEntry adds a history entry that remembers it was reached from inside
 *  the dashboard, which is what lets ‹ go back instead of guessing. */
export function pushEntry(href: string) {
  history.pushState({ inApp: true }, '', href)
}

/** goBack is ‹: the entry before this one when we came from it, else (a link
 *  opened cold) the screen this one belongs under. */
export function goBack(up: () => void) {
  if (history.state?.inApp) history.back()
  else up()
}

/** Keeps the app exactly as tall as what is visible. iOS lays the keyboard
 *  over the page without resizing it, which hides the composer; --app-h
 *  follows the visual viewport, and html.kb-open drops the tab bar. */
export function useAppHeight() {
  useEffect(() => {
    const vv = window.visualViewport
    if (!vv) return
    const root = document.documentElement
    let tallest = 0
    let width = 0
    const apply = () => {
      // Pinched in: the viewport is small because it is a magnifier.
      if (vv.scale > 1.01) return
      if (!isPhone()) {
        root.style.removeProperty('--app-h')
        root.classList.remove('kb-open')
        return
      }
      if (vv.width !== width) { width = vv.width; tallest = 0 } // rotated
      tallest = Math.max(tallest, vv.height)
      const typing = !!document.activeElement?.matches('input, textarea, select, [contenteditable="true"]')
      root.style.setProperty('--app-h', `${Math.round(vv.height)}px`)
      root.classList.toggle('kb-open', typing && tallest - vv.height > 120)
      // Safari also scrolls the page up to the field; the app has already
      // made room for it.
      if (vv.offsetTop > 0 && document.activeElement?.closest('[data-composer]')) window.scrollTo(0, 0)
    }
    apply()
    vv.addEventListener('resize', apply)
    vv.addEventListener('scroll', apply)
    PHONE?.addEventListener('change', apply)
    return () => {
      vv.removeEventListener('resize', apply)
      vv.removeEventListener('scroll', apply)
      PHONE?.removeEventListener('change', apply)
    }
  }, [])
}
