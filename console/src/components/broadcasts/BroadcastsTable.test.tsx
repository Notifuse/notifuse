import '../../__tests__/resizeObserverMock'
import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react'
import { App } from 'antd'
import { BroadcastsTable, type BroadcastsTableProps } from './BroadcastsTable'
import { BROADCAST_NAME_MIN_WIDTH, minTableWidth } from './tableWidth'
import type { Workspace } from '../../services/api/types'
import type { Broadcast } from '../../services/api/broadcast'
import type { BroadcastProgress } from './broadcastStatus'

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useRouter: () => ({ buildLocation: () => ({ href: '#' }) })
}))

const props = (over: Partial<BroadcastsTableProps> = {}): BroadcastsTableProps => ({
  workspace: {
    id: 'ws',
    settings: { timezone: 'UTC' }
  } as unknown as Workspace,
  rows: [],
  loading: false,
  permissions: null,
  canReadHistory: true,
  canReadWeb: false,
  pageStats: {
    stats: new Map(),
    statsLoading: false,
    statsError: false,
    progress: new Map(),
    visits: new Map(),
    visitsLoading: false,
    visitsError: false
  },
  estimates: new Map(),
  lists: [],
  segments: [],
  onOpen: vi.fn(),
  onCompose: vi.fn(),
  onAction: vi.fn(),
  onDelete: vi.fn(),
  ...over
})

const tableWidth = (container: HTMLElement) => container.querySelector('table')?.style.width

describe('minTableWidth', () => {
  it('adds the minimum of the column without a width to the fixed widths', () => {
    expect(minTableWidth([{}, { width: 120 }, { width: 80 }], 200)).toBe(400)
  })

  it('counts only widths given in pixels', () => {
    expect(minTableWidth([{}, { width: 120 }, { width: '10%' }], 200)).toBe(320)
  })
})

const broadcast = (over: Partial<Broadcast>): Broadcast =>
  ({
    id: 'b1',
    name: 'Black Friday',
    status: 'completed',
    commercial: true,
    audience: { list: 'l1' },
    test_settings: { enabled: false, variations: [] },
    updated_at: '2026-11-10T08:00:00Z',
    ...over
  }) as unknown as Broadcast

const renderTable = (over: Partial<BroadcastsTableProps>) =>
  render(
    <App>
      <BroadcastsTable {...props(over)} />
    </App>
  )

describe('BroadcastsTable', () => {
  // One Cancel entry, with no Back to draft beside it: it asks which way out (cancelOrDraft).
  it('offers one Cancel entry that asks for back to draft or cancel', async () => {
    const onAction = vi.fn()
    const scheduled = broadcast({ status: 'scheduled' } as Partial<Broadcast>)
    renderTable({ rows: [scheduled], onAction, permissions: { broadcasts: { read: true, write: true } } as never })
    fireEvent.click(screen.getByRole('button', { name: 'More actions' }))
    expect(screen.queryByText('Back to draft')).toBeNull()
    fireEvent.click(await screen.findByText('Cancel'))
    expect(onAction).toHaveBeenCalledWith('cancelOrDraft', scheduled)
  })

  it('offers no "More actions" on a sent broadcast with nothing to do', () => {
    // It used to open an empty menu.
    renderTable({ rows: [broadcast({ status: 'completed' } as Partial<Broadcast>)], permissions: { broadcasts: { read: true, write: true } } as never })
    expect(screen.queryByRole('button', { name: 'More actions' })).toBeNull()
  })

  describe('delete', () => {
    const write = { broadcasts: { read: true, write: true } } as never
    // A closed popover stays in the page with ant-popover-hidden: it is not destroyed when hidden.
    const confirmClosed = () => {
      const title = screen.queryByText('Delete this broadcast?')
      return !title || !!title.closest('.ant-popover')?.className.includes('ant-popover-hidden')
    }
    const chooseDelete = async () => {
      fireEvent.click(screen.getByRole('button', { name: 'More actions' }))
      fireEvent.click(await screen.findByText('Delete'))
      return screen.findByText('Delete this broadcast?')
    }

    for (const status of ['cancelled', 'failed', 'draft'] as const) {
      it(`deletes a ${status} broadcast once confirmed, without opening its row`, async () => {
        const onDelete = vi.fn().mockResolvedValue(true)
        const onOpen = vi.fn()
        const row = broadcast({ status, completed_at: status === 'cancelled' ? '2026-11-15T10:00:00Z' : undefined } as Partial<Broadcast>)
        renderTable({ rows: [row], onDelete, onOpen, permissions: write })
        await chooseDelete()
        expect(onDelete).not.toHaveBeenCalled()
        fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
        await waitFor(() => expect(onDelete).toHaveBeenCalledWith(row))
        await waitFor(() => expect(confirmClosed()).toBe(true))
        expect(onOpen).not.toHaveBeenCalled()
      })
    }

    it('keeps the broadcast and its row closed on Cancel', async () => {
      const onDelete = vi.fn()
      const onOpen = vi.fn()
      renderTable({ rows: [broadcast({ status: 'cancelled', completed_at: '2026-11-15T10:00:00Z' } as Partial<Broadcast>)], onDelete, onOpen, permissions: write })
      await chooseDelete()
      fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
      await waitFor(() => expect(confirmClosed()).toBe(true))
      expect(onDelete).not.toHaveBeenCalled()
      expect(onOpen).not.toHaveBeenCalled()
    })

    it('says what is lost once a cancelled broadcast has sent', async () => {
      renderTable({
        rows: [broadcast({ status: 'cancelled', started_at: '2026-11-15T09:00:00Z', completed_at: '2026-11-15T10:00:00Z' } as Partial<Broadcast>)],
        permissions: write
      })
      await chooseDelete()
      expect(
        screen.getByText(
          'The emails already sent and their logs are kept, but the broadcast and its statistics are deleted for good.'
        )
      ).toBeInTheDocument()
    })

    it('offers it disabled without write access', async () => {
      const onDelete = vi.fn()
      renderTable({
        rows: [broadcast({ status: 'cancelled', completed_at: '2026-11-15T10:00:00Z' } as Partial<Broadcast>)],
        onDelete,
        permissions: { broadcasts: { read: true, write: false } } as never
      })
      fireEvent.click(screen.getByRole('button', { name: 'More actions' }))
      const item = (await screen.findByText('Delete')).closest('li')
      expect(item).toHaveClass('ant-dropdown-menu-item-disabled')
      fireEvent.click(screen.getByText('Delete'))
      expect(screen.queryByText('Delete this broadcast?')).toBeNull()
    })
  })

  it('cancels a broadcast whose sending started straight from Cancel', async () => {
    const onAction = vi.fn()
    const started = broadcast({ status: 'sending', started_at: '2026-11-15T09:00:00Z' } as Partial<Broadcast>)
    renderTable({ rows: [started], onAction, permissions: { broadcasts: { read: true, write: true } } as never })
    fireEvent.click(screen.getByRole('button', { name: 'More actions' }))
    fireEvent.click(await screen.findByText('Cancel'))
    expect(onAction).toHaveBeenCalledWith('cancel', started)
    expect(screen.queryByText('Back to draft')).toBeNull()
  })

  it('offers Pause on the row at every step of an A/B test', () => {
    const onAction = vi.fn()
    for (const ab_phase of ['testing', 'waiting_winner', 'sending_winner'] as const) {
      const ab = broadcast({ id: ab_phase, status: 'sending', ab_phase, started_at: '2026-11-15T09:00:00Z' } as Partial<Broadcast>)
      const { unmount } = renderTable({ rows: [ab], onAction, permissions: { broadcasts: { read: true, write: true } } as never })
      fireEvent.click(screen.getByRole('button', { name: 'Pause' }))
      expect(onAction).toHaveBeenLastCalledWith('pause', ab)
      unmount()
    }
  })

  it('shows « A/B » after the name on the first line, its variants and test in a popover', async () => {
    renderTable({
      rows: [
        broadcast({
          test_settings: {
            enabled: true,
            sample_percentage: 20,
            auto_send_winner: true,
            auto_send_winner_metric: 'click_rate',
            test_duration_hours: 6,
            variations: [
              { variation_name: 'variation-a', template_id: 't1', template: { name: 'Spring offer' } },
              { variation_name: 'variation-b', template_id: 't2', template: { name: 'Spring offer, short' } }
            ]
          },
          winning_template: 't2'
        } as Partial<Broadcast>)
      ]
    })
    const pill = document.querySelector('[data-ab-pill]') as HTMLElement
    // The name's line, right after it.
    const nameLine = screen.getByText('Black Friday').parentElement as HTMLElement
    expect(nameLine.contains(pill)).toBe(true)
    // Seen: « A/B » alone, the summary being for screen readers only.
    const visible = pill.cloneNode(true) as HTMLElement
    visible.querySelectorAll('.sr-only').forEach((node) => node.remove())
    expect(visible.textContent?.trim()).toBe('A/B')
    // The former summary stays for screen readers.
    expect(pill.querySelector('.sr-only')).toHaveTextContent('A/B · Spring offer, short')

    fireEvent.mouseEnter(pill)
    const popover = await waitFor(() => {
      const node = document.querySelector('[data-ab-popover]')
      expect(node).not.toBeNull()
      return node as HTMLElement
    })
    expect(popover).toHaveTextContent('Spring offer')
    expect(popover).toHaveTextContent('Winner')
    // Each variant by its letter, as in the composer, never by its internal name.
    expect(within(popover).getByText('A')).toBeInTheDocument()
    expect(within(popover).getByText('B')).toBeInTheDocument()
    expect(popover).not.toHaveTextContent('variation-a')
    expect(popover).toHaveTextContent('20 %')
    expect(popover).toHaveTextContent('Click rate')
    expect(popover).toHaveTextContent('6')
  })

  it('lists Website traffic in the row menu without a divider, even with no action above it', async () => {
    renderTable({
      canReadWeb: true,
      rows: [
        broadcast({
          status: 'completed',
          started_at: '2026-11-10T08:00:00Z',
          utm_parameters: { campaign: 'black-friday' }
        } as Partial<Broadcast>)
      ]
    })
    fireEvent.click(screen.getByRole('button', { name: 'More actions' }))
    expect(await screen.findByText('Website traffic')).toBeInTheDocument()
    expect(document.querySelector('.ant-dropdown-menu-item-divider')).toBeNull()
  })

  it('scrolls below the width that leaves the Broadcast column its minimum', () => {
    expect(BROADCAST_NAME_MIN_WIDTH).toBe(200)
    expect(tableWidth(renderTable({}).container)).toBe('1110px')
  })

  it('makes room for the website visits column when it is shown', () => {
    const { container } = renderTable({ canReadWeb: true })
    expect(tableWidth(container)).toBe('1190px')
    expect(container.querySelector('thead')).toHaveTextContent('Site visits')
  })

  it('writes a scheduled date on one line and its time and zone on the next', () => {
    renderTable({
      rows: [
        broadcast({
          status: 'scheduled',
          scheduled_at: '2026-11-27T08:30:00Z'
        })
      ]
    })
    const date = screen.getByText('Nov 27, 2026')
    const time = screen.getByText(/^8:30\sAM UTC$/)
    expect(date).not.toBe(time)
    expect(date.parentElement).toBe(time.parentElement)
  })

  it('truncates a status pill too long for its column, and starts its tooltip with the whole label', async () => {
    renderTable({ rows: [broadcast({ status: 'sending', ab_phase: 'waiting_winner' })] })
    const label = screen.getByText('Pick a winner')
    expect(label.className).toContain('truncate')
    fireEvent.mouseEnter(label)
    expect(await screen.findByText(/A\/B test has completed/)).toBeInTheDocument()
    expect(screen.getAllByText('Pick a winner')).toHaveLength(2)
  })

  it('shows a send in progress as a bar and its share, the counts in a tooltip', async () => {
    const progress: BroadcastProgress = { total: 100, sent: 30, notSent: 0, waiting: 70, failed: 0 }
    const { container } = renderTable({
      rows: [broadcast({ status: 'sending', started_at: '2026-11-10T08:00:00Z' })],
      pageStats: { ...props().pageStats, progress: new Map([['b1', progress]]) }
    })
    expect(screen.getByText('30.0%')).toBeInTheDocument()
    fireEvent.mouseEnter(container.querySelector('[data-sending-progress]')!)
    await waitFor(() => expect(document.querySelector('.ant-tooltip')).toHaveTextContent('30 of 100 processed'))
  })

  it('shows the start date once nothing is left to send', () => {
    const progress: BroadcastProgress = { total: 100, sent: 100, notSent: 0, waiting: 0, failed: 0 }
    const { container } = renderTable({
      rows: [broadcast({ started_at: '2026-11-10T08:00:00Z' })],
      pageStats: { ...props().pageStats, progress: new Map([['b1', progress]]) }
    })
    expect(container.querySelector('[data-sending-progress]')).toBeNull()
    expect(screen.getByText('Nov 10, 2026, 8:00 AM')).toBeInTheDocument()
  })
})
