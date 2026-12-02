import type { Dayjs } from 'dayjs'
import { useWebAnalytics } from '../../components/web_analytics/useWebAnalytics'
import { buildWebQuery, readTotals, useWebQuery, webAnalyticsLiveClient } from '../../components/web_analytics/lib/query'
import type { ResolvedRange } from '../../components/web_analytics/lib/types'

/** Last activity, not session start: a visitor who landed an hour ago and is still reading is live. */
export const LIVE_TIME_DIMENSION = 'updated_at'

/** The desktop live page's window: the last 30 minutes, and 5 ahead for a clock running fast. */
export function liveRange(anchor: Dayjs): ResolvedRange {
  const start = anchor.subtract(30, 'minute')
  const end = anchor.add(5, 'minute')
  return {
    startDay: start.format('YYYY-MM-DD'),
    endDay: end.format('YYYY-MM-DD'),
    startUtc: start.toISOString(),
    endUtc: end.toISOString()
  }
}

/** Sessions active in the window, polled; undefined until the first answer. */
export function useLiveCount(range: ResolvedRange, refetchInterval: number): number | undefined {
  const { workspaceId, timezone } = useWebAnalytics()
  const result = useWebQuery(
    workspaceId,
    buildWebQuery({
      schema: 'web_sessions',
      measures: ['sessions'],
      range,
      timeDimension: LIVE_TIME_DIMENSION,
      timezone
    }),
    { refetchInterval, client: webAnalyticsLiveClient }
  )
  return result.data ? readTotals(result.data, ['sessions']).sessions : undefined
}
