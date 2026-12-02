import { useNavigate, useParams } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import { useAuth, useWorkspacePermissions } from '../../contexts/AuthContext'
import { Pill } from '../../components/layout/Pill'
import { useNumberFormat } from '../../components/layout/format'
import { WebAnalyticsProvider } from '../../components/web_analytics/context'
import { useMinuteTick } from '../../components/web_analytics/lib/useMinuteTick'
import { useConsoleMode } from '../consoleMode'
import { MobileInstallGate } from '../webAnalytics/MobileInstallGate'
import { TopTable } from '../webAnalytics/TopTable'
import { LIVE_TIME_DIMENSION, liveRange, useLiveCount } from '../webAnalytics/live'
import type { LiveWindow } from '../webAnalytics/useTopRows'
import { MobileBack, MobilePermissionsLoading, MobileStateCard, MobileTitle } from '../ui'

const ROUTE = '/console/workspace/$workspaceId/web-analytics/live'
const REFRESH_MS = 10_000

/** Most sessions carry no campaign; without this the table would be one "(empty)" row. */
const WITH_CAMPAIGN = [{ dimension: 'utm_campaign', operator: 'isNotEmpty' as const, values: [] }]

/**
 * The visitors on the site now, on a phone: their count and where the sessions of the last 30
 * minutes landed, came from and browse with, refreshed every 10 seconds. The map is for a computer.
 */
export function MobileWebAnalyticsLivePage() {
  const { t } = useLingui()
  const { workspaceId } = useParams({ from: ROUTE })
  const { preferFull } = useConsoleMode()
  const { workspaces } = useAuth()
  const { permissions, loading: permissionsLoading } = useWorkspacePermissions(workspaceId)
  const navigate = useNavigate()
  const workspace = workspaces.find((candidate) => candidate.id === workspaceId)

  if (!workspace) return null
  if (permissionsLoading) return <MobilePermissionsLoading title={t`Live`} />
  if (!permissions?.web_analytics?.read) {
    return (
      <div className="flex flex-col gap-3">
        <MobileTitle>{t`Live`}</MobileTitle>
        <MobileStateCard title={t`You don't have access to web analytics`} />
      </div>
    )
  }
  const back = () =>
    void navigate({
      to: '/console/workspace/$workspaceId/web-analytics/$tab',
      params: { workspaceId, tab: 'dashboard' }
    })
  return (
    <WebAnalyticsProvider workspaceId={workspaceId}>
      <div className="flex flex-col gap-3">
        <MobileBack label={t`Web Analytics`} onBack={back} />
        <MobileTitle>{t`Live`}</MobileTitle>
        <MobileInstallGate onFullConsole={preferFull}>
          <LiveView />
        </MobileInstallGate>
      </div>
    </WebAnalyticsProvider>
  )
}

function LiveView() {
  const { t } = useLingui()
  const { int } = useNumberFormat()
  // The window moves once a minute, so the query key holds between renders; the poll keeps it fresh.
  const anchor = useMinuteTick()
  const range = liveRange(anchor)
  const count = useLiveCount(range, REFRESH_MS)
  const liveText = int(count ?? 0)
  const live: LiveWindow = { range, timeDimension: LIVE_TIME_DIMENSION, refetchInterval: REFRESH_MS }

  return (
    <>
      <div className="flex flex-col items-start gap-1">
        <Pill tone="success" pulse>
          {t`${liveText} live now`}
        </Pill>
        <p data-unreset className="m-0 text-sm text-ink-3">
          {t`Sessions active in the last 30 minutes, refreshed every 10 seconds.`}
        </p>
      </div>
      <TopTable title={t`Top pages`} dimension="landing_path" emptyText={t`No pages`} live={live} />
      <TopTable title={t`Top cities`} dimension="city" emptyText={t`No city data`} live={live} />
      <TopTable title={t`Top referrers`} dimension="referrer_domain" emptyText={t`No referrers`} live={live} />
      <TopTable title={t`Channels`} dimension="channel_group" emptyText={t`No channel data`} live={live} />
      <TopTable title={t`Devices`} dimension="device" emptyText={t`No device data`} live={live} />
      <TopTable
        title={t`Campaigns`}
        dimension="utm_campaign"
        emptyText={t`No campaign data`}
        filters={WITH_CAMPAIGN}
        live={live}
      />
      <p data-unreset className="m-0 text-center text-sm text-ink-3">
        {t`The live map is on a computer.`}
      </p>
    </>
  )
}
