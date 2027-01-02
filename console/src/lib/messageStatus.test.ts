import { describe, expect, it } from 'vitest'
import { canRelaunch, messageStatus } from './messageStatus'

const at = '2026-11-12T10:00:00Z'

describe('messageStatus', () => {
  it.each([
    [{ failed_at: at }, 'failed', 'danger'],
    [{ complained_at: at }, 'complained', 'danger'],
    [{ bounced_at: at }, 'bounced', 'warning'],
    [{ unsubscribed_at: at }, 'unsubscribed', 'warning'],
    [{ clicked_at: at }, 'clicked', 'primary'],
    [{ opened_at: at }, 'opened', 'info'],
    [{ delivered_at: at }, 'delivered', 'success'],
    [{}, 'sent', 'neutral']
  ] as const)('reads %o as %s', (events, key, tone) => {
    expect(messageStatus(events)).toEqual({ key, tone })
  })

  it('keeps the most advanced event when several are set', () => {
    expect(messageStatus({ delivered_at: at, opened_at: at, clicked_at: at }).key).toBe('clicked')
    expect(messageStatus({ delivered_at: at, opened_at: at, unsubscribed_at: at }).key).toBe('unsubscribed')
    expect(messageStatus({ delivered_at: at, complained_at: at, bounced_at: at }).key).toBe('complained')
    expect(messageStatus({ delivered_at: at, failed_at: at }).key).toBe('failed')
  })

  it.each([
    ['pending', 'info'],
    ['failed', 'danger'],
    ['expired', 'danger'],
    ['skipped', 'neutral'],
    ['cancelled', 'neutral']
  ] as const)('reads a message that did not leave as %s', (status, tone) => {
    expect(messageStatus({ status })).toEqual({ key: status, tone })
  })

  it('reads a message that left by its events', () => {
    expect(messageStatus({ status: 'sent', clicked_at: at }).key).toBe('clicked')
  })

  it('leaves a message opened without a delivery event as opened', () => {
    expect(messageStatus({ opened_at: at }).key).toBe('opened')
  })
})

describe('canRelaunch', () => {
  const now = new Date('2026-11-15T10:00:00Z').getTime()

  it('lets a failed message go again for seven days', () => {
    expect(canRelaunch({ status: 'failed', failed_at: at }, now)).toBe(true)
    expect(canRelaunch({ status: 'failed', failed_at: '2026-11-08T09:59:00Z' }, now)).toBe(false)
  })

  it('never lets go again one of a broadcast, one that did not fail, or one sent before statuses existed', () => {
    expect(canRelaunch({ status: 'failed', failed_at: at, broadcast_id: 'b1' }, now)).toBe(false)
    expect(canRelaunch({ status: 'expired' }, now)).toBe(false)
    expect(canRelaunch({ failed_at: at }, now)).toBe(false)
  })
})
