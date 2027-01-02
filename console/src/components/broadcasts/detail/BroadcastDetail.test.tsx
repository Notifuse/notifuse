import '../../../__tests__/resizeObserverMock'
import { describe, it, expect, vi, beforeEach, type Mock } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { App as AntApp } from 'antd'
import { BroadcastDetail, type BroadcastDetailProps } from './BroadcastDetail'
import { broadcastApi, type Broadcast } from '../../../services/api/broadcast'
import { getBroadcastStats, getBroadcastVariationStats, getBroadcastLinkStats } from '../../../services/api/messages_history'
import { sendingStatusApi } from '../../../services/api/sending_status'
import { listsApi } from '../../../services/api/list'
import { listSegments } from '../../../services/api/segment'
import { ApiError } from '../../../services/api/client'
import type { Workspace } from '../../../services/api/types'
import type { UserPermissions } from '../../../services/api/workspace'

vi.mock('../../../services/api/broadcast', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../../services/api/broadcast')>()
  return {
    ...actual,
    broadcastApi: {
      get: vi.fn(),
      getTestResults: vi.fn(),
      delete: vi.fn(),
      pause: vi.fn(),
      selectWinner: vi.fn(),
      unschedule: vi.fn()
    }
  }
})
vi.mock('../../../services/api/client', async () => ({
  ...(await vi.importActual<typeof import('../../../services/api/errors')>('../../../services/api/errors')),
  api: { get: vi.fn(), post: vi.fn() }
}))
vi.mock('../../../services/api/messages_history', () => ({
  getBroadcastStats: vi.fn(),
  getBroadcastVariationStats: vi.fn(),
  getBroadcastLinkStats: vi.fn()
}))
vi.mock('../../../services/api/sending_status', () => ({ sendingStatusApi: { get: vi.fn() } }))
vi.mock('../../../services/api/list', () => ({ listsApi: { list: vi.fn() } }))
vi.mock('../../../services/api/segment', () => ({ listSegments: vi.fn() }))
vi.mock('../broadcastQueryClient', () => ({ runBroadcastQuery: vi.fn().mockResolvedValue({ data: [] }) }))
vi.mock('../ChangeVariationSenderModal', () => ({
  ChangeVariationSenderModal: ({ canReadTemplates }: { canReadTemplates: boolean }) => (
    <span data-testid="sender-modal" data-can-read-templates={String(canReadTemplates)} />
  )
}))
vi.mock('./EngagementChart', () => ({ EngagementChart: () => <div data-testid="engagement-chart" /> }))
vi.mock('./BroadcastRecipients', () => ({
  BroadcastRecipients: ({ step, variants }: { step: string; variants: { letter: string }[] }) => (
    <div data-testid="recipients" data-step={step} data-variants={variants.map((v) => v.letter).join(',')} />
  )
}))
vi.mock('./TemplatePreviewFrame', () => ({ TemplatePreviewFrame: () => <div data-testid="frame" /> }))
vi.mock('../../templates/SendTemplateModal', () => ({
  default: ({ isOpen, template }: { isOpen: boolean; template: { id: string } | null }) =>
    isOpen ? <div data-testid="send-test-modal">{template?.id}</div> : null
}))
const navigate = vi.fn()
vi.mock('@tanstack/react-router', () => ({
  useNavigate: () => navigate,
  useRouter: () => ({ buildLocation: () => ({ href: '/analytics' }) })
}))

const workspace = {
  id: 'ws1',
  name: 'Acme',
  settings: { marketing_email_provider_id: 'int1', timezone: 'UTC' },
  integrations: [
    {
      id: 'int1',
      email_provider: {
        kind: 'sendgrid',
        senders: [
          { id: 's1', name: 'Acme', email: 'hello@acme.test', is_default: true },
          { id: 's2', name: 'Acme News', email: 'news@acme.test', is_default: false }
        ]
      }
    }
  ]
} as unknown as Workspace

const allPermissions = {
  broadcasts: { read: true, write: true },
  message_history: { read: true, write: false },
  lists: { read: true, write: false },
  segments: { read: true, write: false },
  templates: { read: true, write: true },
  transactional: { read: true, write: true },
  contacts: { read: true, write: false }
} as unknown as UserPermissions

const tpl = (id: string) => ({ id, name: `Template ${id}`, email: { subject: `Subject ${id}` } })

const broadcastOf = (overrides: Partial<Broadcast> = {}): Broadcast =>
  ({
    id: 'bc1',
    workspace_id: 'ws1',
    name: 'November news',
    status: 'completed',
    ab_phase: 'none',
    commercial: true,
    audience_total: 1000,
    audience: { list: 'l1' },
    test_settings: {
      enabled: false,
      sample_percentage: 0,
      auto_send_winner: false,
      variations: [{ variation_name: 'A', template_id: 'tpl-a', template: tpl('tpl-a') }]
    },
    utm_parameters: { campaign: 'november_news' },
    created_at: '2026-11-01T10:00:00Z',
    updated_at: '2026-11-01T10:00:00Z',
    started_at: '2026-11-02T10:00:00Z',
    completed_at: '2026-11-02T11:00:00Z',
    ...overrides
  }) as Broadcast

const statsOf = (overrides: Record<string, number> = {}) => ({
  broadcast_id: 'bc1',
  stats: {
    total_sent: 1000,
    total_delivered: 990,
    total_opened: 400,
    total_clicked: 100,
    total_opens_tracked: 1000,
    total_clicks_tracked: 1000,
    total_bounced: 10,
    total_complained: 0,
    total_failed: 0,
    total_expired: 0,
    total_skipped: 0,
    total_cancelled: 0,
    total_unsubscribed: 2,
    ...overrides
  },
  queue: { pending: 0, processing: 0, paused: 0, failed_retrying: 0, failed_terminal: 0, recipients_kept: true, sent: 1000 }
})

const renderDetail = (props: Partial<BroadcastDetailProps> = {}) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const onEdit = vi.fn()
  const onClose = vi.fn()
  const view = render(
    <QueryClientProvider client={client}>
      <AntApp>
        <BroadcastDetail
          workspace={workspace}
          permissions={allPermissions}
          broadcastId="bc1"
          onEdit={onEdit}
          onClose={onClose}
          {...props}
        />
      </AntApp>
    </QueryClientProvider>
  )
  return { ...view, client, onEdit, onClose }
}

describe('BroadcastDetail', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf() })
    ;(getBroadcastStats as Mock).mockResolvedValue(statsOf())
    ;(getBroadcastVariationStats as Mock).mockResolvedValue({ stats: statsOf().stats })
    ;(getBroadcastLinkStats as Mock).mockResolvedValue({ link_stats: [] })
    ;(sendingStatusApi.get as Mock).mockResolvedValue({ integrations: {}, chains: { marketing: { down: false } } })
    ;(listsApi.list as Mock).mockResolvedValue({ lists: [{ id: 'l1', name: 'Newsletter' }] })
    ;(listSegments as Mock).mockResolvedValue({ segments: [] })
  })

  it('loads the broadcast by id with its templates, not from the list', async () => {
    renderDetail()
    expect(await screen.findByRole('heading', { name: 'November news', level: 1 })).toBeInTheDocument()
    expect(broadcastApi.get).toHaveBeenCalledWith({ workspace_id: 'ws1', id: 'bc1', with_templates: true })
  })

  it('says Broadcast not found for an unknown id, with a way back', async () => {
    ;(broadcastApi.get as Mock).mockRejectedValue(new ApiError('not found', 404))
    const { onClose } = renderDetail()
    expect(await screen.findByText('Broadcast not found')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Back to broadcasts' }))
    expect(onClose).toHaveBeenCalled()
  })

  it('shows the sent date, list and sender on the meta line of a sent broadcast', async () => {
    renderDetail()
    expect(await screen.findByText(/^Sent on .* at /)).toBeInTheDocument()
    expect(await screen.findByText('List Newsletter, unsubscribed excluded')).toBeInTheDocument()
    expect(screen.getAllByText('Acme <hello@acme.test>').length).toBeGreaterThan(0)
  })

  it('says Several senders when the variants leave from different senders', async () => {
    ;(broadcastApi.get as Mock).mockResolvedValue({
      broadcast: broadcastOf({
        test_settings: {
          enabled: true,
          sample_percentage: 20,
          auto_send_winner: false,
          variations: [
            { variation_name: 'A', template_id: 'tpl-a', template: tpl('tpl-a') as never },
            { variation_name: 'B', template_id: 'tpl-b', sender_id: 's2', template: tpl('tpl-b') as never }
          ]
        }
      })
    })
    renderDetail()
    expect(await screen.findByText('Several senders')).toBeInTheDocument()
    expect(screen.getByText('A/B test')).toBeInTheDocument()
  })

  it('shows the funnel from the broadcast stats, and lists the recipients of the cell clicked', async () => {
    renderDetail()
    const sent = await screen.findByText('1,000')
    // A tracked broadcast lists its opens first.
    expect(screen.getByTestId('recipients')).toHaveAttribute('data-step', 'opened')
    await userEvent.click(sent)
    expect(screen.getByTestId('recipients')).toHaveAttribute('data-step', 'sent')
    await userEvent.click(screen.getByText('Bounces'))
    expect(screen.getByTestId('recipients')).toHaveAttribute('data-step', 'bounced')
    // A cell no longer opens the logs.
    expect(navigate).not.toHaveBeenCalled()
    expect(screen.getByTestId('engagement-chart')).toBeInTheDocument()
  })

  it('lists the sent recipients first for a broadcast sent without tracking', async () => {
    ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf({ tracking_mode: 'no_tracking' }) })
    renderDetail()
    await screen.findByText('1,000')
    expect(screen.getByTestId('recipients')).toHaveAttribute('data-step', 'sent')
  })

  it('opens the sending logs from the menu, without a status filter', async () => {
    renderDetail()
    await screen.findByText('1,000')
    await userEvent.click(screen.getByRole('button', { name: 'More actions' }))
    await userEvent.click(await screen.findByText('View sending logs'))
    expect(navigate).toHaveBeenCalledWith({ to: '/console/workspace/ws1/logs?broadcast_id=bc1' })
  })

  it('lists no recipients without the message history permission', async () => {
    renderDetail({ permissions: { ...allPermissions, message_history: { read: false, write: false } } as UserPermissions })
    await screen.findByText('November news')
    expect(screen.queryByTestId('recipients')).not.toBeInTheDocument()
  })

  it('waits for the start of a draft or scheduled broadcast before any stats', async () => {
    ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf({ status: 'draft', started_at: undefined, completed_at: undefined }) })
    const { onEdit } = renderDetail()
    expect(await screen.findByText('Stats appear once the broadcast starts sending')).toBeInTheDocument()
    expect(getBroadcastStats).not.toHaveBeenCalled()
    expect(screen.queryByTestId('engagement-chart')).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Edit' }))
    expect(onEdit).toHaveBeenCalledWith('bc1')
  })

  it('shows opens and clicks as not tracked, with no chart, for a broadcast sent without tracking', async () => {
    ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf({ tracking_mode: 'no_tracking' }) })
    renderDetail()
    expect(await screen.findByText('Sent without click tracking')).toBeInTheDocument()
    expect(screen.getAllByText('Not tracked').length).toBeGreaterThan(0)
    expect(screen.queryByTestId('engagement-chart')).not.toBeInTheDocument()
  })

  it('shows no funnel, chart nor links without the message history right', async () => {
    renderDetail({
      permissions: { ...allPermissions, message_history: { read: false, write: false } } as unknown as UserPermissions
    })
    await screen.findByRole('heading', { name: 'November news', level: 1 })
    expect(getBroadcastStats).not.toHaveBeenCalled()
    expect(screen.queryByText('Delivered')).not.toBeInTheDocument()
    expect(screen.queryByTestId('engagement-chart')).not.toBeInTheDocument()
    expect(screen.queryByText('Clicked links')).not.toBeInTheDocument()
  })

  it.each([true, false])('passes Templates read %s to the change of sender', async (read) => {
    ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf({ status: 'paused' }) })
    renderDetail({ permissions: { ...allPermissions, templates: { read, write: false } } as unknown as UserPermissions })
    expect(await screen.findByTestId('sender-modal')).toHaveAttribute('data-can-read-templates', String(read))
  })

  it('says why it is paused under the header, except when a person paused it', async () => {
    ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf({ status: 'paused', pause_cause: 'sender_removed' }) })
    const first = renderDetail()
    expect(await screen.findByRole('alert')).toHaveTextContent('One of its senders is no longer in the email integration')
    first.unmount()
    ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf({ status: 'paused', pause_cause: 'user_manual' }) })
    renderDetail()
    await screen.findByText('1,000')
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  describe('while it sends', () => {
    const halfway = { pending: 600, processing: 0, paused: 0, failed_retrying: 0, failed_terminal: 0, sent: 380 }
    beforeEach(() => {
      ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf({ status: 'sending', completed_at: undefined }) })
      ;(getBroadcastStats as Mock).mockResolvedValue({ ...statsOf({ total_sent: 380, total_failed: 20 }), queue: halfway })
    })

    it('shows how far it is, and no banner while a provider can send', async () => {
      renderDetail()
      expect(await screen.findByText('400 of 1,000 processed')).toBeInTheDocument()
      expect(screen.getByText('600 waiting')).toBeInTheDocument()
      await waitFor(() => expect(sendingStatusApi.get).toHaveBeenCalledWith('ws1'))
      expect(screen.queryByText(/No email provider can send right now/)).not.toBeInTheDocument()
    })

    it('says when no provider can send, and leads to the email sending settings', async () => {
      ;(sendingStatusApi.get as Mock).mockResolvedValue({ integrations: {}, chains: { marketing: { down: true, down_since: '2026-11-02T10:30:00Z' } } })
      renderDetail()
      expect(await screen.findByText(/No email provider can send right now/)).toBeInTheDocument()
      // No time left is promised while nothing leaves.
      expect(screen.queryByText(/^About .* left$/)).not.toBeInTheDocument()
    })
  })

  it('shows no progress bar and reads no provider state once it is done', async () => {
    renderDetail()
    await screen.findByText('1,000')
    expect(screen.queryByRole('progressbar')).not.toBeInTheDocument()
    expect(sendingStatusApi.get).not.toHaveBeenCalled()
  })

  it('offers Pause and Cancel while sending, disabled without write permission', async () => {
    ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf({ status: 'sending', completed_at: undefined }) })
    renderDetail({ permissions: { ...allPermissions, broadcasts: { read: true, write: false } } as unknown as UserPermissions })
    expect(await screen.findByRole('button', { name: /Pause/ })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeDisabled()
    expect(screen.queryByRole('button', { name: 'Edit' })).not.toBeInTheDocument()
  })

  it('asks back to draft or cancel from one Cancel button on a scheduled broadcast not yet sending', async () => {
    ;(broadcastApi.get as Mock).mockResolvedValue({
      broadcast: broadcastOf({ status: 'scheduled', started_at: undefined, completed_at: undefined })
    })
    ;(broadcastApi.unschedule as Mock).mockResolvedValue({ success: true })
    renderDetail()
    // One Cancel button, no Back to draft beside it: it asks which way out, and choosing is the
    // confirmation. Cancel broadcast stays, the server may still refuse going back to draft.
    expect(screen.queryByRole('button', { name: 'Back to draft' })).toBeNull()
    const cancelButton = await screen.findByRole('button', { name: 'Cancel' })
    expect(cancelButton.className).not.toContain('dangerous')
    await userEvent.click(cancelButton)
    expect((await screen.findAllByText('Cancel the scheduled send?')).length).toBeGreaterThan(0)
    expect(screen.getByRole('button', { name: /^Cancel broadcast/ })).toBeInTheDocument()
    expect(broadcastApi.unschedule).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: /^Back to draft/ }))
    await waitFor(() => expect(broadcastApi.unschedule).toHaveBeenCalledWith({ workspace_id: 'ws1', id: 'bc1' }))
  })

  it('offers Cancel, not Back to draft, on a broadcast that has started sending', async () => {
    ;(broadcastApi.get as Mock).mockResolvedValue({
      broadcast: broadcastOf({ status: 'sending', started_at: '2026-11-15T09:00:00Z', completed_at: undefined })
    })
    renderDetail()
    expect(await screen.findByRole('button', { name: 'Cancel' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Back to draft' })).not.toBeInTheDocument()
  })

  it('opens the test modal on the single template', async () => {
    renderDetail()
    await userEvent.click(await screen.findByRole('button', { name: /Send test/ }))
    expect(screen.getByTestId('send-test-modal')).toHaveTextContent('tpl-a')
  })

  // Refresh stats sits in the drawer's bar (BroadcastsPage), not in this menu.
  it('does not offer Refresh stats in its menu', async () => {
    renderDetail()
    await screen.findByText('1,000')
    const more = screen.queryByRole('button', { name: 'More actions' })
    if (more) {
      await userEvent.click(more)
      expect(screen.queryByText('Refresh stats')).toBeNull()
    }
  })

  it('closes before the delete refreshes the list', async () => {
    ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf({ status: 'draft', started_at: undefined, completed_at: undefined }) })
    const order: string[] = []
    ;(broadcastApi.delete as Mock).mockImplementation(async () => {
      order.push('delete')
      return { success: true }
    })
    const { onClose } = renderDetail()
    onClose.mockImplementation(() => order.push('close'))
    await userEvent.click(await screen.findByRole('button', { name: 'More actions' }))
    await userEvent.click(await screen.findByText('Delete'))
    await screen.findByText('Delete this broadcast?')
    expect(screen.getByText('This cannot be undone.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(order).toEqual(['close', 'delete']))
  })

  describe('delete', () => {
    const openMenu = async () => {
      await userEvent.click(await screen.findByRole('button', { name: 'More actions' }))
      await waitFor(() => expect(document.querySelector('.ant-dropdown')).not.toBeNull())
    }

    for (const status of ['cancelled', 'failed'] as const) {
      it(`deletes a ${status} broadcast once confirmed, saying what is lost`, async () => {
        ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf({ status }) })
        ;(broadcastApi.delete as Mock).mockResolvedValue({ success: true })
        const { onClose } = renderDetail()
        await screen.findByText('1,000')
        await openMenu()
        await userEvent.click(await screen.findByText('Delete'))
        await screen.findByText(
          'The emails already sent and their logs are kept, but the broadcast and its statistics are deleted for good.'
        )
        await userEvent.click(screen.getByRole('button', { name: 'Delete' }))
        await waitFor(() => expect(broadcastApi.delete).toHaveBeenCalledWith({ workspace_id: 'ws1', id: 'bc1' }))
        expect(onClose).toHaveBeenCalled()
      })
    }

    it('does not open again by itself once a broadcast that was retried fails again', async () => {
      // A closed popover stays in the page with ant-popover-hidden: it is not destroyed when hidden.
      const confirmClosed = () => {
        const title = screen.queryByText('Delete this broadcast?')
        return !title || !!title.closest('.ant-popover')?.className.includes('ant-popover-hidden')
      }
      const becomes = async (client: QueryClient, status: Broadcast['status']) => {
        ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf({ status, completed_at: undefined }) })
        await client.invalidateQueries({ queryKey: ['broadcast', 'ws1', 'bc1'] })
      }
      ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf({ status: 'failed' }) })
      const { client } = renderDetail()
      await screen.findByText('1,000')
      await openMenu()
      await userEvent.click(await screen.findByText('Delete'))
      await screen.findByText('Delete this broadcast?')
      await becomes(client, 'sending')
      await screen.findByRole('button', { name: /Pause/ })
      expect(confirmClosed()).toBe(true)
      await becomes(client, 'failed')
      await screen.findByRole('button', { name: /Retry/ })
      await new Promise((resolve) => setTimeout(resolve, 50))
      expect(confirmClosed()).toBe(true)
    })

    it('does not offer it on a sent broadcast', async () => {
      renderDetail()
      await screen.findByText('1,000')
      if (screen.queryByRole('button', { name: 'More actions' })) await openMenu()
      expect(screen.queryByText('Delete')).toBeNull()
    })

    it('offers it disabled without write access', async () => {
      ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf({ status: 'cancelled' }) })
      renderDetail({ permissions: { ...allPermissions, broadcasts: { read: true, write: false } } as UserPermissions })
      await screen.findByText('1,000')
      await openMenu()
      expect((await screen.findByText('Delete')).closest('li')).toHaveClass('ant-dropdown-menu-item-disabled')
      await userEvent.click(screen.getByText('Delete'), { pointerEventsCheck: 0 })
      expect(screen.queryByText('Delete this broadcast?')).toBeNull()
    })
  })

  it('refetches the broadcast every 30 seconds while it sends', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf({ status: 'sending', completed_at: undefined }) })
      renderDetail()
      await screen.findByRole('heading', { name: 'November news', level: 1 })
      expect(broadcastApi.get).toHaveBeenCalledTimes(1)
      await vi.advanceTimersByTimeAsync(30_000)
      await waitFor(() => expect(broadcastApi.get).toHaveBeenCalledTimes(2))
    } finally {
      vi.useRealTimers()
    }
  })

  it('reads its numbers once more when it stops sending', async () => {
    ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf({ status: 'sending', completed_at: undefined }) })
    ;(getBroadcastStats as Mock).mockResolvedValue(statsOf({ total_sent: 380 }))
    const { client } = renderDetail()
    expect(await screen.findByText('380')).toBeInTheDocument()
    ;(getBroadcastStats as Mock).mockResolvedValue(statsOf())
    ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf() })
    await client.invalidateQueries({ queryKey: ['broadcast', 'ws1', 'bc1'] })
    expect(await screen.findByText('1,000')).toBeInTheDocument()
    expect(screen.queryByText('380')).toBeNull()
  })

  it('reads a cancelled broadcast until it is over, then its numbers once more', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      const cancelled = (completed_at?: string) => ({ broadcast: broadcastOf({ status: 'cancelled', completed_at }) })
      const queue = { pending: 0, processing: 0, paused: 0, failed_retrying: 0, failed_terminal: 0 }
      // No email waits any more, and the recipients without one are not counted yet.
      ;(broadcastApi.get as Mock).mockResolvedValue(cancelled())
      ;(getBroadcastStats as Mock).mockResolvedValue({ ...statsOf({ total_sent: 960 }), queue: { ...queue, never_written_to: 0 } })
      renderDetail()
      await screen.findByText('960')
      ;(broadcastApi.get as Mock).mockResolvedValue(cancelled('2026-11-02T11:00:00Z'))
      ;(getBroadcastStats as Mock).mockResolvedValue({ ...statsOf({ total_sent: 960 }), queue: { ...queue, never_written_to: 40 } })
      await vi.advanceTimersByTimeAsync(31_000)
      await waitFor(() => expect(screen.getByText('Not sent').closest('button')).toHaveTextContent('40'))
      const reads = (getBroadcastStats as Mock).mock.calls.length
      await vi.advanceTimersByTimeAsync(61_000)
      expect(getBroadcastStats).toHaveBeenCalledTimes(reads)
    } finally {
      vi.useRealTimers()
    }
  })

  it('sees a broadcast sent at once start', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      const due = new Date().toISOString()
      ;(broadcastApi.get as Mock).mockResolvedValue({
        broadcast: broadcastOf({ status: 'scheduled', scheduled_at: due, started_at: undefined, completed_at: undefined })
      })
      renderDetail()
      await screen.findByText('Stats appear once the broadcast starts sending')
      ;(broadcastApi.get as Mock).mockResolvedValue({ broadcast: broadcastOf({ status: 'sending', completed_at: undefined }) })
      await vi.advanceTimersByTimeAsync(6_000)
      expect(await screen.findByRole('button', { name: /Pause/ })).toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })

  it('does not refetch a sent broadcast', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      renderDetail()
      await screen.findByText('1,000')
      await vi.advanceTimersByTimeAsync(31_000)
      expect(broadcastApi.get).toHaveBeenCalledTimes(1)
    } finally {
      vi.useRealTimers()
    }
  })
})
