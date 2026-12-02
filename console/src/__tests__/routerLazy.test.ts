import { describe, it, expect } from 'vitest'
import { render } from '@testing-library/react'
import { createElement, type ComponentType } from 'react'
import { router } from '../router'
import { RootLayout } from '../layouts/RootLayout'
import { WorkspaceLayout } from '../layouts/WorkspaceLayout'

// The routes that render no page of their own: the two layouts load with the entry chunk, and the
// redirect components only navigate.
const ROUTES_WITHOUT_PAGE = [
  '__root__',
  '/console/workspace/$workspaceId',
  '/console/workspace/$workspaceId/settings',
  '/console/workspace/$workspaceId/web-analytics',
  '/console/workspace/$workspaceId/lists'
]

type Preloadable = ComponentType & {
  preload?: () => Promise<void>
  pages?: { desktop: ComponentType; mobile?: ComponentType }
}

const componentOf = (id: string): Preloadable | undefined =>
  (router.routesById as Record<string, { options: { component?: Preloadable } }>)[id]?.options.component

describe('route-level code splitting', () => {
  it('loads every page component on demand', () => {
    const eager = Object.keys(router.routesById)
      .filter((id) => !ROUTES_WITHOUT_PAGE.includes(id))
      .filter((id) => typeof componentOf(id)?.preload !== 'function')

    expect(eager).toEqual([])
  })

  // An adaptive route always has a preload of its own: the views it switches between must be lazy too.
  it('loads both views of an adaptive route on demand', () => {
    const eager = Object.keys(router.routesById).flatMap((id) => {
      const pages = componentOf(id)?.pages
      if (!pages) return []
      return Object.entries(pages)
        .filter(([, view]) => view && typeof (view as Preloadable).preload !== 'function')
        .map(([name]) => `${id} (${name})`)
    })
    expect(eager).toEqual([])
  })

  it('keeps the layouts and the redirects in the entry chunk', () => {
    expect(componentOf('__root__')).toBe(RootLayout)
    expect(componentOf('/console/workspace/$workspaceId')).toBe(WorkspaceLayout)
    for (const id of ROUTES_WITHOUT_PAGE.slice(2)) {
      expect(componentOf(id)?.preload, id).toBeUndefined()
    }
  })

  const WORKSPACE = '/console/workspace/$workspaceId/'
  const workspacePages = () =>
    Object.keys(router.routesById).filter((id) => id.startsWith(WORKSPACE) && !ROUTES_WITHOUT_PAGE.includes(id))

  it('gives every workspace page a mobile view or the desktop-only notice', () => {
    expect(workspacePages().length).toBeGreaterThan(0)
    const plain = workspacePages().filter((id) => !componentOf(id)?.pages?.desktop)
    expect(plain).toEqual([])
  })

  it('has a mobile view for the pages a phone reads, and no other', () => {
    const withMobile = workspacePages()
      .filter((id) => componentOf(id)?.pages?.mobile)
      .sort()
    expect(withMobile).toEqual([
      '/console/workspace/$workspaceId/',
      '/console/workspace/$workspaceId/analytics',
      '/console/workspace/$workspaceId/automations',
      '/console/workspace/$workspaceId/broadcasts',
      '/console/workspace/$workspaceId/contacts',
      '/console/workspace/$workspaceId/logs',
      '/console/workspace/$workspaceId/transactional-notifications',
      '/console/workspace/$workspaceId/web-analytics/$tab',
      '/console/workspace/$workspaceId/web-analytics/live'
    ])
  })

  it('leaves the pages outside a workspace and the redirects as they are', () => {
    const outside = Object.keys(router.routesById).filter((id) => !id.startsWith('/console/workspace/$workspaceId'))
    for (const id of [...outside, ...ROUTES_WITHOUT_PAGE]) {
      expect(componentOf(id)?.pages, id).toBeUndefined()
    }
  })

  it('preloads a page when its link is hovered', () => {
    expect(router.options.defaultPreload).toBe('intent')
  })

  it('shows an inline spinner while a page loads, never one over the sidebar', () => {
    const Pending = router.options.defaultPendingComponent as ComponentType
    expect(Pending).toBeDefined()
    const { container } = render(createElement(Pending))
    expect(container.querySelector('.ant-spin')).not.toBeNull()
    expect(container.querySelector('.ant-spin-fullscreen')).toBeNull()
    expect(router.options.defaultPendingMs).toBe(150)
    expect(router.options.defaultPendingMinMs).toBe(200)
  })
})
