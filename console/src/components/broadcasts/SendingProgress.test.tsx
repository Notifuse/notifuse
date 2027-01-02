import { afterEach, describe, expect, it } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { i18n } from '@lingui/core'
import dayjs from '../../lib/dayjs'
import { SendingProgress } from './SendingProgress'
import { sendingTimeLeft } from './sendingTimeLeft'
import type { BroadcastProgress } from './broadcastStatus'

afterEach(() => {
  i18n.activate('en')
})

const progress = (total: number, sent: number, notSent = 0): BroadcastProgress => ({
  total,
  sent,
  notSent,
  waiting: total - sent - notSent,
  failed: 0
})
const sending = { status: 'sending', ab_phase: 'none' } as const

describe('SendingProgress', () => {
  it('writes the counts with the separators of the console language', () => {
    i18n.load('fr', {})
    i18n.activate('fr')
    render(<SendingProgress broadcast={sending} progress={progress(5678, 1234)} />)
    // French groups thousands with a narrow no-break space, which \s matches.
    expect(screen.getByText(/^1\s234 of 5\s678 processed$/)).toBeInTheDocument()
  })

  it('shows what was sent, not sent and what waits, in a bar', () => {
    render(<SendingProgress broadcast={sending} progress={progress(200, 50, 10)} />)
    expect(screen.getByText('50 sent')).toBeInTheDocument()
    expect(screen.getByText('10 not sent')).toBeInTheDocument()
    expect(screen.getByText('140 waiting')).toBeInTheDocument()
    const bar = screen.getByRole('progressbar')
    expect(bar).toHaveAttribute('aria-valuenow', '60')
    expect(bar).toHaveAttribute('aria-valuemax', '200')
  })

  it('in a table cell, shows the bar and its share, the counts in a tooltip', async () => {
    const { container } = render(<SendingProgress compact broadcast={sending} progress={progress(200, 40, 10)} />)
    expect(screen.getByText('25.0%')).toBeInTheDocument()
    expect(container.querySelector<HTMLElement>('[data-rate-fill]')!.style.width).toBe('25%')
    fireEvent.mouseEnter(container.querySelector<HTMLElement>('[data-sending-progress]')!)
    await waitFor(() => expect(document.querySelector('.ant-tooltip')).toHaveTextContent('50 of 200 processed'))
  })

  it('never reads 100 % while some are left to send', () => {
    render(<SendingProgress compact broadcast={sending} progress={progress(10000, 9997)} />)
    expect(screen.getByText('99.9%')).toBeInTheDocument()
  })

  it('renders nothing once nothing is left, in both forms', () => {
    const { container, rerender } = render(<SendingProgress broadcast={sending} progress={progress(10, 10)} />)
    expect(container).toBeEmptyDOMElement()
    rerender(<SendingProgress compact broadcast={sending} progress={progress(10, 10)} />)
    expect(container).toBeEmptyDOMElement()
  })
})

describe('sendingTimeLeft', () => {
  const now = dayjs('2026-11-12T12:00:00Z')
  const broadcast = { ...sending, started_at: '2026-11-12T11:00:00Z' }

  it('goes on at the pace so far, emails not sent included', () => {
    expect(sendingTimeLeft({ broadcast, progress: progress(400, 90, 10) }, now)).toBe('3 hours')
  })

  it('says nothing when the pace says nothing', () => {
    const p = progress(400, 100)
    expect(sendingTimeLeft({ broadcast, progress: p, stalled: true }, now)).toBeNull()
    expect(sendingTimeLeft({ broadcast, progress: progress(400, 0) }, now)).toBeNull()
    expect(sendingTimeLeft({ broadcast: { ...broadcast, started_at: undefined }, progress: p }, now)).toBeNull()
    expect(sendingTimeLeft({ broadcast: { ...broadcast, status: 'paused' }, progress: p }, now)).toBeNull()
    expect(sendingTimeLeft({ broadcast: { ...broadcast, ab_phase: 'testing' }, progress: p }, now)).toBeNull()
    expect(sendingTimeLeft({ broadcast: { ...broadcast, ab_phase: 'waiting_winner' }, progress: p }, now)).toBeNull()
  })
})
