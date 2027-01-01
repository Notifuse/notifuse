import type { I18n } from '@lingui/core'
import type { PillTone } from '../../components/layout/Pill'
import type { MessageHistory } from '../../services/api/messages_history'
import { messageStatus } from '../../lib/messageStatus'
import { MESSAGE_STATUS_LABELS } from '../../components/logs/labels'

type MessageEvents = Partial<
  Pick<
    MessageHistory,
    'status' | 'failed_at' | 'complained_at' | 'bounced_at' | 'unsubscribed_at' | 'clicked_at' | 'opened_at' | 'delivered_at'
  >
>

/** The most advanced status of a message, named as the desktop Logs name it, with its pill tone. */
export function messageStatusLabel(message: MessageEvents, i18n: I18n): { label: string; tone: PillTone } {
  const status = messageStatus(message as Parameters<typeof messageStatus>[0])
  return { label: i18n._(MESSAGE_STATUS_LABELS[status.key]), tone: status.tone }
}
