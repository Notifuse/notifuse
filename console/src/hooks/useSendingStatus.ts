import { useQuery } from '@tanstack/react-query'
import { sendingStatusApi } from '../services/api/sending_status'

const REFETCH_MS = 30_000

/** Whether the email integrations of a workspace can send, and what they sent. Read again every 30 s. */
export function useSendingStatus(workspaceId: string, enabled = true) {
  return useQuery({
    queryKey: ['sending-status', workspaceId],
    queryFn: () => sendingStatusApi.get(workspaceId),
    enabled: enabled && !!workspaceId,
    refetchInterval: REFETCH_MS
  })
}
