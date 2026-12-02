import { useSyncExternalStore } from 'react'

export type ConsoleMode = 'mobile' | 'desktop'

/** The stored choice: `full` keeps the desktop console on a phone, `auto` follows the device. */
export const CONSOLE_VIEW_KEY = 'notifuse.console.view'

/**
 * A phone, in portrait or landscape: a coarse pointer on a narrow or short screen. A tablet, wider and
 * taller, keeps the desktop console.
 */
export const PHONE_QUERY = '(pointer: coarse) and (max-width: 767px), (pointer: coarse) and (max-height: 500px)'

export interface ConsoleModeWindow {
  localStorage: Pick<Storage, 'getItem' | 'setItem'>
  matchMedia: (query: string) => { matches: boolean }
  addEventListener: (type: 'storage', listener: (event: StorageEvent) => void) => void
}

export interface ConsoleModeSnapshot {
  mode: ConsoleMode
  /** Whether the device was a phone when the page loaded, or when the user last asked for the mobile view. */
  phone: boolean
}

export interface ConsoleModeStore {
  getSnapshot: () => ConsoleModeSnapshot
  subscribe: (listener: () => void) => () => void
  preferFull: () => void
  preferAuto: () => void
}

function readPreference(win: ConsoleModeWindow): 'full' | 'auto' {
  try {
    return win.localStorage.getItem(CONSOLE_VIEW_KEY) === 'full' ? 'full' : 'auto'
  } catch {
    // Storage blocked (private mode, a policy): the device decides.
    return 'auto'
  }
}

function isPhone(win: ConsoleModeWindow): boolean {
  try {
    return win.matchMedia(PHONE_QUERY).matches
  } catch {
    return false
  }
}

/**
 * The console's mode, decided once when the page loads and then changed only by the user: rotating a
 * phone or resizing a split screen never swaps the shell under an open page.
 */
export function createConsoleModeStore(win: ConsoleModeWindow): ConsoleModeStore {
  const decide = (phone: boolean, preference: 'full' | 'auto'): ConsoleModeSnapshot => ({
    mode: phone && preference === 'auto' ? 'mobile' : 'desktop',
    phone
  })
  let snapshot = decide(isPhone(win), readPreference(win))
  const listeners = new Set<() => void>()
  const set = (next: ConsoleModeSnapshot) => {
    if (next.mode === snapshot.mode && next.phone === snapshot.phone) return
    snapshot = next
    listeners.forEach((listener) => listener())
  }
  const write = (preference: 'full' | 'auto') => {
    try {
      win.localStorage.setItem(CONSOLE_VIEW_KEY, preference)
    } catch {
      // Not kept, but this visit still follows the choice.
    }
  }

  // Another tab switched view: follow it, keeping what this page knows about the device.
  win.addEventListener('storage', (event) => {
    if (event.key !== CONSOLE_VIEW_KEY) return
    set(decide(snapshot.phone, event.newValue === 'full' ? 'full' : 'auto'))
  })

  return {
    getSnapshot: () => snapshot,
    subscribe: (listener) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    preferFull: () => {
      write('full')
      set(decide(snapshot.phone, 'full'))
    },
    preferAuto: () => {
      write('auto')
      // Asked for explicitly, so the device is looked at again.
      set(decide(isPhone(win), 'auto'))
    }
  }
}

let defaultStore: ConsoleModeStore | null = null

/** The page's store, created on first use from the page's window. */
export function consoleModeStore(): ConsoleModeStore {
  defaultStore ??= createConsoleModeStore(window)
  return defaultStore
}

export interface UseConsoleMode extends ConsoleModeSnapshot {
  preferFull: () => void
  preferAuto: () => void
}

/** The console's mode and the user's two switches. `store` is for tests; the app uses the page's own. */
export function useConsoleMode(store: ConsoleModeStore = consoleModeStore()): UseConsoleMode {
  const snapshot = useSyncExternalStore(store.subscribe, store.getSnapshot)
  return { ...snapshot, preferFull: store.preferFull, preferAuto: store.preferAuto }
}
