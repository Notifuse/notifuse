import { describe, expect, it } from 'vitest'
import { sortUpcoming } from './upcomingSendsModel'
import type { Broadcast } from '../../services/api/broadcast'

const broadcast = (id: string, scheduled_at?: string): Broadcast =>
  ({ id, name: id, status: 'scheduled', scheduled_at }) as unknown as Broadcast

describe('sortUpcoming', () => {
  it('orders by instant, whatever the offset it is written with, and drops undated ones', () => {
    const rows = sortUpcoming([
      broadcast('ny-9', '2026-11-27T09:00:00-05:00'),
      broadcast('paris-10', '2026-11-27T10:00:00+01:00'),
      broadcast('undated'),
      broadcast('early', '2026-11-20T22:00:00Z')
    ])
    expect(rows.map((row) => row.broadcast.id)).toEqual(['early', 'paris-10', 'ny-9'])
    expect(rows[1].at.toISOString()).toBe('2026-11-27T09:00:00.000Z')
  })
})
