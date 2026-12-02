import { describe, expect, it } from 'vitest'
import type { UserPermissions } from '../services/api/types'
import { currentNavKey, mobileNav, type MobileNavKey } from './mobileNav'

const ws = '/console/workspace/ws1'

describe('currentNavKey', () => {
  const cases: [string, MobileNavKey | null][] = [
    [ws, 'dashboard'],
    [`${ws}/`, 'dashboard'],
    [`${ws}/analytics`, 'dashboard'],
    [`${ws}/broadcasts`, 'broadcasts'],
    [`${ws}/contacts`, 'contacts'],
    [`${ws}/lists`, 'contacts'],
    [`${ws}/web-analytics`, 'web-analytics'],
    [`${ws}/web-analytics/dashboard`, 'web-analytics'],
    [`${ws}/web-analytics/live`, 'web-analytics'],
    [`${ws}/web-analytics/goals`, 'web-analytics'],
    [`${ws}/settings/web-analytics`, null],
    [`${ws}/settings/team`, null],
    [`${ws}/automations`, 'more'],
    [`${ws}/transactional-notifications`, 'more'],
    [`${ws}/logs`, 'more'],
    [`${ws}/templates`, null],
    [`${ws}/blog`, null],
    [`${ws}/file-manager`, null],
    [`${ws}/debug-segment`, null]
  ]
  it.each(cases)('%s → %s', (pathname, key) => {
    expect(currentNavKey(pathname)).toBe(key)
  })
})

const RESOURCES = [
  'message_history',
  'broadcasts',
  'contacts',
  'lists',
  'web_analytics',
  'automations',
  'transactional'
] as const

type Resource = (typeof RESOURCES)[number]

const only = (...granted: Resource[]) => (resource: keyof UserPermissions) =>
  (granted as string[]).includes(resource)

describe('mobileNav', () => {
  it('shows every entry, in the bar and in More, when every right is granted', () => {
    const nav = mobileNav(only(...RESOURCES), true)
    expect(nav.bar.map((entry) => entry.key)).toEqual(['dashboard', 'broadcasts', 'contacts', 'web-analytics', 'more'])
    expect(nav.more.map((entry) => entry.key)).toEqual(['automations', 'transactional', 'logs'])
  })

  const entries: { key: string; needs: Resource[]; where: 'bar' | 'more' }[] = [
    { key: 'dashboard', needs: ['message_history'], where: 'bar' },
    { key: 'broadcasts', needs: ['broadcasts'], where: 'bar' },
    { key: 'contacts', needs: ['contacts'], where: 'bar' },
    { key: 'contacts', needs: ['lists'], where: 'bar' },
    { key: 'web-analytics', needs: ['web_analytics'], where: 'bar' },
    { key: 'automations', needs: ['automations'], where: 'more' },
    { key: 'transactional', needs: ['transactional'], where: 'more' }
  ]

  it.each(entries)('$key shows with $needs, and not without it', ({ key, needs, where }) => {
    const keys = (granted: Resource[]) => mobileNav(only(...granted), false)[where].map((entry) => entry.key)
    expect(keys(needs)).toContain(key)
    expect(keys(RESOURCES.filter((resource) => !needs.includes(resource) && !(key === 'contacts' && (resource === 'contacts' || resource === 'lists'))))).not.toContain(key)
  })

  it('shows Logs when one of its tabs can open, and not otherwise', () => {
    expect(mobileNav(only(), true).more.map((entry) => entry.key)).toEqual(['logs'])
    expect(mobileNav(only(...RESOURCES), false).more.map((entry) => entry.key)).not.toContain('logs')
  })

  it('drops More when none of its entries is allowed', () => {
    const nav = mobileNav(only('message_history', 'broadcasts'), false)
    expect(nav.more).toEqual([])
    expect(nav.bar.map((entry) => entry.key)).toEqual(['dashboard', 'broadcasts'])
  })

  it('shows More alone when only its entries are allowed', () => {
    expect(mobileNav(only('automations'), false).bar.map((entry) => entry.key)).toEqual(['more'])
  })
})
