import type { Dayjs } from 'dayjs'
import dayjs from '../../lib/dayjs'
import type { Broadcast } from '../../services/api/broadcast'
import type { BroadcastStatsResult } from '../../services/api/messages_history'
import type { PillTone } from '../layout'

/** How far a broadcast is, in emails. */
export interface BroadcastProgress {
  /** The contacts it is for. */
  total: number
  sent: number
  /** Failed, expired, left out, cancelled, or never written to. */
  notSent: number
  /** Still to send. */
  waiting: number
  /** Failed, expired or never written to: what a retry is for. */
  failed: number
  /** How many a retry would send. Undefined when the server could not count them. */
  relaunchable?: number
  /** The list of its recipients still exists. Undefined when the server did not say. */
  recipientsKept?: boolean
}

/** The progress of a broadcast, from its audience and `messages.broadcastStats`. */
export function broadcastProgress(broadcast: Pick<Broadcast, 'audience_total'>, { stats, queue }: BroadcastStatsResult): BroadcastProgress {
  const neverWrittenTo = queue?.never_written_to ?? 0
  const failed = stats.total_failed + (stats.total_expired ?? 0) + neverWrittenTo
  const notSent = failed + (stats.total_skipped ?? 0) + (stats.total_cancelled ?? 0)
  const total = broadcast.audience_total ?? 0
  return {
    total,
    sent: stats.total_sent,
    notSent,
    waiting: queue
      ? queue.pending + queue.processing + queue.paused + queue.failed_retrying
      : Math.max(0, total - stats.total_sent - notSent),
    failed,
    relaunchable: queue && (queue.recipients_kept === false ? 0 : queue.failed_terminal + neverWrittenTo),
    recipientsKept: queue?.recipients_kept
  }
}

/** Which label and tooltip the status pill shows; `BroadcastStatusPill` words them. */
export type StatusPillKind =
  | 'draft'
  | 'scheduled'
  | 'testing'
  | 'waitingWinner'
  | 'pickWinner'
  | 'winnerSending'
  | 'sending'
  | 'paused'
  | 'sent'
  | 'someFailed'
  | 'cancelled'
  | 'failed'
  | 'unknown'

export interface StatusPillSpec {
  tone: PillTone
  pulse: boolean
  kind: StatusPillKind
  /** The emails still to go (`sending`) or that failed (`someFailed`). */
  count?: number
}

export interface StatusPillContext {
  /** The progress of a row whose numbers are loaded. */
  progress?: BroadcastProgress
  /** The failed and expired emails of the row in its stats (L2), for rows without their progress. */
  l2Failed?: number
}

const pill = (tone: PillTone, kind: StatusPillKind, pulse = false, count?: number): StatusPillSpec =>
  count === undefined ? { tone, pulse, kind } : { tone, pulse, kind, count }

export function statusPill(broadcast: Broadcast, { progress, l2Failed }: StatusPillContext = {}): StatusPillSpec {
  switch (broadcast.status) {
    case 'draft':
      return pill('neutral', 'draft')
    case 'scheduled':
      return pill('info', 'scheduled')
    case 'sending':
      switch (broadcast.ab_phase) {
        case 'testing':
          return pill('primary', 'testing', true)
        case 'waiting_winner':
          return broadcast.test_settings?.auto_send_winner ? pill('primary', 'waitingWinner', true) : pill('info', 'pickWinner')
        case 'sending_winner':
          return pill('primary', 'winnerSending', true)
        default:
          return pill('primary', 'sending', true, progress?.waiting)
      }
    case 'paused':
      return pill('warning', 'paused')
    case 'completed': {
      const failed = progress?.failed ?? l2Failed ?? 0
      return failed > 0 ? pill('warning', 'someFailed', false, failed) : pill('success', 'sent')
    }
    case 'cancelled':
      return pill('neutral', 'cancelled')
    case 'failed':
      return pill('danger', 'failed')
    default:
      return pill('neutral', 'unknown')
  }
}

const FOLLOW_COMPLETED_DAYS = 3

/**
 * A row whose progress the list reads: in progress, failed, or completed less than three days ago
 * (a later retry is unlikely).
 */
export function isFollowedRow(broadcast: Broadcast, now: Dayjs = dayjs()): boolean {
  switch (broadcast.status) {
    case 'sending':
    case 'paused':
    case 'failed':
      return true
    case 'completed':
      return !broadcast.completed_at || now.diff(dayjs(broadcast.completed_at), 'day', true) < FOLLOW_COMPLETED_DAYS
    default:
      return false
  }
}

/** A row whose numbers move by themselves: the list and its stats refetch while one is loaded. */
export const isLiveRow = (broadcast: Pick<Broadcast, 'status'>): boolean => broadcast.status === 'sending'

/** Cancelled, but not over: its last emails are being cancelled, then its recipients counted. */
const isEnding = (broadcast: Pick<Broadcast, 'status' | 'completed_at'>) => broadcast.status === 'cancelled' && !broadcast.completed_at

/** A broadcast whose numbers are not the last ones. */
export const isMoving = (broadcast: Pick<Broadcast, 'status' | 'completed_at'>): boolean => isLiveRow(broadcast) || isEnding(broadcast)

export const LIVE_REFETCH_MS = 30_000
const START_REFETCH_MS = 5_000
// A read due while the tab is hidden is skipped: the next one must not be far.
const SCHEDULED_REFETCH_MS = 5 * 60_000

/**
 * When to read a broadcast again, in milliseconds, or false. One sent at once is scheduled for now
 * until the engine takes it, a few seconds later: a scheduled one is read again at its date.
 */
export function nextRead(
  broadcast: Pick<Broadcast, 'status' | 'completed_at' | 'scheduled_at'>,
  now: number = Date.now()
): number | false {
  if (isMoving(broadcast)) return LIVE_REFETCH_MS
  if (broadcast.status !== 'scheduled' || !broadcast.scheduled_at) return false
  const left = Date.parse(broadcast.scheduled_at) - now
  if (left < -60_000) return LIVE_REFETCH_MS
  return Math.min(Math.max(left, 0) + START_REFETCH_MS, SCHEDULED_REFETCH_MS)
}

/**
 * The time left before the winner of an A/B test is chosen, as a duration alone ("2 hours"): the
 * sentence around it is a translated message of the caller. Null when nothing is chosen by itself,
 * and once the time is over.
 */
export function getRemainingTestTime(broadcast: Broadcast, now: Dayjs = dayjs()): string | null {
  const test = broadcast.test_settings
  if (broadcast.status !== 'sending' || broadcast.ab_phase !== 'waiting_winner') return null
  if (!test?.auto_send_winner || !test.test_duration_hours || !broadcast.test_sent_at) return null
  const end = dayjs(broadcast.test_sent_at)
    .add(test.test_duration_hours, 'hour')
    .add(broadcast.test_paused_seconds ?? 0, 'second')
  return now.isAfter(end) ? null : now.to(end, true)
}

/** The lifecycle actions a broadcast offers, by status and progress (list and detail). */
export interface BroadcastActionSet {
  edit: boolean
  pause: boolean
  resume: boolean
  cancel: boolean
  /** A broadcast that has not started goes back to draft. */
  unschedule: boolean
  /** The emails that failed can be sent again; a failed broadcast goes on. */
  retryFailed: boolean
  delete: boolean
}

export function availableActions(
  broadcast: Pick<Broadcast, 'status' | 'started_at' | 'scheduled_at' | 'completed_at'>,
  progress?: BroadcastProgress
): BroadcastActionSet {
  const { status } = broadcast
  const started = !!broadcast.started_at
  return {
    edit: status === 'draft' || status === 'scheduled',
    pause: status === 'sending',
    // One that never started and has no date has nothing to go back to: it is sent back to draft.
    resume: status === 'paused' && (started || !!broadcast.scheduled_at),
    cancel: status === 'scheduled' || status === 'sending' || status === 'paused',
    unschedule: status === 'scheduled' || ((status === 'paused' || status === 'failed') && !started),
    retryFailed:
      (status === 'completed' && (progress?.relaunchable ?? 0) > 0) ||
      (status === 'failed' && started && !!progress?.recipientsKept),
    // The server refuses it until a cancelled broadcast is over.
    delete: status === 'draft' || status === 'failed' || (status === 'cancelled' && !isEnding(broadcast))
  }
}
