import type { ListStats } from '../../services/api/list'
import type { ContactsView } from './contactsView'

export interface ContactNavigationInput {
  /** The ids of the loaded table rows, in their order. */
  keys: string[]
  /** The id of the contact the sheet shows. */
  key: string
  /** More rows can be loaded: a cursor remains and the row limit is not reached. */
  hasMore: boolean
  /** The view's real total when it is known (no search, no filter). */
  exactTotal?: number
}

export interface ContactNavigation {
  /** 1-based; absent when the contact is not among the loaded rows. */
  position?: number
  total?: number
  /** The total is the loaded rows and more remain: "50+". */
  more?: boolean
  prevKey?: string
  nextKey?: string
  /** On the last loaded row with more to load: J loads the next page first. */
  needsMore: boolean
}

/** Where the open contact sits in the table, and its neighbours. Reads only the loaded rows. */
export function contactNavigation({
  keys,
  key,
  hasMore,
  exactTotal
}: ContactNavigationInput): ContactNavigation {
  const index = keys.indexOf(key)
  if (index === -1) return { needsMore: false }
  const isLast = index === keys.length - 1
  const exact = exactTotal !== undefined
  return {
    position: index + 1,
    total: exact ? Math.max(exactTotal, keys.length) : keys.length,
    more: !exact && hasMore,
    prevKey: index > 0 ? keys[index - 1] : undefined,
    nextKey: isLast ? undefined : keys[index + 1],
    needsMore: isLast && hasMore
  }
}

export interface ExactViewTotalInput {
  view: ContactsView
  hasFilters: boolean
  /** contacts.count of the workspace. */
  contactsCount?: number
  listStats?: ListStats
  /** The list tab (contact_list_status); absent for All. */
  status?: string
  /** users_count of the segment. */
  segmentCount?: number
}

const STATUS_KEYS: Record<string, keyof ListStats> = {
  active: 'total_active',
  pending: 'total_pending',
  unsubscribed: 'total_unsubscribed',
  bounced: 'total_bounced',
  complained: 'total_complained'
}

/** The real number of contacts in the view, known only while no search or filter applies. */
export function exactViewTotal({
  view,
  hasFilters,
  contactsCount,
  listStats,
  status,
  segmentCount
}: ExactViewTotalInput): number | undefined {
  if (hasFilters) return undefined
  if (view.kind === 'all') return contactsCount
  if (view.kind === 'segment') return segmentCount
  if (!listStats) return undefined
  const key = status ? STATUS_KEYS[status] : undefined
  if (key) return listStats[key]
  if (status) return undefined
  return Object.values(STATUS_KEYS).reduce((sum, statKey) => sum + listStats[statKey], 0)
}
