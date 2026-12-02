import type { UserPermissions } from '../services/api/types'
import { activeGroup } from '../layouts/app-shell/menuItems'

export type MobileNavKey = 'dashboard' | 'broadcasts' | 'contacts' | 'web-analytics' | 'more'
export type MobileMoreKey = 'automations' | 'transactional' | 'logs'

type HasAccess = (resource: keyof UserPermissions) => boolean

export interface MobileNav {
  /** The bottom bar, in its order; "More" is last, and only when it lists something. */
  bar: { key: MobileNavKey }[]
  /** The entries of the "More" sheet, in its order. */
  more: { key: MobileMoreKey }[]
}

/**
 * The entries the member's rights allow, by the desktop menu's rules: read or write on the resource,
 * Contacts with contacts or lists, Logs when one of its tabs can open.
 */
export function mobileNav(hasAccess: HasAccess, canOpenLogs: boolean): MobileNav {
  const more = [
    hasAccess('automations') && { key: 'automations' as const },
    hasAccess('transactional') && { key: 'transactional' as const },
    canOpenLogs && { key: 'logs' as const }
  ].filter((entry) => entry !== false)
  const bar = [
    hasAccess('message_history') && { key: 'dashboard' as const },
    hasAccess('broadcasts') && { key: 'broadcasts' as const },
    (hasAccess('contacts') || hasAccess('lists')) && { key: 'contacts' as const },
    hasAccess('web_analytics') && { key: 'web-analytics' as const },
    more.length > 0 && { key: 'more' as const }
  ].filter((entry) => entry !== false)
  return { bar, more }
}

/** The bottom-bar entry a path belongs to, or none (a settings, content or debug page). */
export function currentNavKey(pathname: string): MobileNavKey | null {
  // The web analytics settings live under /settings and belong to no entry.
  if (pathname.includes('/settings')) return null
  if (activeGroup(pathname) === 'web-analytics') return 'web-analytics'
  if (pathname.includes('/broadcasts')) return 'broadcasts'
  if (pathname.includes('/contacts') || pathname.includes('/lists')) return 'contacts'
  if (['/automations', '/transactional-notifications', '/logs'].some((page) => pathname.includes(page))) return 'more'
  if (/^\/console\/workspace\/[^/]+(\/(analytics)?)?\/?$/.test(pathname)) return 'dashboard'
  return null
}
