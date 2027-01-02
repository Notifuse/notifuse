import type { MessageHistoryStatusSum } from '../../services/api/messages_history'

/** The emails that did not leave and will not, whatever the reason. */
export const notSentTotal = (stats: MessageHistoryStatusSum) =>
  stats.total_failed + stats.total_expired + stats.total_skipped + stats.total_cancelled
