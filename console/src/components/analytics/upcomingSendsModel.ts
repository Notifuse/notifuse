import type { Broadcast } from '../../services/api/broadcast'

export interface UpcomingSend {
  broadcast: Broadcast
  at: Date
}

/**
 * Scheduled broadcasts, soonest first. broadcasts.list sorts by creation and returns 100 at most:
 * past 100 scheduled broadcasts, a rare case, an old one scheduled sooner than the rest can be
 * missed. Accepted.
 */
export function sortUpcoming(broadcasts: Broadcast[]): UpcomingSend[] {
  return broadcasts
    .flatMap((broadcast) => (broadcast.scheduled_at ? [{ broadcast, at: new Date(broadcast.scheduled_at) }] : []))
    .sort((a, b) => a.at.getTime() - b.at.getTime())
}
