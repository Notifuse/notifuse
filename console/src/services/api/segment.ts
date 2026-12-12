import { api } from './client'
import type { IconDefinition } from '@fortawesome/fontawesome-svg-core'

// Utility types
export interface MapOfStrings {
  [key: string]: string
}

export interface MapOfInterfaces {
  [key: string]: unknown
}

// Segment types
export type SegmentStatus = 'active' | 'deleted' | 'building'

// Tree structure types
export type TreeNodeKind = 'branch' | 'leaf'
export type BooleanOperator = 'and' | 'or'
export type SourceType =
  | 'contacts'
  | 'contact_lists'
  | 'contact_timeline'
  | 'custom_events_goals'
  | 'retention'
  | 'companies'

// Dimension filter types
export type FieldType = 'string' | 'number' | 'time' | 'json'
export type FilterOperator =
  | 'is_set'
  | 'is_not_set'
  | 'equals'
  | 'not_equals'
  | 'contains'
  | 'not_contains'
  | 'starts_with'
  | 'ends_with'
  | 'gt'
  | 'gte'
  | 'lt'
  | 'lte'
  | 'in_date_range'
  | 'not_in_date_range'
  | 'before_date'
  | 'after_date'
  | 'in_the_last_days'
  | 'not_in_the_last_days'
  | 'in_array'

// Contact list operators
export type ContactListOperator = 'in' | 'not_in'

// Timeline operators
export type CountOperator = 'at_least' | 'at_most' | 'exactly'
export type TimeframeOperator =
  | 'anytime'
  | 'in_date_range'
  | 'before_date'
  | 'after_date'
  | 'in_the_last_days'

export interface DimensionFilter {
  field_name: string
  field_type: FieldType
  operator: FilterOperator
  string_values?: string[]
  number_values?: number[]
  // JSON-specific field for navigating nested JSON structures
  // Each element is either a key name or a numeric index (as string)
  // Example: ["user", "tags", "0"] represents user.tags[0]
  json_path?: string[]
}

export interface ContactCondition {
  filters: DimensionFilter[]
}

export interface ContactListCondition {
  operator: ContactListOperator
  list_id: string
  status?: string
}

export interface ContactTimelineCondition {
  kind: string
  count_operator: CountOperator
  count_value: number
  template_id?: string
  broadcast_id?: string
  link_url?: string
  timeframe_operator?: TimeframeOperator
  timeframe_values?: string[]
  filters?: DimensionFilter[]
}

// Goal types for custom events
export type GoalType =
  | 'purchase'
  | 'subscription'
  | 'lead'
  | 'signup'
  | 'booking'
  | 'trial'
  | 'other'
  | '*'

// Aggregate operators for custom events goals
export type AggregateOperator = 'sum' | 'count' | 'avg' | 'min' | 'max'

// Comparison operators for custom events goals
export type GoalComparisonOperator = 'gte' | 'lte' | 'eq' | 'between'

export interface CustomEventsGoalCondition {
  goal_type: GoalType
  goal_name?: string
  event_name?: string
  aggregate_operator: AggregateOperator
  operator: GoalComparisonOperator
  value: number
  value_2?: number // For between operator
  timeframe_operator: TimeframeOperator
  timeframe_values?: string[]
  // Inverts the whole condition. The aggregation is compiled as an EXISTS subquery grouped by
  // email, so a contact with no matching events can never satisfy it however the comparison is
  // written — negating the leaf is the only way to express "has not done this".
  negate?: boolean
  // Filters on the event's properties payload
  filters?: DimensionFilter[]
}

export interface TreeNodeLeaf {
  source: SourceType
  contact?: ContactCondition
  contact_list?: ContactListCondition
  contact_timeline?: ContactTimelineCondition
  custom_events_goal?: CustomEventsGoalCondition
  retention?: RetentionCondition
  company?: CompanyCondition
}

/** Who a company condition looks at: any company of the contact, or its main company. */
export type CompanyConditionScope = 'any' | 'primary'

/** How a company condition reads the contact's role in the company. Absent means any role. */
export type CompanyRoleOperator = 'any' | 'contains' | 'equals' | 'is_not_set'

/**
 * Contacts that have (`in`) or have not (`not_in`) a company, or a main company, meeting every
 * filter, with the role given. The filters and the role all apply to the same company.
 */
export interface CompanyCondition {
  operator: 'in' | 'not_in'
  scope: CompanyConditionScope
  role_operator?: CompanyRoleOperator
  role_value?: string
  filters?: DimensionFilter[]
}

/** Contacts the inactive-contact retention category deletes within `days` (1 to 365). */
export interface RetentionCondition {
  operator: 'expires_within_days'
  days: number
}

export interface TreeNodeBranch {
  operator: BooleanOperator
  leaves: TreeNode[]
}

export interface TreeNode {
  kind: TreeNodeKind
  branch?: TreeNodeBranch
  leaf?: TreeNodeLeaf
}

export interface Segment {
  id: string
  name: string
  color: string
  parent_segment_id?: string
  tree: TreeNode
  timezone: string
  version: number
  status: SegmentStatus
  generated_sql?: string
  generated_args?: Record<string, unknown>
  db_created_at: string
  db_updated_at: string
  users_count?: number
  /** Why the segment's last computation failed, until a build completes or its tree changes. */
  last_error?: SegmentLastError
  last_error_at?: string
}

/**
 * A contact value a segment's conditions cannot convert (a custom JSON date such as 2026-02-30).
 * column, path and type are empty when the failing filter is not known; email and value are empty
 * when no contact was found, or for a member without contacts read.
 */
export interface SegmentValueErrorDetails {
  column?: string
  path?: string[]
  type?: 'date' | 'number' | ''
  email?: string
  value?: string
}

export interface SegmentLastError extends SegmentValueErrorDetails {
  kind: 'value_conversion' | 'other'
  cause?: string
  source: 'build' | 'contact_queue'
}

// Editing state type
export interface EditingNodeLeaf extends TreeNode {
  is_new?: boolean // flag to remove node from tree if cancel a new condition without confirm
  path: string
  key: number
}

// Schema interfaces for segmentation
export interface TableSchema {
  name: string
  title: string
  description?: string
  icon?: IconDefinition
  fields: { [key: string]: FieldSchema }
}

export interface FieldSchema {
  name: string
  title: string
  description?: string
  type: 'string' | 'number' | 'time' | 'boolean' | 'json'
  shown?: boolean
  options?: FieldOption[] // For predefined values (e.g., countries, languages)
}

export interface FieldOption {
  value: string | number
  label: string
}

export interface List {
  id: string
  name: string
}

// API Request/Response types
export interface CreateSegmentRequest {
  workspace_id: string
  id: string
  name: string
  color: string
  tree: TreeNode
  timezone: string
}

export interface GetSegmentsRequest {
  workspace_id: string
  with_count?: boolean // Whether to include contact counts (can be expensive)
}

export interface GetSegmentRequest {
  workspace_id: string
  id: string
}

export interface UpdateSegmentRequest {
  workspace_id: string
  id: string
  name: string
  color: string
  tree: TreeNode
  timezone: string
}

export interface DeleteSegmentRequest {
  workspace_id: string
  id: string
}

export interface RebuildSegmentRequest {
  workspace_id: string
  segment_id: string
}

export interface PreviewSegmentRequest {
  workspace_id: string
  tree: TreeNode
  limit?: number
}

export interface GetSegmentContactsRequest {
  workspace_id: string
  segment_id: string
  limit?: number
  offset?: number
}

export interface GetSegmentsResponse {
  segments: Segment[]
}

export interface GetSegmentResponse {
  segment: Segment
}

export interface CreateSegmentResponse {
  segment: Segment
}

export interface UpdateSegmentResponse {
  segment: Segment
}

export interface DeleteSegmentResponse {
  success: boolean
}

export interface RebuildSegmentResponse {
  success: boolean
  message: string
}

export interface PreviewSegmentResponse {
  emails: string[] // Deprecated: Always empty for privacy/performance. Use getSegmentContacts for actual emails.
  total_count: number
  limit: number
  generated_sql: string
  sql_args: unknown[]
}

export interface GetSegmentContactsResponse {
  emails: string[]
  limit: number
  offset: number
}

/**
 * List all segments for a workspace
 */
export async function listSegments(req: GetSegmentsRequest): Promise<GetSegmentsResponse> {
  const params = new URLSearchParams({
    workspace_id: req.workspace_id
  })

  if (req.with_count !== undefined) {
    params.append('with_count', req.with_count ? 'true' : 'false')
  }

  return api.get<GetSegmentsResponse>(`/api/segments.list?${params.toString()}`)
}

/**
 * Get a single segment by ID
 */
export async function getSegment(req: GetSegmentRequest): Promise<GetSegmentResponse> {
  const params = new URLSearchParams({
    workspace_id: req.workspace_id,
    id: req.id
  })

  return api.get<GetSegmentResponse>(`/api/segments.get?${params.toString()}`)
}

/**
 * Create a new segment
 */
export async function createSegment(req: CreateSegmentRequest): Promise<CreateSegmentResponse> {
  return api.post<CreateSegmentResponse>('/api/segments.create', req)
}

/**
 * Update an existing segment
 */
export async function updateSegment(req: UpdateSegmentRequest): Promise<UpdateSegmentResponse> {
  return api.post<UpdateSegmentResponse>('/api/segments.update', req)
}

/**
 * Delete a segment
 */
export async function deleteSegment(req: DeleteSegmentRequest): Promise<DeleteSegmentResponse> {
  return api.post<DeleteSegmentResponse>('/api/segments.delete', req)
}

/**
 * Rebuild a segment (recalculate membership)
 */
export async function rebuildSegment(req: RebuildSegmentRequest): Promise<RebuildSegmentResponse> {
  return api.post<RebuildSegmentResponse>('/api/segments.rebuild', req)
}

/**
 * Preview contacts that would match a segment tree
 */
export async function previewSegment(req: PreviewSegmentRequest): Promise<PreviewSegmentResponse> {
  return api.post<PreviewSegmentResponse>('/api/segments.preview', req)
}

/**
 * Get contacts belonging to a segment
 */
export async function getSegmentContacts(
  req: GetSegmentContactsRequest
): Promise<GetSegmentContactsResponse> {
  const params = new URLSearchParams({
    workspace_id: req.workspace_id,
    segment_id: req.segment_id
  })

  if (req.limit !== undefined) {
    params.append('limit', req.limit.toString())
  }

  if (req.offset !== undefined) {
    params.append('offset', req.offset.toString())
  }

  return api.get<GetSegmentContactsResponse>(`/api/segments.contacts?${params.toString()}`)
}
