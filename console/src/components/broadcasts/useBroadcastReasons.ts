import { useLingui } from '@lingui/react/macro'
import type { Broadcast } from '../../services/api/broadcast'

/** Why a broadcast is paused or failed, in words. Undefined when the server gives no reason. */
export function useBroadcastReasons() {
  const { t } = useLingui()

  // A pause asked by a person needs no reason.
  const pause = (broadcast: Pick<Broadcast, 'pause_cause' | 'scheduled_at' | 'started_at'>): string | undefined => {
    switch (broadcast.pause_cause) {
      case 'data_feed_error':
        return t`Its data feed could not be read. Check the feed, then resume.`
      case 'sender_removed':
        return t`One of its senders is no longer in the email integration. Choose another sender, then resume.`
      case 'template_deleted':
        return t`One of its templates was deleted. It can't go on without it.`
      case 'monthly_cap':
        return t`Every email provider it can use reached its monthly cap. Raise a cap or wait for next month, then resume.`
      case 'upgrade':
        return broadcast.started_at || broadcast.scheduled_at
          ? t`It was paused during an upgrade. Check it, then resume.`
          : t`It was paused during an upgrade and has no date. Send it back to draft, then schedule it again.`
      case 'late':
        return t`It could not start at its date, and was paused instead of being sent late. Resume it to send it now.`
      default:
        return undefined
    }
  }

  const failure = (broadcast: Pick<Broadcast, 'failure_reason'>): string | undefined => {
    switch (broadcast.failure_reason) {
      case 'list_deleted':
        return t`Its list was deleted.`
      case 'segment_deleted':
        return t`One of its segments was deleted.`
      case 'execution_max_attempts':
        return t`It stopped after several errors in a row.`
      default:
        return undefined
    }
  }

  /** The reason to show for the status a broadcast has now. */
  const current = (broadcast: Parameters<typeof pause>[0] & Parameters<typeof failure>[0] & Pick<Broadcast, 'status'>): string | undefined =>
    broadcast.status === 'paused'
      ? pause(broadcast)
      : broadcast.status === 'failed'
        ? failure(broadcast)
        : undefined

  return { pause, failure, current }
}
