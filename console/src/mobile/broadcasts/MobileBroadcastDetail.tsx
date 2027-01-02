import { useQuery } from '@tanstack/react-query'
import { useLingui } from '@lingui/react/macro'
import { ChevronLeft, Trophy } from 'lucide-react'
import type { Broadcast, BroadcastVariation, TestResultsResponse } from '../../services/api/broadcast'
import type { MessageHistoryStatusSum } from '../../services/api/messages_history'
import { getBroadcastLinkStats } from '../readApi'
import type { Workspace } from '../../services/api/types'
import type { UserPermissions } from '../../services/api/workspace'
import { trackedBase } from '../../lib/emailTracking'
import { canSelectWinner } from '../../lib/abTestWinner'
import { Pill } from '../../components/layout/Pill'
import { useNumberFormat } from '../../components/layout/format'
import { BroadcastStatusPill } from '../../components/broadcasts/BroadcastStatusPill'
import { SendingProgress } from '../../components/broadcasts/SendingProgress'
import { getRemainingTestTime } from '../../components/broadcasts/broadcastStatus'
import { workspaceTimezone } from '../../components/broadcasts/access'
import { useBroadcastDates } from '../../components/broadcasts/useBroadcastDates'
import { useBroadcastReasons } from '../../components/broadcasts/useBroadcastReasons'
import { toVariationMetrics, type VariationRowMetrics } from '../../components/broadcasts/variationMetrics'
import { isNotFound, useBroadcastDetailData } from '../../components/broadcasts/detail/useBroadcastDetailData'

/** The links listed: the most clicked ones, the rest is for a computer. */
const LINKS_SHOWN = 5

const FOCUS_RING = 'focus-visible:ring-2 focus-visible:ring-primary-500/18 focus-visible:outline-none'
const CARD = 'flex flex-col gap-2 rounded-lg border border-line bg-surface px-3.5 py-3'

export interface MobileBroadcastDetailProps {
  workspace: Workspace
  permissions?: UserPermissions | null
  broadcastId: string
  /** Back to the list. */
  onBack: () => void
}

/**
 * The detail of a broadcast on a phone, read only: its status and progress, its key figures, the
 * variants of an A/B test and the most clicked links. It reads what the desktop detail reads, through
 * the same hook, so both refetch alike while it sends.
 */
export function MobileBroadcastDetail({ workspace, permissions, broadcastId, onBack }: MobileBroadcastDetailProps) {
  const { t } = useLingui()
  const ws = workspace.id
  const timezone = workspaceTimezone(workspace)
  const canReadHistory = Boolean(permissions?.message_history?.read)
  const dates = useBroadcastDates()
  const reasons = useBroadcastReasons()
  const { broadcastQuery, broadcast, started, statsQuery, progress, stalled, abEnabled, testResults, variationStats } =
    useBroadcastDetailData(ws, broadcastId, canReadHistory)

  const untracked = broadcast?.tracking_mode === 'no_tracking'
  // F5, under the desktop's key: whole broadcast, no variant chosen.
  const linksQuery = useQuery({
    queryKey: ['broadcast-link-stats', ws, broadcastId, ''],
    queryFn: () => getBroadcastLinkStats(ws, broadcastId, undefined),
    enabled: !!broadcast && started && canReadHistory && !untracked,
    staleTime: 60_000,
    retry: false
  })

  const back = (
    <button
      data-unreset
      type="button"
      onClick={onBack}
      className={`-ml-1.5 flex min-h-11 cursor-pointer items-center gap-1 self-start border-0 bg-transparent px-1.5 text-sm font-medium text-primary-600 ${FOCUS_RING}`}
    >
      <ChevronLeft size={18} aria-hidden="true" />
      {t`Broadcasts`}
    </button>
  )

  if (broadcastQuery.isLoading) {
    return (
      <div className="flex flex-col gap-3">
        {back}
        <div data-testid="mobile-broadcast-loading" aria-busy="true" className="flex flex-col gap-3">
          <span className="h-4.5 w-48 rounded-sm bg-line" />
          <div className="grid grid-cols-2 gap-2">
            {[0, 1, 2, 3].map((key) => (
              <div key={key} className={CARD}>
                <span className="h-2.5 w-16 rounded-sm bg-fill" />
                <span className="h-4 w-12 rounded-sm bg-line" />
              </div>
            ))}
          </div>
        </div>
      </div>
    )
  }

  if (broadcastQuery.isError || !broadcast) {
    const notFound = isNotFound(broadcastQuery.error)
    return (
      <div className="flex flex-col gap-3">
        {back}
        <div className="flex flex-col items-center gap-3 rounded-lg border border-line bg-surface px-4 py-8 text-center">
          <p data-unreset className="m-0 text-base font-medium text-ink">
            {notFound ? t`Broadcast not found` : t`Couldn't load this broadcast`}
          </p>
          <button
            data-unreset
            type="button"
            onClick={notFound ? onBack : () => void broadcastQuery.refetch()}
            className={`min-h-11 cursor-pointer rounded-md border border-line bg-surface px-4 text-base font-medium text-ink ${FOCUS_RING}`}
          >
            {notFound ? t`Back to broadcasts` : t`Retry`}
          </button>
        </div>
      </div>
    )
  }

  const stats = statsQuery.data?.stats

  // The desktop's meta line, its status part.
  const statusMeta = ((): string | null => {
    switch (broadcast.status) {
      case 'scheduled': {
        if (!broadcast.scheduled_at) return null
        const date = dates.date(broadcast.scheduled_at, timezone)
        const time = dates.time(broadcast.scheduled_at, timezone)
        const zone = dates.zone(broadcast.scheduled_at, timezone)
        return t`Scheduled for ${date} at ${time} ${zone}`
      }
      case 'completed': {
        const at = broadcast.completed_at || broadcast.started_at
        if (!at) return null
        const date = dates.date(at, timezone)
        const time = dates.time(at, timezone)
        return t`Sent on ${date} at ${time}`
      }
      case 'sending': {
        const duration = getRemainingTestTime(broadcast)
        if (duration) return t`Test ends in ${duration}`
        if (!broadcast.started_at) return null
        const since = dates.time(broadcast.started_at, timezone)
        return t`Sending since ${since}`
      }
      default:
        return null
    }
  })()
  const reason = reasons.current(broadcast)

  const links = linksQuery.data?.link_stats ?? []

  return (
    <div className="flex flex-col gap-3">
      {back}
      <div className="-mt-2 flex flex-col gap-1">
        <div className="flex items-start justify-between gap-2">
          <h1 data-unreset className="m-0 min-w-0 text-title font-semibold break-words text-ink">{broadcast.name}</h1>
          <span className="flex shrink-0 items-center gap-1 pt-0.5">
            <BroadcastStatusPill broadcast={broadcast} progress={progress} />
            {abEnabled ? (
              <Pill tone="primary" dot={false}>
                {t`A/B`}
              </Pill>
            ) : null}
          </span>
        </div>
        {statusMeta ? <p data-unreset className="m-0 text-sm text-ink-2">{statusMeta}</p> : null}
      </div>

      {reason ? (
        <div
          role="alert"
          className={`rounded-lg px-3.5 py-3 text-sm ${broadcast.status === 'failed' ? 'bg-danger-bg text-danger-fg' : 'bg-warning-bg text-warning-fg'}`}
        >
          {reason}
        </div>
      ) : null}
      {stalled ? (
        <div role="alert" className="rounded-lg bg-warning-bg px-3.5 py-3 text-sm text-warning-fg">
          {t`No email provider can send right now. The remaining emails leave as soon as one can.`}
        </div>
      ) : null}

      {progress && (broadcast.status === 'sending' || broadcast.status === 'paused') ? (
        <section aria-label={t`Progress`}>
          <SendingProgress broadcast={broadcast} progress={progress} stalled={stalled} />
        </section>
      ) : null}

      {!started ? (
        <p data-unreset className="m-0 rounded-lg border border-line bg-surface px-4 py-6 text-center text-sm text-ink-3">
          {t`Stats appear once the broadcast starts sending`}
        </p>
      ) : canReadHistory ? (
        stats ? (
          <KeyFigures stats={stats} untracked={untracked} />
        ) : statsQuery.isError ? (
          <p data-unreset className="m-0 rounded-lg bg-warning-bg px-3.5 py-3 text-sm text-warning-fg">
            {t`Couldn't load the statistics of this broadcast`}
          </p>
        ) : (
          <div aria-busy="true" className="grid grid-cols-2 gap-2">
            {[0, 1, 2, 3].map((key) => (
              <div key={key} className={CARD}>
                <span className="h-2.5 w-16 rounded-sm bg-fill" />
                <span className="h-4 w-12 rounded-sm bg-line" />
              </div>
            ))}
          </div>
        )
      ) : null}

      {abEnabled ? (
        <Variants broadcast={broadcast} testResults={testResults} variationStats={variationStats} />
      ) : null}

      {links.length > 0 ? (
        <section aria-labelledby="mobile-broadcast-links" className={CARD}>
          <h2 data-unreset id="mobile-broadcast-links" className="m-0 text-subtitle font-semibold text-ink">
            {t`Clicked links`}
          </h2>
          <ul data-unreset className="m-0 flex list-none flex-col gap-1.5 p-0">
            {links.slice(0, LINKS_SHOWN).map((link) => (
              <li key={link.url} className="flex justify-between gap-2 text-sm">
                <span className="min-w-0 truncate text-ink-2">{link.url}</span>
                <span className="shrink-0 font-semibold text-ink tabular-nums">{link.unique_clicks}</span>
              </li>
            ))}
          </ul>
        </section>
      ) : null}
    </div>
  )
}

/** Delivered, open rate, click rate and bounces, two by two. */
function KeyFigures({ stats, untracked }: { stats: MessageHistoryStatusSum; untracked: boolean }) {
  const { t } = useLingui()
  const { int, percent } = useNumberFormat()
  const rate = (count: number, tracked: number | undefined) => {
    const base = trackedBase(stats.total_sent, tracked)
    return untracked || !base ? '—' : percent(count / base)
  }
  const figures = [
    { label: t`Delivered`, value: int(stats.total_delivered) },
    { label: t`Open rate`, value: rate(stats.total_opened, stats.total_opens_tracked) },
    { label: t`Click rate`, value: rate(stats.total_clicked, stats.total_clicks_tracked) },
    { label: t`Bounces`, value: int(stats.total_bounced) }
  ]
  return (
    <section aria-label={t`Key figures`} className="grid grid-cols-2 gap-2">
      {figures.map((figure) => (
        <div key={figure.label} className="flex flex-col gap-0.5 rounded-lg border border-line bg-surface px-3 py-2.5">
          <span className="text-xs text-ink-2">{figure.label}</span>
          <span className="text-kpi font-semibold text-ink tabular-nums">{figure.value}</span>
        </div>
      ))}
    </section>
  )
}

interface VariantsProps {
  broadcast: Broadcast
  testResults?: TestResultsResponse
  variationStats: Record<string, MessageHistoryStatusSum>
}

/** The variants of an A/B test with their rates, the winner named; the choice is made on a computer. */
function Variants({ broadcast, testResults, variationStats }: VariantsProps) {
  const { t } = useLingui()
  const { percent } = useNumberFormat()
  const winner = testResults?.winning_template || broadcast.winning_template
  const variations = broadcast.test_settings?.variations ?? []
  // The desktop panel's sources, in its order: the test results, the variant's totals, the stored metrics.
  const metricsOf = (variation: BroadcastVariation): VariationRowMetrics | undefined =>
    testResults?.variation_results?.[variation.template_id] ||
    toVariationMetrics(variationStats[variation.template_id]) ||
    variation.metrics
  const rateText = (value: number, recipients: number, tracked: number | undefined) =>
    trackedBase(recipients, tracked) ? percent(value) : '—'

  return (
    <section aria-labelledby="mobile-broadcast-variants" className={CARD}>
      <h2 data-unreset id="mobile-broadcast-variants" className="m-0 text-subtitle font-semibold text-ink">
        {t`Variants`}
      </h2>
      <ul data-unreset className="m-0 flex list-none flex-col gap-2 p-0">
        {variations.map((variation, index) => {
          const metrics = metricsOf(variation)
          const isWinner = !!winner && winner === variation.template_id
          const recipients = metrics?.recipients ?? 0
          const opens = metrics ? rateText(metrics.open_rate || 0, recipients, metrics.opens_tracked) : '—'
          const clicks = metrics ? rateText(metrics.click_rate || 0, recipients, metrics.clicks_tracked) : '—'
          const width = metrics && trackedBase(recipients, metrics.opens_tracked) ? Math.min(1, metrics.open_rate || 0) : 0
          return (
            <li key={variation.template_id || index} className="flex flex-col gap-1.5 border-t border-line-soft pt-2">
              <div className="flex items-center justify-between gap-2">
                <span className="flex min-w-0 items-center gap-2">
                  <span className="flex size-5 shrink-0 items-center justify-center rounded-sm bg-fill text-xs font-semibold text-ink-2">
                    {String.fromCharCode(65 + index)}
                  </span>
                  <span className="min-w-0 truncate text-base font-medium text-ink">
                    {variation.template?.name || variation.variation_name || variation.template_id}
                  </span>
                </span>
                {isWinner ? (
                  <Pill tone="success" icon={<Trophy aria-hidden="true" />}>
                    {t({ message: 'Winner', context: 'newsletter A/B' })}
                  </Pill>
                ) : null}
              </div>
              <div className="flex items-center gap-2">
                <span className="h-1.5 min-w-0 flex-1 overflow-hidden rounded-xs bg-fill">
                  <span
                    className={`block h-1.5 ${isWinner || !winner ? 'bg-primary-500' : 'bg-gray-300'}`}
                    style={{ width: `${width * 100}%` }}
                  />
                </span>
                <span className="shrink-0 text-xs text-ink-2 tabular-nums">
                  {t`Opens ${opens}`} · {t`Clicks ${clicks}`}
                </span>
              </div>
            </li>
          )
        })}
      </ul>
      {canSelectWinner(broadcast) ? (
        <p data-unreset className="m-0 text-xs text-ink-3">{t`The winner is picked from a computer.`}</p>
      ) : null}
    </section>
  )
}
