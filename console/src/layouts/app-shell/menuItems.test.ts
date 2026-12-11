import { describe, it, expect, vi } from 'vitest'
import { i18n } from '@lingui/core'
import type { ReactNode } from 'react'
import type { UserPermissions } from '../../services/api/types'
import {
  activeGroup,
  buildMenuItems,
  firstAccessiblePage,
  firstPageOfGroup,
  homePage,
  pageLabel,
  selectedMenuKey,
  type HasAccess,
  type MenuItem
} from './menuItems'

vi.mock('./MenuLink', () => ({
  MenuLink: ({ children }: { children: ReactNode }) => children
}))

const ws = '/console/workspace/ws1'

describe('selectedMenuKey', () => {
  it.each([
    [ws, 'analytics'],
    [`${ws}/settings/team`, 'settings'],
    [`${ws}/settings/web-analytics`, 'settings'],
    [`${ws}/web-analytics/live`, 'web-analytics-live'],
    [`${ws}/web-analytics/annotations`, 'web-analytics-annotations'],
    [`${ws}/web-analytics/unknown`, 'web-analytics-dashboard'],
    [`${ws}/web-analytics`, 'web-analytics-dashboard'],
    // The Lists page redirects to Contacts, whose rail holds the lists.
    [`${ws}/lists`, 'contacts'],
    [`${ws}/templates`, 'templates'],
    [`${ws}/blog`, 'blog'],
    [`${ws}/contacts`, 'contacts'],
    [`${ws}/companies`, 'companies'],
    [`${ws}/file-manager`, 'file-manager'],
    [`${ws}/transactional-notifications`, 'transactional-notifications'],
    [`${ws}/logs`, 'logs'],
    [`${ws}/broadcasts`, 'broadcasts'],
    [`${ws}/automations`, 'automations'],
    [`${ws}/debug-segment`, 'analytics']
  ])('%s selects %s', (pathname, key) => {
    expect(selectedMenuKey(pathname)).toBe(key)
  })
})

describe('activeGroup', () => {
  it.each([
    [`${ws}/web-analytics/goals`, 'web-analytics'],
    [`${ws}/templates`, 'content'],
    [`${ws}/blog`, 'content'],
    [`${ws}/file-manager`, 'content'],
    [`${ws}/settings/web-analytics`, null],
    [`${ws}/contacts`, null]
  ])('%s is in %s', (pathname, group) => {
    expect(activeGroup(pathname)).toBe(group)
  })
})

const allowAll = () => true
const allowAllBut =
  (...denied: (keyof UserPermissions)[]) =>
  (resource: keyof UserPermissions) =>
    !denied.includes(resource)

describe('firstPageOfGroup', () => {
  it('opens the web analytics dashboard', () => {
    expect(firstPageOfGroup('web-analytics', allowAll, 'ws1')).toEqual({
      to: '/console/workspace/$workspaceId/web-analytics/$tab',
      params: { workspaceId: 'ws1', tab: 'dashboard' }
    })
  })

  it('opens templates, else the blog, else the file manager, else nothing', () => {
    expect(firstPageOfGroup('content', allowAll, 'ws1')).toEqual({
      to: '/console/workspace/$workspaceId/templates',
      params: { workspaceId: 'ws1' }
    })
    expect(firstPageOfGroup('content', allowAllBut('templates'), 'ws1')).toEqual({
      to: '/console/workspace/$workspaceId/blog',
      params: { workspaceId: 'ws1' }
    })
    // The blog right alone opens the files, not the blog page, which needs the workspace right.
    expect(firstPageOfGroup('content', allowAllBut('templates', 'workspace'), 'ws1')).toEqual({
      to: '/console/workspace/$workspaceId/file-manager',
      params: { workspaceId: 'ws1' }
    })
    expect(
      firstPageOfGroup('content', allowAllBut('templates', 'workspace', 'blog'), 'ws1')
    ).toBeNull()
  })

  it('has no page for an unknown group', () => {
    expect(firstPageOfGroup('other', allowAll, 'ws1')).toBeNull()
  })
})

type WithChildren = { key: string; children?: MenuItem[] }
const keys = (items: MenuItem[]) => items.map((item) => (item as WithChildren).key)
const childKeys = (items: MenuItem[], key: string) =>
  keys((items.find((item) => (item as WithChildren).key === key) as WithChildren).children ?? [])

describe('buildMenuItems', () => {
  it('lists every entry in the menu order for a full access', () => {
    const items = buildMenuItems({ hasAccess: allowAll, workspaceId: 'ws1', i18n })
    expect(keys(items)).toEqual([
      'analytics',
      'web-analytics',
      'contacts',
      'companies',
      'broadcasts',
      'automations',
      'transactional-notifications',
      'content',
      'logs',
      'settings'
    ])
    expect(childKeys(items, 'web-analytics')).toEqual([
      'web-analytics-dashboard',
      'web-analytics-live',
      'web-analytics-explore',
      'web-analytics-goals',
      'web-analytics-filters',
      'web-analytics-annotations'
    ])
    expect(childKeys(items, 'content')).toEqual(['templates', 'blog', 'file-manager'])
  })

  it.each([
    ['message_history', ['analytics', 'logs']],
    ['web_analytics', ['web-analytics']],
    ['broadcasts', ['broadcasts']],
    ['automations', ['automations']],
    ['transactional', ['transactional-notifications']],
    ['workspace', ['settings']]
  ] as const)('drops the entries a member without %s cannot reach', (resource, gone) => {
    const items = keys(
      buildMenuItems({ hasAccess: allowAllBut(resource), workspaceId: 'ws1', i18n })
    )
    gone.forEach((key) => expect(items).not.toContain(key))
  })

  it('shows Logs when the layout says a Logs tab can open, whatever the message history right', () => {
    const entries = (
      canOpenLogs: boolean,
      hasAccess: (resource: keyof UserPermissions) => boolean
    ) => keys(buildMenuItems({ hasAccess, workspaceId: 'ws1', i18n, canOpenLogs }))
    expect(entries(true, allowAllBut('message_history'))).toContain('logs')
    expect(entries(false, allowAll)).not.toContain('logs')
  })

  it('shows Contacts with contacts or lists, and drops it without both', () => {
    const entries = (hasAccess: (resource: keyof UserPermissions) => boolean) =>
      keys(buildMenuItems({ hasAccess, workspaceId: 'ws1', i18n }))
    expect(entries(allowAllBut('contacts'))).toContain('contacts')
    expect(entries(allowAllBut('lists'))).toContain('contacts')
    expect(entries(allowAllBut('contacts', 'lists'))).not.toContain('contacts')
  })

  it('shows Companies with contacts read only', () => {
    const entries = (hasAccess: (resource: keyof UserPermissions) => boolean) =>
      keys(buildMenuItems({ hasAccess, workspaceId: 'ws1', i18n }))
    expect(entries(allowAllBut('lists'))).toContain('companies')
    expect(entries(allowAllBut('contacts'))).not.toContain('companies')
  })

  it('keeps Blog and File Manager without templates, and drops Content without any child', () => {
    const noTemplates = buildMenuItems({
      hasAccess: allowAllBut('templates'),
      workspaceId: 'ws1',
      i18n
    })
    expect(childKeys(noTemplates, 'content')).toEqual(['blog', 'file-manager'])
    const none = buildMenuItems({
      hasAccess: allowAllBut('templates', 'workspace', 'blog'),
      workspaceId: 'ws1',
      i18n
    })
    expect(keys(none)).not.toContain('content')
  })

  it('shows File Manager with templates or the blog, as the server lists the files', () => {
    const content = (hasAccess: HasAccess) =>
      childKeys(buildMenuItems({ hasAccess, workspaceId: 'ws1', i18n }), 'content')
    const only =
      (...resources: (keyof UserPermissions)[]): HasAccess =>
      (resource) =>
        resources.includes(resource)
    expect(content(only('templates'))).toEqual(['templates', 'file-manager'])
    expect(content(only('blog'))).toEqual(['file-manager'])
    // The workspace right shows the blog page, not the files.
    expect(content(only('workspace'))).toEqual(['blog'])
  })

  it('gives each top entry an icon and no child an icon', () => {
    const items = buildMenuItems({ hasAccess: allowAll, workspaceId: 'ws1', i18n }) as {
      icon?: unknown
      children?: { icon?: unknown }[]
    }[]
    items.forEach((item) => expect(item.icon).toBeTruthy())
    items
      .flatMap((item) => item.children ?? [])
      .forEach((child) => expect(child.icon).toBeUndefined())
  })
})

describe('firstAccessiblePage', () => {
  const only =
    (...resources: (keyof UserPermissions)[]): HasAccess =>
    (resource) =>
      resources.includes(resource)

  it.each([
    ['a full access', allowAll],
    ['no web analytics', allowAllBut('web_analytics')],
    ['lists and logs only', only('lists', 'message_history')],
    ['templates and logs only', only('templates', 'message_history')],
    ['logs only', only('message_history')]
  ] as const)(
    'opens the first entry after the dashboard the sidebar shows, with %s',
    (_, hasAccess) => {
      const shown = keys(buildMenuItems({ hasAccess, workspaceId: 'ws1', i18n })).filter(
        (key) => key !== 'analytics'
      )
      expect(firstAccessiblePage(hasAccess, 'ws1').key).toBe(shown[0])
    }
  )

  it('lands on the web analytics dashboard, else the first content page', () => {
    expect(firstAccessiblePage(allowAll, 'ws1').target).toEqual({
      to: '/console/workspace/$workspaceId/web-analytics/$tab',
      params: { workspaceId: 'ws1', tab: 'dashboard' }
    })
    expect(firstAccessiblePage(only('templates'), 'ws1').target).toEqual({
      to: '/console/workspace/$workspaceId/templates',
      params: { workspaceId: 'ws1' }
    })
    expect(firstAccessiblePage(only('contacts'), 'ws1').target).toEqual({
      to: '/console/workspace/$workspaceId/contacts',
      params: { workspaceId: 'ws1' }
    })
  })

  it('lands on the file manager for a member who only has the blog right', () => {
    expect(firstAccessiblePage(only('blog'), 'ws1')).toEqual({
      key: 'content',
      target: { to: '/console/workspace/$workspaceId/file-manager', params: { workspaceId: 'ws1' } }
    })
  })

  it('falls back to settings when nothing is reachable', () => {
    expect(firstAccessiblePage(() => false, 'ws1')).toEqual({
      key: 'settings',
      target: { to: '/console/workspace/$workspaceId/settings', params: { workspaceId: 'ws1' } }
    })
  })
})

describe('homePage', () => {
  const grant = (grants: Partial<Record<keyof UserPermissions, { read: boolean; write: boolean }>>) =>
    grants as unknown as UserPermissions

  it('leads to the dashboard for a member who reads the messages, and while the rights load', () => {
    const dashboard = {
      target: { to: '/console/workspace/$workspaceId', params: { workspaceId: 'ws1' } },
      label: 'Dashboard'
    }
    expect(homePage(grant({ message_history: { read: true, write: false } }), false, 'ws1', i18n)).toEqual(dashboard)
    expect(homePage(undefined, true, 'ws1', i18n)).toEqual(dashboard)
  })

  it('leads where the dashboard would send a member who cannot read it, under that page\'s name', () => {
    const contactsOnly = grant({
      contacts: { read: true, write: false },
      message_history: { read: false, write: true }
    })
    expect(homePage(contactsOnly, false, 'ws1', i18n)).toEqual({
      target: { to: '/console/workspace/$workspaceId/contacts', params: { workspaceId: 'ws1' } },
      label: 'Contacts'
    })
    expect(homePage(grant({}), false, 'ws1', i18n)).toEqual({
      target: { to: '/console/workspace/$workspaceId/settings', params: { workspaceId: 'ws1' } },
      label: 'Settings'
    })
  })
})

describe('pageLabel', () => {
  it.each([
    ['/console/workspace/ws1', 'Dashboard'],
    ['/console/workspace/ws1/analytics', 'Dashboard'],
    ['/console/workspace/ws1/templates', 'Templates'],
    ['/console/workspace/ws1/blog', 'Blog'],
    ['/console/workspace/ws1/file-manager', 'File Manager'],
    ['/console/workspace/ws1/settings/team', 'Settings'],
    ['/console/workspace/ws1/settings/web-analytics', 'Settings'],
    ['/console/workspace/ws1/web-analytics/goals', 'Web Analytics'],
    ['/console/workspace/ws1/web-analytics/live', 'Web Analytics'],
    ['/console/workspace/ws1/contacts', 'Contacts'],
    ['/console/workspace/ws1/lists', 'Contacts'],
    ['/console/workspace/ws1/companies', 'Companies'],
    ['/console/workspace/ws1/broadcasts', 'Broadcasts'],
    ['/console/workspace/ws1/automations', 'Automations'],
    ['/console/workspace/ws1/transactional-notifications', 'Transactional'],
    ['/console/workspace/ws1/logs', 'Logs']
  ])('%s → %s', (pathname, label) => {
    expect(pageLabel(pathname, i18n)).toBe(label)
  })
})
