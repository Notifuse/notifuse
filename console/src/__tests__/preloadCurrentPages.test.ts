import { describe, it, expect, vi } from 'vitest'
import { preloadCurrentPages } from '../lib/preloadCurrentPages'
import { router } from '../router'

describe('preloadCurrentPages', () => {
  it('starts loading the page of the current URL before the router renders', async () => {
    const page = { preload: vi.fn(() => Promise.resolve()) }
    const layout = {}
    const fake = {
      state: { location: { pathname: '/console/workspace/w1/broadcasts' } },
      matchRoutes: vi.fn(() => [{ routeId: 'layout' }, { routeId: 'page' }]),
      routesById: { layout: { options: { component: layout } }, page: { options: { component: page } } }
    }

    await preloadCurrentPages(fake)

    expect(fake.matchRoutes).toHaveBeenCalledWith(fake.state.location)
    expect(page.preload).toHaveBeenCalledTimes(1)
  })

  it('rejects when a page fails to load, so the caller keeps its reload guard', async () => {
    const fake = {
      state: { location: { pathname: '/x' } },
      matchRoutes: () => [{ routeId: 'page' }],
      routesById: { page: { options: { component: { preload: () => Promise.reject(new Error('gone')) } } } }
    }
    await expect(preloadCurrentPages(fake)).rejects.toThrow('gone')
  })

  it('works with the real router on a workspace page', async () => {
    window.history.replaceState(null, '', '/console/workspace/w1/logs')
    await expect(preloadCurrentPages(router)).resolves.toBeUndefined()
  })
})
