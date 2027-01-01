import { api } from './client'

/**
 * Channel-specific delivery options for email
 * Structure allows future extension for SMS/push without breaking changes
 */
export interface ChannelOptions {
  // Email options
  from_name?: string
  // Set when the send forced them (transactional email_options), as stored, Liquid included.
  subject?: string
  subject_preview?: string
  cc?: string[]
  bcc?: string[]
  reply_to?: string
}

export interface MessageData {
  data: Record<string, unknown>
  metadata?: Record<string, unknown>
}

export interface MessageAttachment {
  checksum: string
  filename: string
  content_type: string
  disposition: string
  content_id?: string
}

/** What became of a message. */
export type MessageSendStatus = 'pending' | 'sent' | 'failed' | 'expired' | 'skipped' | 'cancelled'

/** Why a message was not sent. */
export type NotSentCause =
  | 'unsubscribed'
  | 'hard_bounce'
  | 'complaint'
  | 'soft_bounce_block'
  | 'removed_from_list'
  | 'list_deleted'
  | 'double_optin_pending'
  | 'contact_deleted'
  | 'address_changed'
  | 'automation_exited'
  | 'expired'
  | 'expired_while_paused'
  | 'broadcast_cancelled'
  | 'build_error'
  | 'data_feed_error'
  | 'sender_removed'
  | 'template_deleted'
  | 'recipient_refused'
  | 'integration_deleted'
  | 'provider_retired'
  | 'max_attempts_exhausted'
  | 'provider_refused'

export interface MessageHistory {
  id: string
  external_id?: string
  /** The address the message was sent to. */
  contact_email: string
  /** The contact it was sent to, which may hold another address by now; absent when nobody was named. */
  contact_id?: string
  broadcast_id?: string
  automation_id?: string
  transactional_notification_id?: string
  list_id?: string
  template_id: string
  template_version: number
  channel: string
  /** Absent on a message sent before Notifuse recorded it: its dates tell what happened. */
  status?: MessageSendStatus
  cause?: NotSentCause
  /** The integration that last tried the message; absent while none did. */
  integration_id?: string
  // The provider's own explanation of a failure. Named status_info because
  // that is the field the API returns; nothing was ever sent under the name
  // `error`, which is why this column read blank for every message.
  status_info?: string
  message_data: MessageData
  channel_options?: ChannelOptions
  attachments?: MessageAttachment[]

  // Event timestamps
  /** When a provider took the message; absent while none did. */
  sent_at?: string
  delivered_at?: string
  failed_at?: string
  opened_at?: string
  clicked_at?: string
  bounced_at?: string
  complained_at?: string
  unsubscribed_at?: string

  // Whether the email carried the open pixel and tracked links; absent on messages older than these
  // fields, which were tracked.
  opens_tracked?: boolean
  clicks_tracked?: boolean

  // System timestamps
  created_at: string
  updated_at: string
}

/** What sent a message: a broadcast, an automation, a transactional notification, or none of them. */
export type MessageOrigin = 'broadcast' | 'automation' | 'transactional' | 'other'

export interface MessageFilterParams {
  id?: string
  external_id?: string
  list_id?: string
  channel?: string
  // The address the message was sent to.
  contact_email?: string
  // The contact the message was sent to, at every address it held.
  contact_id?: string
  broadcast_id?: string
  // Messages sent by this automation's email steps.
  automation_id?: string
  template_id?: string
  transactional_notification_id?: string
  // Messages on which this exact URL was clicked; requires broadcast_id.
  clicked_url?: string
  is_sent?: boolean
  is_delivered?: boolean
  is_failed?: boolean
  is_opened?: boolean
  is_clicked?: boolean
  is_bounced?: boolean
  is_complained?: boolean
  is_unsubscribed?: boolean
  origin?: MessageOrigin
  status?: MessageSendStatus
  cause?: NotSentCause

  // Time range filters; created_after and created_before are the indexed ones.
  created_after?: string
  created_before?: string
  sent_after?: string
  sent_before?: string
  updated_after?: string
  updated_before?: string
}

/** A date of a message that messages.list can sort on. */
export type MessageOrderBy =
  | 'created_at'
  | 'sent_at'
  | 'delivered_at'
  | 'opened_at'
  | 'clicked_at'
  | 'bounced_at'
  | 'complained_at'
  | 'unsubscribed_at'
  | 'failed_at'

export interface MessageListParams extends MessageFilterParams {
  cursor?: string
  limit?: number
  /** created_at when absent. Any other order needs an indexed filter, such as broadcast_id. */
  order_by?: MessageOrderBy
  /** desc when absent. */
  order?: 'asc' | 'desc'
}

export interface MessageListResult {
  messages: MessageHistory[]
  next_cursor?: string
  has_more: boolean
}

// The filters messages.list and messages.count share.
const FILTER_KEYS = [
  'id',
  'external_id',
  'list_id',
  'channel',
  'contact_email',
  'contact_id',
  'broadcast_id',
  'automation_id',
  'template_id',
  'transactional_notification_id',
  'clicked_url',
  'is_sent',
  'is_delivered',
  'is_failed',
  'is_opened',
  'is_clicked',
  'is_bounced',
  'is_complained',
  'is_unsubscribed',
  'origin',
  'status',
  'cause',
  'created_after',
  'created_before',
  'sent_after',
  'sent_before',
  'updated_after',
  'updated_before'
] as const satisfies readonly (keyof MessageFilterParams)[]

function filterQuery(workspaceId: string, params: MessageFilterParams): URLSearchParams {
  const query = new URLSearchParams()
  query.append('workspace_id', workspaceId)
  for (const key of FILTER_KEYS) {
    const value = params[key]
    // A false status filter is a filter; an empty text is none.
    if (typeof value === 'boolean') query.append(key, String(value))
    else if (value) query.append(key, value)
  }
  return query
}

/**
 * Lists message history with pagination and filtering
 */
export function listMessages(
  workspaceId: string,
  params: MessageListParams
): Promise<MessageListResult> {
  const queryParams = filterQuery(workspaceId, params)
  if (params.cursor) queryParams.append('cursor', params.cursor)
  if (params.limit) queryParams.append('limit', String(params.limit))
  if (params.order_by) queryParams.append('order_by', params.order_by)
  if (params.order) queryParams.append('order', params.order)
  return api.get<MessageListResult>(`/api/messages.list?${queryParams.toString()}`)
}

export interface RelaunchMessageResult {
  message_id: string
  status: MessageSendStatus
  /** The first try may have left: the recipient can get the email twice. */
  possible_duplicate?: boolean
}

/** Sends again a message that failed. The server refuses (409) one that cannot be. */
export function relaunchMessage(workspaceId: string, id: string): Promise<RelaunchMessageResult> {
  return api.post<RelaunchMessageResult>('/api/messages.relaunch', { workspace_id: workspaceId, id })
}

/** The counts of messages.count; each follows the is_*=true filter of the same name. */
export interface MessageCounts {
  total: number
  delivered: number
  opened: number
  clicked: number
  bounced: number
  failed: number
  complained: number
}

/**
 * Counts the messages of the same filters as listMessages, in total and by status. The server
 * refuses (400) a count without created_after and without an indexed filter.
 */
export function countMessages(
  workspaceId: string,
  params: MessageFilterParams
): Promise<MessageCounts> {
  return api.get<MessageCounts>(
    `/api/messages.count?${filterQuery(workspaceId, params).toString()}`
  )
}

/**
 * Stats for each message status in a broadcast
 * Matches MessageHistoryStatusSum from the backend
 */
export interface MessageHistoryStatusSum {
  total_sent: number
  total_delivered: number
  total_bounced: number
  total_complained: number
  total_failed: number
  total_opened: number
  total_clicked: number
  total_unsubscribed: number
  /** Could not be sent before the end of their validity. */
  total_expired: number
  /** Left out on purpose: an unsubscribed contact, a blocked address… */
  total_skipped: number
  total_cancelled: number
  // Sent emails that carried the open pixel / tracked links: the denominators
  // of the open and click rates.
  total_opens_tracked?: number
  total_clicks_tracked?: number
}

/**
 * Response from the broadcast stats endpoint
 */
// What one broadcast still has to send. Absent when the queue could not
// be read, which the caller must treat as "unknown" rather than as "nothing left".
export interface BroadcastQueueCounts {
  /** Waiting for their turn, or still to be created. */
  pending: number
  processing: number
  paused: number
  /** Still has attempts left; it will be picked up again on its own. */
  failed_retrying: number
  /** Failed or expired. Only an explicit retry sends them again. */
  failed_terminal: number
  /** The recipients for whom no email was created when it ended or failed: no message tells of them. */
  never_written_to?: number
  /** Its list of recipients still exists: nothing is retried without it. */
  recipients_kept?: boolean
}

export interface BroadcastStatsResult {
  broadcast_id: string
  stats: MessageHistoryStatusSum
  queue?: BroadcastQueueCounts
}

/**
 * Gets statistics for a specific broadcast
 */
export function getBroadcastStats(
  workspaceId: string,
  broadcastId: string
): Promise<BroadcastStatsResult> {
  const queryParams = new URLSearchParams()
  queryParams.append('workspace_id', workspaceId)
  queryParams.append('broadcast_id', broadcastId)

  return api.get<BroadcastStatsResult>(`/api/messages.broadcastStats?${queryParams.toString()}`)
}

/**
 * Response from the broadcast variation stats endpoint (one A/B variation)
 */
export interface BroadcastVariationStatsResult {
  broadcast_id: string
  template_id: string
  stats: MessageHistoryStatusSum
}

/**
 * Gets aggregate statistics for a single variation (template) of a broadcast.
 * Available regardless of broadcast status, so it powers per-variation metrics after a
 * broadcast has finished sending (when the A/B testResults endpoint no longer applies).
 */
export function getBroadcastVariationStats(
  workspaceId: string,
  broadcastId: string,
  templateId: string
): Promise<BroadcastVariationStatsResult> {
  const queryParams = new URLSearchParams()
  queryParams.append('workspace_id', workspaceId)
  queryParams.append('broadcast_id', broadcastId)
  queryParams.append('template_id', templateId)

  return api.get<BroadcastVariationStatsResult>(
    `/api/messages.broadcastVariationStats?${queryParams.toString()}`
  )
}

/**
 * Per-URL click stats for a broadcast
 * Matches LinkClickStats from the backend
 */
export interface LinkClickStats {
  url: string
  total_clicks: number
  unique_clicks: number
}

/**
 * Response from the broadcast link stats endpoint
 */
export interface BroadcastLinkStatsResult {
  link_stats: LinkClickStats[]
}

/**
 * Gets per-link click statistics for a specific broadcast.
 * Pass templateId to scope the breakdown to a single A/B variation (the template its
 * messages were sent with); omit it for the whole broadcast.
 */
export function getBroadcastLinkStats(
  workspaceId: string,
  broadcastId: string,
  templateId?: string
): Promise<BroadcastLinkStatsResult> {
  const queryParams = new URLSearchParams()
  queryParams.append('workspace_id', workspaceId)
  queryParams.append('broadcast_id', broadcastId)
  if (templateId) queryParams.append('template_id', templateId)

  return api.get<BroadcastLinkStatsResult>(
    `/api/messages.broadcastLinkStats?${queryParams.toString()}`
  )
}
