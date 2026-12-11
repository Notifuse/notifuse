import type { MessageData } from './messages_history'
import { api } from './client'

// Entity data types for each entity type
export interface ContactEntityData {
  email: string
  first_name?: string
  last_name?: string
  external_id?: string
}

export interface ContactListEntityData {
  id: string
  name: string
  status: string
}

export interface MessageHistoryEntityData {
  id: string
  template_id: string
  template_version: number
  template_name?: string | null
  template_category?: string | null
  template_email?: Record<string, unknown> | null
  channel: string
  sent_at: string
  delivered_at?: string
  opened_at?: string
  clicked_at?: string
  /** The stored envelope: the template data under `data`. */
  message_data?: MessageData
  /** What sent the message: at most one is set. */
  broadcast_id?: string | null
  automation_id?: string | null
  transactional_notification_id?: string | null
}

export interface InboundWebhookEventEntityData {
  id: string
  type: string // delivered, bounce, complaint, unsubscribe, opened, clicked, auth_email, before_user_created
  source: string // ses, postmark, mailgun, sparkpost, mailjet, smtp, supabase
  message_id?: string | null
  timestamp: string
  bounce_type?: string | null
  bounce_category?: string | null
  bounce_diagnostic?: string | null
  complaint_feedback_type?: string | null
  template_id?: string | null
  template_version?: number | null
  template_name?: string | null
}

export interface ContactSegmentEntityData {
  id: string
  name: string
  color?: string
  version?: number
}

export interface CustomEventEntityData {
  event_name: string
  external_id: string
  email: string
  properties: Record<string, unknown>
  occurred_at: string
  source: string
  integration_id?: string | null
  // Goal tracking fields
  goal_name?: string | null
  goal_type?: string | null
  goal_value?: number | null
  created_at: string
  updated_at: string
}

export interface AutomationEventEntityData {
  id: string
  name: string
  status: string
}

/** A company a link entry names, while the company exists (none once its deletion started). */
export interface ContactCompanyEntityData {
  id: string
  name: string
}

export type EntityData =
  | ContactEntityData
  | ContactListEntityData
  | MessageHistoryEntityData
  | InboundWebhookEventEntityData
  | ContactSegmentEntityData
  | CustomEventEntityData
  | AutomationEventEntityData
  | ContactCompanyEntityData

/** The entity types timeline.list filters on. */
export type TimelineEntityType =
  | 'contact'
  | 'contact_list'
  | 'contact_segment'
  | 'message_history'
  | 'custom_event'
  | 'inbound_webhook_event'
  | 'webhook_event'
  | 'automation'
  | 'web_session'
  | 'web_page'
  | 'contact_company'

export interface ContactTimelineEntry {
  id: string
  email: string
  operation: 'insert' | 'update' | 'delete'
  entity_type: 'contact' | 'contact_list' | 'message_history' | 'inbound_webhook_event' | 'contact_segment' | 'custom_event' | 'automation' | 'web_session' | 'web_page' | 'contact_company'
  kind: string // Semantic event names (e.g., 'contact.created', 'list.subscribed', 'segment.joined', 'orders/fulfilled')
  changes: Record<string, unknown>
  entity_id?: string // NULL for contact, list_id for contact_list, message_id for message_history and inbound_webhook_event, segment_id for contact_segment, external_id for custom_event
  entity_data?: EntityData // Joined entity data with contact, list, message, webhook event, or custom event details
  created_at: string // Can be set to historical data
  db_created_at: string // Timestamp when record was inserted into database
}

export interface TimelineListRequest {
  workspace_id: string
  email: string
  limit?: number // Default 50, max 100
  cursor?: string
  // Only these entity types; the server also drops the ones the member may not read.
  entity_types?: TimelineEntityType[]
}

export interface TimelineListResponse {
  timeline: ContactTimelineEntry[]
  next_cursor?: string
}

export const contactTimelineApi = {
  /**
   * List timeline entries for a contact with pagination
   */
  list: async (params: TimelineListRequest): Promise<TimelineListResponse> => {
    const searchParams = new URLSearchParams()

    // Add required params
    searchParams.append('workspace_id', params.workspace_id)
    searchParams.append('email', params.email)

    // Add optional params if they exist
    if (params.limit !== undefined) {
      searchParams.append('limit', params.limit.toString())
    }
    if (params.cursor) {
      searchParams.append('cursor', params.cursor)
    }
    if (params.entity_types && params.entity_types.length > 0) {
      searchParams.append('entity_types', params.entity_types.join(','))
    }

    return api.get<TimelineListResponse>(`/api/timeline.list?${searchParams.toString()}`)
  }
}
