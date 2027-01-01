import type { MessageDescriptor } from '@lingui/core'
import { msg } from '@lingui/core/macro'
import type { NotSentCause } from '../../services/api/messages_history'
import type { MessageStatusKey } from '../../lib/messageStatus'

/** Audit categories, as `auditLogs.actions` names them. */
export const AUDIT_CATEGORY_LABELS: Record<string, MessageDescriptor> = {
  auth: msg`Sign-in`,
  licence: msg`Licence`,
  system: msg`System`,
  workspaces: msg`Workspace`,
  members: msg`Members`,
  api_keys: msg`API keys`,
  integrations: msg`Integrations`,
  webhooks: msg`Webhooks`,
  templates: msg`Templates`,
  broadcasts: msg`Newsletters`,
  automations: msg`Automations`,
  lists: msg`Lists`,
  segments: msg`Segments`,
  transactional: msg`Transactional`,
  blog: msg`Blog`,
  files: msg`Files`,
  web_analytics: msg`Web analytics`,
  contacts: msg`Contacts`,
  audit: msg`Audit log`
}

export const AUDIT_OUTCOME_LABELS: Record<'success' | 'failure' | 'denied', MessageDescriptor> = {
  success: msg`Success`,
  failure: msg`Failed`,
  denied: msg`Denied`
}

/** Status of a webhook delivery; Retrying is a failed delivery with attempts left. */
export const DELIVERY_STATUS_LABELS: Record<
  'pending' | 'delivering' | 'delivered' | 'retrying' | 'failed',
  MessageDescriptor
> = {
  pending: msg`Pending`,
  delivering: msg`Delivering`,
  delivered: msg`Delivered`,
  retrying: msg`Retrying`,
  failed: msg`Failed`
}

/** Providers and services that send webhooks to Notifuse. */
export const WEBHOOK_SOURCE_LABELS: Record<
  'ses' | 'postmark' | 'mailgun' | 'sparkpost' | 'mailjet' | 'smtp' | 'sendgrid' | 'supabase',
  MessageDescriptor
> = {
  ses: msg`Amazon SES`,
  postmark: msg`Postmark`,
  mailgun: msg`Mailgun`,
  sparkpost: msg`SparkPost`,
  mailjet: msg`Mailjet`,
  smtp: msg`SMTP`,
  sendgrid: msg`SendGrid`,
  supabase: msg`Supabase`
}

/** Types of incoming webhook events. */
export const INBOUND_EVENT_LABELS: Record<
  | 'delivered'
  | 'bounce'
  | 'complaint'
  | 'unsubscribe'
  | 'reply'
  | 'auto_reply'
  | 'auth_email'
  | 'before_user_created',
  MessageDescriptor
> = {
  delivered: msg`Delivered`,
  bounce: msg`Bounce`,
  complaint: msg`Complaint`,
  unsubscribe: msg`Unsubscribe`,
  reply: msg`Reply`,
  auto_reply: msg`Auto-reply`,
  auth_email: msg`Auth email`,
  before_user_created: msg`User created`
}

/** Origins of a message, as the Origin filter and the Message column name them. */
export const MESSAGE_ORIGIN_LABELS: Record<
  'broadcast' | 'automation' | 'transactional' | 'other',
  MessageDescriptor
> = {
  broadcast: msg`Newsletter`,
  automation: msg`Automation`,
  transactional: msg`Transactional`,
  other: msg`Other`
}

/** The most advanced status of a message (lib/messageStatus). */
export const MESSAGE_STATUS_LABELS: Record<MessageStatusKey, MessageDescriptor> = {
  failed: msg`Failed`,
  complained: msg`Complaint`,
  bounced: msg`Bounced`,
  unsubscribed: msg`Unsubscribed`,
  clicked: msg`Clicked`,
  opened: msg`Opened`,
  delivered: msg`Delivered`,
  sent: msg`Sent`,
  pending: msg`Waiting`,
  skipped: msg`Skipped`,
  expired: msg`Expired`,
  cancelled: msg`Cancelled`
}

/** Why a message was not sent. */
export const NOT_SENT_CAUSE_LABELS: Record<NotSentCause, MessageDescriptor> = {
  unsubscribed: msg`The contact unsubscribed`,
  hard_bounce: msg`Address blocked after a bounce`,
  complaint: msg`Address blocked after a spam complaint`,
  soft_bounce_block: msg`Address blocked after repeated bounces`,
  removed_from_list: msg`The contact left the list`,
  list_deleted: msg`The list was deleted`,
  double_optin_pending: msg`Subscription not confirmed`,
  contact_deleted: msg`The contact was deleted`,
  address_changed: msg`The contact's address changed`,
  automation_exited: msg`The contact left the automation`,
  expired: msg`Could not be sent in time`,
  expired_while_paused: msg`Paused for too long`,
  broadcast_cancelled: msg`The newsletter was cancelled`,
  build_error: msg`The email could not be built`,
  data_feed_error: msg`The data feed failed`,
  sender_removed: msg`The sender was removed`,
  template_deleted: msg`The template was deleted`,
  recipient_refused: msg`The address was refused`,
  integration_deleted: msg`The email provider was deleted`,
  provider_retired: msg`The email provider is no longer supported`,
  max_attempts_exhausted: msg`Every attempt failed`,
  provider_refused: msg`Refused by the email provider`
}
