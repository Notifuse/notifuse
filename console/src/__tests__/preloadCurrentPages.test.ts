import { describe, it, expect, vi, afterEach } from 'vitest'
import { preloadCurrentPages } from '../lib/preloadCurrentPages'
import { router } from '../router'

interface Preloadable {
  preload: () => Promise<void>
}

const componentOf = (id: string): Preloadable =>
  (router.routesById as Record<string, { options: { component: Preloadable } }>)[id].options.component

describe('preloadCurrentPages', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('starts loading the page of a workspace URL with the real router', () => {
    const logs = componentOf('/console/workspace/$workspaceId/logs')
    const broadcasts = componentOf('/console/workspace/$workspaceId/broadcasts')
    const logsPreload = vi.spyOn(logs, 'preload').mockResolvedValue(undefined)
    const broadcastsPreload = vi.spyOn(broadcasts, 'preload').mockResolvedValue(undefined)
    const location = router.buildLocation({
      to: '/console/workspace/$workspaceId/logs',
      params: { workspaceId: 'w1' }
    })

    preloadCurrentPages(router, location)

    expect(logsPreload).toHaveBeenCalledTimes(1)
    expect(broadcastsPreload).not.toHaveBeenCalled()
  })

  it('leaves a page that fails to load to the router', async () => {
    // A plain function: a vi.fn would attach its own handlers to the promise it returns, and so
    // hide an unhandled rejection.
    let calls = 0
    const failing = () => {
      calls++
      return Promise.reject(new Error('gone'))
    }
    const fake = {
      matchRoutes: () => [{ routeId: 'layout' }, { routeId: 'page' }],
      routesById: { layout: { options: { component: {} } }, page: { options: { component: { preload: failing } } } }
    }
    const unhandled = vi.fn()
    process.on('unhandledRejection', unhandled)
    expect(() => preloadCurrentPages(fake, {})).not.toThrow()
    await new Promise((resolve) => setTimeout(resolve, 0))
    process.off('unhandledRejection', unhandled)
    expect(calls).toBe(1)
    expect(unhandled).not.toHaveBeenCalled()
  })
})
