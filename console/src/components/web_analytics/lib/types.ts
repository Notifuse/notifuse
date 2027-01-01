import { colors } from '../../../theme/tokens'

// Shared types for the web analytics console. Field names mirror
// internal/domain/web_analytics_schemas.go so a dimension or measure id can be
// pasted straight into an analytics query.

/**
 * The web analytics sections, in the order they are rendered as tabs.
 *
 * Lives here rather than beside the context that consumes it because the AI
 * tool definitions need the names as a VALUE, for the navigate_to_tab enum, and
 * value-importing them from `context.tsx` would drag services/api/workspace →
 * services/api/client → the router into a module whose whole point is that it
 * imports nothing heavy. `context.tsx` re-exports both, so every existing
 * importer is unaffected.
 */
export const WEB_ANALYTICS_TABS = [
  'dashboard',
  'explore',
  'goals',
  'filters',
  'annotations'
] as const
export type WebAnalyticsTab = (typeof WEB_ANALYTICS_TABS)[number]

export const DATE_PRESETS = [
  'today',
  'yesterday',
  'previous_7_days',
  'previous_14_days',
  'previous_28_days',
  'previous_30_days',
  'previous_90_days',
  'previous_91_days',
  'this_week',
  'previous_week',
  'this_month',
  'previous_month',
  'this_quarter',
  'previous_quarter',
  'this_year',
  'previous_year',
  'previous_12_months',
  'all_time',
  'custom'
] as const

export type DatePreset = (typeof DATE_PRESETS)[number]

/** The presets offered in the picker, grouped the way they are rendered. */
export const PRESET_GROUPS: DatePreset[][] = [
  ['today', 'yesterday'],
  ['previous_7_days', 'previous_28_days', 'previous_91_days'],
  ['this_month', 'previous_month'],
  ['this_year', 'previous_12_months'],
  ['all_time', 'custom']
]

export type ComparisonMode = 'previous_period' | 'previous_year' | 'none'

export type Granularity = 'hour' | 'day' | 'week' | 'month' | 'year'

/** Operators the dimension filter builder offers, by dimension type. */
export const DIMENSION_FILTER_OPERATORS = [
  'equals',
  'notEquals',
  'contains',
  'notContains',
  'isEmpty',
  'isNotEmpty',
  'in',
  'notIn',
  'gt',
  'gte',
  'lt',
  'lte'
] as const

export type DimensionFilterOperator = (typeof DIMENSION_FILTER_OPERATORS)[number]

/**
 * Dashboard filter operators that carry no value: the chip writes none and the builder asks for none.
 * Attribution rule conditions spell theirs in snake_case: VALUELESS_RULE_OPERATORS in filterCatalog.ts.
 */
export const VALUELESS_DIMENSION_FILTER_OPERATORS: readonly DimensionFilterOperator[] = ['isEmpty', 'isNotEmpty']

export function isValuelessDimensionFilterOperator(operator: string): boolean {
  return (VALUELESS_DIMENSION_FILTER_OPERATORS as readonly string[]).includes(operator)
}

/** A filter on a dimension, applied to every widget of the current tab. */
export interface WebDimensionFilter {
  dimension: string
  operator: DimensionFilterOperator
  values: (string | number)[]
}

export const METRIC_FILTER_OPERATORS = ['gt', 'gte', 'lt', 'lte'] as const

export type MetricFilterOperator = (typeof METRIC_FILTER_OPERATORS)[number]

/** A filter on an aggregated measure, rendered as SQL HAVING by the engine. */
export interface WebMetricFilter {
  metric: string
  operator: MetricFilterOperator
  values: number[]
}

/**
 * A date range resolved to concrete bounds.
 *
 * Two representations of the same span: `startDay`/`endDay` are local calendar
 * days for `timeDimensions`, whose periods the gap filler builds from those
 * days; `startUtc`/`endUtc` are the instants (ISO 8601 with `Z`) for plain
 * `inDateRange` filters. The server reads both forms in the query timezone, a
 * bare end date covering its whole day, and an instant with `Z` stays that
 * instant whatever the timezone, so a KPI card and the chart above it agree.
 */
export interface ResolvedRange {
  startDay: string
  endDay: string
  startUtc: string
  endUtc: string
}

/** The three web analytics cube schemas. */
export type WebSchema = 'web_sessions' | 'web_pages' | 'web_goals'

/** Each schema's time dimension, used for range filtering and bucketing. */
export const SCHEMA_TIME_DIMENSION: Record<WebSchema, string> = {
  web_sessions: 'created_at',
  web_pages: 'entered_at',
  web_goals: 'goal_at'
}

/** Value formats used by KPI tiles, chart axes and table cells. */
export type ValueFormat = 'number' | 'duration' | 'percentage' | 'currency'

export interface MetricConfig {
  key: string
  label: string
  format: ValueFormat
  color: string
  /** Lower is better, so a negative change is rendered as an improvement. */
  invertTrend?: boolean
  tooltip?: string
  /** `false`: a figure only, which the chart cannot plot (a rate of two series). */
  selectable?: false
}

export const COMPARISON_COLOR = colors.chart.comparison
export const PRIMARY_COLOR = colors.chart.primary

/**
 * The four session metrics the dashboard and explore views are built around.
 * Labels are English here and translated at render time.
 */
export const SESSION_METRICS: MetricConfig[] = [
  { key: 'sessions', label: 'Sessions', format: 'number', color: PRIMARY_COLOR },
  {
    key: 'median_duration',
    label: 'Median TimeScore',
    format: 'duration',
    color: colors.chart.series3,
    tooltip: 'TimeScore is the median engaged time of human sessions. Automated traffic is left out.'
  },
  {
    key: 'bounce_rate',
    label: 'Bounce Rate',
    format: 'percentage',
    color: colors.chart.series4,
    invertTrend: true
  },
  { key: 'median_scroll', label: 'Median Scroll Depth', format: 'percentage', color: colors.chart.series2 }
]

export const SESSION_METRIC_KEYS = SESSION_METRICS.map((metric) => metric.key)

/**
 * TimeScore value (in seconds) treated as "good enough" by the heat map. The
 * scale runs white → green up to this point and green → cyan beyond it.
 */
export const TIMESCORE_REFERENCE_SECONDS = 60

/** One point of a metric time series. */
export interface ChartDataPoint {
  timestamp: string
  value: number | null
}

/** A measure's current and comparison totals plus the derived change. */
export interface MetricTotals<T extends number | null = number> {
  current: T
  previous: T
  changePercent?: number
}

/** A row of a dimension breakdown, with `prev_*` fields when comparing. */
export interface DimensionRow {
  dimension_value: string
  [key: string]: string | number | null | undefined
}
