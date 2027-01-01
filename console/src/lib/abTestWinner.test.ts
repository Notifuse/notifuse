import { describe, it, expect } from 'vitest'
import { canSelectWinner } from './abTestWinner'
import type { Broadcast, BroadcastABPhase, BroadcastStatus } from '../services/api/broadcast'

const broadcast = (
  status: BroadcastStatus,
  phase: BroadcastABPhase,
  settings: { auto_send_winner?: boolean; sample_percentage?: number } = {}
) =>
  ({
    id: 'bc-1',
    status,
    ab_phase: phase,
    test_settings: { enabled: true, auto_send_winner: false, sample_percentage: 20, ...settings }
  }) as Broadcast

describe('canSelectWinner', () => {
  it.each(['sending', 'paused'] as const)('offers the choice once the test emails are sent, on a %s broadcast', (status) => {
    expect(canSelectWinner(broadcast(status, 'waiting_winner'))).toBe(true)
  })

  it.each(['none', 'testing', 'sending_winner'] as const)('does not offer it in the %s phase', (phase) => {
    expect(canSelectWinner(broadcast('sending', phase))).toBe(false)
  })

  it.each(['draft', 'scheduled', 'completed', 'cancelled', 'failed'] as const)('does not offer it on a %s broadcast', (status) => {
    expect(canSelectWinner(broadcast(status, 'waiting_winner'))).toBe(false)
  })

  it('does not offer it when the winner is chosen automatically, or when the test went to everyone', () => {
    expect(canSelectWinner(broadcast('sending', 'waiting_winner', { auto_send_winner: true }))).toBe(false)
    expect(canSelectWinner(broadcast('sending', 'waiting_winner', { sample_percentage: 100 }))).toBe(false)
  })
})
