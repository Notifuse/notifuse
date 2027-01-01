import { describe, expect, it, vi, beforeEach } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { useSyncExternalStore } from 'react'
import type { TransactionalSearch } from '../../components/transactional/transactionalSearch'
import type { NotificationStats } from '../../components/transactional/transactionalStats'
import type { UserPermissions } from '../../services/api/workspace'

const url = vi.hoisted(() => {
  let search: TransactionalSearch = {}
  const listeners = new Set<() => void>()
  return {
    get: () => search,
    set: (next: TransactionalSearch) => {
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
  vi.fn((options: { search?: (previous: TransactionalSearch) => TransactionalSearch }) => {
    if (options.search) url.set(options.search(url.get()))
  })
)

const state = vi.hoisted(() => ({
  list: vi.fn(),
  get: vi.fn(),
  analytics: vi.fn(),
  statsArgs: [] as Record<string, unknown>[],
  stats: new Map<string, NotificationStats>(),
  statsError: false,
  permissions: {} as UserPermissions,
  /** The permissions not answered yet: null with loading, as the real hook returns them. */
  permissionsLoading: false,
  preferFull: vi.fn(),
  smtp: false
}))

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useParams: () => ({ workspaceId: 'ws1' }),
  useSearch: () => useSyncExternalStore(url.subscribe, url.get),
  useNavigate: () => navigate
}))
vi.mock('../../contexts/AuthContext', () => ({
  useAuth: () => ({
    workspaces: [
      {
        id: 'ws1',
        name: 'Acme',
        settings: { timezone: 'UTC', transactional_email_provider_id: 'i1' },
        integrations: [{ id: 'i1', name: 'Mail', type: 'email', email_provider: { kind: state.smtp ? 'smtp' : 'ses', senders: [] } }]
      }
    ]
  }),
  useWorkspacePermissions: () => ({
    permissions: state.permissionsLoading ? null : state.permissions,
    loading: state.permissionsLoading
  })
}))
vi.mock('../consoleMode', () => ({
  useConsoleMode: () => ({ mode: 'mobile', phone: true, preferFull: state.preferFull, preferAuto: vi.fn() }),
  consoleModeStore: () => ({ getSnapshot: () => ({ mode: 'mobile', phone: true }) })
}))
vi.mock('../MobileDesktopOnly', () => ({
  MobileDesktopOnly: ({ onFullConsole }: { onFullConsole: () => void }) => (
    <button type="button" onClick={onFullConsole}>
      desktop only
    </button>
  )
}))
vi.mock('../readApi', () => ({
  listTransactionalNotifications: (...args: unknown[]) => state.list(...args),
  getTransactionalNotification: (...args: unknown[]) => state.get(...args),
  isNotFound: (error: unknown) => (error as { status?: number } | undefined)?.status === 404
}))
vi.mock('../../components/transactional/useTransactionalStats', () => ({
  useCurrentStats: (args: Record<string, unknown>) => {
    state.statsArgs.push(args)
    return {
      data: args.enabled && !state.statsError ? { period: args.period, stats: state.stats } : undefined,
      isLoading: false,
      isError: state.statsError
    }
  }
}))
vi.mock('../../components/transactional/transactionalClient', () => ({
  transactionalAnalytics: { query: (...args: unknown[]) => state.analytics(...args) },
  useMinuteTick: () => 0
}))

import { MobileTransactionalPage } from './MobileTransactionalPage'

const notification = (id: string, name: string) => ({
  id,
  name,
  description: '',
  channels: {},
  tracking_settings: {},
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z'
})

const stats = (overrides: Partial<NotificationStats> = {}): NotificationStats => ({
  sent: 1284,
  delivered: 1276,
  failed: 0,
  bounced: 8,
  opened: 800,
  opensTracked: 1270,
  clicked: 230,
  clicksTracked: 1270,
  ...overrides
})

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MobileTransactionalPage />
    </QueryClientProvider>
  )
}

const lastStatsArgs = () => state.statsArgs.at(-1)!

beforeEach(() => {
  state.permissionsLoading = false
  url.set({})
  navigate.mockClear()
  state.list.mockReset()
  state.list.mockResolvedValue({
    notifications: [notification('order_shipped', 'Order shipped'), notification('invoice_ready', 'Invoice ready')],
    total: 2
  })
  state.get.mockReset()
  state.get.mockResolvedValue({ notification: notification('order_shipped', 'Order shipped') })
  state.analytics.mockReset()
  state.analytics.mockResolvedValue({
    data: [
      { created_at_day: '2026-11-30T00:00:00Z', count_sent: 168, count_delivered: 167, count_bounced: 1, count_failed: 0 },
      { created_at_day: '2026-12-01T00:00:00Z', count_sent: 231, count_delivered: 230, count_bounced: 1, count_failed: 0 }
    ]
  })
  state.statsArgs = []
  state.stats = new Map([
    ['order_shipped', stats()],
    ['invoice_ready', stats({ sent: 96, delivered: 88, failed: 8 })]
  ])
  state.statsError = false
  state.permissions = {
    transactional: { read: true, write: false },
    message_history: { read: true, write: false }
  } as UserPermissions
  state.preferFull.mockReset()
  state.smtp = false
})

describe('MobileTransactionalPage, the list', () => {
  it('lists the notifications with their sends, delivery and open rate over 30 days', async () => {
    renderPage()
    expect(screen.getByRole('heading', { level: 1, name: 'Transactional' })).toBeInTheDocument()
    const shipped = await screen.findByRole('button', { name: /Order shipped/ })
    expect(shipped).toHaveTextContent('order_shipped')
    expect(shipped).toHaveTextContent('Sends1,284')
    expect(shipped).toHaveTextContent('Delivered99.4%')
    expect(shipped).toHaveTextContent('Open rate63.0%')
    expect(lastStatsArgs()).toMatchObject({ workspaceId: 'ws1', period: '30d', ids: ['invoice_ready', 'order_shipped'] })
  })

  it('puts the failures in place of the open rate when there are some', async () => {
    renderPage()
    const invoice = await screen.findByRole('button', { name: /Invoice ready/ })
    expect(invoice).toHaveTextContent('Failed8')
    expect(invoice).not.toHaveTextContent('Open rate')
  })

  it('switches the period in the URL the desktop reads', async () => {
    renderPage()
    await screen.findByRole('button', { name: /Order shipped/ })
    fireEvent.click(within(screen.getByRole('group', { name: 'Period' })).getByRole('button', { name: '7 days' }))
    expect(url.get().period).toBe('7d')
    expect(lastStatsArgs()).toMatchObject({ period: '7d' })
    fireEvent.click(within(screen.getByRole('group', { name: 'Period' })).getByRole('button', { name: '30 days' }))
    expect(url.get().period).toBeUndefined()
  })

  it('shows no figures without message_history.read', async () => {
    state.permissions = { transactional: { read: true, write: false } } as UserPermissions
    renderPage()
    const shipped = await screen.findByRole('button', { name: /Order shipped/ })
    expect(shipped).not.toHaveTextContent('Sends')
    expect(lastStatsArgs().enabled).toBe(false)
  })

  it('reads the deliveries an SMTP server reported', async () => {
    state.smtp = true
    renderPage()
    expect(await screen.findByRole('button', { name: /Order shipped/ })).toHaveTextContent('Delivered99.4%')
  })

  it('reads no delivery from an SMTP server that reported none', async () => {
    state.smtp = true
    state.stats = new Map([['order_shipped', stats({ delivered: 0, bounced: 0 })]])
    renderPage()
    const shipped = await screen.findByRole('button', { name: /Order shipped/ })
    expect(shipped).toHaveTextContent('Delivered—')
  })

  it('says the workspace has no notification yet, and offers Retry on failure', async () => {
    state.list.mockResolvedValueOnce({ notifications: [], total: 0 })
    const { unmount } = renderPage()
    expect(await screen.findByText('No transactional notifications yet')).toBeInTheDocument()
    unmount()
    state.list.mockRejectedValueOnce(new Error('down'))
    renderPage()
    expect(await screen.findByText("Couldn't load the notifications")).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByRole('button', { name: /Order shipped/ })).toBeInTheDocument()
  })

  it('waits for the permissions before saying there is no access, and reads nothing meanwhile', () => {
    state.permissionsLoading = true
    renderPage()
    expect(screen.getByTestId('mobile-permissions-loading')).toHaveAttribute('aria-busy', 'true')
    expect(screen.queryByText("You don't have access to transactional notifications")).not.toBeInTheDocument()
    expect(state.list).not.toHaveBeenCalled()
  })

  it('reads nothing without transactional.read and says so', () => {
    state.permissions = { message_history: { read: true, write: false } } as UserPermissions
    renderPage()
    expect(screen.getByText("You don't have access to transactional notifications")).toBeInTheDocument()
    expect(state.list).not.toHaveBeenCalled()
  })

  it('shows the notice for a new notification, which is written on a computer', () => {
    url.set({ new: true })
    renderPage()
    fireEvent.click(screen.getByRole('button', { name: 'desktop only' }))
    expect(state.preferFull).toHaveBeenCalled()
  })
})

describe('MobileTransactionalPage, a notification', () => {
  it('opens a notification from the list and goes back', async () => {
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: /Order shipped/ }))
    expect(url.get().notification).toBe('order_shipped')
    fireEvent.click(await screen.findByRole('button', { name: 'Transactional' }))
    expect(url.get().notification).toBeUndefined()
  })

  it('shows its figures and its sends per day, from a deep link', async () => {
    url.set({ notification: 'order_shipped', period: '7d' })
    renderPage()
    expect(await screen.findByRole('heading', { level: 1, name: 'Order shipped' })).toBeInTheDocument()
    expect(state.get).toHaveBeenCalledWith({ workspace_id: 'ws1', id: 'order_shipped' })
    expect(lastStatsArgs()).toMatchObject({ ids: ['order_shipped'], period: '7d' })
    const figures = screen.getByRole('region', { name: 'Key figures' })
    expect(figures).toHaveTextContent('Sends1,284')
    expect(figures).toHaveTextContent('Delivered99.4%')
    expect(figures).toHaveTextContent('Open rate63.0%')
    expect(figures).toHaveTextContent('Click rate18.1%')
    const chart = await screen.findByRole('region', { name: 'Sends per day' })
    await waitFor(() => expect(within(chart).getAllByRole('listitem')).toHaveLength(2))
    expect(chart).toHaveTextContent('Dec 1: 231 sends')
    const query = state.analytics.mock.calls[0][0] as { filters: { values: string[] }[] }
    expect(query.filters[0].values).toEqual(['order_shipped'])
    expect(screen.getByText('API code samples, preview and editing are on a computer.')).toBeInTheDocument()
  })

  it('says a notification that does not exist is not found', async () => {
    url.set({ notification: 'gone' })
    state.get.mockRejectedValue(Object.assign(new Error('gone'), { status: 404 }))
    renderPage()
    expect(await screen.findByText('Notification not found')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Back to Transactional' }))
    expect(url.get().notification).toBeUndefined()
  })

  it('shows no figures nor chart without message_history.read', async () => {
    url.set({ notification: 'order_shipped' })
    state.permissions = { transactional: { read: true, write: false } } as UserPermissions
    renderPage()
    await screen.findByRole('heading', { level: 1, name: 'Order shipped' })
    expect(screen.queryByRole('region', { name: 'Key figures' })).toBeNull()
    expect(screen.queryByRole('region', { name: 'Sends per day' })).toBeNull()
    expect(state.analytics).not.toHaveBeenCalled()
  })
})
