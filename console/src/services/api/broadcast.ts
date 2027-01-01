import { api } from './client'

export interface UTMParameters {
  source?: string
  medium?: string
  campaign?: string
  term?: string
  content?: string
}

export interface VariationMetrics {
  recipients: number
  delivered: number
  opens: number
  clicks: number
  open_rate: number
  click_rate: number
  bounced: number
  complained: number
  unsubscribed: number
  opens_tracked?: number
  clicks_tracked?: number
}

// Define the EmailTemplate interface
export interface EmailTemplate {
  sender_id: string
  reply_to?: string
  subject: string
  subject_preview?: string
  compiled_preview: string
  visual_editor_tree: Record<string, unknown>
  text?: string
}

// Define the Template interface
export interface Template {
  id: string
  name: string
  version: number
  channel: string
  email: EmailTemplate
  category: string
  template_macro_id?: string
  integration_id?: string
  utm_source?: string
  utm_medium?: string
  utm_campaign?: string
  test_data?: Record<string, unknown>
  settings?: Record<string, unknown>
  created_at: string
  updated_at: string
  deleted_at?: string
}

export interface BroadcastVariation {
  variation_name: string
  template_id: string
  // One of the marketing integration's senders, in place of the template's. Absent: the
  // template's sender.
  sender_id?: string
  metrics?: VariationMetrics
  template?: Template // Template joined from server when with_templates is true
}

export interface BroadcastTestSettings {
  enabled: boolean
  sample_percentage: number
  auto_send_winner: boolean
  auto_send_winner_metric?: 'open_rate' | 'click_rate'
  test_duration_hours?: number
  variations: BroadcastVariation[]
}

export interface AudienceSettings {
  list?: string
  segments?: string[]
}

export type BroadcastStatus = 'draft' | 'scheduled' | 'sending' | 'paused' | 'completed' | 'cancelled' | 'failed'

/** Where the A/B test of a broadcast is. `none` without a test, and before it starts. */
export type BroadcastABPhase = 'none' | 'testing' | 'waiting_winner' | 'sending_winner'

/** Why a broadcast is paused. */
export type BroadcastPauseCause =
  | 'user_manual'
  | 'data_feed_error'
  | 'sender_removed'
  | 'template_deleted'
  | 'monthly_cap'
  | 'upgrade'
  | 'late'

/** Why a broadcast failed. */
export type BroadcastFailureReason = 'list_deleted' | 'segment_deleted' | 'execution_max_attempts'

export interface BroadcastChannels {
  email: boolean
}

// Data feed types
export interface DataFeedHeader {
  name: string
  value: string
}

export interface GlobalFeedSettings {
  enabled: boolean
  url?: string
  headers: DataFeedHeader[]
}

export interface RecipientFeedSettings {
  enabled: boolean
  url?: string
  headers: DataFeedHeader[]
}

// DataFeedSettings consolidates all feed configuration and runtime data
export interface DataFeedSettings {
  global_feed?: GlobalFeedSettings
  global_feed_data?: Record<string, unknown>
  global_feed_fetched_at?: string
  recipient_feed?: RecipientFeedSettings
}

export interface Broadcast {
  id: string
  workspace_id: string
  name: string
  channel_type: string
  status: BroadcastStatus
  /** Leaves out who unsubscribed from the list. Otherwise it is a notice every member receives. */
  commercial: boolean
  audience: AudienceSettings
  /** When it starts, or was to start. Absent from a draft that was never scheduled. */
  scheduled_at?: string
  test_settings: BroadcastTestSettings
  utm_parameters?: UTMParameters
  metadata?: Record<string, unknown>
  channels?: BroadcastChannels // Legacy/frontend-only field
  ab_phase: BroadcastABPhase
  winning_template?: string
  /** How the winner was chosen: by its metric, as the first variation when none had a result, or by a person. */
  winner_selection_origin?: 'automatic' | 'automatic_fallback_first' | 'manual'
  test_sent_at?: string
  winner_sent_at?: string
  /** Seconds an A/B test waiting for its winner spent paused; left out of its test duration. */
  test_paused_seconds?: number
  /** How many contacts it is for, once it started. */
  audience_total: number
  created_at: string
  updated_at: string
  started_at?: string
  completed_at?: string
  cancelled_at?: string
  paused_at?: string
  pause_cause?: BroadcastPauseCause
  failed_at?: string
  failure_reason?: BroadcastFailureReason
  // Data feed settings (consolidated)
  data_feed?: DataFeedSettings
  // Absent follows the workspace and each contact's consent; 'no_tracking'
  // drops the open pixel and click redirect for every recipient, keeping UTM.
  tracking_mode?: BroadcastTrackingMode
}

export type BroadcastTrackingMode = 'inherit' | 'no_tracking'

export interface CreateBroadcastRequest {
  workspace_id: string
  name: string
  /** Absent: true. */
  commercial?: boolean
  audience: AudienceSettings
  test_settings: BroadcastTestSettings
  utm_parameters?: UTMParameters
  metadata?: Record<string, unknown>
  data_feed?: DataFeedSettings
  tracking_mode?: BroadcastTrackingMode
}

// broadcasts.update is a patch: a key this request does not carry leaves the stored value
// alone. Its date is not one of them: broadcasts.schedule sets it.
export interface UpdateBroadcastRequest {
  workspace_id: string
  id: string
  name: string
  commercial?: boolean
  audience: AudienceSettings
  test_settings: BroadcastTestSettings
  utm_parameters?: UTMParameters
  metadata?: Record<string, unknown>
  data_feed?: DataFeedSettings
  tracking_mode?: BroadcastTrackingMode
}

export interface ListBroadcastsRequest {
  workspace_id: string
  statuses?: BroadcastStatus[]
  search?: string
  limit?: number
  offset?: number
  with_templates?: boolean
  /** Adds `status_counts`, counted under every filter but the status one. */
  with_status_counts?: boolean
  /** An ISO instant: the broadcasts that started at or after it. */
  started_after?: string
}

// Status filter groups shown in the broadcasts list Segmented control. Each
// group maps to one or more underlying broadcast statuses. 'all' (no filter)
// is intentionally not part of this map.
export type BroadcastStatusGroup = 'all' | 'draft' | 'scheduled' | 'sending' | 'sent' | 'failed' | 'cancelled'

export const BROADCAST_STATUS_GROUPS: Record<
  Exclude<BroadcastStatusGroup, 'all'>,
  BroadcastStatus[]
> = {
  draft: ['draft'],
  scheduled: ['scheduled'],
  sending: ['sending', 'paused'],
  sent: ['completed'],
  failed: ['failed'],
  // Stopped on purpose: not a failure.
  cancelled: ['cancelled']
}

// getStatusesForGroup resolves a Segmented group value to the list of statuses
// to filter by. Returns undefined for 'all' or any unknown group (no filter).
export const getStatusesForGroup = (group: string | undefined): BroadcastStatus[] | undefined => {
  if (!group || group === 'all') return undefined
  return BROADCAST_STATUS_GROUPS[group as Exclude<BroadcastStatusGroup, 'all'>]
}

export interface ListBroadcastsResponse {
  broadcasts: Broadcast[]
  total_count: number
  /** With `with_status_counts`: the count of each status; a status absent counts 0. */
  status_counts?: Partial<Record<BroadcastStatus, number>>
}

export interface EstimateAudienceRequest {
  workspace_id: string
  audience: AudienceSettings
  /** That of the broadcast. Absent: true. */
  commercial?: boolean
}

export interface EstimateAudienceResponse {
  count: number
}

export interface GetBroadcastRequest {
  workspace_id: string
  id: string
  with_templates?: boolean
}

export interface GetBroadcastResponse {
  broadcast: Broadcast
}

export interface ScheduleBroadcastRequest {
  workspace_id: string
  id: string
  send_now: boolean
  scheduled_date?: string
  scheduled_time?: string
  timezone?: string
}

export interface PauseBroadcastRequest {
  workspace_id: string
  id: string
}

export interface ResumeBroadcastRequest {
  workspace_id: string
  id: string
}

export interface CancelBroadcastRequest {
  workspace_id: string
  id: string
}

export interface UnscheduleBroadcastRequest {
  workspace_id: string
  id: string
}

export interface SendToIndividualRequest {
  workspace_id: string
  broadcast_id: string
  recipient_email: string
  template_id?: string
}

export interface DeleteBroadcastRequest {
  workspace_id: string
  id: string
}

export interface GetTestResultsRequest {
  workspace_id: string
  id: string
}

export interface SelectWinnerRequest {
  workspace_id: string
  id: string
  template_id: string
}

export interface VariationResult {
  template_id: string
  template_name: string
  recipients: number
  delivered: number
  opens: number
  clicks: number
  open_rate: number // opens / opens_tracked
  click_rate: number // clicks / clicks_tracked
  // Emails of the variation that carried the open pixel / tracked links
  opens_tracked?: number
  clicks_tracked?: number
}

export interface TestResultsResponse {
  broadcast_id: string
  status: string
  test_started_at?: string
  test_completed_at?: string
  variation_results: Record<string, VariationResult>
  recommended_winner?: string
  winning_template?: string
  is_auto_send_winner: boolean
}

// Data feed API request/response types
export interface RefreshGlobalFeedRequest {
  workspace_id: string
  broadcast_id: string
  url: string
  headers: DataFeedHeader[]
}

export interface RefreshGlobalFeedResponse {
  data?: Record<string, unknown>
  fetched_at?: string
  error?: string
}

export interface TestRecipientFeedRequest {
  workspace_id: string
  broadcast_id: string
  contact_email?: string
  url: string
  headers: DataFeedHeader[]
}

export interface TestRecipientFeedResponse {
  data?: Record<string, unknown>
  fetched_at?: string
  error?: string
  contact_email?: string
}

/**
 * The mailing list a broadcast's test email is sent for: the broadcast's audience list, without
 * the List-Unsubscribe header when the broadcast also goes to the list's unsubscribed contacts,
 * as its real emails are sent.
 */
export const testEmailListProps = (
  broadcast: Pick<Broadcast, 'audience' | 'commercial'>
): { defaultListId?: string; omitListUnsubscribeHeader: boolean } => ({
  defaultListId: broadcast.audience.list || undefined,
  omitListUnsubscribeHeader: !broadcast.commercial
})

export const broadcastApi = {
  list: async (params: ListBroadcastsRequest): Promise<ListBroadcastsResponse> => {
    const searchParams = new URLSearchParams()
    searchParams.append('workspace_id', params.workspace_id)
    if (params.statuses && params.statuses.length > 0)
      searchParams.append('status', params.statuses.join(','))
    if (params.search) searchParams.append('search', params.search)
    if (params.limit) searchParams.append('limit', params.limit.toString())
    if (params.offset) searchParams.append('offset', params.offset.toString())
    if (params.with_templates !== undefined)
      searchParams.append('with_templates', params.with_templates.toString())
    if (params.with_status_counts) searchParams.append('with_status_counts', 'true')
    if (params.started_after) searchParams.append('started_after', params.started_after)

    return api.get<ListBroadcastsResponse>(`/api/broadcasts.list?${searchParams.toString()}`)
  },

  get: async (params: GetBroadcastRequest): Promise<GetBroadcastResponse> => {
    const searchParams = new URLSearchParams()
    searchParams.append('workspace_id', params.workspace_id)
    searchParams.append('id', params.id)
    if (params.with_templates !== undefined)
      searchParams.append('with_templates', params.with_templates.toString())

    return api.get<GetBroadcastResponse>(`/api/broadcasts.get?${searchParams.toString()}`)
  },

  create: async (params: CreateBroadcastRequest): Promise<GetBroadcastResponse> => {
    return api.post<GetBroadcastResponse>('/api/broadcasts.create', params)
  },

  update: async (params: UpdateBroadcastRequest): Promise<GetBroadcastResponse> => {
    return api.post<GetBroadcastResponse>('/api/broadcasts.update', params)
  },

  schedule: async (params: ScheduleBroadcastRequest): Promise<{ success: boolean }> => {
    return api.post<{ success: boolean }>('/api/broadcasts.schedule', params)
  },

  pause: async (params: PauseBroadcastRequest): Promise<{ success: boolean }> => {
    return api.post<{ success: boolean }>('/api/broadcasts.pause', params)
  },

  resume: async (params: ResumeBroadcastRequest): Promise<{ success: boolean }> => {
    return api.post<{ success: boolean }>('/api/broadcasts.resume', params)
  },

  cancel: async (params: CancelBroadcastRequest): Promise<{ success: boolean }> => {
    return api.post<{ success: boolean }>('/api/broadcasts.cancel', params)
  },

  /**
   * Sends a broadcast back to draft, keeping its date. Refused (409) once some of its emails exist.
   */
  unschedule: async (params: UnscheduleBroadcastRequest): Promise<{ success: boolean }> => {
    return api.post<{ success: boolean }>('/api/broadcasts.unschedule', params)
  },

  /**
   * Sends again the emails that failed or expired, and reports how many. A failed broadcast also goes
   * on with the recipients it had not reached. Only accepted once it is completed or failed.
   */
  retryFailed: async (params: {
    workspace_id: string
    id: string
  }): Promise<{ status: string; requeued: number }> => {
    return api.post<{ status: string; requeued: number }>('/api/broadcasts.retryFailed', params)
  },

  sendToIndividual: async (params: SendToIndividualRequest): Promise<{ success: boolean }> => {
    return api.post<{ success: boolean }>('/api/broadcasts.sendToIndividual', params)
  },

  delete: async (params: DeleteBroadcastRequest): Promise<{ success: boolean }> => {
    return api.post<{ success: boolean }>('/api/broadcasts.delete', params)
  },

  getTestResults: async (params: GetTestResultsRequest): Promise<TestResultsResponse> => {
    const searchParams = new URLSearchParams()
    searchParams.append('workspace_id', params.workspace_id)
    searchParams.append('id', params.id)

    return api.get<TestResultsResponse>(`/api/broadcasts.getTestResults?${searchParams.toString()}`)
  },

  selectWinner: async (params: SelectWinnerRequest): Promise<{ success: boolean }> => {
    return api.post<{ success: boolean }>('/api/broadcasts.selectWinner', params)
  },

  refreshGlobalFeed: async (params: RefreshGlobalFeedRequest): Promise<RefreshGlobalFeedResponse> => {
    return api.post<RefreshGlobalFeedResponse>('/api/broadcasts.refreshGlobalFeed', params)
  },

  /** The contacts a broadcast with this audience would be sent to now. */
  estimateAudience: async (params: EstimateAudienceRequest): Promise<EstimateAudienceResponse> => {
    return api.post<EstimateAudienceResponse>('/api/broadcasts.estimateAudience', params)
  },

  testRecipientFeed: async (params: TestRecipientFeedRequest): Promise<TestRecipientFeedResponse> => {
    return api.post<TestRecipientFeedResponse>('/api/broadcasts.testRecipientFeed', params)
  }
}
