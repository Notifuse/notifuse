import { useEffect, useMemo, useState } from 'react'
import { Navigate, useNavigate, useParams, useSearch } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import { useAuth, useWorkspacePermissions } from '../../contexts/AuthContext'
import { DashboardKpis } from '../../components/analytics/DashboardKpis'
import { RecentFailures } from '../../components/analytics/RecentFailures'
import { SendingCard } from '../../components/analytics/SendingCard'
import { UpcomingSends } from '../../components/analytics/UpcomingSends'
import { useOriginSeries } from '../../components/analytics/useOriginSeries'
import { useLatestMessage } from '../../components/analytics/useLatestMessage'
import { sendStateOf } from '../../components/analytics/dashboardSendState'
import { roleReady } from '../../components/analytics/getStartedModel'
import { MESSAGE_ORIGINS } from '../../components/analytics/dashboardKpisModel'
import { resolveDashboardPeriods } from '../../components/analytics/dashboardPeriods'
import {
  dashboardPeriod,
  validateDashboardSearch,
  type DashboardPeriod
} from '../../components/analytics/dashboardSearch'
import { canReadDashboard, dashboardFallback } from '../../layouts/app-shell/menuItems'
import { MobileSegmented, type MobileSegmentedOption } from '../MobileSegmented'

/** Changes once a minute, so the periods move to the next day at midnight on an open tab. */
function useMinuteTick(): number {
  const [tick, setTick] = useState(() => Math.floor(Date.now() / 60_000))
  useEffect(() => {
    const id = window.setInterval(() => setTick(Math.floor(Date.now() / 60_000)), 60_000)
    return () => window.clearInterval(id)
  }, [])
  return tick
}

/**
 * The dashboard on a phone: its KPIs, the sending state, the recent failures and the upcoming sends, with
 * nothing to write. Keyed by workspace, as the desktop page is.
 */
export function MobileDashboardPage() {
  const { workspaceId } = useParams({ from: '/console/workspace/$workspaceId' })
  return <Dashboard key={workspaceId} workspaceId={workspaceId} />
}

function Dashboard({ workspaceId }: { workspaceId: string }) {
  const { t } = useLingui()
  const search = validateDashboardSearch(useSearch({ strict: false }))
  const navigate = useNavigate()
  const { workspaces } = useAuth()
  const { permissions, loading: permissionsLoading } = useWorkspacePermissions(workspaceId)
  const workspace = workspaces.find((candidate) => candidate.id === workspaceId)
  const timezone = workspace?.settings?.timezone || 'UTC'

  const period = dashboardPeriod(search)
  const tick = useMinuteTick()
  // eslint-disable-next-line react-hooks/exhaustive-deps -- tick only recomputes the bounds
  const periods = useMemo(() => resolveDashboardPeriods(period, timezone), [period, timezone, tick])

  const canRead = canReadDashboard(permissions)
  const series = useOriginSeries({ workspaceId, timezone, range: periods.current, enabled: canRead })
  const latest = useLatestMessage(workspaceId, canRead)
  const periodSent = series.totals
    ? MESSAGE_ORIGINS.reduce((sum, origin) => sum + (series.totals?.[origin]?.sent ?? 0), 0)
    : undefined
  const sendState = sendStateOf({
    latestAt: latest.latestAt,
    latestError: latest.isError,
    periodEndUtc: periods.current.endUtc,
    endsWith: periods.endsWith,
    periodSent,
    seriesError: series.isError
  })

  // The desktop's parameter, the default left out of the URL: a link opens the same period on both.
  const setPeriod = (value: DashboardPeriod) =>
    void navigate({
      to: '.',
      search: (previous: Record<string, unknown>) => ({ ...previous, period: value === '30d' ? undefined : value })
    })

  if (!workspace) {
    return (
      <div className="text-center">
        <h2 data-unreset>{t`Workspace not found`}</h2>
        <p data-unreset>{t`The requested workspace could not be found.`}</p>
      </div>
    )
  }

  if (!permissionsLoading && !canRead) {
    return <Navigate {...dashboardFallback(permissions, workspaceId).target} replace />
  }

  const periodOptions: MobileSegmentedOption<DashboardPeriod>[] = [
    { value: '7d', label: t`7 days` },
    { value: '30d', label: t`30 days` },
    // Only when a desktop link chose it: the phone offers the two shorter periods.
    ...(period === '90d' ? [{ value: period, label: t`90 days` }] : []),
    ...(period === 'this_month' ? [{ value: period, label: t`This month` }] : []),
    ...(period === 'previous_month' ? [{ value: period, label: t`Previous month` }] : [])
  ]

  const header = (
    <div className="flex items-center justify-between gap-2">
      <h1 data-unreset className="m-0 text-title font-semibold text-ink">{t`Dashboard`}</h1>
      {/* Before the first send there is no period to choose. */}
      {sendState !== 'never' ? (
        <MobileSegmented label={t`Period`} value={period} options={periodOptions} onChange={setPeriod} />
      ) : null}
    </div>
  )

  if (permissionsLoading || !permissions) {
    return (
      <div className="flex flex-col gap-3">
        {header}
        <div data-testid="mobile-dashboard-loading" aria-busy="true" className="grid grid-cols-2 gap-2">
          {[0, 1, 2, 3].map((key) => (
            <div key={key} className="flex flex-col gap-2 rounded-lg border border-line bg-surface p-3">
              <span className="h-2.5 w-18 rounded-sm bg-fill" />
              <span className="h-4 w-24 rounded-sm bg-line" />
              <span className="h-2.5 w-14 rounded-sm bg-fill" />
            </div>
          ))}
        </div>
      </div>
    )
  }

  const canBroadcasts = Boolean(permissions.broadcasts?.read)

  return (
    <div className="flex flex-col gap-3">
      {header}
      <DashboardKpis
        workspace={workspace}
        permissions={permissions}
        periods={periods}
        timezone={timezone}
        totals={series.totals}
        seriesError={series.isError}
        seriesPlaceholder={series.isPlaceholderData}
        onRetrySeries={series.refetch}
        sendState={sendState}
        maxColumns={2}
      />
      <SendingCard workspace={workspace} canConfigure={false} />
      <RecentFailures workspaceId={workspaceId} timezone={timezone} sendState={sendState} />
      {canBroadcasts ? (
        <UpcomingSends
          workspaceId={workspaceId}
          timezone={timezone}
          canReadLists={Boolean(permissions.lists?.read)}
          canCreate={false}
          marketingReady={roleReady(workspace, 'marketing')}
          canConfigure={false}
        />
      ) : null}
    </div>
  )
}
