import { describe, expect, it, vi, beforeEach } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { useSyncExternalStore } from 'react'
import type { Contact } from '../../services/api/contacts'
import type { ContactsSearch } from '../../router'
import type { UserPermissions } from '../../services/api/workspace'

// The URL is a small store: navigate applies its search function and the page re-renders.
const url = vi.hoisted(() => {
  let search: ContactsSearch = {}
  const listeners = new Set<() => void>()
  return {
    get: () => search,
    set: (next: ContactsSearch) => {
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
  vi.fn((options: { search?: (previous: ContactsSearch) => ContactsSearch }) => {
    if (options.search) url.set(options.search(url.get()))
  })
)

const state = vi.hoisted(() => ({
  rows: [] as Contact[],
  nextCursor: undefined as string | undefined,
  isLoading: false,
  isError: false,
  tableArgs: [] as unknown[][],
  refetch: vi.fn(),
  total: 8932,
  countContacts: vi.fn(),
  permissions: {} as UserPermissions,
  /** The permissions not answered yet: null with loading, as the real hook returns them. */
  permissionsLoading: false,
  listsEnabled: [] as boolean[],
  segmentsEnabled: [] as boolean[],
  /** The lookups answer null, as the API encodes an empty list. */
  nullLookups: false,
  /**
   * Each caller of the permissions hook waits for an answer from its own start, as the real hook
   * does: loading until `answerPermissions` answers the callers mounted by then.
   */
  perCaller: false,
  waiting: new Set<() => void>()
}))

function answerPermissions() {
  const waiting = [...state.waiting]
  state.waiting.clear()
  act(() => waiting.forEach((answer) => answer()))
}

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useParams: () => ({ workspaceId: 'ws1' }),
  useSearch: () => useSyncExternalStore(url.subscribe, url.get),
  useNavigate: () => navigate
}))
vi.mock('../../contexts/AuthContext', async () => {
  const { useEffect, useState } = await import('react')
  return {
    useAuth: () => ({ workspaces: [{ id: 'ws1', name: 'Acme', settings: { timezone: 'UTC' } }] }),
    useWorkspacePermissions: () => {
      const [answered, setAnswered] = useState(!state.perCaller)
      useEffect(() => {
        if (answered) return
        const answer = () => setAnswered(true)
        state.waiting.add(answer)
        return () => void state.waiting.delete(answer)
      }, [answered])
      const loading = state.permissionsLoading || !answered
      return { permissions: loading ? null : state.permissions, loading }
    }
  }
})
vi.mock('../consoleMode', () => ({
  useConsoleMode: () => ({ mode: 'mobile', phone: true, preferFull: vi.fn(), preferAuto: vi.fn() }),
  consoleModeStore: () => ({ getSnapshot: () => ({ mode: 'mobile', phone: true }) })
}))
vi.mock('../readApi', () => ({
  countContacts: (...args: unknown[]) => state.countContacts(...args)
}))
vi.mock('../contacts/MobileContactSheet', () => ({
  MobileContactSheet: ({ contact, onBack }: { contact: string; onBack: () => void }) => (
    <div data-testid="sheet">
      {contact}
      <button type="button" onClick={onBack}>
        back
      </button>
    </div>
  )
}))
vi.mock('../../components/contacts/useContactsTableQuery', () => ({
  useContactsTableQuery: (...args: unknown[]) => {
    state.tableArgs.push(args)
    return {
      data: state.isError || state.isLoading ? undefined : { contacts: state.rows, next_cursor: state.nextCursor },
      isLoading: state.isLoading,
      isError: state.isError,
      isSuccess: !state.isLoading && !state.isError,
      isFetching: false,
      refetch: state.refetch
    }
  }
}))
vi.mock('../../components/contacts/useContactsLookups', () => ({
  useListsQuery: (_ws: string, enabled = true) => {
    state.listsEnabled.push(enabled)
    if (!enabled) return { data: undefined }
    return { data: { lists: state.nullLookups ? null : [{ id: 'l1', name: 'Loyal customers' }] } }
  },
  useSegmentsQuery: (_ws: string, enabled = true) => {
    state.segmentsEnabled.push(enabled)
    if (!enabled) return { data: undefined }
    return { data: { segments: state.nullLookups ? null : [{ id: 's1', name: 'Big spenders' }] } }
  }
}))

import { MobileContactsPage } from './MobileContactsPage'

const contact = (overrides: Partial<Contact> = {}): Contact => ({
  id: 'id-claire',
  email: 'claire.martin@example.com',
  first_name: 'Claire',
  last_name: 'Martin',
  created_at: '2025-03-12T09:00:00Z',
  updated_at: '2025-03-12T09:00:00Z',
  contact_lists: [],
  ...overrides
})

const allRights: UserPermissions = {
  contacts: { read: true, write: true },
  lists: { read: true, write: true },
  segments: { read: true, write: true },
  message_history: { read: true, write: false }
} as UserPermissions

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MobileContactsPage />
    </QueryClientProvider>
  )
}

const lastTableSearch = () => state.tableArgs[state.tableArgs.length - 1][1] as Record<string, unknown>

beforeEach(() => {
  state.permissionsLoading = false
  url.set({})
  navigate.mockClear()
  state.rows = [
    contact(),
    contact({ id: 'id-no-name', email: 'no.name@example.com', first_name: undefined, last_name: undefined })
  ]
  state.nextCursor = undefined
  state.isLoading = false
  state.isError = false
  state.tableArgs = []
  state.refetch.mockReset()
  state.countContacts.mockReset()
  state.countContacts.mockResolvedValue({ total_contacts: state.total })
  state.permissions = allRights
  state.listsEnabled = []
  state.segmentsEnabled = []
  state.nullLookups = false
  state.perCaller = false
  state.waiting.clear()
})

describe('MobileContactsPage, the list', () => {
  it('lists the contacts with their initials, name and email, and the workspace total', async () => {
    renderPage()
    expect(screen.getByRole('heading', { level: 1, name: 'Contacts' })).toBeInTheDocument()
    expect(await screen.findByText('8,932 in total')).toBeInTheDocument()
    const claire = screen.getByRole('button', { name: /Claire Martin/ })
    expect(within(claire).getByText('CM')).toBeInTheDocument()
    expect(claire).toHaveTextContent('claire.martin@example.com')
    // Without a name, the email leads and says so.
    const unnamed = screen.getByRole('button', { name: /no\.name@example\.com/ })
    expect(unnamed).toHaveTextContent('No name')
    expect(screen.getByText('2 contacts')).toBeInTheDocument()
  })

  it('reads the table through the desktop query, without the sheet', () => {
    url.set({ search: 'claire', contact: undefined, limit: 50 })
    renderPage()
    expect(state.tableArgs[0][0]).toBe('ws1')
    expect(lastTableSearch()).toMatchObject({ search: 'claire', limit: 50 })
    expect(lastTableSearch()).not.toHaveProperty('contact')
  })

  it('writes the search in the URL after a pause, and starts again from the first rows', () => {
    vi.useFakeTimers()
    try {
      url.set({ limit: 100 })
      renderPage()
      fireEvent.change(screen.getByRole('searchbox', { name: 'Search by email or name' }), {
        target: { value: ' claire ' }
      })
      expect(url.get().search).toBeUndefined()
      act(() => vi.advanceTimersByTime(300))
      expect(url.get()).toMatchObject({ search: 'claire', limit: undefined })
    } finally {
      vi.useRealTimers()
    }
  })

  it('opens the sheet of a contact by its id in ?contact= and closes it with Back', () => {
    renderPage()
    fireEvent.click(screen.getByRole('button', { name: /Claire Martin/ }))
    // The id, not the email: the link still opens the contact once its email has changed.
    expect(url.get().contact).toBe('id-claire')
    expect(screen.getByTestId('sheet')).toHaveTextContent('id-claire')
    fireEvent.click(screen.getByRole('button', { name: 'back' }))
    expect(url.get().contact).toBeUndefined()
    expect(screen.getByRole('heading', { level: 1, name: 'Contacts' })).toBeInTheDocument()
  })

  it('opens the sheet straight from a deep link', () => {
    url.set({ contact: 'ann@example.com' })
    renderPage()
    expect(screen.getByTestId('sheet')).toHaveTextContent('ann@example.com')
  })

  it('loads more rows by raising the limit, and says more remain', () => {
    state.nextCursor = 'next'
    renderPage()
    expect(screen.getByText('2+ contacts')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Load more' }))
    expect(url.get().limit).toBe(100)
  })
})

describe('MobileContactsPage, views and filters', () => {
  it('names the list of a list_id link and clears it', () => {
    url.set({ list_id: 'l1', contact_list_status: 'active' })
    renderPage()
    expect(lastTableSearch()).toMatchObject({ list_id: 'l1' })
    const chip = screen.getByRole('group', { name: 'View' })
    expect(within(chip).getByText('List')).toBeInTheDocument()
    expect(within(chip).getByText('Loyal customers')).toBeInTheDocument()
    fireEvent.click(within(chip).getByRole('button', { name: 'Show all contacts' }))
    expect(url.get()).toMatchObject({ list_id: undefined, contact_list_status: undefined })
  })

  it('names the segment of a segment_id link', () => {
    url.set({ segment_id: 's1' })
    renderPage()
    expect(lastTableSearch()).toMatchObject({ segment_id: 's1' })
    const chip = screen.getByRole('group', { name: 'View' })
    expect(within(chip).getByText('Segment')).toBeInTheDocument()
    expect(within(chip).getByText('Big spenders')).toBeInTheDocument()
  })

  it('falls back to every contact when a list or segment is not readable', () => {
    state.permissions = { contacts: { read: true, write: false } } as UserPermissions
    url.set({ list_id: 'l1', segment_id: 's1' })
    renderPage()
    expect(lastTableSearch()).toMatchObject({ list_id: undefined, segment_id: undefined })
    expect(screen.queryByRole('group', { name: 'View' })).toBeNull()
    expect(state.listsEnabled.every((enabled) => !enabled)).toBe(true)
    expect(state.segmentsEnabled.every((enabled) => !enabled)).toBe(true)
  })

  it('says nothing matches and clears the search and filters, keeping the view', () => {
    state.rows = []
    url.set({ list_id: 'l1', search: 'zzz', country: 'FR', limit: 100 })
    renderPage()
    expect(screen.getByText('No contacts match')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Clear filters' }))
    expect(url.get()).toMatchObject({ list_id: 'l1', search: undefined, country: undefined, limit: undefined })
    expect(screen.getByRole('searchbox')).toHaveValue('')
  })
})

describe('MobileContactsPage, states', () => {
  it('shows a skeleton while the rows load', () => {
    state.isLoading = true
    renderPage()
    expect(screen.getByTestId('mobile-contacts-loading')).toHaveAttribute('aria-busy', 'true')
  })

  it('offers Retry when the rows cannot load', () => {
    state.isError = true
    renderPage()
    expect(screen.getByText("Couldn't load the contacts")).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(state.refetch).toHaveBeenCalled()
  })

  it('says the workspace has no contact yet', () => {
    state.rows = []
    state.countContacts.mockResolvedValue({ total_contacts: 0 })
    renderPage()
    expect(screen.getByText('No contacts yet')).toBeInTheDocument()
  })

  it('says an empty list is empty and goes back to every contact', () => {
    state.rows = []
    url.set({ list_id: 'l1' })
    renderPage()
    expect(screen.getByText('No contacts in this view')).toBeInTheDocument()
    fireEvent.click(screen.getAllByRole('button', { name: 'Show all contacts' }).at(-1)!)
    expect(url.get().list_id).toBeUndefined()
  })

  it('waits for the permissions before saying there is no access, and reads nothing meanwhile', () => {
    state.permissionsLoading = true
    renderPage()
    expect(screen.getByTestId('mobile-permissions-loading')).toHaveAttribute('aria-busy', 'true')
    expect(screen.queryByText("You don't have access to contacts")).not.toBeInTheDocument()
    expect(state.countContacts).not.toHaveBeenCalled()
  })

  it('shows the list once the permissions answer, never « no access » to a member who may read it', () => {
    state.perCaller = true
    renderPage()
    expect(screen.getByTestId('mobile-permissions-loading')).toBeInTheDocument()
    answerPermissions()
    expect(screen.queryByText("You don't have access to contacts")).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: /claire\.martin@example\.com/ })).toBeInTheDocument()
  })

  it('opens no contact from a link without contacts.read', () => {
    state.permissions = { lists: { read: true, write: false } } as UserPermissions
    url.set({ contact: 'claire.martin@example.com', list_id: 'l1' })
    renderPage()
    expect(screen.getByText("You don't have access to contacts")).toBeInTheDocument()
    expect(screen.queryByTestId('sheet')).not.toBeInTheDocument()
    expect(state.listsEnabled.every((enabled) => !enabled)).toBe(true)
  })

  it('names the view by its id when the lists and segments answer null', () => {
    state.permissions = allRights
    state.nullLookups = true
    url.set({ list_id: 'l1' })
    const { unmount } = renderPage()
    expect(within(screen.getByRole('group', { name: 'View' })).getByText('l1')).toBeInTheDocument()
    unmount()
    url.set({ segment_id: 's1' })
    renderPage()
    expect(within(screen.getByRole('group', { name: 'View' })).getByText('s1')).toBeInTheDocument()
  })

  it('reads nothing without contacts.read and says so', async () => {
    state.permissions = { lists: { read: true, write: false } } as UserPermissions
    renderPage()
    expect(screen.getByText("You don't have access to contacts")).toBeInTheDocument()
    await waitFor(() => expect(state.countContacts).not.toHaveBeenCalled())
    expect(state.tableArgs.every((args) => (args[2] as { enabled?: boolean })?.enabled === false)).toBe(true)
  })
})
