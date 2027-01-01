import { useEffect, useRef } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import type { Broadcast } from '../../services/api/broadcast'
import { isMoving } from './broadcastStatus'

/**
 * Reads the numbers of a broadcast once more when it is over. They are refetched only while it sends,
 * apart from its status: the last ones read would stay those of up to 30 seconds before its end. Its
 * totals in the list, kept for ten minutes, may even be those of before it was retried.
 */
export function useLastNumbers(workspaceId: string, broadcasts: Pick<Broadcast, 'id' | 'status' | 'completed_at'>[]) {
  const queryClient = useQueryClient()
  const wasMoving = useRef(new Set<string>())
  const states = broadcasts.map((b) => `${b.id} ${b.status} ${b.completed_at}`).join()
  useEffect(() => {
    const over = broadcasts.filter((b) => !isMoving(b) && wasMoving.current.has(b.id))
    for (const b of over) {
      for (const key of ['broadcast-stats', 'testResults', 'broadcast-variation-stats', 'broadcast-recipients']) {
        void queryClient.invalidateQueries({ queryKey: [key, workspaceId, b.id] })
      }
    }
    if (over.length > 0) void queryClient.invalidateQueries({ queryKey: ['broadcast-page-stats', workspaceId] })
    wasMoving.current = new Set(broadcasts.filter(isMoving).map((b) => b.id))
    // The rows are a new array on each render; their states are what matters.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [queryClient, workspaceId, states])
}
