// A deploy replaces the hashed files of the build. A tab opened before it still asks for the old
// ones when it first visits a page, and the server no longer has them. Vite reports each such
// failure (a script or a stylesheet) as a `vite:preloadError` event on the window.
//
// While the router loads another page (or the first one), the tab reloads to pick up the new build:
// the person is leaving the page on screen, and a navigation that an unsaved-changes guard holds
// back never starts loading. A page that only rewrites its own search parameters stays on screen,
// so that does not count. A failure outside a navigation does not reload: a hovered link tries
// again when clicked, and a part of a page that loads on demand says it could not load
// (components/common/LazyLoadBoundary.tsx).
//
// A reload is skipped when one happened less than RELOAD_WINDOW_MS ago, or when this tab was
// opened by our own reload less than AFTER_RELOAD_MS ago, however slowly its files fail. So a file
// missing from the new build too does not reload the tab in a loop: the failure goes on to the
// router, as it would without this handler.

export const PRELOAD_RELOAD_KEY = 'notifuse.preload-reload-at'
export const RELOAD_WINDOW_MS = 30_000
export const AFTER_RELOAD_MS = 10 * 60_000

interface FlagStorage {
  getItem: (key: string) => string | null
  setItem: (key: string, value: string) => void
}

interface PreloadErrorDeps {
  storage: FlagStorage
  reload: () => void
  /** Whether the router is loading a page it is about to show in place of the current one. */
  isNavigating: () => boolean
  now: () => number
  /** When this tab's document started loading (performance.timeOrigin). */
  timeOrigin: number
}

export function handlePreloadError({ storage, reload, isNavigating, now, timeOrigin }: PreloadErrorDeps): void {
  if (!isNavigating()) return
  try {
    const last = Number(storage.getItem(PRELOAD_RELOAD_KEY))
    const elapsed = now() - last
    if (last > 0 && elapsed >= 0) {
      if (elapsed < RELOAD_WINDOW_MS) return
      // Recorded shortly before this tab started: the reload that opened it.
      const openedByOurReload = last <= timeOrigin && last >= timeOrigin - RELOAD_WINDOW_MS
      if (openedByOurReload && elapsed < AFTER_RELOAD_MS) return
    }
    storage.setItem(PRELOAD_RELOAD_KEY, String(now()))
  } catch {
    // Without storage nothing would stop a reload loop, so the tab does not reload.
    return
  }
  reload()
}

interface RouterStateLike {
  state: {
    status: string
    location: { pathname: string }
    resolvedLocation?: { pathname: string }
  }
}

/**
 * True while the router loads a page it will show: the first page of the tab, or a navigation to
 * another path. A navigation that only changes the search parameters of the page on screen keeps it.
 */
export function routerIsNavigating(router: RouterStateLike): boolean {
  const { status, location, resolvedLocation } = router.state
  if (resolvedLocation === undefined) return true
  return status === 'pending' && location.pathname !== resolvedLocation.pathname
}

interface PreloadWindow {
  addEventListener: (type: string, listener: () => void) => void
  sessionStorage: FlagStorage
  location: { reload: () => void }
  performance: { timeOrigin: number }
}

/** Reloads the tab when a file of an old build fails to load during a navigation (see above). */
export function installPreloadReload(router: RouterStateLike, win: PreloadWindow): void {
  // Read through the methods, so a browser that refuses storage throws inside the guarded calls.
  const storage: FlagStorage = {
    getItem: (key) => win.sessionStorage.getItem(key),
    setItem: (key, value) => win.sessionStorage.setItem(key, value)
  }
  win.addEventListener('vite:preloadError', () =>
    handlePreloadError({
      storage,
      reload: () => win.location.reload(),
      isNavigating: () => routerIsNavigating(router),
      now: Date.now,
      timeOrigin: win.performance.timeOrigin
    })
  )
}
