import { describe, it, expect, vi } from 'vitest'
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  lazyRouteComponent
} from '@tanstack/react-router'
import { handlePreloadError, PRELOAD_RELOAD_KEY, RELOAD_WINDOW_MS, routerIsNavigating } from '../lib/preloadError'

interface FakeStorage {
  getItem: (key: string) => string | null
  setItem: (key: string, value: string) => void
}

function memoryStorage(initial: Record<string, string> = {}): FakeStorage & { data: Record<string, string> } {
  const data = { ...initial }
  return {
    data,
    getItem: (key) => (key in data ? data[key] : null),
    setItem: (key, value) => {
      data[key] = value
    }
  }
}

function throwingStorage(): FakeStorage {
  const fail = () => {
    throw new Error('storage disabled')
  }
  return { getItem: fail, setItem: fail }
}

const NOW = 1_800_000_000_000

describe('handlePreloadError', () => {
  // Every combination of: navigating or not, and when the last reload happened.
  const lastReloads: Array<[string, Record<string, string>, boolean]> = [
    ['never', {}, true],
    ['just now', { [PRELOAD_RELOAD_KEY]: String(NOW - 1_000) }, false],
    ['just inside the window', { [PRELOAD_RELOAD_KEY]: String(NOW - RELOAD_WINDOW_MS + 1) }, false],
    ['at the end of the window', { [PRELOAD_RELOAD_KEY]: String(NOW - RELOAD_WINDOW_MS) }, true],
    ['an hour ago', { [PRELOAD_RELOAD_KEY]: String(NOW - 3_600_000) }, true],
    ['in the future (clock moved back)', { [PRELOAD_RELOAD_KEY]: String(NOW + 60_000) }, true],
    ['unreadable', { [PRELOAD_RELOAD_KEY]: 'garbage' }, true]
  ]

  for (const navigating of [true, false]) {
    it.each(lastReloads)(`navigating=${navigating}, last reload %s`, (_name, initial, reloadsWhenNavigating) => {
      const storage = memoryStorage(initial)
      const reload = vi.fn()
      handlePreloadError({ storage, reload, isNavigating: () => navigating, now: () => NOW })

      const reloads = navigating && reloadsWhenNavigating
      expect(reload).toHaveBeenCalledTimes(reloads ? 1 : 0)
      expect(storage.data[PRELOAD_RELOAD_KEY]).toBe(reloads ? String(NOW) : initial[PRELOAD_RELOAD_KEY])
    })
  }

  it('records the reload before reloading', () => {
    const storage = memoryStorage()
    const seen: Array<string | null> = []
    handlePreloadError({
      storage,
      reload: () => seen.push(storage.getItem(PRELOAD_RELOAD_KEY)),
      isNavigating: () => true,
      now: () => NOW
    })
    expect(seen).toEqual([String(NOW)])
  })

  it('reloads once when every load of the tab fails, then lets the error show', () => {
    const storage = memoryStorage()
    const reload = vi.fn()
    let now = NOW
    // Each load of the new build fails again within a couple of seconds.
    for (let load = 0; load < 5; load++) {
      handlePreloadError({ storage, reload, isNavigating: () => true, now: () => now })
      now += 2_000
    }
    expect(reload).toHaveBeenCalledTimes(1)
  })

  it('does not reload without storage', () => {
    const reload = vi.fn()
    handlePreloadError({ storage: throwingStorage(), reload, isNavigating: () => true, now: () => NOW })
    expect(reload).not.toHaveBeenCalled()
  })
})

describe('routerIsNavigating', () => {
  it('is true for the first page and a navigation, false for a hover preload', async () => {
    let release!: () => void
    const gate = new Promise<void>((resolve) => (release = resolve))
    const root = createRootRoute()
    const home = createRoute({ getParentRoute: () => root, path: '/', component: () => null })
    const page = createRoute({
      getParentRoute: () => root,
      path: '/page',
      component: lazyRouteComponent(() => gate.then(() => ({ default: () => null })))
    })
    const router = createRouter({
      routeTree: root.addChildren([home, page]),
      history: createMemoryHistory({ initialEntries: ['/'] })
    })
    const wait = () => new Promise((resolve) => setTimeout(resolve, 10))

    // Before the first page has shown, nothing on screen can be lost.
    expect(routerIsNavigating(router)).toBe(true)
    await router.load()
    expect(routerIsNavigating(router)).toBe(false)

    const preload = router.preloadRoute({ to: '/page' } as never)
    await wait()
    expect(routerIsNavigating(router)).toBe(false)

    const navigation = router.navigate({ to: '/page' } as never)
    await wait()
    expect(routerIsNavigating(router)).toBe(true)

    release()
    await navigation
    await preload
    expect(routerIsNavigating(router)).toBe(false)
  })
})
