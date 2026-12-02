import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { ApiError } from '../../../services/api/client'
import { broadcastApi, type Broadcast } from '../../../services/api/broadcast'
import { getBroadcastStats } from '../../../services/api/messages_history'
import { taskApi } from '../../../services/api/task'
import { deliveryVerdict, progressStatsFrom } from '../broadcastStatus'
import { useVariationStats } from './useVariationStats'

/** Refetch period of a broadcast that is sending or testing. */
export const DETAIL_LIVE_REFETCH_MS = 30_000
const FIVE_MINUTES = 5 * 60_000

const TESTING_STATUSES: Broadcast['status'][] = ['testing', 'test_completed', 'winner_selected']

export const isNotFound = (error: unknown) => error instanceof ApiError && error.status === 404

/**
 * What the detail of a broadcast reads, on a computer and on a phone alike: the broadcast (F1), its
 * sending task (F3), its totals and queue (F2), the A/B test results and each variant's totals (F4).
 * Everything refetches every 30 s while the broadcast sends or tests, or while its queue says it
 * still sends.
 */
export function useBroadcastDetailData(workspaceId: string, broadcastId: string, canReadHistory: boolean) {
  // The refetch rhythm follows the last verdict read, which needs F2 itself.
  const [verdictSending, setVerdictSending] = useState(false)

  // F1
  const broadcastQuery = useQuery({
    queryKey: ['broadcast', workspaceId, broadcastId],
    queryFn: async () =>
      (await broadcastApi.get({ workspace_id: workspaceId, id: broadcastId, with_templates: true })).broadcast,
    retry: (count, error) => !isNotFound(error) && count < 2,
    refetchInterval: (query) => {
      const status = query.state.data?.status
      return status === 'testing' || status === 'processing' || status === 'winner_selected' || verdictSending
        ? DETAIL_LIVE_REFETCH_MS
        : false
    }
  })
  const broadcast = broadcastQuery.data
  const status = broadcast?.status
  const started = !!broadcast && status !== 'draft' && status !== 'scheduled'
  const live = status === 'testing' || status === 'processing' || status === 'winner_selected' || verdictSending
  const refetchInterval = live ? DETAIL_LIVE_REFETCH_MS : (false as const)

  // F3: the sending task, among the workspace's last 100.
  const taskQuery = useQuery({
    queryKey: ['task', workspaceId, broadcastId],
    queryFn: () => taskApi.findByBroadcastId(workspaceId, broadcastId),
    enabled: !!broadcast && status !== 'draft',
    refetchInterval
  })
  const task = taskQuery.data

  // F2
  const statsQuery = useQuery({
    queryKey: ['broadcast-stats', workspaceId, broadcastId],
    queryFn: () => getBroadcastStats(workspaceId, broadcastId),
    enabled: canReadHistory && started,
    staleTime: live ? 0 : FIVE_MINUTES,
    refetchInterval
  })
  const enqueued = task?.state?.send_broadcast?.enqueued_count
  const progress = statsQuery.data ? progressStatsFrom(statsQuery.data, enqueued) : undefined
  const verdict = progress ? deliveryVerdict(progress) : undefined
  const sendingVerdict = status === 'processed' && verdict?.kind === 'sending'
  if (sendingVerdict !== verdictSending) setVerdictSending(sendingVerdict)

  const abEnabled = !!broadcast?.test_settings?.enabled
  const testResultsQuery = useQuery({
    queryKey: ['testResults', workspaceId, broadcastId],
    queryFn: () => broadcastApi.getTestResults({ workspace_id: workspaceId, id: broadcastId }),
    enabled: abEnabled && !!status && TESTING_STATUSES.includes(status),
    refetchInterval
  })

  // F4
  const variationStats = useVariationStats(workspaceId, broadcast, {
    enabled: canReadHistory && started,
    refetchInterval
  })

  return {
    broadcastQuery,
    broadcast,
    started,
    live,
    refetchInterval,
    task,
    statsQuery,
    enqueued,
    progress,
    verdict,
    abEnabled,
    testResults: testResultsQuery.data,
    variationStats
  }
}
