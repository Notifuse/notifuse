import { Tooltip } from 'antd'
import { useLingui } from '@lingui/react/macro'
import { Panel, RateBar, useNumberFormat } from '../layout'
import { sendingTimeLeft, type SendingPace } from './sendingTimeLeft'

export interface SendingProgressProps extends SendingPace {
  /** A table cell: the bar and its percentage, the counts and the time left in a tooltip. */
  compact?: boolean
}

/** How far a broadcast that still has emails to send is. Nothing once none is left. */
export function SendingProgress({ broadcast, progress, compact, stalled }: SendingProgressProps) {
  const { t } = useLingui()
  const { int } = useNumberFormat()
  if (progress.waiting === 0) return null

  const processed = progress.sent + progress.notSent
  const total = Math.max(progress.total, processed + progress.waiting)
  const done = int(processed)
  const all = int(total)
  const sent = int(progress.sent)
  const notSent = int(progress.notSent)
  const waiting = int(progress.waiting)
  const duration = sendingTimeLeft({ broadcast, progress, stalled })
  const counts = t`${done} of ${all} processed`
  const left = duration ? t`About ${duration} left` : null

  if (compact) {
    const details = (
      <>
        <span className="block">{counts}</span>
        {left}
      </>
    )
    // The counts are read with the bar; the row opens the detail, which shows them in full.
    return (
      <Tooltip title={details}>
        <span data-sending-progress className="inline-flex cursor-help">
          {/* Rounded down: a send with some left never reads 100 %. */}
          <RateBar rate={Math.floor((processed / total) * 1000) / 1000} />
          <span className="sr-only">{details}</span>
        </span>
      </Tooltip>
    )
  }

  const share = (count: number) => ({ width: `${(count / total) * 100}%` })
  return (
    <Panel>
      <div data-sending-progress>
        <div className="mb-2 flex flex-wrap items-baseline justify-between gap-x-3">
          <span className="text-sm font-medium text-ink">{counts}</span>
          {left ? <span className="text-sm text-ink-3">{left}</span> : null}
        </div>
        <div
          role="progressbar"
          aria-label={counts}
          aria-valuemin={0}
          aria-valuemax={total}
          aria-valuenow={processed}
          className="flex h-2 w-full gap-px overflow-hidden rounded-sm bg-line-soft"
        >
          <span className="bg-primary-500" style={share(progress.sent)} />
          <span className="bg-danger-fg" style={share(progress.notSent)} />
        </div>
        <div className="mt-2.5 flex flex-wrap gap-x-5 gap-y-1">
          <Legend color="bg-primary-500">{t({ message: `${sent} sent`, context: 'newsletter progress' })}</Legend>
          <Legend color="bg-danger-fg">{t({ message: `${notSent} not sent`, context: 'newsletter progress' })}</Legend>
          <Legend color="bg-line">{t({ message: `${waiting} waiting`, context: 'newsletter progress' })}</Legend>
        </div>
      </div>
    </Panel>
  )
}

function Legend({ color, children }: { color: string; children: string }) {
  return (
    <span className="inline-flex items-center gap-1.5 text-sm text-ink-2 tabular-nums">
      <span aria-hidden="true" className={`size-2 rounded-xs ${color}`} />
      {children}
    </span>
  )
}
