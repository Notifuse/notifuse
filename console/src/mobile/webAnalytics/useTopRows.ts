import { useMemo } from 'react'
import { useWebAnalytics } from '../../components/web_analytics/useWebAnalytics'
import { mergeWidgetFilters } from '../../components/web_analytics/lib/dimensions'
import {
  buildWebQuery,
  mergeComparisonRows,
  useWebComparisonQuery,
  webAnalyticsLiveClient
} from '../../components/web_analytics/lib/query'
import type { DimensionRow, ResolvedRange, WebDimensionFilter } from '../../components/web_analytics/lib/types'

/** A live table: a rolling window on last activity, polled; no comparison. */
export interface LiveWindow {
  range: ResolvedRange
  timeDimension: string
  refetchInterval: number
}

const MEASURES = ['sessions']

/**
 * The first rows of one dimension by sessions, as the desktop's `DimensionTableWidget` asks for them
 * (its data hook: the page filters merged with the table's own, the comparison period when it is on),
 * without the widget, which brings the country map.
 */
export function useTopRows(
  dimension: string,
  options: { limit: number; filters?: WebDimensionFilter[]; live?: LiveWindow }
): { rows: DimensionRow[]; isLoading: boolean; error: unknown } {
  const context = useWebAnalytics()
  const { limit, filters: own, live } = options
  const filters = useMemo(() => mergeWidgetFilters(context.filters, own, 'web_sessions'), [context.filters, own])

  const base = {
    schema: 'web_sessions' as const,
    measures: MEASURES,
    dimensions: [dimension],
    filters,
    order: { sessions: 'desc' as const },
    limit,
    timezone: context.timezone,
    timeDimension: live?.timeDimension
  }
  const current = buildWebQuery({ ...base, range: live?.range ?? context.resolved })
  // "Now" has no period to be compared with.
  const previous =
    !live && context.showComparison && context.resolvedCompare
      ? buildWebQuery({ ...base, range: context.resolvedCompare })
      : null
  const result = useWebComparisonQuery(context.workspaceId, current, previous, {
    refetchInterval: live?.refetchInterval,
    client: live ? webAnalyticsLiveClient : undefined
  })
  const currentRows = result.current?.data
  const previousRows = result.previous?.data
  const rows = useMemo(
    () => mergeComparisonRows(currentRows ?? [], previousRows, dimension, MEASURES),
    [currentRows, previousRows, dimension]
  )
  return { rows, isLoading: result.isLoading, error: result.error }
}
