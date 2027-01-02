import { api } from './client'
import type { TestTemplateRequest, TestTemplateResponse, TrackingSettings } from './template'

export type TransactionalChannel = 'email'
// Add other channels in the future (sms, push, etc.)

// The mailing list a test email is sent for
export interface TestTemplateListOptions {
  listId?: string
  // Keep the list's links but leave out the List-Unsubscribe header
  omitListUnsubscribeHeader?: boolean
}

export interface ChannelTemplate {
  template_id: string
  settings?: Record<string, unknown>
}

export interface ChannelTemplates {
  email?: ChannelTemplate
  // Other channel templates in the future
}

export interface TransactionalNotification {
  id: string
  name: string
  description: string
  channels: ChannelTemplates
  tracking_settings: TrackingSettings
  metadata?: Record<string, unknown>
  integration_id?: string
  /** How long its emails can wait before they expire, in seconds: 120 to 518400. Absent: the default. */
  validity_duration?: number
  created_at: string
  updated_at: string
  deleted_at?: string
}

export interface Attachment {
  filename: string
  content: string // base64 encoded
  content_type?: string
  disposition?: 'attachment' | 'inline'
}

export interface EmailOptions {
  from_name?: string
  subject?: string
  subject_preview?: string
  reply_to?: string
  // One of the transactional integration's senders, in place of the template's.
  sender_id?: string
  cc?: string[]
  bcc?: string[]
  attachments?: Attachment[]
}

/**
 * Tracking settings as a request writes them: `enable_tracking` may be left out, the server works it
 * out for each send from the workspace, the contact and the tracking mode.
 */
export type TrackingSettingsInput = Omit<TrackingSettings, 'enable_tracking'> & { enable_tracking?: boolean }

export interface CreateTransactionalNotificationRequest {
  workspace_id: string
  notification: {
    id: string
    name: string
    description?: string
    channels: ChannelTemplates
    tracking_settings: TrackingSettingsInput
    metadata?: Record<string, unknown>
    validity_duration?: number
  }
}

export interface UpdateTransactionalNotificationRequest {
  workspace_id: string
  id: string
  updates: {
    name?: string
    // An empty string clears it; leaving it out keeps it.
    description?: string
    channels?: ChannelTemplates
    tracking_settings?: TrackingSettingsInput
    metadata?: Record<string, unknown>
    /** 0 goes back to the default. */
    validity_duration?: number
  }
}

export interface ListTransactionalNotificationsRequest {
  workspace_id: string
  search?: string
  limit?: number
  offset?: number
}

export interface ListTransactionalNotificationsResponse {
  notifications: TransactionalNotification[]
  total: number
}

export interface GetTransactionalNotificationRequest {
  workspace_id: string
  id: string
}

export interface GetTransactionalNotificationResponse {
  notification: TransactionalNotification
}

export interface DeleteTransactionalNotificationRequest {
  workspace_id: string
  id: string
}

export interface Contact {
  email?: string
  phone?: string
  push_token?: string
  // Other contact methods in the future
}

export interface SendTransactionalNotificationRequest {
  workspace_id: string
  notification: {
    id: string
    contact: Contact
    channels?: TransactionalChannel[]
    data?: Record<string, unknown>
    metadata?: Record<string, unknown>
    email_options?: EmailOptions
  }
}

export interface SendTransactionalNotificationResponse {
  message_id: string
}

export const transactionalNotificationsApi = {
  list: async (
    params: ListTransactionalNotificationsRequest
  ): Promise<ListTransactionalNotificationsResponse> => {
    const searchParams = new URLSearchParams()
    searchParams.append('workspace_id', params.workspace_id)
    if (params.search) searchParams.append('search', params.search)
    if (params.limit) searchParams.append('limit', params.limit.toString())
    if (params.offset) searchParams.append('offset', params.offset.toString())

    return api.get<ListTransactionalNotificationsResponse>(
      `/api/transactional.list?${searchParams.toString()}`
    )
  },

  get: async (
    params: GetTransactionalNotificationRequest
  ): Promise<GetTransactionalNotificationResponse> => {
    const searchParams = new URLSearchParams()
    searchParams.append('workspace_id', params.workspace_id)
    searchParams.append('id', params.id)

    return api.get<GetTransactionalNotificationResponse>(
      `/api/transactional.get?${searchParams.toString()}`
    )
  },

  create: async (
    params: CreateTransactionalNotificationRequest
  ): Promise<GetTransactionalNotificationResponse> => {
    return api.post<GetTransactionalNotificationResponse>('/api/transactional.create', params)
  },

  update: async (
    params: UpdateTransactionalNotificationRequest
  ): Promise<GetTransactionalNotificationResponse> => {
    return api.post<GetTransactionalNotificationResponse>('/api/transactional.update', params)
  },

  delete: async (params: DeleteTransactionalNotificationRequest): Promise<{ success: boolean }> => {
    return api.post<{ success: boolean }>('/api/transactional.delete', params)
  },

  send: async (
    params: SendTransactionalNotificationRequest
  ): Promise<SendTransactionalNotificationResponse> => {
    return api.post<SendTransactionalNotificationResponse>('/api/transactional.send', params)
  },

  /**
   * Test a template by sending a test email
   * @param workspaceId The ID of the workspace
   * @param templateId The ID of the template to test
   * @param integrationId The ID of the integration to use
   * @param recipientEmail The email address to send the test email to
   * @param email_options Optional email options
   * @param listOptions Optional mailing list the test is sent for, and whether to leave out its
   *   List-Unsubscribe header
   * @returns A response indicating success or failure
   */
  testTemplate: (
    workspaceId: string,
    templateId: string,
    integrationId: string,
    senderId: string,
    recipientEmail: string,
    language?: string,
    email_options?: EmailOptions,
    listOptions?: TestTemplateListOptions
  ): Promise<TestTemplateResponse> => {
    const request: TestTemplateRequest = {
      workspace_id: workspaceId,
      template_id: templateId,
      integration_id: integrationId,
      sender_id: senderId,
      recipient_email: recipientEmail,
      language: language || undefined,
      email_options: email_options
    }
    if (listOptions?.listId) {
      request.list_id = listOptions.listId
      if (listOptions.omitListUnsubscribeHeader) {
        request.omit_list_unsubscribe_header = true
      }
    }
    return api.post<TestTemplateResponse>('/api/transactional.testTemplate', request)
  }
}
