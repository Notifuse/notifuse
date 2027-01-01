import dayjs from '../../lib/dayjs'
import { computeComparisonRange, computeDateRange, resolveRange } from '../web_analytics/lib/dates'
import type { DatePreset, ResolvedRange } from '../web_analytics/lib/types'
import type { DashboardPeriod } from './dashboardSearch'

export interface DashboardPeriods {
  /** The calendar days of the period, today included for the current month. */
  days: number
  /** The web analytics preset of the same period, for the link to its dashboard. */
  preset: DatePreset
  current: ResolvedRange
  previous: ResolvedRange
  /**
   * The same number of calendar days ending today, today included: what counts new contacts, which
   * a period ending yesterday showed as "+0" right after an import. For the previous month, that
   * month itself.
   */
  recent: ResolvedRange
  /** Where the period ends: yesterday (the default), today, or with the previous month. */
  endsWith: 'yesterday' | 'today' | 'previous_month'
}

const PERIODS = {
  '7d': { preset: 'previous_7_days', endsWith: 'yesterday' },
  '30d': { preset: 'previous_30_days', endsWith: 'yesterday' },
  '90d': { preset: 'previous_90_days', endsWith: 'yesterday' },
  this_month: { preset: 'this_month', endsWith: 'today' },
  previous_month: { preset: 'previous_month', endsWith: 'previous_month' }
} as const satisfies Record<DashboardPeriod, Pick<DashboardPeriods, 'preset' | 'endsWith'>>

const DAY = 86_400_000

/** The calendar days of a range, both ends included: read from the dates, so DST changes nothing. */
const daysOf = ({ startDay, endDay }: ResolvedRange) =>
  (Date.parse(`${endDay}T00:00:00Z`) - Date.parse(`${startDay}T00:00:00Z`)) / DAY + 1

/**
 * The period and the same number of days before it, as the web analytics computes them in the
 * workspace timezone, so the visits figure is the one web analytics shows. The periods in days end
 * yesterday; the current month includes today, or it would be empty on the 1st.
 * Days serve the daily series (`dateRange`), instants the totals (`inDateRange`).
 */
export function resolveDashboardPeriods(period: DashboardPeriod, timezone: string): DashboardPeriods {
  const tz = timezone || 'UTC'
  const { preset, endsWith } = PERIODS[period]
  const range = computeDateRange(preset, tz)
  // Never null for 'previous_period'; the fallback only satisfies the type.
  const previous = computeComparisonRange(range, 'previous_period') ?? range
  const current = resolveRange(range, tz)
  const days = daysOf(current)
  const now = dayjs().tz(tz)
  // resolveRange takes the local days and widens them to whole days, DST included.
  const recent = { start: now.subtract(days - 1, 'day').startOf('day'), end: now.endOf('day') }
  return {
    days,
    preset,
    current,
    previous: resolveRange(previous, tz),
    recent: endsWith === 'previous_month' ? current : resolveRange(recent, tz),
    endsWith
  }
}
