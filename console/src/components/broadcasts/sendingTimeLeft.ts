import dayjs from '../../lib/dayjs'
import type { Broadcast } from '../../services/api/broadcast'
import type { BroadcastProgress } from './broadcastStatus'

export interface SendingPace {
  broadcast: Pick<Broadcast, 'status' | 'ab_phase' | 'started_at'>
  progress: BroadcastProgress
  /** No email provider can send: no time left is given. */
  stalled?: boolean
}

/**
 * The time left at the pace so far, as a duration alone ("54 minutes"). Null when it says nothing:
 * nothing processed yet, or an A/B test that waits for its winner.
 */
export function sendingTimeLeft(
  { broadcast, progress, stalled }: SendingPace,
  now = dayjs()
): string | null {
  const processed = progress.sent + progress.notSent
  if (stalled || broadcast.status !== 'sending' || !broadcast.started_at || progress.waiting === 0 || processed === 0) return null
  if (broadcast.ab_phase === 'testing' || broadcast.ab_phase === 'waiting_winner') return null
  const elapsed = now.diff(dayjs(broadcast.started_at))
  if (elapsed <= 0) return null
  return now.to(now.add((elapsed / processed) * progress.waiting, 'millisecond'), true)
}
