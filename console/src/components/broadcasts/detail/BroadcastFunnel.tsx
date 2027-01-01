import type { ReactNode } from 'react'
import { Tooltip } from 'antd'
import { useLingui } from '@lingui/react/macro'
import { KpiStrip, useNumberFormat, type KpiItem } from '../../layout'
import type { MessageHistoryStatusSum } from '../../../services/api/messages_history'
import { isPartiallyTracked, trackedBase } from '../../../lib/emailTracking'
import { TrackedTooltipTitle } from '../../common/TrackedTooltipTitle'
import { formatDuration, formatValue } from '../../web_analytics/lib/format'
import type { BroadcastVisits } from '../broadcastAnalytics'
import { CouldntLoad } from '../CouldntLoad'

/** A step of the funnel, or one of its incidents: what the recipients list below it shows. */
export type RecipientStep = 'sent' | 'delivered' | 'opened' | 'clicked' | 'bounced' | 'complained' | 'unsubscribed' | 'notSent'

export interface BroadcastFunnelProps {
  stats: MessageHistoryStatusSum
  /** The recipients without any email, counted in Not sent. */
  neverWrittenTo?: number
  smtp: boolean
  /** Not tracked: opens and clicks read "—". */
  untracked: boolean
  /** Shown with web analytics only. */
  web?: {
    visits?: BroadcastVisits
    loading: boolean
    error: boolean
    /** The reason of BroadcastAnalyticsLinks when the broadcast has no campaign. */
    noCampaign?: string
  }
  /** The step the recipients list shows. */
  selected?: RecipientStep
  onSelect: (step: RecipientStep) => void
}

/** The emails that did not leave and will not, whatever the reason. */
export const notSentTotal = (stats: MessageHistoryStatusSum) =>
  stats.total_failed + stats.total_expired + stats.total_skipped + stats.total_cancelled

/** F2 as a funnel, Sent to Conversions, with the incidents aside. */
export function BroadcastFunnel({ stats, neverWrittenTo = 0, smtp, untracked, web, selected, onSelect }: BroadcastFunnelProps) {
  const { t } = useLingui()
  const { int, percent } = useNumberFormat()
  const sent = stats.total_sent
  const notSent = notSentTotal(stats) + neverWrittenTo
  const share = (n: number, of: number) => (of > 0 ? percent(n / of) : '—')

  const opensBase = trackedBase(sent, stats.total_opens_tracked)
  const clicksBase = trackedBase(sent, stats.total_clicks_tracked)
  const smtpNote = t`No delivery events received via SMTP relay webhook for this broadcast.`
  const notTracked = t`Not tracked`

  const items: KpiItem[] = [
    { key: 'sent', label: t`Sent`, value: int(sent), sub: share(sent, sent), onClick: () => onSelect('sent'), active: selected === 'sent' },
    smtp && stats.total_delivered === 0
      ? { key: 'delivered', label: t`Delivered`, value: <Tooltip title={smtpNote}><span>—</span></Tooltip> }
      : {
          key: 'delivered',
          label: t`Delivered`,
          value: int(stats.total_delivered),
          sub: share(stats.total_delivered, sent),
          onClick: () => onSelect('delivered'),
          active: selected === 'delivered'
        },
    untracked
      ? { key: 'opened', label: t`Opened`, value: '—', sub: notTracked }
      : {
          key: 'opened',
          label: t`Opened`,
          value: int(stats.total_opened),
          sub: share(stats.total_opened, opensBase),
          hint: isPartiallyTracked(sent, stats.total_opens_tracked) ? (
            <TrackedTooltipTitle title={t`Open rate`} tracked={stats.total_opens_tracked} />
          ) : undefined,
          onClick: () => onSelect('opened'),
          active: selected === 'opened'
        },
    untracked
      ? { key: 'clicked', label: t`Clicked`, value: '—', sub: notTracked }
      : {
          key: 'clicked',
          label: t`Clicked`,
          value: int(stats.total_clicked),
          sub: share(stats.total_clicked, clicksBase),
          hint: isPartiallyTracked(sent, stats.total_clicks_tracked) ? (
            <TrackedTooltipTitle title={t`Click rate`} tracked={stats.total_clicks_tracked} />
          ) : undefined,
          onClick: () => onSelect('clicked'),
          active: selected === 'clicked'
        }
  ]

  if (web) {
    const unavailable: ReactNode = web.noCampaign ? (
      <Tooltip title={web.noCampaign}>
        <span>—</span>
      </Tooltip>
    ) : web.error ? (
      <CouldntLoad />
    ) : null
    const visits = web.visits
    const median = visits && visits.medianDuration > 0 ? formatDuration(visits.medianDuration) : '—'
    items.push(
      {
        key: 'visits',
        label: t`Website visits`,
        value: unavailable ?? int(visits?.sessions ?? 0),
        // Short enough for the strip's narrow cell, which cut "median time on site".
        sub: unavailable ? undefined : t`${median} median visit`
      },
      {
        key: 'conversions',
        label: t`Conversions`,
        value: unavailable ?? int(visits?.conversions ?? 0),
        sub: unavailable ? undefined : formatValue(visits?.value ?? 0, 'currency')
      }
    )
  }

  const incidents: { key: RecipientStep; label: string; count: number; of: number; tone: 'warning' | 'danger'; smtpNote?: string }[] = [
    {
      key: 'bounced',
      label: t`Bounces`,
      count: stats.total_bounced,
      of: sent,
      tone: 'warning',
      smtpNote: smtp && stats.total_bounced === 0 ? t`No bounce events received via SMTP relay webhook for this broadcast.` : undefined
    },
    {
      key: 'complained',
      label: t`Complaints`,
      count: stats.total_complained,
      of: sent,
      tone: 'danger',
      smtpNote: smtp && stats.total_complained === 0 ? t`No complaint events received via SMTP relay webhook for this broadcast.` : undefined
    },
    { key: 'unsubscribed', label: t`Unsubscribed`, count: stats.total_unsubscribed, of: sent, tone: 'warning' },
    // An email that did not leave is not in Sent: its share is over both.
    { key: 'notSent', label: t`Not sent`, count: notSent, of: sent + notSent, tone: 'danger' }
  ]

  const aside = (
    <ul data-unreset className="m-0 flex list-none flex-col gap-1 p-0 text-sm">
      {incidents.map((incident) => {
        const tone = incident.count > 0 ? (incident.tone === 'danger' ? 'text-danger-fg' : 'text-warning-fg') : 'text-ink'
        if (incident.smtpNote) {
          return (
            <li key={incident.key} className="flex items-center justify-between gap-6">
              <span className="text-ink-3">{incident.label}</span>
              <Tooltip title={incident.smtpNote}>
                <span className="text-ink-3">—</span>
              </Tooltip>
            </li>
          )
        }
        return (
          <li key={incident.key}>
            <button
              type="button"
              aria-pressed={selected === incident.key}
              onClick={() => onSelect(incident.key)}
              className={`flex w-full cursor-pointer items-center justify-between gap-6 rounded-sm border-0 p-0 text-left ${
                selected === incident.key ? 'bg-primary-50' : 'bg-transparent hover:bg-fill'
              }`}
            >
              <span className="text-ink-3">{incident.label}</span>
              <span className={`tabular-nums ${tone}`}>
                {int(incident.count)} <span className="text-ink-3">· {share(incident.count, incident.of)}</span>
              </span>
            </button>
          </li>
        )
      })}
    </ul>
  )

  return <KpiStrip items={items} connector="arrow" aside={aside} />
}
