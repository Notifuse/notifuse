// A deploy replaces the hashed files of the build. A tab opened before it still asks for the old
// ones when it first visits a page, and the server no longer has them. Vite reports each such
// failure (a script or a stylesheet) as a `vite:preloadError` event on the window.
//
// While the router is showing a new page (or the first one), the page reloads to pick up the new
// build: the person is leaving the current page anyway, and its unsaved-changes guards have already
// run. A failure outside a navigation does not reload: a hovered link tries again when clicked, and
// a dialog that loads on demand shows its own message. A reload is skipped when one happened less
// than RELOAD_WINDOW_MS ago, so a file missing from the new build too ends in an error, not a loop.

export const PRELOAD_RELOAD_KEY = 'notifuse.preload-reload-at'
export const RELOAD_WINDOW_MS = 30_000

interface FlagStorage {
  getItem: (key: string) => string | null
  setItem: (key: string, value: string) => void
}

interface PreloadErrorDeps {
  storage: FlagStorage
  reload: () => void
  /** Whether the router is loading the page it is about to show. */
  isNavigating: () => boolean
  now: () => number
}

export function handlePreloadError({ storage, reload, isNavigating, now }: PreloadErrorDeps): void {
  if (!isNavigating()) return
  try {
    const last = Number(storage.getItem(PRELOAD_RELOAD_KEY))
    const elapsed = now() - last
    if (last > 0 && elapsed >= 0 && elapsed < RELOAD_WINDOW_MS) return
    storage.setItem(PRELOAD_RELOAD_KEY, String(now()))
  } catch {
    // Without storage nothing would stop a reload loop: the error reaches the page's error view.
    return
  }
  reload()
}

interface RouterStateLike {
  state: { status: string; resolvedLocation?: unknown }
}

/** True while the router loads a page it will show: a navigation, or the first page of the tab. */
export function routerIsNavigating(router: RouterStateLike): boolean {
  return router.state.status === 'pending' || router.state.resolvedLocation === undefined
}
