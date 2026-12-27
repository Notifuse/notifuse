import { describe, it, expect } from 'vitest'
import { router } from '../router'

describe('route page layouts', () => {
  it('declares the rail layout on Settings, its sections, the Blog, Contacts, the Companies, the Lists redirect and the files, and on nothing else', () => {
    const declared = Object.values(router.routesById)
      .filter((route) => route.options.staticData?.layout !== undefined)
      .map((route) => [route.id, route.options.staticData?.layout])
      .sort(([a], [b]) => String(a).localeCompare(String(b)))

    expect(declared).toEqual([
      ['/console/workspace/$workspaceId/blog', 'rail'],
      ['/console/workspace/$workspaceId/companies', 'rail'],
      ['/console/workspace/$workspaceId/contacts', 'rail'],
      ['/console/workspace/$workspaceId/file-manager', 'rail'],
      ['/console/workspace/$workspaceId/lists', 'rail'],
      ['/console/workspace/$workspaceId/settings', 'rail'],
      ['/console/workspace/$workspaceId/settings/$section', 'rail']
    ])
  })
})
