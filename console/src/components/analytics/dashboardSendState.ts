import type { DashboardPeriods } from './dashboardPeriods'

/**
 * Where the workspace stands with sending, for the dashboard's empty states:
 * - `loading`: not known yet;
 * - `never`: no message at all;
 * - `today`: messages, but only after the period's end (today) and none in its days: the
 *   period counts complete days up to yesterday, so today's sends show tomorrow. Never for a
 *   calendar month, which counts today or will not count it tomorrow either;
 * - `counted`: the period's figures say what there is to say (an error reading the latest
 *   message or the series counts as this, so the page keeps its usual figures).
 */
export type SendState = 'loading' | 'never' | 'today' | 'counted'

export interface SendStateInput {
  /** The latest message's creation; null when there is none, undefined while it loads. */
  latestAt: string | null | undefined
  latestError?: boolean
  /** The period's end (instant). */
  periodEndUtc: string
  /** Where the period ends (DashboardPeriods.endsWith). */
  endsWith: DashboardPeriods['endsWith']
  /** Emails sent in the period's series; undefined while it loads. */
  periodSent: number | undefined
  seriesError?: boolean
}

export function sendStateOf({
  latestAt,
  latestError,
  periodEndUtc,
  endsWith,
  periodSent,
  seriesError
}: SendStateInput): SendState {
  if (latestError) return 'counted'
  if (latestAt === undefined) return 'loading'
  if (latestAt === null) return 'never'
  if (endsWith !== 'yesterday') return 'counted'
  // Parsed on both sides: the server's timestamps may carry an offset or nanoseconds.
  const latest = Date.parse(latestAt)
  const end = Date.parse(periodEndUtc)
  if (!(latest > end)) return 'counted'
  if (seriesError) return 'counted'
  if (periodSent === undefined) return 'loading'
  return periodSent === 0 ? 'today' : 'counted'
}
