import { useLingui } from '@lingui/react/macro'
import type { MessageHistory } from '../../services/api/messages_history'
import type { Workspace } from '../../services/api/types'
import { NOT_SENT_CAUSE_LABELS } from './labels'

/**
 * Why a message was not sent: the cause, then the provider's own words if it gave any. Undefined for
 * a message that left, or whose reason is unknown.
 */
export function useNotSentReason(workspace?: Pick<Workspace, 'integrations'>) {
  const { t, i18n } = useLingui()
  return (message: Pick<MessageHistory, 'status' | 'cause' | 'status_info' | 'failed_at' | 'integration_id'>): string | undefined => {
    const info = message.status_info
    // A cause this console does not know still says something.
    const label = message.cause && NOT_SENT_CAUSE_LABELS[message.cause]
    if (!message.cause) return message.failed_at ? info : undefined
    const provider = workspace?.integrations?.find((integration) => integration.id === message.integration_id)?.name
    const cause = message.cause === 'provider_refused' && provider ? t`Refused by ${provider}` : label ? i18n._(label) : message.cause
    return info ? t`${cause}: ${info}` : cause
  }
}
