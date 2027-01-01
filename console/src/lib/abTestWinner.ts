import type { Broadcast } from '../services/api/broadcast'

/**
 * Whether the winner of an A/B test can be picked from the variations table: the test emails are all
 * sent, the winner is not chosen automatically, and somebody is left to receive it. The server also
 * takes the choice while the test emails leave; it is offered once they all have.
 */
export function canSelectWinner(broadcast: Pick<Broadcast, 'status' | 'ab_phase' | 'test_settings'>): boolean {
  return (
    (broadcast.status === 'sending' || broadcast.status === 'paused') &&
    broadcast.ab_phase === 'waiting_winner' &&
    !broadcast.test_settings?.auto_send_winner &&
    (broadcast.test_settings?.sample_percentage ?? 0) < 100
  )
}
