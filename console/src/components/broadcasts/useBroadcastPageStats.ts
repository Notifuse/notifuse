import { useMemo } from 'react'
import { useQueries, useQuery } from '@tanstack/react-query'
import dayjs from '../../lib/dayjs'
import type { Broadcast } from '../../services/api/broadcast'
import { getBroadcastStats } from '../../services/api/messages_history'
import type { Workspace } from '../../services/api/types'
import { campaignDayRows, campaignVisitsQuery, pageStatsQuery, pageVisitsStart, statsByBroadcast, type BroadcastRowStats } from './broadcastAnalytics'
import { runBroadcastQuery } from './broadcastQueryClient'
import { broadcastVisits, campaignsOf } from './attribution'
import { useLastNumbers } from './useLastNumbers'
import { broadcastProgress, isFollowedRow, isLiveRow, LIVE_REFETCH_MS, type BroadcastProgress } from './broadcastStatus'
import { workspaceTimezone } from './access'

const TEN_MINUTES = 10 * 60_000
const sortedIds = (rows: Broadcast[]) => rows.map((b) => b.id).sort()

export interface PageStatsOptions {
  workspace: Workspace | undefined
  rows: Broadcast[]
  canReadHistory: boolean
  canReadWeb: boolean
}

export interface PageStats {
  /** L2 by broadcast id. */
  stats: Map<string, BroadcastRowStats>
  statsLoading: boolean
  statsError: boolean
  /** L2c by broadcast id: the followed rows whose numbers are loaded. */
  progress: Map<string, BroadcastProgress>
  /** L3 by broadcast id: null for "—". */
  visits: Map<string, number | null>
  visitsLoading: boolean
  visitsError: boolean
}

/**
 * The numbers of the loaded rows: L2a (live rows, every 30 s), L2b (finished rows, 10 min), L2c
 * (the progress of followed rows) and L3 (website visits).
 */
export function useBroadcastPageStats({ workspace, rows, canReadHistory, canReadWeb }: PageStatsOptions): PageStats {
  const workspaceId = workspace?.id ?? ''
  const timezone = workspaceTimezone(workspace)
  const now = dayjs()
  const followed = rows.filter((b) => isFollowedRow(b, now))

  const statsResults = useQueries({
    queries: followed.map((b) => ({
      queryKey: ['broadcast-stats', workspaceId, b.id],
      queryFn: () => getBroadcastStats(workspaceId, b.id),
      enabled: canReadHistory && Boolean(workspaceId),
      refetchInterval: isLiveRow(b) ? LIVE_REFETCH_MS : (false as const)
    }))
  })

  const progress = useMemo(() => {
    const map = new Map<string, BroadcastProgress>()
    followed.forEach((b, index) => {
      const data = statsResults[index]?.data
      if (data) map.set(b.id, broadcastProgress(b, data))
    })
    return map
    // statsResults is a new array on each render; its data is what matters.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [followed.map((b) => `${b.id} ${b.audience_total}`).join(), statsResults.map((r) => r.dataUpdatedAt).join()])

  const live = rows.filter(isLiveRow)
  const done = rows.filter((b) => b.started_at && !live.includes(b))

  const liveIds = sortedIds(live)
  const doneIds = sortedIds(done)
  const liveStats = useQuery({
    queryKey: ['broadcast-page-stats', workspaceId, 'live', liveIds],
    queryFn: () => runBroadcastQuery(pageStatsQuery(liveIds, timezone), workspaceId),
    enabled: canReadHistory && liveIds.length > 0,
    refetchInterval: LIVE_REFETCH_MS
  })
  const doneStats = useQuery({
    queryKey: ['broadcast-page-stats', workspaceId, 'done', doneIds],
    queryFn: () => runBroadcastQuery(pageStatsQuery(doneIds, timezone), workspaceId),
    enabled: canReadHistory && doneIds.length > 0,
    staleTime: TEN_MINUTES
  })
  const stats = useMemo(
    () => new Map([...statsByBroadcast(doneStats.data?.data ?? []), ...statsByBroadcast(liveStats.data?.data ?? [])]),
    [doneStats.data, liveStats.data]
  )

  // L3: sessions by campaign and day since the oldest start of the page (90 days at most).
  const started = rows.filter((b) => b.started_at)
  const startedIds = sortedIds(started)
  const visitsStart = pageVisitsStart(started, timezone, now)
  const campaigns = campaignsOf(started)
  const visitsQuery = useQuery({
    queryKey: ['broadcast-page-visits', workspaceId, startedIds],
    queryFn: () =>
      runBroadcastQuery(
        campaignVisitsQuery({ campaigns, start: visitsStart!, end: dayjs(), timezone }),
        workspaceId
      ),
    enabled: canReadWeb && campaigns.length > 0 && visitsStart !== null,
    staleTime: TEN_MINUTES
  })
  const visits = useMemo(() => {
    const dayRows = campaignDayRows(visitsQuery.data?.data ?? [])
    const map = new Map<string, number | null>()
    for (const b of started) map.set(b.id, broadcastVisits(b, dayRows, timezone))
    return map
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [visitsQuery.data, startedIds.join(), timezone])

  // After the queries: the rows that are over have then moved from L2a to L2b, and are read once.
  useLastNumbers(workspaceId, rows)

  return {
    stats,
    statsLoading: liveStats.isLoading || doneStats.isLoading,
    statsError: liveStats.isError || doneStats.isError,
    progress,
    visits,
    visitsLoading: visitsQuery.isLoading,
    visitsError: visitsQuery.isError
  }
}
