import { Link, useParams } from '@tanstack/react-router'
import { useQueryClient } from '@tanstack/react-query'
import { useLingui } from '@lingui/react/macro'
import { plural } from '@lingui/core/macro'
import { useAuth, useWorkspacePermissions } from '../../contexts/AuthContext'
import { WebAnalyticsProvider } from '../../components/web_analytics/context'
import { useWebAnalytics } from '../../components/web_analytics/useWebAnalytics'
import { usePeriodLabels } from '../../components/web_analytics/usePeriodLabels'
import { useMinuteTick } from '../../components/web_analytics/lib/useMinuteTick'
import { Delta } from '../../components/web_analytics/Delta'
import { changePercent, formatValue } from '../../components/web_analytics/lib/format'
import { filtersForSchema } from '../../components/web_analytics/lib/dimensions'
import { buildWebQuery, readMeasure, useWebComparisonQuery } from '../../components/web_analytics/lib/query'
import { PRESET_GROUPS, SESSION_METRICS, SESSION_METRIC_KEYS, type DatePreset } from '../../components/web_analytics/lib/types'
import { useNumberFormat } from '../../components/layout/format'
import { useConsoleMode } from '../consoleMode'
import { MobileDesktopOnly } from '../MobileDesktopOnly'
import { MobileInstallGate } from '../webAnalytics/MobileInstallGate'
import { TopTable } from '../webAnalytics/TopTable'
import { liveRange, useLiveCount } from '../webAnalytics/live'
import { FOCUS_RING, MobileFilterChip, MobilePermissionsLoading, MobileStateCard, MobileTitle } from '../ui'

const ROUTE = '/console/workspace/$workspaceId/web-analytics/$tab'
const LIVE_REFRESH_MS = 15_000

/**
 * Web analytics on a phone: the dashboard's figures over the desktop's period, its first pages,
 * sources, countries and devices, and the count of visitors live now. The other sections (Explore,
 * Goals, Filters, Annotations) are for a computer.
 */
export function MobileWebAnalyticsPage() {
  const { t } = useLingui()
  const { workspaceId, tab } = useParams({ from: ROUTE })
  const { preferFull } = useConsoleMode()
  const { workspaces } = useAuth()
  const { permissions, loading: permissionsLoading } = useWorkspacePermissions(workspaceId)
  const workspace = workspaces.find((candidate) => candidate.id === workspaceId)

  if (tab !== 'dashboard') return <MobileDesktopOnly onFullConsole={preferFull} />
  if (!workspace) return null
  if (permissionsLoading) return <MobilePermissionsLoading title={t`Web Analytics`} />
  if (!permissions?.web_analytics?.read) {
    return (
      <div className="flex flex-col gap-3">
        <MobileTitle>{t`Web Analytics`}</MobileTitle>
        <MobileStateCard title={t`You don't have access to web analytics`} />
      </div>
    )
  }
  return (
    <WebAnalyticsProvider workspaceId={workspaceId}>
      <Dashboard onFullConsole={preferFull} />
    </WebAnalyticsProvider>
  )
}

function Dashboard({ onFullConsole }: { onFullConsole: () => void }) {
  const { t } = useLingui()
  const context = useWebAnalytics()
  const periodLabels = usePeriodLabels()
  const anchor = useMinuteTick()
  const live = useLiveCount(liveRange(anchor), LIVE_REFRESH_MS)
  const { int } = useNumberFormat()
  const liveText = int(live ?? 0)

  // The desktop picker's presets, without the custom range a phone cannot pick, plus the period of
  // the link when the picker does not list it (a custom range, or a preset only a link can carry).
  const pickable: DatePreset[] = PRESET_GROUPS.flat().filter((preset) => preset !== 'custom')
  const presets: DatePreset[] = pickable.includes(context.period) ? pickable : [...pickable, context.period]
  const filterCount = context.filters.length

  return (
    <div className="flex flex-col gap-3">
      <MobileTitle>{t`Web Analytics`}</MobileTitle>
      <MobileInstallGate onFullConsole={onFullConsole}>
        <div className="flex items-center justify-between gap-2">
          <select
            data-unreset
            aria-label={t`Period`}
            value={context.period}
            onChange={(event) => context.setPeriod(event.target.value as DatePreset)}
            className={`min-h-9 min-w-0 cursor-pointer rounded-full border border-line bg-surface px-3 text-touch text-ink-2 ${FOCUS_RING}`}
          >
            {presets.map((preset) => (
              <option key={preset} value={preset}>
                {periodLabels[preset]}
              </option>
            ))}
          </select>
          <Link
            to="/console/workspace/$workspaceId/web-analytics/live"
            params={{ workspaceId: context.workspaceId }}
            data-plain-link
            className={`flex min-h-9 shrink-0 items-center gap-2 rounded-full border border-line bg-surface px-3 text-sm text-ink-2 ${FOCUS_RING}`}
          >
            <span aria-hidden="true" className="relative flex size-2">
              <span className="absolute inline-flex size-full animate-ping rounded-full bg-success-fg opacity-50" />
              <span className="relative inline-flex size-2 rounded-full bg-success-fg" />
            </span>
            {live === undefined ? t`Live` : t`${liveText} live`}
          </Link>
        </div>
        {filterCount > 0 ? (
          <MobileFilterChip
            groupLabel={t`Filters`}
            text={plural(filterCount, { one: '# filter from the link', other: '# filters from the link' })}
            clearLabel={t`Clear filters`}
            onClear={() => context.setFilters([])}
          />
        ) : null}
        <Figures />
        <TopTable title={t`Top pages`} dimension="landing_path" emptyText={t`No pages`} />
        <TopTable title={t`Top sources`} dimension="channel" emptyText={t`No sources`} />
        <TopTable title={t`Countries`} dimension="country" emptyText={t`No country data`} />
        <TopTable title={t`Devices`} dimension="device" emptyText={t`No device data`} />
        <p data-unreset className="m-0 text-center text-sm text-ink-3">
          {t`Explore, goals, filters and annotations are on a computer.`}
        </p>
      </MobileInstallGate>
    </div>
  )
}

/** The dashboard's four figures over the period, with their change when the comparison is on. */
function Figures() {
  const { t } = useLingui()
  const context = useWebAnalytics()
  const queryClient = useQueryClient()
  const labels: Record<string, string> = {
    sessions: t`Sessions`,
    median_duration: t`Median TimeScore`,
    bounce_rate: t`Bounce Rate`,
    median_scroll: t`Median Scroll Depth`
  }
  const base = {
    schema: 'web_sessions' as const,
    measures: SESSION_METRIC_KEYS,
    dimensions: [],
    // As the desktop: a filter web_sessions lacks (a goal) would have the engine refuse the query.
    filters: filtersForSchema(context.filters, 'web_sessions'),
    timezone: context.timezone
  }
  // Under the desktop dashboard's keys: no granularity, since a median averaged over buckets is not
  // the median of the period.
  const totals = useWebComparisonQuery(
    context.workspaceId,
    buildWebQuery({ ...base, range: context.resolved }),
    context.showComparison && context.resolvedCompare ? buildWebQuery({ ...base, range: context.resolvedCompare }) : null
  )

  if (totals.error && !totals.current) {
    return (
      <MobileStateCard
        title={t`Couldn't load web analytics`}
        action={{
          label: t`Retry`,
          onClick: () => void queryClient.refetchQueries({ queryKey: ['web-analytics', context.workspaceId] })
        }}
      />
    )
  }

  const current = totals.current?.data?.[0]
  const previous = totals.previous?.data?.[0]
  return (
    <section aria-label={t`Key figures`} className="grid grid-cols-2 gap-2">
      {SESSION_METRICS.map((metric) => {
        const value = readMeasure(current, metric.key)
        const change = previous ? changePercent(value, readMeasure(previous, metric.key)) : undefined
        return (
          <div key={metric.key} className="flex min-w-0 flex-col gap-0.5 rounded-lg border border-line bg-surface px-3 py-2.5">
            <span className="truncate text-xs text-ink-2">{labels[metric.key] ?? metric.label}</span>
            <span className="text-kpi font-semibold text-ink tabular-nums">
              {totals.isLoading && !current ? '—' : formatValue(value, metric.format)}
            </span>
            <Delta change={change} invertTrend={metric.invertTrend} small />
          </div>
        )
      })}
    </section>
  )
}
