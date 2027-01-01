import { useMemo, type ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useNavigate, useParams, useSearch } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import { useAuth, useWorkspacePermissions } from '../../contexts/AuthContext'
import type { TransactionalNotification } from '../../services/api/transactional_notifications'
import type { Workspace } from '../../services/api/types'
import { listTransactionalNotifications } from '../readApi'
import { useNumberFormat } from '../../components/layout/format'
import {
  transactionalPeriod,
  validateTransactionalSearch,
  type TransactionalPeriod
} from '../../components/transactional/transactionalSearch'
import { resolveTransactionalPeriod, workspaceToday } from '../../components/transactional/period'
import { useMinuteTick } from '../../components/transactional/transactionalClient'
import { useCurrentStats } from '../../components/transactional/useTransactionalStats'
import { reportedEvents, statsOf, statsRates, type NotificationStats } from '../../components/transactional/transactionalStats'
import { useConsoleMode } from '../consoleMode'
import { MobileDesktopOnly } from '../MobileDesktopOnly'
import { MobileTransactionalDetail } from '../transactional/MobileTransactionalDetail'
import { FOCUS_RING, MobileChips, MobilePermissionsLoading, MobileSkeletonList, MobileStateCard, MobileTitle } from '../ui'

const ROUTE = '/console/workspace/$workspaceId/transactional-notifications'
const PERIODS: TransactionalPeriod[] = ['7d', '30d', '60d']

/** Whether the workspace's transactional provider is SMTP: see reportedEvents. */
function transactionalSmtp(workspace: Workspace): boolean {
  const id = workspace.settings?.transactional_email_provider_id
  return workspace.integrations?.find((integration) => integration.id === id)?.email_provider?.kind === 'smtp'
}

/**
 * The transactional notifications on a phone: each one's sends and rates over the desktop's period,
 * and the detail of the one in `?notification=`. Writing one (`?new=`) is for a computer.
 */
export function MobileTransactionalPage() {
  const { t } = useLingui()
  const { workspaceId } = useParams({ from: ROUTE })
  const search = validateTransactionalSearch(useSearch({ from: ROUTE }) as Record<string, unknown>)
  const navigate = useNavigate({ from: ROUTE })
  const { preferFull } = useConsoleMode()
  const { workspaces } = useAuth()
  const { permissions, loading: permissionsLoading } = useWorkspacePermissions(workspaceId)
  const workspace = workspaces.find((candidate) => candidate.id === workspaceId)
  const canRead = Boolean(permissions?.transactional?.read)
  const canReadMessages = !permissionsLoading && Boolean(permissions?.message_history?.read)

  const period = transactionalPeriod(search)
  const timezone = workspace?.settings?.timezone || 'UTC'
  const tick = useMinuteTick()
  // The minute's start, read again each minute: the period slides when the workspace's day changes.
  const today = workspaceToday(timezone, new Date(tick * 60_000))
  // The queries key on the period and its last day, never on this object.
  const periods = resolveTransactionalPeriod(period, timezone, today)

  const periodLabels: Record<TransactionalPeriod, string> = {
    '7d': t`7 days`,
    '30d': t`30 days`,
    '60d': t`60 days`
  }
  const periodChips = (
    <MobileChips
      label={t`Period`}
      options={PERIODS.map((value) => ({ value, label: periodLabels[value] }))}
      value={period}
      onChange={(value) =>
        void navigate({ search: (previous) => ({ ...previous, period: value === '30d' ? undefined : value }) })
      }
    />
  )

  if (search.new) return <MobileDesktopOnly onFullConsole={preferFull} />
  if (!workspace) return null
  if (permissionsLoading) return <MobilePermissionsLoading title={t`Transactional`} />
  if (!canRead) {
    return (
      <div className="flex flex-col gap-3">
        <MobileTitle>{t`Transactional`}</MobileTitle>
        <MobileStateCard title={t`You don't have access to transactional notifications`} />
      </div>
    )
  }
  const smtp = transactionalSmtp(workspace)
  if (search.notification) {
    return (
      <MobileTransactionalDetail
        key={search.notification}
        workspace={workspace}
        notificationId={search.notification}
        canReadMessages={canReadMessages}
        smtp={smtp}
        period={period}
        periods={periods}
        timezone={timezone}
        periodChips={periodChips}
        onBack={() => void navigate({ search: (previous) => ({ ...previous, notification: undefined }) })}
      />
    )
  }

  return (
    <NotificationList
      workspace={workspace}
      canReadMessages={canReadMessages}
      smtp={smtp}
      period={period}
      periods={periods}
      timezone={timezone}
      periodChips={periodChips}
      onOpen={(id) => void navigate({ search: (previous) => ({ ...previous, notification: id }) })}
    />
  )
}

interface NotificationListProps {
  workspace: Workspace
  canReadMessages: boolean
  smtp: boolean
  period: TransactionalPeriod
  periods: ReturnType<typeof resolveTransactionalPeriod>
  timezone: string
  periodChips: ReactNode
  onOpen: (id: string) => void
}

function NotificationList({ workspace, canReadMessages, smtp, period, periods, timezone, periodChips, onOpen }: NotificationListProps) {
  const { t } = useLingui()
  // Under the desktop page's key.
  const list = useQuery({
    queryKey: ['transactional-notifications', workspace.id],
    queryFn: () => listTransactionalNotifications({ workspace_id: workspace.id })
  })
  const notifications = useMemo(() => list.data?.notifications ?? [], [list.data])
  const ids = useMemo(() => notifications.map((item) => item.id).sort(), [notifications])
  const current = useCurrentStats({
    workspaceId: workspace.id,
    ids,
    period,
    periods,
    timezone,
    enabled: canReadMessages && ids.length > 0
  })

  const reported = reportedEvents(smtp, current.data?.stats)

  const content = (() => {
    if (list.isLoading) return <MobileSkeletonList testId="mobile-transactional-loading" />
    if (list.isError && !list.data) {
      return (
        <MobileStateCard
          title={t`Couldn't load the notifications`}
          action={{ label: t`Retry`, onClick: () => void list.refetch() }}
        />
      )
    }
    if (notifications.length === 0) {
      return (
        <MobileStateCard
          title={t`No transactional notifications yet`}
          detail={t`Notifications are created on a computer`}
        />
      )
    }
    return (
      <ul data-unreset className="m-0 flex list-none flex-col gap-2 p-0">
        {notifications.map((notification) => (
          <li key={notification.id}>
            <NotificationCard
              notification={notification}
              stats={canReadMessages && current.data ? statsOf(current.data.stats, notification.id) : undefined}
              delivered={reported.deliveries}
              onOpen={() => onOpen(notification.id)}
            />
          </li>
        ))}
      </ul>
    )
  })()

  return (
    <div className="flex flex-col gap-3">
      <MobileTitle>{t`Transactional`}</MobileTitle>
      {periodChips}
      {content}
    </div>
  )
}

interface NotificationCardProps {
  notification: TransactionalNotification
  stats?: NotificationStats
  /** Whether deliveries are reported. */
  delivered: boolean
  onOpen: () => void
}

/** One notification: its name and ID, then its sends, delivery, and the open rate or the failures. */
function NotificationCard({ notification, stats, delivered, onOpen }: NotificationCardProps) {
  const { t } = useLingui()
  const { int, percent } = useNumberFormat()
  const rates = stats ? statsRates(stats) : undefined
  const rate = (value: number | null | undefined) => (value === null || value === undefined ? '—' : percent(value))
  const figures = stats
    ? [
        { label: t`Sends`, value: int(stats.sent), danger: false },
        { label: t`Delivered`, value: delivered ? rate(rates?.delivered) : '—', danger: false },
        stats.failed > 0
          ? { label: t`Failed`, value: int(stats.failed), danger: true }
          : { label: t`Open rate`, value: rate(rates?.opens.rate), danger: false }
      ]
    : []
  return (
    <button
      data-unreset
      type="button"
      onClick={onOpen}
      className={`flex w-full cursor-pointer flex-col gap-2 rounded-lg border border-line bg-surface px-3.5 py-3 text-left ${FOCUS_RING}`}
    >
      <span className="flex min-w-0 flex-col">
        <span className="truncate text-base font-semibold text-ink">{notification.name}</span>
        <span className="truncate font-mono text-xs text-ink-3">{notification.id}</span>
      </span>
      {figures.length > 0 ? (
        <span className="grid grid-cols-3 gap-2">
          {figures.map((figure) => (
            <span key={figure.label} className="flex min-w-0 flex-col">
              <span className="truncate text-xs text-ink-3">{figure.label}</span>
              <span className={`text-base font-semibold tabular-nums ${figure.danger ? 'text-danger-fg' : 'text-ink'}`}>
                {figure.value}
              </span>
            </span>
          ))}
        </span>
      ) : null}
    </button>
  )
}
