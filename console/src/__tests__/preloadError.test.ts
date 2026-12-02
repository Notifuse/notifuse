import { describe, it, expect, vi } from 'vitest'
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  lazyRouteComponent
} from '@tanstack/react-router'
import {
  AFTER_RELOAD_MS,
  handlePreloadError,
  installPreloadReload,
  PRELOAD_RELOAD_KEY,
  RELOAD_WINDOW_MS,
  routerIsNavigating
} from '../lib/preloadError'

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
// This tab opened long before any of the reloads below, unless a test says otherwise.
const OPENED_LONG_AGO = NOW - 5 * 3_600_000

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
      handlePreloadError({
        storage,
        reload,
        isNavigating: () => navigating,
        now: () => NOW,
        timeOrigin: OPENED_LONG_AGO
      })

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
      now: () => NOW,
      timeOrigin: OPENED_LONG_AGO
    })
    expect(seen).toEqual([String(NOW)])
  })

  it('reloads once when every load of the tab fails, then lets the error show', () => {
    const storage = memoryStorage()
    const reload = vi.fn()
    let now = NOW
    // Each load of the new build fails again within a couple of seconds.
    for (let load = 0; load < 5; load++) {
      handlePreloadError({ storage, reload, isNavigating: () => true, now: () => now, timeOrigin: now - 1_000 })
      now += 2_000
    }
    expect(reload).toHaveBeenCalledTimes(1)
  })

  it('reloads once when every load of the tab fails slowly, then lets the error show', () => {
    const storage = memoryStorage()
    let opened = NOW - 1_000
    let now = opened
    let reloads = 0
    // A proxy answers each missing file after a long timeout: every failure comes a minute after
    // the navigation that asked for it, well past RELOAD_WINDOW_MS. A reload opens a new tab.
    for (let navigation = 0; navigation < 5; navigation++) {
      now += 60_000
      handlePreloadError({
        storage,
        reload: () => {
          reloads++
          opened = now + 500
          now = opened
        },
        isNavigating: () => true,
        now: () => now,
        timeOrigin: opened
      })
    }
    expect(reloads).toBe(1)
  })

  // A tab that our own reload opened: the reload was recorded just before the tab started.
  const afterOurReload: Array<[string, number, number, boolean]> = [
    ['a minute after', NOW - 500, NOW - 500 + 60_000, false],
    ['just inside the window after it', NOW - 500, NOW - 500 + AFTER_RELOAD_MS - 1, false],
    ['at the end of the window after it', NOW - 500, NOW - 500 + AFTER_RELOAD_MS, true],
    [
      'when the reload was recorded just over RELOAD_WINDOW_MS before the tab opened',
      NOW - RELOAD_WINDOW_MS - 1,
      NOW + 60_000,
      true
    ],
    [
      'when the reload was recorded exactly RELOAD_WINDOW_MS before the tab opened',
      NOW - RELOAD_WINDOW_MS,
      NOW + 60_000,
      false
    ],
    // A reload this tab asked for that did not happen (the person stayed on a leave-page prompt).
    ['when the reload was recorded after the tab opened', NOW + 1_000, NOW + 60_000, true]
  ]
  it.each(afterOurReload)('in a tab opened by our reload, fails %s', (_name, last, now, reloads) => {
    const storage = memoryStorage({ [PRELOAD_RELOAD_KEY]: String(last) })
    const reload = vi.fn()
    handlePreloadError({ storage, reload, isNavigating: () => true, now: () => now, timeOrigin: NOW })
    expect(reload).toHaveBeenCalledTimes(reloads ? 1 : 0)
  })

  it('does not reload without storage', () => {
    const reload = vi.fn()
    handlePreloadError({
      storage: throwingStorage(),
      reload,
      isNavigating: () => true,
      now: () => NOW,
      timeOrigin: OPENED_LONG_AGO
    })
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

  it('is false while the page on screen only rewrites its own search parameters', async () => {
    let release!: () => void
    const root = createRootRoute()
    const list = createRoute({
      getParentRoute: () => root,
      path: '/list',
      validateSearch: (search: Record<string, unknown>) => ({ q: String(search.q ?? '') }),
      loaderDeps: ({ search }) => ({ q: search.q }),
      loader: ({ deps }) => (deps.q ? new Promise<void>((resolve) => (release = resolve)) : undefined),
      component: () => null
    })
    const router = createRouter({
      routeTree: root.addChildren([list]),
      history: createMemoryHistory({ initialEntries: ['/list'] })
    })
    await router.load()

    const navigation = router.navigate({ to: '/list', search: { q: 'shoes' } } as never)
    await new Promise((resolve) => setTimeout(resolve, 10))
    expect(router.state.status).toBe('pending')
    expect(routerIsNavigating(router)).toBe(false)

    release()
    await navigation
  })
})

describe('installPreloadReload', () => {
  function fakeWindow() {
    const target = new EventTarget()
    const reload = vi.fn()
    const win = {
      addEventListener: (type: string, listener: () => void) => target.addEventListener(type, listener),
      sessionStorage: memoryStorage(),
      location: { reload },
      performance: { timeOrigin: Date.now() - 3_600_000 }
    }
    const failLoad = () => target.dispatchEvent(new Event('vite:preloadError'))
    return { win, reload, failLoad }
  }

  function gatedRouter() {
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
    return { router, release }
  }

  const wait = () => new Promise((resolve) => setTimeout(resolve, 10))

  it('reloads when a file fails while the first page loads', () => {
    const { router } = gatedRouter()
    const { win, reload, failLoad } = fakeWindow()
    installPreloadReload(router, win)
    failLoad()
    expect(reload).toHaveBeenCalledTimes(1)
  })

  it('does not reload on a failed hover preload, and reloads on a failed navigation', async () => {
    const { router, release } = gatedRouter()
    const { win, reload, failLoad } = fakeWindow()
    installPreloadReload(router, win)
    await router.load()

    const preload = router.preloadRoute({ to: '/page' } as never)
    await wait()
    failLoad()
    expect(reload).not.toHaveBeenCalled()

    const navigation = router.navigate({ to: '/page' } as never)
    await wait()
    failLoad()
    expect(reload).toHaveBeenCalledTimes(1)

    release()
    await navigation
    await preload
  })

  it('does not reload when the browser refuses storage', () => {
    const { router } = gatedRouter()
    const { win, reload, failLoad } = fakeWindow()
    installPreloadReload(router, {
      ...win,
      get sessionStorage(): never {
        throw new Error('SecurityError')
      }
    })
    failLoad()
    expect(reload).not.toHaveBeenCalled()
  })
})
