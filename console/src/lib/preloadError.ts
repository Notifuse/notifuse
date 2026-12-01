// A deploy replaces the hashed files of the build. A tab opened before it still asks for the old
// ones when it first visits a page, a lazy dialog or a chart, and the server no longer has them.
// Vite reports each such failure (a script or a stylesheet) as a `vite:preloadError` event on the
// window: the page reloads once to pick up the new build. The flag stops a loop when the file is
// missing from the new build too; it is cleared once a page has loaded, so the next deploy in the
// same tab reloads again.

export const PRELOAD_RELOAD_FLAG = 'notifuse.preload-reload'

interface FlagStorage {
  getItem: (key: string) => string | null
  setItem: (key: string, value: string) => void
  removeItem: (key: string) => void
}

interface PreloadErrorDeps {
  storage: FlagStorage
  reload: () => void
}

export function handlePreloadError(event: Event, { storage, reload }: PreloadErrorDeps): void {
  try {
    if (storage.getItem(PRELOAD_RELOAD_FLAG) !== null) return
    storage.setItem(PRELOAD_RELOAD_FLAG, '1')
  } catch {
    // Without storage nothing would stop a reload loop: the error reaches the error boundary.
    return
  }
  // Prevented, Vite resolves the import instead of throwing, and the page goes away at once.
  event.preventDefault()
  reload()
}

export function clearPreloadFlag(storage: FlagStorage): void {
  try {
    storage.removeItem(PRELOAD_RELOAD_FLAG)
  } catch {
    // Nothing to clear without storage.
  }
}
