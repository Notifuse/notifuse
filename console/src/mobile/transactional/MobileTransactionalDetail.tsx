import { useMemo, type ReactNode } from 'react'
import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { useLingui } from '@lingui/react/macro'
import type { Workspace } from '../../services/api/types'
import { getTransactionalNotification, isNotFound } from '../readApi'
import { useNumberFormat } from '../../components/layout/format'
import type { TransactionalPeriod } from '../../components/transactional/transactionalSearch'
import type { TransactionalPeriods } from '../../components/transactional/period'
import { transactionalAnalytics } from '../../components/transactional/transactionalClient'
import { useCurrentStats } from '../../components/transactional/useTransactionalStats'
import { parseDaily, reportedEvents, statsOf, statsRates, type DailyPoint } from '../../components/transactional/transactionalStats'
import { formatSeriesDay } from '../../components/transactional/transactionalTime'
import { CARD, MobileBack, MobileFigure, MobileSectionTitle, MobileStateCard } from '../ui'

export interface MobileTransactionalDetailProps {
  workspace: Workspace
  notificationId: string
  canReadMessages: boolean
  smtp: boolean
  period: TransactionalPeriod
  periods: TransactionalPeriods
  timezone: string
  /** The period chips, the list's. */
  periodChips: ReactNode
  onBack: () => void
}

/**
 * A transactional notification on a phone, read only: its figures over the period and its sends per
 * day, drawn without a chart library. The API samples, the preview and the editor are for a computer.
 */
export function MobileTransactionalDetail(props: MobileTransactionalDetailProps) {
  const { t } = useLingui()
  const { workspace, notificationId, onBack } = props
  // Under the desktop sheet's key.
  const query = useQuery({
    queryKey: ['transactional-notification', workspace.id, notificationId],
    queryFn: () => getTransactionalNotification({ workspace_id: workspace.id, id: notificationId }),
    retry: (count, error) => !isNotFound(error) && count < 2
  })
  const back = <MobileBack label={t`Transactional`} onBack={onBack} />
  const notification = query.data?.notification

  if (!notification) {
    if (query.isError) {
      const notFound = isNotFound(query.error)
      return (
        <div className="flex flex-col gap-3">
          {back}
          <MobileStateCard
            title={notFound ? t`Notification not found` : t`Couldn't load this notification`}
            action={
              notFound
                ? { label: t`Back to Transactional`, onClick: onBack }
                : { label: t`Retry`, onClick: () => void query.refetch() }
            }
          />
        </div>
      )
    }
    return (
      <div className="flex flex-col gap-3">
        {back}
        <div data-testid="mobile-notification-loading" aria-busy="true" className="flex flex-col gap-2">
          <span className="h-5 w-48 rounded-sm bg-line" />
          <span className="h-3 w-32 rounded-sm bg-fill" />
        </div>
      </div>
    )
  }

  return (
    <div className="flex flex-col gap-3">
      {back}
      <div className="flex flex-col gap-0.5">
        <h1 data-unreset className="m-0 text-title font-semibold break-words text-ink">
          {notification.name}
        </h1>
        <span className="font-mono text-xs break-all text-ink-3">{notification.id}</span>
      </div>
      {props.periodChips}
      {props.canReadMessages ? <Figures {...props} /> : null}
      <p data-unreset className="m-0 text-center text-sm text-ink-3">
        {t`API code samples, preview and editing are on a computer.`}
      </p>
    </div>
  )
}

function Figures({ workspace, notificationId, smtp, period, periods, timezone }: MobileTransactionalDetailProps) {
  const { t } = useLingui()
  const { int, percent } = useNumberFormat()
  const ids = useMemo(() => [notificationId], [notificationId])
  const current = useCurrentStats({ workspaceId: workspace.id, ids, period, periods, timezone, enabled: true })
  // Under the desktop sheet's key.
  const daily = useQuery({
    queryKey: ['transactional-daily', workspace.id, notificationId, period, periods.current.endDay],
    queryFn: async () => {
      const response = await transactionalAnalytics.query(
        {
          schema: 'message_history',
          measures: ['count_sent', 'count_delivered', 'count_bounced', 'count_failed'],
          dimensions: [],
          timezone,
          timeDimensions: [
            {
              dimension: 'created_at',
              granularity: 'day',
              dateRange: [periods.current.startDay, periods.current.endDay]
            }
          ],
          filters: [{ member: 'transactional_notification_id', operator: 'equals', values: [notificationId] }]
        },
        workspace.id
      )
      return parseDaily(response.data)
    },
    staleTime: 60_000,
    placeholderData: keepPreviousData
  })

  const stats = current.data ? statsOf(current.data.stats, notificationId) : undefined
  const rates = stats ? statsRates(stats) : undefined
  const reported = reportedEvents(smtp, current.data?.stats)
  const rate = (value: number | null | undefined) => (value === null || value === undefined ? '—' : percent(value))

  return (
    <>
      <section aria-label={t`Key figures`} className="grid grid-cols-2 gap-2">
        <MobileFigure label={t`Sends`} value={stats ? int(stats.sent) : '—'} />
        <MobileFigure label={t`Delivered`} value={reported.deliveries ? rate(rates?.delivered) : '—'} />
        <MobileFigure label={t`Open rate`} value={rate(rates?.opens.rate)} />
        <MobileFigure label={t`Click rate`} value={rate(rates?.clicks.rate)} />
      </section>
      <section aria-labelledby="mobile-notification-daily" className={CARD}>
        <MobileSectionTitle id="mobile-notification-daily">{t`Sends per day`}</MobileSectionTitle>
        {daily.isError && !daily.data ? (
          <p data-unreset className="m-0 text-sm text-ink-3">
            {t`Couldn't load the sends per day`}
          </p>
        ) : daily.data ? (
          <DailyBars points={daily.data} />
        ) : (
          <div aria-busy="true" className="h-32 rounded-md bg-fill" />
        )}
      </section>
    </>
  )
}

/** The sends of each day as bars, today's included; the labels of the first and last day under them. */
function DailyBars({ points }: { points: DailyPoint[] }) {
  const { t, i18n } = useLingui()
  const { int } = useNumberFormat()
  const max = Math.max(1, ...points.map((point) => point.sent))
  if (points.length === 0) {
    return (
      <p data-unreset className="m-0 text-sm text-ink-3">
        {t`No sends in this period`}
      </p>
    )
  }
  const first = formatSeriesDay(points[0].day, i18n.locale)
  const last = formatSeriesDay(points[points.length - 1].day, i18n.locale)
  return (
    <div className="flex flex-col gap-1">
      <ol data-unreset className="m-0 flex h-32 list-none items-end gap-0.5 p-0">
        {points.map((point) => {
          const day = formatSeriesDay(point.day, i18n.locale)
          const sends = int(point.sent)
          return (
            <li key={point.day} className="flex h-full min-w-0 flex-1 items-end">
              <span
                aria-hidden="true"
                className="w-full rounded-t-xs bg-primary-500"
                style={{ height: `${Math.max(point.sent > 0 ? 2 : 0, (point.sent / max) * 100)}%` }}
              />
              <span className="sr-only">{t`${day}: ${sends} sends`}</span>
            </li>
          )
        })}
      </ol>
      <div aria-hidden="true" className="flex justify-between text-xs text-ink-3">
        <span>{first}</span>
        {points.length > 1 ? <span>{last}</span> : null}
      </div>
    </div>
  )
}
