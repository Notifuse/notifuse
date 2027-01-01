import { useQuery } from '@tanstack/react-query'
import { useSendingStatus } from '../../../hooks/useSendingStatus'
import { ApiError } from '../../../services/api/client'
import { broadcastApi } from '../../../services/api/broadcast'
import { getBroadcastStats } from '../../../services/api/messages_history'
import { broadcastProgress, isLiveRow, isMoving, LIVE_REFETCH_MS, nextRead } from '../broadcastStatus'
import { useLastNumbers } from '../useLastNumbers'
import { useVariationStats } from './useVariationStats'

const FIVE_MINUTES = 5 * 60_000

export const isNotFound = (error: unknown) => error instanceof ApiError && error.status === 404

/**
 * What the detail of a broadcast reads, on a computer and on a phone alike: the broadcast (F1), its
 * totals and progress (F2), the A/B test results and each variant's totals (F4), and whether an email
 * provider can send. Everything refetches every 30 s while the broadcast sends.
 */
export function useBroadcastDetailData(workspaceId: string, broadcastId: string, canReadHistory: boolean) {
  // F1
  const broadcastQuery = useQuery({
    queryKey: ['broadcast', workspaceId, broadcastId],
    queryFn: async () =>
      (await broadcastApi.get({ workspace_id: workspaceId, id: broadcastId, with_templates: true })).broadcast,
    retry: (count, error) => !isNotFound(error) && count < 2,
    refetchInterval: (query) => (query.state.data ? nextRead(query.state.data) : false)
  })
  const broadcast = broadcastQuery.data
  const started = !!broadcast?.started_at
  const live = !!broadcast && isLiveRow(broadcast)
  const refetchInterval = live ? LIVE_REFETCH_MS : (false as const)

  // F2
  const statsQuery = useQuery({
    queryKey: ['broadcast-stats', workspaceId, broadcastId],
    queryFn: () => getBroadcastStats(workspaceId, broadcastId),
    enabled: canReadHistory && started,
    staleTime: live ? 0 : FIVE_MINUTES,
    // Once paused or failed, an email under way still ends by itself.
    refetchInterval: (query) =>
      (broadcast && isMoving(broadcast)) || (query.state.data?.queue?.processing ?? 0) > 0 ? LIVE_REFETCH_MS : false
  })
  useLastNumbers(workspaceId, broadcast ? [broadcast] : [])
  const progress = broadcast && statsQuery.data ? broadcastProgress(broadcast, statsQuery.data) : undefined

  const abEnabled = !!broadcast?.test_settings?.enabled
  const testResultsQuery = useQuery({
    queryKey: ['testResults', workspaceId, broadcastId],
    queryFn: () => broadcastApi.getTestResults({ workspace_id: workspaceId, id: broadcastId }),
    enabled: abEnabled && started,
    refetchInterval
  })

  // F4
  const variationStats = useVariationStats(workspaceId, broadcast, {
    enabled: canReadHistory && started,
    refetchInterval
  })

  const sendingStatus = useSendingStatus(workspaceId, live).data
  /** No email provider can send: the emails left wait until one can. */
  const stalled = live && !!sendingStatus?.chains.marketing?.down && progress?.waiting !== 0

  return {
    broadcastQuery,
    broadcast,
    started,
    live,
    refetchInterval,
    statsQuery,
    progress,
    stalled,
    abEnabled,
    testResults: testResultsQuery.data,
    variationStats
  }
}
