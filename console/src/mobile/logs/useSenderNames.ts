import { useQuery } from '@tanstack/react-query'
import type { MessageHistory } from '../../services/api/messages_history'
import type { UserPermissions } from '../../services/api/workspace'
import { listAutomations, listBroadcasts } from '../readApi'

const FIVE_MINUTES = 5 * 60 * 1000

/**
 * The name of the broadcast or automation that sent a message, read under the desktop Logs' keys
 * and only with the right to read them: undefined while unknown.
 */
export function useSenderNames(workspaceId: string, permissions?: UserPermissions | null) {
  const broadcasts = useQuery({
    queryKey: ['broadcasts', workspaceId],
    queryFn: () => listBroadcasts({ workspace_id: workspaceId, limit: 1000 }),
    enabled: Boolean(permissions?.broadcasts?.read),
    staleTime: FIVE_MINUTES
  })
  const automations = useQuery({
    queryKey: ['automations', workspaceId],
    queryFn: () => listAutomations({ workspace_id: workspaceId, with_journey_counts: true }),
    enabled: Boolean(permissions?.automations?.read),
    staleTime: FIVE_MINUTES
  })
  return (message: Pick<MessageHistory, 'broadcast_id' | 'automation_id'>): string | undefined => {
    if (message.broadcast_id) return broadcasts.data?.broadcasts?.find((item) => item.id === message.broadcast_id)?.name
    if (message.automation_id)
      return automations.data?.automations?.find((item) => item.id === message.automation_id)?.name
    return undefined
  }
}
