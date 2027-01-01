import type { PillTone } from '../components/layout'
import type { MessageHistory } from '../services/api/messages_history'

export type MessageStatusKey =
  | 'failed'
  | 'complained'
  | 'bounced'
  | 'unsubscribed'
  | 'clicked'
  | 'opened'
  | 'delivered'
  | 'sent'
  | 'pending'
  | 'skipped'
  | 'expired'
  | 'cancelled'

export interface MessageStatus {
  key: MessageStatusKey
  tone: PillTone
}

type MessageEvents = Pick<
  MessageHistory,
  'status' | 'failed_at' | 'complained_at' | 'bounced_at' | 'unsubscribed_at' | 'clicked_at' | 'opened_at' | 'delivered_at'
>

// Most advanced first: the first event a message has is its status.
const ORDER: { key: MessageStatusKey; field: keyof MessageEvents; tone: PillTone }[] = [
  { key: 'failed', field: 'failed_at', tone: 'danger' },
  { key: 'complained', field: 'complained_at', tone: 'danger' },
  { key: 'bounced', field: 'bounced_at', tone: 'warning' },
  { key: 'unsubscribed', field: 'unsubscribed_at', tone: 'warning' },
  { key: 'clicked', field: 'clicked_at', tone: 'primary' },
  { key: 'opened', field: 'opened_at', tone: 'info' },
  { key: 'delivered', field: 'delivered_at', tone: 'success' }
]

// A message in one of these has no event of its own.
const UNSENT: Partial<Record<NonNullable<MessageHistory['status']>, PillTone>> = {
  pending: 'info',
  failed: 'danger',
  expired: 'danger',
  skipped: 'neutral',
  cancelled: 'neutral'
}

/** Days during which a failed message can be sent again: what it is made of is then erased. */
const RELAUNCH_DAYS = 7

/** Whether a failed message can be sent again on its own. Those of a broadcast are, all together. */
export const canRelaunch = (
  message: Pick<MessageHistory, 'status' | 'failed_at' | 'broadcast_id'>,
  now: number = Date.now()
): boolean =>
  message.status === 'failed' &&
  !message.broadcast_id &&
  !!message.failed_at &&
  now - new Date(message.failed_at).getTime() < RELAUNCH_DAYS * 24 * 3600 * 1000

/**
 * The most advanced status of a message. There is no SMTP case: without delivery webhooks, an
 * accepted message stays Sent until it is opened or clicked, which is all that is known of it.
 */
export function messageStatus(message: MessageEvents): MessageStatus {
  const unsent = message.status ? UNSENT[message.status] : undefined
  if (message.status && unsent) return { key: message.status, tone: unsent }
  const found = ORDER.find(({ field }) => Boolean(message[field]))
  return found ? { key: found.key, tone: found.tone } : { key: 'sent', tone: 'neutral' }
}
