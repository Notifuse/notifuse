import { describe, it, expect } from 'vitest'
import dayjs from '../../lib/dayjs'
import {
  availableActions,
  broadcastProgress,
  nextRead,
  statusPill,
  isFollowedRow,
  isLiveRow,
  getRemainingTestTime,
  type BroadcastProgress
} from './broadcastStatus'
import type { Broadcast, BroadcastStatus } from '../../services/api/broadcast'
import type { BroadcastStatsResult } from '../../services/api/messages_history'

const broadcast = (over: Partial<Broadcast>): Broadcast =>
  ({
    id: 'bc-1',
    name: 'Newsletter',
    status: 'draft',
    ab_phase: 'none',
    test_settings: { enabled: false, sample_percentage: 50, auto_send_winner: false, variations: [] },
    ...over
  }) as unknown as Broadcast

const progress = (over: Partial<BroadcastProgress> = {}): BroadcastProgress => ({
  total: 10,
  sent: 8,
  notSent: 2,
  waiting: 0,
  failed: 2,
  relaunchable: 2,
  ...over
})

const statsResult = (
  stats: Partial<BroadcastStatsResult['stats']> = {},
  queue?: BroadcastStatsResult['queue']
): BroadcastStatsResult =>
  ({
    broadcast_id: 'bc-1',
    stats: { total_sent: 45, total_delivered: 40, total_opened: 10, total_clicked: 2, total_failed: 3, ...stats },
    queue
  }) as BroadcastStatsResult

const ALL_STATUSES: BroadcastStatus[] = ['draft', 'scheduled', 'sending', 'paused', 'completed', 'cancelled', 'failed']

describe('broadcastProgress', () => {
  it('splits the audience into sent, not sent and waiting', () => {
    const result = broadcastProgress(
      { audience_total: 100 },
      statsResult(
        { total_expired: 2, total_skipped: 4, total_cancelled: 1 },
        { pending: 30, processing: 5, paused: 6, failed_retrying: 4, failed_terminal: 3 }
      )
    )
    expect(result).toEqual({ total: 100, sent: 45, notSent: 10, waiting: 45, failed: 5, relaunchable: 3 })
  })

  it('reads what waits from the audience when the server could not count the queue', () => {
    const result = broadcastProgress({ audience_total: 100 }, statsResult({ total_skipped: 2 }))
    expect(result.waiting).toBe(50)
    expect(result.relaunchable).toBeUndefined()
  })

  it('never says a negative number waits', () => {
    expect(broadcastProgress({ audience_total: 0 }, statsResult()).waiting).toBe(0)
  })

  it('counts the recipients without any email as not sent, and as ones a retry would send', () => {
    const queue = { pending: 0, processing: 0, paused: 0, failed_retrying: 0, failed_terminal: 3, never_written_to: 52 }
    const kept = broadcastProgress({ audience_total: 100 }, statsResult({}, { ...queue, recipients_kept: true }))
    expect(kept).toMatchObject({ sent: 45, notSent: 55, waiting: 0, failed: 55, relaunchable: 55, recipientsKept: true })
    const gone = broadcastProgress({ audience_total: 100 }, statsResult({}, { ...queue, recipients_kept: false }))
    expect(gone).toMatchObject({ notSent: 55, relaunchable: 0, recipientsKept: false })
  })
})

describe('statusPill', () => {
  it.each([
    ['draft', 'neutral', false, 'draft'],
    ['scheduled', 'info', false, 'scheduled'],
    ['sending', 'primary', true, 'sending'],
    ['paused', 'warning', false, 'paused'],
    ['completed', 'success', false, 'sent'],
    ['cancelled', 'neutral', false, 'cancelled'],
    ['failed', 'danger', false, 'failed']
  ] as const)('%s is a %s pill', (status, tone, pulse, kind) => {
    expect(statusPill(broadcast({ status }))).toEqual({ tone, pulse, kind })
  })

  it('names the step of an A/B test while it is sending', () => {
    const at = (ab_phase: Broadcast['ab_phase'], auto = true) =>
      statusPill(
        broadcast({
          status: 'sending',
          ab_phase,
          test_settings: { enabled: true, sample_percentage: 20, auto_send_winner: auto, variations: [] }
        })
      ).kind
    expect(at('testing')).toBe('testing')
    expect(at('waiting_winner')).toBe('waitingWinner')
    expect(at('waiting_winner', false)).toBe('pickWinner')
    expect(at('sending_winner')).toBe('winnerSending')
  })

  it('reads paused, not the step of the test, when a test is paused', () => {
    expect(statusPill(broadcast({ status: 'paused', ab_phase: 'testing' })).kind).toBe('paused')
  })

  it('counts the emails still to go', () => {
    expect(statusPill(broadcast({ status: 'sending' }), { progress: progress({ waiting: 12 }) })).toMatchObject({
      kind: 'sending',
      count: 12
    })
  })

  it('counts the emails that failed once completed, from its progress first', () => {
    const b = broadcast({ status: 'completed' })
    expect(statusPill(b, { progress: progress({ failed: 4 }), l2Failed: 9 })).toEqual({
      tone: 'warning',
      pulse: false,
      kind: 'someFailed',
      count: 4
    })
    expect(statusPill(b, { l2Failed: 7 })).toMatchObject({ kind: 'someFailed', count: 7 })
    expect(statusPill(b, { l2Failed: 0 }).kind).toBe('sent')
  })

  it('does not call an email left out a failure', () => {
    expect(statusPill(broadcast({ status: 'completed' }), { progress: progress({ failed: 0, notSent: 6 }) }).kind).toBe('sent')
  })

  it('has a neutral pill for a status it does not know', () => {
    expect(statusPill(broadcast({ status: 'later' as BroadcastStatus }))).toMatchObject({ tone: 'neutral', kind: 'unknown' })
  })
})

describe('isFollowedRow and isLiveRow', () => {
  const now = dayjs('2026-11-12T12:00:00Z')

  it.each(['sending', 'paused', 'failed'] as const)('follows a %s row', (status) => {
    expect(isFollowedRow(broadcast({ status }), now)).toBe(true)
  })

  it.each(['draft', 'scheduled', 'cancelled'] as const)('does not follow a %s row', (status) => {
    expect(isFollowedRow(broadcast({ status }), now)).toBe(false)
  })

  it('follows a completed row for three days', () => {
    const completed = (completed_at?: string) => isFollowedRow(broadcast({ status: 'completed', completed_at }), now)
    expect(completed('2026-11-10T12:00:00Z')).toBe(true)
    expect(completed('2026-11-08T12:00:00Z')).toBe(false)
    expect(completed()).toBe(true)
  })

  it('calls a row live only while it is sending', () => {
    expect(ALL_STATUSES.filter((status) => isLiveRow({ status }))).toEqual(['sending'])
  })
})

describe('getRemainingTestTime', () => {
  const now = dayjs('2026-11-12T12:00:00Z')
  const waiting = (over: Partial<Broadcast> = {}) =>
    broadcast({
      status: 'sending',
      ab_phase: 'waiting_winner',
      test_sent_at: '2026-11-12T10:00:00Z',
      test_settings: { enabled: true, sample_percentage: 20, auto_send_winner: true, test_duration_hours: 4, variations: [] },
      ...over
    })

  it('returns the duration alone, with no sentence around it', () => {
    expect(getRemainingTestTime(waiting(), now)).toBe('2 hours')
  })

  it('adds the time the test spent paused', () => {
    expect(getRemainingTestTime(waiting({ test_paused_seconds: 3600 }), now)).toBe('3 hours')
  })

  it('returns null once the time is over, or when nothing is chosen by itself', () => {
    expect(getRemainingTestTime(waiting({ test_sent_at: '2026-11-12T06:00:00Z' }), now)).toBeNull()
    expect(getRemainingTestTime(waiting({ test_sent_at: undefined }), now)).toBeNull()
    expect(getRemainingTestTime(waiting({ ab_phase: 'testing' }), now)).toBeNull()
    expect(getRemainingTestTime(waiting({ status: 'paused' }), now)).toBeNull()
    expect(
      getRemainingTestTime(
        waiting({ test_settings: { enabled: true, sample_percentage: 20, auto_send_winner: false, test_duration_hours: 4, variations: [] } }),
        now
      )
    ).toBeNull()
  })
})

describe('nextRead', () => {
  const now = Date.parse('2026-12-01T09:00:00Z')
  const due = (scheduled_at?: string) => nextRead({ status: 'scheduled', scheduled_at }, now)

  it('reads a scheduled broadcast again at its date, and one sent at once within seconds', () => {
    expect(due('2026-12-01T09:00:00Z')).toBe(5_000)
    expect(due('2026-12-01T08:59:50Z')).toBe(5_000)
    expect(due('2026-12-01T09:02:00Z')).toBe(125_000)
    // One that does not start is not asked for every five seconds for ever.
    expect(due('2026-12-01T08:00:00Z')).toBe(30_000)
    expect(due('2027-03-01T09:00:00Z')).toBe(300_000)
    expect(due()).toBe(false)
  })

  it('reads a cancelled broadcast until it is over, and no other one at rest', () => {
    expect(nextRead({ status: 'sending' }, now)).toBe(30_000)
    expect(nextRead({ status: 'cancelled' }, now)).toBe(30_000)
    expect(nextRead({ status: 'cancelled', completed_at: '2026-12-01T08:00:00Z' }, now)).toBe(false)
    for (const status of ['draft', 'paused', 'completed', 'failed'] as const) expect(nextRead({ status }, now)).toBe(false)
  })
})

describe('availableActions', () => {
  const started_at = '2026-11-15T09:00:00Z'
  const on = (b: Pick<Broadcast, 'status' | 'started_at' | 'scheduled_at' | 'completed_at'>, p?: BroadcastProgress) =>
    Object.entries(availableActions(b, p))
      .filter(([, offered]) => offered)
      .map(([name]) => name)

  it('offers the actions of each status', () => {
    expect(on({ status: 'draft' })).toEqual(['edit', 'delete'])
    expect(on({ status: 'scheduled' })).toEqual(['edit', 'cancel', 'unschedule'])
    expect(on({ status: 'sending', started_at })).toEqual(['pause', 'cancel'])
    expect(on({ status: 'paused', started_at })).toEqual(['resume', 'cancel'])
    expect(on({ status: 'completed', started_at })).toEqual([])
    expect(on({ status: 'cancelled', completed_at: started_at })).toEqual(['delete'])
    expect(on({ status: 'cancelled' })).toEqual([])
    expect(on({ status: 'failed', started_at }, progress({ recipientsKept: true }))).toEqual(['retryFailed', 'delete'])
  })

  it('offers back to draft on a paused or failed broadcast that sent nothing', () => {
    expect(on({ status: 'paused', scheduled_at: started_at })).toEqual(['resume', 'cancel', 'unschedule'])
    expect(on({ status: 'failed' })).toEqual(['unschedule', 'delete'])
  })

  it('offers a retry once completed only when the server can send an email again', () => {
    expect(on({ status: 'completed', started_at }, progress())).toEqual(['retryFailed'])
    expect(on({ status: 'completed', started_at }, progress({ relaunchable: 0 }))).toEqual([])
    expect(on({ status: 'completed', started_at }, progress({ relaunchable: undefined }))).toEqual([])
  })

  it('does not offer to resume a broadcast that never started and has no date', () => {
    expect(on({ status: 'paused' })).toEqual(['cancel', 'unschedule'])
  })

  it('offers no retry once the list of its recipients is gone', () => {
    expect(on({ status: 'failed', started_at }, progress({ recipientsKept: false }))).toEqual(['delete'])
    expect(on({ status: 'failed', started_at })).toEqual(['delete'])
  })

  it('offers nothing on a status it does not know', () => {
    expect(on({ status: 'later' as BroadcastStatus })).toEqual([])
  })
})
