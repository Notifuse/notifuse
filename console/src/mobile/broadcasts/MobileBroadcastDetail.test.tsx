import { describe, expect, it, vi, beforeEach } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { Broadcast, BroadcastStatus, TestResultsResponse } from '../../services/api/broadcast'
import type { MessageHistoryStatusSum } from '../../services/api/messages_history'
import type { Workspace } from '../../services/api/types'
import type { UserPermissions } from '../../services/api/workspace'
import type { BroadcastProgress } from '../../components/broadcasts/broadcastStatus'
import { ApiError } from '../../services/api/errors'

interface DetailData {
  broadcastQuery: { isLoading: boolean; isError: boolean; error: unknown; refetch: () => void }
  broadcast?: Broadcast
  started: boolean
  live: boolean
  refetchInterval: number | false
  stalled: boolean
  statsQuery: { data?: { stats: MessageHistoryStatusSum }; isError: boolean }
  progress?: BroadcastProgress
  abEnabled: boolean
  testResults?: TestResultsResponse
  variationStats: Record<string, MessageHistoryStatusSum>
}

const state = vi.hoisted(() => ({
  data: undefined as unknown as DetailData,
  hookArgs: [] as unknown[],
  linkStats: [] as { url: string; total_clicks: number; unique_clicks: number }[],
  linkCalls: [] as unknown[]
}))

// The real module reads through the API client, which pulls the router and every page.
vi.mock('../../components/broadcasts/detail/useBroadcastDetailData', async () => ({
  isNotFound: (error: unknown) => (error as { status?: number } | null)?.status === 404,
  useBroadcastDetailData: (...args: unknown[]) => {
    state.hookArgs = args
    return state.data
  }
}))
vi.mock('../../services/api/messages_history', () => ({
  getBroadcastLinkStats: (...args: unknown[]) => {
    state.linkCalls.push(args)
    return Promise.resolve({ link_stats: state.linkStats })
  }
}))

import { MobileBroadcastDetail } from './MobileBroadcastDetail'

const workspace = { id: 'ws1', name: 'Acme', settings: { timezone: 'UTC' } } as Workspace
const permissions = {
  broadcasts: { read: true, write: true },
  message_history: { read: true, write: false }
} as UserPermissions

const totals = (overrides: Partial<MessageHistoryStatusSum> = {}): MessageHistoryStatusSum => ({
  total_sent: 420,
  total_delivered: 418,
  total_bounced: 2,
  total_complained: 0,
  total_failed: 0,
  total_expired: 0,
  total_skipped: 0,
  total_cancelled: 0,
  total_opened: 197,
  total_clicked: 38,
  total_unsubscribed: 0,
  total_opens_tracked: 420,
  total_clicks_tracked: 420,
  ...overrides
})

function broadcast(overrides: Partial<Broadcast> = {}): Broadcast {
  return {
    id: 'b1',
    workspace_id: 'ws1',
    name: 'Winter sales',
    status: 'completed',
    ab_phase: 'none',
    commercial: true,
    audience: { list: 'l1', segments: [] },
    test_settings: { enabled: false, sample_percentage: 0, auto_send_winner: false, variations: [] },
    tracking_mode: 'opens_and_clicks',
    started_at: '2026-11-28T09:00:00Z',
    completed_at: '2026-11-28T10:00:00Z',
    created_at: '2026-11-20T09:00:00Z',
    updated_at: '2026-11-28T10:00:00Z',
    ...overrides
  } as Broadcast
}

function data(overrides: Partial<DetailData> = {}): DetailData {
  const b = overrides.broadcast ?? broadcast()
  const started = b.status !== 'draft' && b.status !== 'scheduled'
  return {
    broadcastQuery: { isLoading: false, isError: false, error: null, refetch: vi.fn() },
    broadcast: b,
    started,
    live: false,
    refetchInterval: false,
    stalled: false,
    statsQuery: { data: started ? { stats: totals() } : undefined, isError: false },
    abEnabled: !!b.test_settings?.enabled,
    variationStats: {},
    ...overrides
  }
}

function renderDetail(onBack = vi.fn(), perms: UserPermissions = permissions) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MobileBroadcastDetail workspace={workspace} permissions={perms} broadcastId="b1" onBack={onBack} />
    </QueryClientProvider>
  )
  return onBack
}

const abBroadcast = (ab_phase: Broadcast['ab_phase'], winning?: string) =>
  broadcast({
    status: 'sending',
    ab_phase,
    winning_template: winning,
    test_settings: {
      enabled: true,
      sample_percentage: 10,
      auto_send_winner: false,
      variations: [
        { variation_name: 'variation-a', template_id: 'ta', template: { name: '−30% on everything' } },
        { variation_name: 'variation-b', template_id: 'tb', template: { name: 'The sales begin' } }
      ]
    } as Broadcast['test_settings']
  })

beforeEach(() => {
  state.data = data()
  state.hookArgs = []
  state.linkStats = []
  state.linkCalls = []
})

describe('MobileBroadcastDetail', () => {
  it('reads the broadcast with the desktop detail hook and goes back', async () => {
    const onBack = renderDetail()
    expect(state.hookArgs).toEqual(['ws1', 'b1', true])
    expect(screen.getByRole('heading', { level: 1, name: 'Winter sales' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Broadcasts' }))
    expect(onBack).toHaveBeenCalledTimes(1)
  })

  it('shows the delivered count, the open and click rates and the bounces', () => {
    renderDetail()
    const kpis = screen.getByRole('region', { name: 'Key figures' })
    expect(within(kpis).getByText('Delivered').nextSibling).toHaveTextContent('418')
    expect(within(kpis).getByText('Open rate').nextSibling).toHaveTextContent('46.9%')
    expect(within(kpis).getByText('Click rate').nextSibling).toHaveTextContent('9.0%')
    expect(within(kpis).getByText('Bounces').nextSibling).toHaveTextContent('2')
  })

  it('shows no rate for a broadcast sent without tracking', () => {
    state.data = data({ broadcast: broadcast({ tracking_mode: 'no_tracking' }) })
    renderDetail()
    const kpis = screen.getByRole('region', { name: 'Key figures' })
    expect(within(kpis).getByText('Open rate').nextSibling).toHaveTextContent('—')
    expect(within(kpis).getByText('Click rate').nextSibling).toHaveTextContent('—')
  })

  // Every status of the type, plus an empty and an unknown one: the pill, and whether the figures show.
  const statuses: [string, string, boolean][] = [
    ['draft', 'Draft', false],
    ['scheduled', 'Scheduled', false],
    ['sending', 'Sending', true],
    ['paused', 'Paused', true],
    ['completed', 'Sent', true],
    ['cancelled', 'Cancelled', true],
    ['failed', 'Failed', true],
    ['', '', true],
    ['archived', 'archived', true]
  ]
  it.each(statuses)('a %s broadcast shows its pill and its figures when started', (status, label, figures) => {
    state.data = data({ broadcast: broadcast({ status: status as BroadcastStatus }) })
    renderDetail()
    if (label) expect(screen.getByText(label)).toBeInTheDocument()
    if (figures) {
      expect(screen.getByRole('region', { name: 'Key figures' })).toBeInTheDocument()
    } else {
      expect(screen.queryByRole('region', { name: 'Key figures' })).toBeNull()
      expect(screen.getByText('Stats appear once the broadcast starts sending')).toBeInTheDocument()
    }
    // Read only: the back button is the only one.
    expect(screen.getAllByRole('button').map((button) => button.textContent)).toEqual(['Broadcasts'])
  })

  it('shows the progress while emails wait', () => {
    state.data = data({
      broadcast: broadcast({ status: 'sending', completed_at: undefined }),
      progress: { total: 8640, sent: 3180, notSent: 0, waiting: 5460, failed: 0 }
    })
    renderDetail()
    expect(screen.getByRole('region', { name: 'Progress' })).toBeInTheDocument()
  })

  it('shows no progress once everything is sent', () => {
    renderDetail()
    expect(screen.queryByRole('region', { name: 'Progress' })).toBeNull()
  })

  it('says why it is paused', () => {
    state.data = data({ broadcast: broadcast({ status: 'paused', pause_cause: 'monthly_cap' }) })
    renderDetail()
    expect(screen.getByRole('alert')).toHaveTextContent('reached its monthly cap')
  })

  it('says when no provider can send', () => {
    state.data = data({ broadcast: broadcast({ status: 'sending' }), stalled: true })
    renderDetail()
    expect(screen.getByText(/No email provider can send right now/)).toBeInTheDocument()
  })

  it('shows the figures to no one without the message history right', () => {
    renderDetail(vi.fn(), { broadcasts: { read: true, write: false } } as UserPermissions)
    expect(state.hookArgs).toEqual(['ws1', 'b1', false])
    expect(screen.queryByRole('region', { name: 'Key figures' })).toBeNull()
  })

  it('says when the statistics cannot be loaded', () => {
    state.data = data({ statsQuery: { isError: true } })
    renderDetail()
    expect(screen.getByText("Couldn't load the statistics of this broadcast")).toBeInTheDocument()
  })

  it('shows the variants of a test in progress, without a way to pick a winner', () => {
    const b = abBroadcast('waiting_winner')
    state.data = data({
      broadcast: b,
      variationStats: {
        ta: totals({ total_sent: 210, total_opened: 109, total_clicked: 23, total_opens_tracked: 210, total_clicks_tracked: 210 }),
        tb: totals({ total_sent: 210, total_opened: 88, total_clicked: 15, total_opens_tracked: 210, total_clicks_tracked: 210 })
      }
    })
    renderDetail()
    const variants = screen.getByRole('region', { name: 'Variants' })
    expect(variants).toHaveTextContent('A')
    expect(variants).toHaveTextContent('−30% on everything')
    expect(variants).toHaveTextContent('The sales begin')
    expect(variants).toHaveTextContent('Opens 51.9%')
    expect(variants).toHaveTextContent('Clicks 7.1%')
    expect(within(variants).getByText('The winner is picked from a computer.')).toBeInTheDocument()
    expect(within(variants).queryByRole('button')).toBeNull()
  })

  it('names the winner once picked', () => {
    state.data = data({ broadcast: abBroadcast('sending_winner', 'tb') })
    renderDetail()
    const variants = screen.getByRole('region', { name: 'Variants' })
    const winner = within(variants).getByText('Winner')
    expect(winner.closest('li')).toHaveTextContent('The sales begin')
    expect(within(variants).queryByText('The winner is picked from a computer.')).toBeNull()
  })

  it('shows no variant without a test', () => {
    renderDetail()
    expect(screen.queryByRole('region', { name: 'Variants' })).toBeNull()
  })

  it('lists the most clicked links', async () => {
    state.linkStats = [
      { url: 'https://example.com/sales', total_clicks: 80, unique_clicks: 64 },
      { url: 'https://example.com/coats', total_clicks: 30, unique_clicks: 21 }
    ]
    renderDetail()
    const links = await screen.findByRole('region', { name: 'Clicked links' })
    expect(within(links).getAllByRole('listitem').map((item) => item.textContent)).toEqual([
      'https://example.com/sales64',
      'https://example.com/coats21'
    ])
    expect(state.linkCalls).toEqual([['ws1', 'b1', undefined]])
  })

  it('reads no links for a broadcast sent without tracking', async () => {
    state.data = data({ broadcast: broadcast({ tracking_mode: 'no_tracking' }) })
    renderDetail()
    await waitFor(() => expect(screen.getByRole('region', { name: 'Key figures' })).toBeInTheDocument())
    expect(state.linkCalls).toEqual([])
  })

  it.each(['draft', 'scheduled'] as const)('reads no links for a %s broadcast, not started', async (status) => {
    state.data = data({ broadcast: broadcast({ status }) })
    renderDetail()
    await waitFor(() => expect(screen.getByText(/Stats appear once/)).toBeInTheDocument())
    expect(state.linkCalls).toEqual([])
  })

  it('says when the broadcast does not exist', async () => {
    state.data = data({
      broadcast: undefined,
      broadcastQuery: { isLoading: false, isError: true, error: new ApiError('not found', 404), refetch: vi.fn() }
    })
    const onBack = renderDetail()
    expect(screen.getByText('Broadcast not found')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Back to broadcasts' }))
    expect(onBack).toHaveBeenCalled()
  })

  it('offers to retry when the broadcast cannot be loaded', async () => {
    const refetch = vi.fn()
    state.data = data({
      broadcast: undefined,
      broadcastQuery: { isLoading: false, isError: true, error: new Error('down'), refetch }
    })
    renderDetail()
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(refetch).toHaveBeenCalled()
  })

  it('shows a skeleton while the broadcast loads', () => {
    state.data = data({ broadcast: undefined, broadcastQuery: { isLoading: true, isError: false, error: null, refetch: vi.fn() } })
    renderDetail()
    expect(screen.getByTestId('mobile-broadcast-loading')).toHaveAttribute('aria-busy', 'true')
  })
})
