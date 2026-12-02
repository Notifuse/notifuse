import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useSyncExternalStore } from 'react'
import type { Broadcast, BroadcastStatus } from '../../services/api/broadcast'
import type { BroadcastsSearch } from '../../router'
import type { PageStats } from '../../components/broadcasts/useBroadcastPageStats'
import type { BroadcastRowStats } from '../../components/broadcasts/broadcastAnalytics'

// The URL is a small store: navigate applies its search function and the page re-renders.
const url = vi.hoisted(() => {
  let search: BroadcastsSearch = {}
  const listeners = new Set<() => void>()
  return {
    get: () => search,
    set: (next: BroadcastsSearch) => {
      search = next
      listeners.forEach((listener) => listener())
    },
    subscribe: (listener: () => void) => {
      listeners.add(listener)
      return () => listeners.delete(listener)
    }
  }
})

const navigate = vi.hoisted(() =>
  vi.fn((options: { search?: (previous: BroadcastsSearch) => BroadcastsSearch }) => {
    if (options.search) url.set(options.search(url.get()))
  })
)

const state = vi.hoisted(() => ({
  rows: [] as Broadcast[],
  counts: undefined as Partial<Record<BroadcastStatus, number>> | undefined,
  total: 0,
  isLoading: false,
  isError: false,
  hasNextPage: false,
  listArgs: [] as Record<string, unknown>[],
  fetchNextPage: vi.fn(),
  refetch: vi.fn(),
  pageStats: undefined as unknown as PageStats,
  pageStatsArgs: undefined as Record<string, unknown> | undefined,
  preferFull: vi.fn()
}))

// The API client imports the app's router, which needs the real exports.
vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useParams: () => ({ workspaceId: 'ws1' }),
  useSearch: () => useSyncExternalStore(url.subscribe, url.get),
  useNavigate: () => navigate
}))
vi.mock('../../contexts/AuthContext', () => ({
  useAuth: () => ({ workspaces: [{ id: 'ws1', name: 'Acme', settings: { timezone: 'UTC' } }] }),
  useWorkspacePermissions: () => ({
    permissions: { broadcasts: { read: true, write: true }, message_history: { read: true, write: false } },
    loading: false
  })
}))
vi.mock('../consoleMode', () => ({
  useConsoleMode: () => ({ mode: 'mobile', phone: true, preferFull: state.preferFull, preferAuto: vi.fn() }),
  // Read when the router's layouts load.
  consoleModeStore: () => ({ getSnapshot: () => ({ mode: 'mobile', phone: true }) })
}))
vi.mock('../MobileDesktopOnly', () => ({
  MobileDesktopOnly: ({ onFullConsole }: { onFullConsole: () => void }) => (
    <button type="button" onClick={onFullConsole}>
      desktop only
    </button>
  )
}))
vi.mock('../broadcasts/MobileBroadcastDetail', () => ({
  MobileBroadcastDetail: ({ broadcastId, onBack }: { broadcastId: string; onBack: () => void }) => (
    <div data-testid="detail">
      {broadcastId}
      <button type="button" onClick={onBack}>
        back
      </button>
    </div>
  )
}))
vi.mock('../../components/broadcasts/useBroadcastsList', () => ({
  PAGE_SIZE: 25,
  groupCount: (counts: Partial<Record<string, number>> | undefined, statuses: string[] | undefined) => {
    if (!counts) return undefined
    const keys = statuses ?? Object.keys(counts)
    return keys.reduce((sum, status) => sum + (counts[status] ?? 0), 0)
  },
  useBroadcastsList: (args: Record<string, unknown>) => {
    state.listArgs.push(args)
    return {
      rows: state.rows,
      statusCounts: state.counts,
      total: state.total,
      isLoading: state.isLoading,
      isError: state.isError,
      isSuccess: !state.isLoading && !state.isError,
      data: state.isError ? undefined : { pages: [] },
      hasNextPage: state.hasNextPage,
      isFetchingNextPage: false,
      fetchNextPage: state.fetchNextPage,
      refetch: state.refetch
    }
  }
}))
vi.mock('../../components/broadcasts/useBroadcastPageStats', () => ({
  useBroadcastPageStats: (args: Record<string, unknown>) => {
    state.pageStatsArgs = args
    return state.pageStats
  }
}))

import { MobileBroadcastsPage } from './MobileBroadcastsPage'

const emptyStats = (): PageStats => ({
  stats: new Map(),
  statsLoading: false,
  statsError: false,
  verdicts: new Map(),
  progress: new Map(),
  tasks: new Map(),
  visits: new Map(),
  visitsLoading: false,
  visitsError: false,
  verdictLive: false
})

const rowStats = (overrides: Partial<BroadcastRowStats> = {}): BroadcastRowStats => ({
  sent: 1000,
  failed: 0,
  opened: 440,
  opensTracked: 1000,
  clicked: 50,
  clicksTracked: 1000,
  unsubscribed: 0,
  bounced: 0,
  ...overrides
})

function broadcast(overrides: Partial<Broadcast> = {}): Broadcast {
  return {
    id: 'b1',
    workspace_id: 'ws1',
    name: 'Black Friday',
    status: 'processed',
    audience: { list: 'l1', segments: [], exclude_unsubscribed: true },
    schedule: { is_scheduled: false },
    test_settings: { enabled: false, sample_percentage: 0, auto_send_winner: false, variations: [] },
    tracking_mode: 'opens_and_clicks',
    started_at: '2026-11-28T09:00:00Z',
    completed_at: '2026-11-28T10:00:00Z',
    created_at: '2026-11-20T09:00:00Z',
    updated_at: '2026-11-28T10:00:00Z',
    ...overrides
  } as Broadcast
}

beforeEach(() => {
  url.set({})
  navigate.mockClear()
  state.rows = [broadcast()]
  state.counts = { processed: 1 }
  state.total = 1
  state.isLoading = false
  state.isError = false
  state.hasNextPage = false
  state.listArgs = []
  state.fetchNextPage.mockReset()
  state.refetch.mockReset()
  state.pageStats = emptyStats()
  state.pageStatsArgs = undefined
  state.preferFull.mockReset()
})

afterEach(() => {
  vi.useRealTimers()
})

const card = (name: string) => screen.getByRole('button', { name: new RegExp(name) })

describe('MobileBroadcastsPage, the list', () => {
  it('lists the broadcasts with their status, date, recipients and open rate', () => {
    state.pageStats.stats.set('b1', rowStats())
    render(<MobileBroadcastsPage />)
    expect(screen.getByRole('heading', { level: 1, name: 'Broadcasts' })).toBeInTheDocument()
    const row = card('Black Friday')
    expect(within(row).getByText('Sent')).toBeInTheDocument()
    expect(row).toHaveTextContent('Nov 28, 2026')
    expect(row).toHaveTextContent('1,000 recipients')
    expect(row).toHaveTextContent('Open rate 44.0%')
  })

  it('reads no website visits, which the phone does not show', () => {
    render(<MobileBroadcastsPage />)
    expect(state.pageStatsArgs?.canReadWeb).toBe(false)
    expect(state.pageStatsArgs?.canReadHistory).toBe(true)
  })

  const statuses: [string | undefined, string][] = [
    ['draft', 'Draft'],
    ['scheduled', 'Scheduled'],
    ['processing', 'Sending'],
    ['paused', 'Paused'],
    ['processed', 'Sent'],
    ['cancelled', 'Cancelled'],
    ['failed', 'Failed'],
    ['testing', 'Testing'],
    ['test_completed', 'Pick a winner'],
    ['winner_selected', 'Sending'],
    ['', ''],
    ['archived', 'archived']
  ]
  it.each(statuses)('shows the pill of a %s broadcast', (status, label) => {
    state.rows = [broadcast({ status: status as BroadcastStatus })]
    render(<MobileBroadcastsPage />)
    const row = card('Black Friday')
    if (label) expect(within(row).getByText(label)).toBeInTheDocument()
    // Nothing on a card writes: it only opens the detail.
    expect(within(row).queryByRole('button')).toBeNull()
  })

  it('says when a draft was last edited and when a scheduled broadcast leaves', () => {
    state.rows = [
      broadcast({ id: 'd', name: 'Gift ideas', status: 'draft', updated_at: new Date().toISOString() }),
      broadcast({
        id: 's',
        name: 'December letter',
        status: 'scheduled',
        schedule: {
          is_scheduled: true,
          scheduled_date: '2026-12-08',
          scheduled_time: '10:30',
          timezone: 'UTC',
          use_recipient_timezone: false
        }
      })
    ]
    render(<MobileBroadcastsPage />)
    expect(card('Gift ideas')).toHaveTextContent(/Edited/)
    expect(card('December letter')).toHaveTextContent('Dec 8, 2026')
    expect(card('December letter')).toHaveTextContent('10:30')
  })

  it('shows how many were sent while a broadcast sends', () => {
    state.rows = [broadcast({ status: 'processed', completed_at: undefined })]
    state.pageStats.verdicts.set('b1', { kind: 'sending', remaining: 5460 })
    state.pageStats.progress.set('b1', {
      remaining: 5460,
      processed: 3180,
      enqueuedCount: 8640,
      sentCount: 3180,
      failedCount: 0,
      inFlight: 5460
    })
    state.pageStats.tasks.set('b1', {
      state: { send_broadcast: { enqueued_count: 8640 } }
    } as never)
    render(<MobileBroadcastsPage />)
    expect(card('Black Friday')).toHaveTextContent('3,180 of 8,640 sent')
  })

  it('opens the detail through the same parameter as the desktop', async () => {
    render(<MobileBroadcastsPage />)
    await userEvent.click(card('Black Friday'))
    expect(url.get()).toEqual({ broadcast: 'b1' })
    expect(screen.getByTestId('detail')).toHaveTextContent('b1')
    await userEvent.click(screen.getByRole('button', { name: 'back' }))
    expect(url.get()).toEqual({ broadcast: undefined })
  })

  it('opens a draft in the detail too: nothing is composed on a phone', async () => {
    state.rows = [broadcast({ status: 'draft' })]
    render(<MobileBroadcastsPage />)
    await userEvent.click(card('Black Friday'))
    expect(url.get()).toEqual({ broadcast: 'b1' })
  })

  it('filters by status through the same parameter as the desktop', async () => {
    state.counts = { processed: 3, draft: 1, scheduled: 2 }
    render(<MobileBroadcastsPage />)
    const group = screen.getByRole('group', { name: 'Status' })
    expect(within(group).getByRole('button', { name: /^All/ })).toHaveAttribute('aria-pressed', 'true')
    await userEvent.click(within(group).getByRole('button', { name: /^Sent/ }))
    expect(url.get()).toEqual({ status: 'sent' })
    expect(state.listArgs.at(-1)).toMatchObject({ statusGroup: 'sent' })
    await userEvent.click(within(group).getByRole('button', { name: /^All/ }))
    expect(url.get()).toEqual({ status: undefined })
  })

  it('offers Failed and Cancelled only when there are some, or when chosen', () => {
    render(<MobileBroadcastsPage />)
    const group = () => screen.getByRole('group', { name: 'Status' })
    expect(within(group()).queryByRole('button', { name: /^Failed/ })).toBeNull()
    expect(within(group()).queryByRole('button', { name: /^Cancelled/ })).toBeNull()
    act(() => url.set({ status: 'cancelled' }))
    expect(within(group()).getByRole('button', { name: /^Cancelled/ })).toHaveAttribute('aria-pressed', 'true')
  })

  it('drops a status the URL names but the screen does not know', () => {
    url.set({ status: 'bogus', q: 'x' })
    render(<MobileBroadcastsPage />)
    expect(url.get()).toEqual({ status: undefined, q: 'x' })
  })

  it('searches by name through the same parameter as the desktop, after a pause', () => {
    vi.useFakeTimers()
    render(<MobileBroadcastsPage />)
    fireEvent.change(screen.getByRole('searchbox', { name: 'Search by name' }), { target: { value: ' black ' } })
    expect(url.get()).toEqual({})
    act(() => vi.advanceTimersByTime(300))
    expect(url.get()).toEqual({ q: 'black' })
    expect(state.listArgs.at(-1)).toMatchObject({ q: 'black' })
  })

  it('fills the search box from a link', () => {
    url.set({ q: 'winter' })
    render(<MobileBroadcastsPage />)
    expect(screen.getByRole('searchbox', { name: 'Search by name' })).toHaveValue('winter')
  })

  it('says when nothing matches and clears the filters', async () => {
    url.set({ status: 'sent', q: 'nothing' })
    state.rows = []
    state.total = 0
    render(<MobileBroadcastsPage />)
    expect(screen.getByText('No broadcasts match')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Clear filters' }))
    expect(url.get()).toEqual({ status: undefined, q: undefined })
  })

  it('says when the workspace has no broadcast yet, with nothing to create', () => {
    state.rows = []
    state.counts = {}
    state.total = 0
    render(<MobileBroadcastsPage />)
    expect(screen.getByText('No broadcasts yet')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /new broadcast/i })).toBeNull()
    expect(screen.queryByRole('group', { name: 'Status' })).toBeNull()
  })

  it('offers to retry when the list fails', async () => {
    state.isError = true
    state.rows = []
    render(<MobileBroadcastsPage />)
    expect(screen.getByText("Couldn't load the broadcasts")).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(state.refetch).toHaveBeenCalled()
  })

  it('shows a skeleton while the list loads', () => {
    state.isLoading = true
    state.rows = []
    render(<MobileBroadcastsPage />)
    expect(screen.getByTestId('mobile-broadcasts-loading')).toHaveAttribute('aria-busy', 'true')
  })

  it('loads the next page', async () => {
    state.hasNextPage = true
    state.total = 40
    render(<MobileBroadcastsPage />)
    await userEvent.click(screen.getByRole('button', { name: 'Load 25 more' }))
    expect(state.fetchNextPage).toHaveBeenCalled()
  })
})

describe('MobileBroadcastsPage, the composer', () => {
  it.each(['new', 'b1'])('shows the desktop-only notice for compose=%s', async (compose) => {
    url.set({ compose, broadcast: 'b1' })
    render(<MobileBroadcastsPage />)
    expect(screen.queryByTestId('detail')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'desktop only' }))
    expect(state.preferFull).toHaveBeenCalledTimes(1)
  })
})
