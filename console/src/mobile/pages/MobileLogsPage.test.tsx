import { describe, expect, it, vi, beforeEach } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { useSyncExternalStore } from 'react'
import type { MessageHistory } from '../../services/api/messages_history'
import type { UserPermissions } from '../../services/api/workspace'

type Search = Record<string, unknown>

// Today in UTC, the workspace's timezone: the rows name the time alone for today.
const TODAY = new Date().toISOString().slice(0, 10)

// The URL is a small store: navigate applies its search (an object or a function) and the page re-renders.
const url = vi.hoisted(() => {
  let search: Search = {}
  const listeners = new Set<() => void>()
  return {
    get: () => search,
    set: (next: Search) => {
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
  vi.fn((options: { search?: Search | ((previous: Search) => Search) }) => {
    if (typeof options.search === 'function') url.set(options.search(url.get()))
    else if (options.search) url.set(options.search)
  })
)

const state = vi.hoisted(() => ({
  listMessages: vi.fn(),
  listBroadcasts: vi.fn(),
  listAutomations: vi.fn(),
  permissions: {} as UserPermissions,
  /** The permissions not answered yet: null with loading, as the real hook returns them. */
  permissionsLoading: false,
  preferFull: vi.fn()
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
        settings: { timezone: 'UTC', marketing_email_provider_id: 'i1', transactional_email_provider_id: 'i2' },
        integrations: [
          { id: 'i1', name: 'Amazon SES', type: 'email', email_provider: { kind: 'ses', senders: [] } },
          { id: 'i2', name: 'Postmark', type: 'email', email_provider: { kind: 'postmark', senders: [] } }
        ]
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
  listMessages: (...args: unknown[]) => state.listMessages(...args),
  listBroadcasts: (...args: unknown[]) => state.listBroadcasts(...args),
  listAutomations: (...args: unknown[]) => state.listAutomations(...args),
  isNotFound: (error: unknown) => (error as { status?: number } | undefined)?.status === 404
}))

import { MobileLogsPage } from './MobileLogsPage'
import { messageStatusLabel } from '../logs/messageStatusLabel'

const message = (overrides: Partial<MessageHistory> = {}): MessageHistory => ({
  id: 'm1',
  contact_email: 'claire.martin@example.com',
  broadcast_id: 'b1',
  template_id: 't1',
  template_version: 1,
  channel: 'email',
  message_data: { data: {} },
  sent_at: `${TODAY}T09:12:01Z`,
  created_at: `${TODAY}T09:11:58Z`,
  updated_at: `${TODAY}T09:12:03Z`,
  ...overrides
})

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MobileLogsPage />
    </QueryClientProvider>
  )
}

const lastListParams = () => state.listMessages.mock.calls.at(-1)![1] as Record<string, unknown>

beforeEach(() => {
  state.permissionsLoading = false
  vi.useRealTimers()
  url.set({})
  navigate.mockClear()
  state.listMessages.mockReset()
  state.listMessages.mockResolvedValue({
    messages: [
      message({ bounced_at: `${TODAY}T09:12:03Z`, status_info: '550 5.1.1 The email account does not exist.' }),
      message({ id: 'm2', contact_email: 'lucas@example.com', broadcast_id: undefined, automation_id: 'a1', opened_at: `${TODAY}T09:20:00Z` })
    ],
    has_more: false
  })
  state.listBroadcasts.mockReset()
  state.listBroadcasts.mockResolvedValue({ broadcasts: [{ id: 'b1', name: 'Winter sale' }], total_count: 1 })
  state.listAutomations.mockReset()
  state.listAutomations.mockResolvedValue({ automations: [{ id: 'a1', name: 'Welcome' }] })
  state.permissions = {
    message_history: { read: true, write: false },
    broadcasts: { read: true, write: false },
    automations: { read: true, write: false }
  } as UserPermissions
  state.preferFull.mockReset()
})

describe('messageStatusLabel', () => {
  // Every event a message can hold, the most advanced first, and none (Sent).
  it.each([
    [{ failed_at: 'x', delivered_at: 'x' }, 'Failed'],
    [{ complained_at: 'x', clicked_at: 'x' }, 'Complaint'],
    [{ bounced_at: 'x' }, 'Bounced'],
    [{ unsubscribed_at: 'x', opened_at: 'x' }, 'Unsubscribed'],
    [{ clicked_at: 'x', opened_at: 'x' }, 'Clicked'],
    [{ opened_at: 'x' }, 'Opened'],
    [{ delivered_at: 'x' }, 'Delivered'],
    [{}, 'Sent'],
    [{ delivered_at: '' }, 'Sent']
  ])('names %o %s', (events, label) => {
    const { i18n } = { i18n: { _: (descriptor: { message?: string }) => descriptor.message ?? '' } }
    expect(messageStatusLabel(events, i18n as never).label).toBe(label)
  })
})

describe('MobileLogsPage, the messages', () => {
  it('lists the messages of the last 24 hours with their status, origin, name and time', async () => {
    renderPage()
    expect(screen.getByRole('heading', { level: 1, name: 'Logs' })).toBeInTheDocument()
    const claire = await screen.findByRole('button', { name: /claire\.martin@example\.com/ })
    expect(within(claire).getByText('Bounced')).toBeInTheDocument()
    await waitFor(() => expect(claire).toHaveTextContent('Newsletter · Winter sale · 09:11'))
    const lucas = screen.getByRole('button', { name: /lucas@example\.com/ })
    expect(within(lucas).getByText('Opened')).toBeInTheDocument()
    await waitFor(() => expect(lucas).toHaveTextContent('Automation · Welcome'))
    expect(screen.getByRole('combobox', { name: 'Period' })).toHaveValue('24h')
    const params = lastListParams()
    expect(params.limit).toBe(50)
    expect(Date.now() - Date.parse(params.created_after as string)).toBeLessThan(25 * 3600 * 1000)
    expect(screen.getByText('Webhooks and the audit log are on a computer.')).toBeInTheDocument()
  })

  it('names what sent a message only with the right to read it', async () => {
    state.permissions = { message_history: { read: true, write: false } } as UserPermissions
    renderPage()
    const claire = await screen.findByRole('button', { name: /claire\.martin@example\.com/ })
    expect(claire).toHaveTextContent('Newsletter · 09:11')
    expect(state.listBroadcasts).not.toHaveBeenCalled()
    expect(state.listAutomations).not.toHaveBeenCalled()
  })

  it('keeps the messages when the broadcasts and automations answer null, as for none', async () => {
    state.listBroadcasts.mockResolvedValue({ broadcasts: null, total_count: 0 })
    state.listAutomations.mockResolvedValue({ automations: null })
    renderPage()
    const claire = await screen.findByRole('button', { name: /claire\.martin@example\.com/ })
    await waitFor(() => expect(state.listAutomations).toHaveBeenCalled())
    await waitFor(() => expect(state.listBroadcasts).toHaveBeenCalled())
    // Settled: both answered null, and the rows still read without a name.
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(screen.getByRole('button', { name: /claire\.martin@example\.com/ })).toHaveTextContent('Newsletter · 09:11')
    expect(screen.getByRole('button', { name: /lucas@example\.com/ })).toHaveTextContent('Automation')
    expect(claire).toBeInTheDocument()
  })

  it('writes the period in the URL the desktop reads', async () => {
    renderPage()
    fireEvent.change(screen.getByRole('combobox', { name: 'Period' }), { target: { value: '7d' } })
    expect(url.get()).toMatchObject({ tab: 'messages', period: '7d' })
    await waitFor(() =>
      expect(Date.now() - Date.parse(lastListParams().created_after as string)).toBeGreaterThan(6 * 24 * 3600 * 1000)
    )
  })

  it('opens a desktop link on its whole history when it names what sent the messages', async () => {
    url.set({ broadcast_id: 'b1' })
    renderPage()
    await screen.findByRole('button', { name: /claire\.martin@example\.com/ })
    expect(screen.getByRole('combobox', { name: 'Period' })).toHaveValue('all')
    expect(lastListParams()).toMatchObject({ broadcast_id: 'b1' })
    expect(lastListParams().created_after).toBeUndefined()
  })

  it('filters by state with the flags the desktop counters write', async () => {
    renderPage()
    const states = screen.getByRole('group', { name: 'State' })
    fireEvent.click(within(states).getByRole('button', { name: 'Bounced' }))
    expect(url.get()).toMatchObject({ is_bounced: true })
    await waitFor(() => expect(lastListParams()).toMatchObject({ is_bounced: true }))
    expect(within(states).getByRole('button', { name: 'Bounced' })).toHaveAttribute('aria-pressed', 'true')
    fireEvent.click(within(states).getByRole('button', { name: 'All' }))
    expect(url.get().is_bounced).toBeUndefined()
  })

  it('presses no state for a combination the chips cannot show', () => {
    url.set({ is_bounced: true, is_opened: true })
    renderPage()
    const states = screen.getByRole('group', { name: 'State' })
    for (const chip of within(states).getAllByRole('button')) expect(chip).toHaveAttribute('aria-pressed', 'false')
  })

  it('searches a recipient once the address is whole', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    renderPage()
    const box = screen.getByRole('searchbox', { name: 'Search a recipient' })
    fireEvent.change(box, { target: { value: 'claire.martin' } })
    act(() => vi.advanceTimersByTime(300))
    expect(url.get().contact_email).toBeUndefined()
    expect(screen.getByText('Type the whole email address')).toBeInTheDocument()
    fireEvent.change(box, { target: { value: 'claire.martin@example.com' } })
    act(() => vi.advanceTimersByTime(300))
    expect(url.get()).toMatchObject({ contact_email: 'claire.martin@example.com' })
    vi.useRealTimers()
  })

  it('keeps the filters it does not show, says so, and clears them', async () => {
    url.set({ channel: 'email', origin: 'broadcast', period: '7d' })
    renderPage()
    await waitFor(() => expect(lastListParams()).toMatchObject({ channel: 'email', origin: 'broadcast' }))
    const chip = screen.getByRole('group', { name: 'Filters' })
    expect(chip).toHaveTextContent('2 filters from the link')
    fireEvent.click(within(chip).getByRole('button', { name: 'Clear filters' }))
    expect(url.get()).toEqual({ tab: 'messages', period: '7d' })
  })

  it('loads more messages', async () => {
    state.listMessages.mockResolvedValueOnce({ messages: [message()], has_more: true, next_cursor: 'c2' })
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: 'Load more' }))
    await waitFor(() => expect(lastListParams()).toMatchObject({ cursor: 'c2' }))
  })

  it('says nothing was sent in the period, and offers Retry on failure', async () => {
    state.listMessages.mockResolvedValueOnce({ messages: [], has_more: false })
    const { unmount } = renderPage()
    expect(await screen.findByText('No messages in this period')).toBeInTheDocument()
    unmount()
    state.listMessages.mockRejectedValueOnce(new Error('down'))
    renderPage()
    expect(await screen.findByText("Couldn't load the messages")).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByRole('button', { name: /claire\.martin@example\.com/ })).toBeInTheDocument()
  })

  it('shows the notice for the other tabs', () => {
    url.set({ tab: 'audit' })
    renderPage()
    fireEvent.click(screen.getByRole('button', { name: 'desktop only' }))
    expect(state.preferFull).toHaveBeenCalled()
    expect(state.listMessages).not.toHaveBeenCalled()
  })

  it('waits for the permissions before saying there is no access, and reads nothing meanwhile', () => {
    state.permissionsLoading = true
    renderPage()
    expect(screen.getByTestId('mobile-permissions-loading')).toHaveAttribute('aria-busy', 'true')
    expect(screen.queryByText("You don't have access to the message logs")).not.toBeInTheDocument()
    expect(state.listMessages).not.toHaveBeenCalled()
  })

  it('reads nothing without message_history.read and says so', () => {
    state.permissions = {} as UserPermissions
    renderPage()
    expect(screen.getByText("You don't have access to the message logs")).toBeInTheDocument()
    expect(state.listMessages).not.toHaveBeenCalled()
  })
})

describe('MobileLogsPage, a message', () => {
  it('opens a message from the list and goes back', async () => {
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: /claire\.martin@example\.com/ }))
    expect(url.get()).toMatchObject({ message: 'm1' })
    fireEvent.click(await screen.findByRole('button', { name: 'Messages' }))
    expect(url.get().message).toBeUndefined()
  })

  it('shows its status, recipient, error, history and details', async () => {
    url.set({ message: 'm1' })
    state.listMessages.mockResolvedValue({
      messages: [message({ bounced_at: `${TODAY}T09:12:03Z`, status_info: '550 5.1.1 The email account does not exist.' })],
      has_more: false
    })
    renderPage()
    expect(await screen.findByRole('heading', { level: 1, name: 'Winter sale' })).toBeInTheDocument()
    expect(state.listMessages).toHaveBeenCalledWith('ws1', { id: 'm1', limit: 1 })
    expect(screen.getByText('To claire.martin@example.com · Newsletter')).toBeInTheDocument()
    expect(screen.getByText('550 5.1.1 The email account does not exist.')).toBeInTheDocument()
    const history = screen.getByRole('list', { name: 'Events' })
    const events = within(history).getAllByRole('listitem').map((item) => item.textContent)
    expect(events).toEqual(['Created09:11:58', 'Sent09:12:01', 'Bounced09:12:03'])
    const details = screen.getByRole('region', { name: 'Details' })
    expect(details).toHaveTextContent('ProviderAmazon SES')
    expect(details).toHaveTextContent('IDm1')
  })

  it('names the transactional provider for a notification', async () => {
    url.set({ message: 'm1' })
    state.listMessages.mockResolvedValue({
      messages: [message({ broadcast_id: undefined, transactional_notification_id: 'n1' })],
      has_more: false
    })
    renderPage()
    const details = await screen.findByRole('region', { name: 'Details' })
    expect(details).toHaveTextContent('ProviderPostmark')
  })

  it('says a message that does not exist is not found', async () => {
    url.set({ message: 'gone' })
    state.listMessages.mockResolvedValue({ messages: [], has_more: false })
    renderPage()
    expect(await screen.findByText('Message not found')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Back to messages' }))
    expect(url.get().message).toBeUndefined()
  })
})
