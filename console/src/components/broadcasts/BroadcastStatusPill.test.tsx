import '../../__tests__/resizeObserverMock'
import { describe, it, expect } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { i18n } from '@lingui/core'
import { generateMessageId } from '@lingui/message-utils/generateMessageId'
import { BroadcastStatusPill } from './BroadcastStatusPill'
import type { Broadcast } from '../../services/api/broadcast'
import type { BroadcastProgress } from './broadcastStatus'

const broadcast = (status: string, over: Partial<Broadcast> = {}): Broadcast =>
  ({ id: 'bc-1', name: 'Newsletter', status, ...over }) as unknown as Broadcast

const hoverTooltip = async (label: string) => {
  fireEvent.mouseEnter(screen.getByText(label).closest('span.inline-flex')!)
  return waitFor(() => expect(document.querySelector('.ant-tooltip')).not.toBeNull())
}

const progress = (over: Partial<BroadcastProgress> = {}): BroadcastProgress => ({
  total: 100,
  sent: 88,
  notSent: 0,
  waiting: 0,
  failed: 0,
  relaunchable: 0,
  ...over
})

describe('BroadcastStatusPill', () => {
  it.each([
    ['draft', 'Draft'],
    ['scheduled', 'Scheduled'],
    ['sending', 'Sending'],
    ['paused', 'Paused'],
    ['completed', 'Sent'],
    ['cancelled', 'Cancelled'],
    ['failed', 'Failed']
  ])('labels %s "%s"', (status, label) => {
    render(<BroadcastStatusPill broadcast={broadcast(status)} />)
    expect(screen.getByText(label)).toBeInTheDocument()
  })

  it.each([
    ['testing', 'Testing'],
    ['waiting_winner', 'Pick a winner'],
    ['sending_winner', 'Sending']
  ] as const)('labels the %s step of an A/B test "%s"', (ab_phase, label) => {
    render(<BroadcastStatusPill broadcast={broadcast('sending', { ab_phase })} />)
    expect(screen.getByText(label)).toBeInTheDocument()
  })

  it('says how many are still to go while it is sending', async () => {
    render(<BroadcastStatusPill broadcast={broadcast('sending')} progress={progress({ waiting: 12 })} />)
    await hoverTooltip('Sending')
    expect(await screen.findByText('Emails are being delivered. 12 still to go.')).toBeInTheDocument()
  })

  it('names the failures, never "Sent", once some emails failed', () => {
    render(<BroadcastStatusPill broadcast={broadcast('completed')} progress={progress({ failed: 23 })} />)
    expect(screen.getByText('23 failed')).toBeInTheDocument()
    expect(screen.queryByText('Sent')).not.toBeInTheDocument()
  })

  it('reads the failures of another row from the 30-day stats', () => {
    render(<BroadcastStatusPill broadcast={broadcast('completed')} l2Failed={4} />)
    expect(screen.getByText('4 failed')).toBeInTheDocument()
  })

  it('keeps naming the winner phase in the tooltip while the winner goes out', async () => {
    render(<BroadcastStatusPill broadcast={broadcast('sending', { ab_phase: 'sending_winner' })} />)
    await hoverTooltip('Sending')
    expect(
      await screen.findByText('A winner has been selected. Emails are being sent to the remaining recipients.')
    ).toBeInTheDocument()
  })

  it.each([
    ['user_manual', 'Sending has been paused. You can resume at any time.'],
    ['data_feed_error', 'Its data feed could not be read. Check the feed, then resume.'],
    ['sender_removed', 'One of its senders is no longer in the email integration. Choose another sender, then resume.'],
    ['template_deleted', "One of its templates was deleted. It can't go on without it."],
    ['monthly_cap', 'Every email provider it can use reached its monthly cap. Raise a cap or wait for next month, then resume.'],
    ['upgrade', 'It was paused during an upgrade and has no date. Send it back to draft, then schedule it again.'],
    ['late', 'It could not start at its date, and was paused instead of being sent late. Resume it to send it now.'],
    [undefined, 'Sending has been paused. You can resume at any time.']
  ] as const)('explains a pause caused by %s', async (pause_cause, text) => {
    render(<BroadcastStatusPill broadcast={broadcast('paused', { pause_cause })} />)
    await hoverTooltip('Paused')
    expect(await screen.findByText(text)).toBeInTheDocument()
  })

  it('says to resume one that an upgrade paused and that has a date', async () => {
    render(<BroadcastStatusPill broadcast={broadcast('paused', { pause_cause: 'upgrade', scheduled_at: '2026-12-01T09:00:00Z' })} />)
    await hoverTooltip('Paused')
    expect(await screen.findByText('It was paused during an upgrade. Check it, then resume.')).toBeInTheDocument()
  })

  it.each([
    ['list_deleted', 'Its list was deleted.'],
    ['segment_deleted', 'One of its segments was deleted.'],
    ['execution_max_attempts', 'It stopped after several errors in a row.'],
    [undefined, 'This broadcast failed due to an error. Check the logs for details.']
  ] as const)('explains a failure caused by %s', async (failure_reason, text) => {
    render(<BroadcastStatusPill broadcast={broadcast('failed', { failure_reason })} />)
    await hoverTooltip('Failed')
    expect(await screen.findByText(text)).toBeInTheDocument()
  })

  it('reads its labels in the newsletter status context, every sending state included', () => {
    const status = (message: string) => generateMessageId(message, 'newsletter status')
    // The plain messages would give the masculine of an email: only the context gives these.
    i18n.load('fr', {
      [status('Sending')]: 'En cours',
      [status('Sent')]: 'Envoyée',
      [status('Scheduled')]: 'Programmée',
      Sending: 'Envoi en cours',
      Sent: 'Envoyé',
      Scheduled: 'Programmé'
    })
    i18n.activate('fr')
    try {
      for (const ab_phase of ['none', 'sending_winner'] as const) {
        const { unmount } = render(<BroadcastStatusPill broadcast={broadcast('sending', { ab_phase })} />)
        expect(screen.getByText('En cours')).toBeInTheDocument()
        unmount()
      }
      const { unmount } = render(<BroadcastStatusPill broadcast={broadcast('completed')} />)
      expect(screen.getByText('Envoyée')).toBeInTheDocument()
      unmount()
      render(<BroadcastStatusPill broadcast={broadcast('scheduled')} />)
      expect(screen.getByText('Programmée')).toBeInTheDocument()
    } finally {
      i18n.activate('en')
    }
  })

  it('truncates in a table column, and starts its tooltip with the whole label', async () => {
    render(<BroadcastStatusPill broadcast={broadcast('sending', { ab_phase: 'waiting_winner' })} truncate />)
    expect(screen.getByText('Pick a winner').className).toContain('truncate')
    fireEvent.mouseEnter(screen.getByText('Pick a winner').closest('span.inline-flex')!)
    await waitFor(() => expect(document.querySelector('.ant-tooltip')).not.toBeNull())
    expect(document.querySelector('.ant-tooltip')).toHaveTextContent(/^Pick a winnerA\/B test has completed/)
  })
})
