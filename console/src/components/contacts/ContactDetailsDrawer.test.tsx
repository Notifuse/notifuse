import '../../__tests__/resizeObserverMock'
import React from 'react'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, act, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { App } from 'antd'
import { createFullPermissions } from '../../services/api/permissions'
import type { Workspace } from '../../services/api/types'
import type { Contact } from '../../services/api/contacts'

const state = vi.hoisted(() => ({
  emails: [] as string[],
  fail: false
}))

// The id of the contact created with a one-letter email (a@x.com): an id tells nothing of the email.
const id = (letter: string) => `00000000-0000-4000-8000-00000000000${letter}`

vi.mock('../../services/api/contacts', async () => ({
  ...(await vi.importActual<typeof import('../../services/api/contacts')>('../../services/api/contacts')),
  contactsApi: {
    // Pages of the table, the cursor being the offset of the next row.
    list: vi.fn(async ({ limit, cursor }: { limit: number; cursor?: string }) => {
      if (state.fail) throw new Error('down')
      const from = cursor ? Number(cursor) : 0
      const rows = state.emails
        .slice(from, from + limit)
        .map((email) => ({ id: `00000000-0000-4000-8000-00000000000${email[0]}`, email, contact_lists: [] }))
      const next = from + limit
      return { contacts: rows, next_cursor: next < state.emails.length ? String(next) : undefined }
    }),
    getByID: vi.fn()
  }
}))
vi.mock('./sheet/ContactSheetTopActions', () => ({
  ContactSheetTopActions: ({ email, onDelete }: { email: string; onDelete: (email: string, forget: boolean) => void }) => (
    // The bar's popconfirm, already confirmed.
    <button type="button" onClick={() => onDelete(email, true)}>
      delete {email}
    </button>
  )
}))
vi.mock('./sheet/ContactDetailsBody', () => ({
  ContactDetailsBody: ({ email, id, onStale }: { email: string; id?: string; onStale?: (id: string) => void }) => (
    <div>
      <div data-testid="body">{email}</div>
      {/* What the body does when the row's email no longer designates the contact of its id. */}
      {id && onStale && (
        <button type="button" onClick={() => onStale(id)}>
          stale {id}
        </button>
      )}
    </div>
  )
}))

import { contactsApi } from '../../services/api/contacts'
import { ContactDetailsDrawer } from './ContactDetailsDrawer'
import { useContactsTableQuery } from './useContactsTableQuery'
import type { ContactsTableSearch } from './contactsView'
import { ApiError } from '../../services/api/errors'

const workspace = { id: 'ws', settings: { timezone: 'UTC' } } as unknown as Workspace
let queryClient: QueryClient

interface HarnessProps {
  /** What the URL holds: the contact's id, or an email in an older link. */
  contact?: string
  search?: ContactsTableSearch
  exactTotal?: number
  onNavigate?: (id: string) => void
  onLoadMore?: () => void
  onClose?: () => void
  onDelete?: (contact: { id?: string; email: string }, forgetOptOuts: boolean) => void
}

/** The page's own table query, then the sheet over it. */
function Page({ contact, search = { limit: 2 }, exactTotal, onNavigate, onLoadMore, onClose, onDelete }: HarnessProps) {
  useContactsTableQuery('ws', search)
  return (
    <ContactDetailsDrawer
      workspace={workspace}
      contact={contact}
      tableSearch={search}
      tableEnabled
      viewName="All contacts"
      exactTotal={exactTotal}
      lists={[]}
      segments={[]}
      permissions={createFullPermissions()}
      onClose={onClose ?? vi.fn()}
      onNavigate={onNavigate ?? vi.fn()}
      onLoadMore={onLoadMore ?? vi.fn()}
      onDelete={onDelete ?? vi.fn()}
    />
  )
}

function renderPage(props: HarnessProps) {
  const ui = (p: HarnessProps) => (
    <QueryClientProvider client={queryClient}>
      <App>
        <Page {...p} />
      </App>
    </QueryClientProvider>
  )
  const result = render(ui(props))
  return { rerender: (p: HarnessProps) => result.rerender(ui(p)) }
}

const position = () => document.querySelector('[data-drawer-position]')?.textContent
const next = () => screen.getByRole('button', { name: 'Next' })
const prev = () => screen.getByRole('button', { name: 'Previous' })

describe('ContactDetailsDrawer', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    state.emails = ['a@x.com', 'b@x.com', 'c@x.com']
    state.fail = false
    queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  })
  afterEach(() => vi.useRealTimers())

  it('walks the loaded rows with J and K, disabled at the bounds', async () => {
    const onNavigate = vi.fn()
    renderPage({ contact: id('a'), search: { limit: 3 }, exactTotal: 3, onNavigate })
    await waitFor(() => expect(position()).toBe('1 of 3'))
    expect(prev()).toBeDisabled()
    fireEvent.click(next())
    expect(onNavigate).toHaveBeenLastCalledWith(id('b'))
    fireEvent.keyDown(document, { key: 'j' })
    expect(onNavigate).toHaveBeenCalledTimes(2)
    expect(onNavigate).toHaveBeenLastCalledWith(id('b'))
    // K at the first row goes nowhere.
    fireEvent.keyDown(document, { key: 'k' })
    expect(onNavigate).toHaveBeenCalledTimes(2)
  })

  it('walks back with K', async () => {
    const onNavigate = vi.fn()
    renderPage({ contact: id('b'), search: { limit: 3 }, exactTotal: 3, onNavigate })
    await waitFor(() => expect(position()).toBe('2 of 3'))
    fireEvent.keyDown(document, { key: 'k' })
    expect(onNavigate).toHaveBeenCalledWith(id('a'))
  })

  it('disables Next on the last row when nothing remains', async () => {
    renderPage({ contact: id('c'), search: { limit: 3 }, exactTotal: 3 })
    await waitFor(() => expect(position()).toBe('3 of 3'))
    expect(next()).toBeDisabled()
    expect(prev()).toBeEnabled()
  })

  it('shows the real total of the view, or the loaded rows and « + » with a filter', async () => {
    const { rerender } = renderPage({ contact: id('a'), exactTotal: 1288 })
    await waitFor(() => expect(position()).toBe('1 of 1,288'))
    rerender({ contact: id('a') })
    await waitFor(() => expect(position()).toBe('1 of 2+'))
  })

  it('shows only the view name for a contact outside the loaded rows, read by its id', async () => {
    vi.mocked(contactsApi.getByID).mockResolvedValue({ contact: { id: id('f'), email: 'z@x.com' } as Contact })
    renderPage({ contact: id('f') })
    expect(await screen.findByTestId('body')).toHaveTextContent('z@x.com')
    expect(contactsApi.getByID).toHaveBeenCalledWith({ workspace_id: 'ws', id: id('f') })
    expect(screen.getByText('All contacts')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Next' })).toBeNull()
    expect(position()).toBeUndefined()
  })

  it('reads no contact by id when the loaded rows hold it', async () => {
    renderPage({ contact: id('a') })
    expect(await screen.findByTestId('body')).toHaveTextContent('a@x.com')
    expect(contactsApi.getByID).not.toHaveBeenCalled()
  })

  // A link written before contacts had an id names the contact by its email.
  it('opens the contact of an older link by its email, and walks on by id', async () => {
    const onNavigate = vi.fn()
    const { rerender } = renderPage({ contact: 'a@x.com', search: { limit: 3 }, exactTotal: 3, onNavigate })
    await waitFor(() => expect(position()).toBe('1 of 3'))
    expect(screen.getByTestId('body')).toHaveTextContent('a@x.com')
    fireEvent.click(next())
    expect(onNavigate).toHaveBeenLastCalledWith(id('b'))
    // An email outside the loaded rows opens as it did: the body reads the contact by it.
    rerender({ contact: 'z@x.com', onNavigate })
    await waitFor(() => expect(screen.getByTestId('body')).toHaveTextContent('z@x.com'))
    expect(contactsApi.getByID).not.toHaveBeenCalled()
  })

  it('stays on the contact when its email changes, at the same place in the rows', async () => {
    renderPage({ contact: id('b'), search: { limit: 3 }, exactTotal: 3 })
    await waitFor(() => expect(position()).toBe('2 of 3'))
    act(() => {
      queryClient.setQueriesData<{ contacts: { id: string; email: string }[] }>({ queryKey: ['contacts', 'ws'] }, (old) =>
        old ? { ...old, contacts: old.contacts.map((c) => (c.id === id('b') ? { ...c, email: 'new@x.com' } : c)) } : old
      )
    })
    await waitFor(() => expect(screen.getByTestId('body')).toHaveTextContent('new@x.com'))
    expect(position()).toBe('2 of 3')
  })

  // The table's rows were read before the contact changed address: the body says so, and the sheet
  // reads the contact by its id, then shows it at its address of now.
  it('reads the contact by its id when the body says the row is stale', async () => {
    vi.mocked(contactsApi.getByID).mockResolvedValue({ contact: { id: id('b'), email: 'moved@x.com' } as Contact })
    renderPage({ contact: id('b'), search: { limit: 3 }, exactTotal: 3 })
    await waitFor(() => expect(screen.getByTestId('body')).toHaveTextContent('b@x.com'))
    expect(contactsApi.getByID).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: `stale ${id('b')}` }))
    await waitFor(() => expect(screen.getByTestId('body')).toHaveTextContent('moved@x.com'))
    expect(contactsApi.getByID).toHaveBeenCalledWith({ workspace_id: 'ws', id: id('b') })
  })

  // An older link names an email, and the row read earlier for that email is a contact that has
  // since left it: once the body says so, that row is no longer the contact of the link, even
  // while the rows cannot be read again. The sheet and its delete go by the email alone.
  it('leaves a stale row of an email link aside, even when the rows fail to load again', async () => {
    const onDelete = vi.fn()
    renderPage({ contact: 'a@x.com', search: { limit: 3 }, exactTotal: 3, onDelete })
    // The row loaded: the body has its id.
    const markStale = await screen.findByRole('button', { name: `stale ${id('a')}` })
    state.fail = true
    fireEvent.click(markStale)
    await waitFor(() => expect(screen.queryByRole('button', { name: `stale ${id('a')}` })).toBeNull())
    expect(screen.getByTestId('body')).toHaveTextContent('a@x.com')
    fireEvent.click(screen.getByRole('button', { name: 'delete a@x.com' }))
    expect(onDelete).toHaveBeenLastCalledWith({ email: 'a@x.com' }, true)
    expect(contactsApi.getByID).not.toHaveBeenCalled()
  })

  it('waits for a contact read by id, and says when the id is nobody’s', async () => {
    let answer: (error: Error) => void = () => {}
    vi.mocked(contactsApi.getByID).mockImplementation(
      () => new Promise((_resolve, reject) => (answer = reject))
    )
    const onClose = vi.fn()
    renderPage({ contact: id('f'), onClose })
    await waitFor(() => expect(contactsApi.getByID).toHaveBeenCalled())
    expect(document.querySelector('.ant-skeleton')).not.toBeNull()
    expect(screen.queryByTestId('body')).toBeNull()
    await act(async () => answer(new ApiError('Contact not found', 404)))
    expect(await screen.findByText('Contact not found')).toBeInTheDocument()
    expect(contactsApi.getByID).toHaveBeenCalledTimes(1)
    fireEvent.click(within(screen.getByText('Contact not found').parentElement!).getByRole('button', { name: 'Close' }))
    expect(onClose).toHaveBeenCalled()
  })

  it('offers to read the contact again when the read by id fails', async () => {
    vi.mocked(contactsApi.getByID)
      .mockRejectedValueOnce(new ApiError('boom', 500))
      .mockResolvedValue({ contact: { id: id('f'), email: 'z@x.com' } as Contact })
    renderPage({ contact: id('f') })
    fireEvent.click(await screen.findByRole('button', { name: 'Retry' }))
    expect(await screen.findByTestId('body')).toHaveTextContent('z@x.com')
  })

  it('does not show the contact opened before while another one is read by id', async () => {
    vi.mocked(contactsApi.getByID).mockImplementation(() => new Promise(() => {}))
    const { rerender } = renderPage({ contact: id('a') })
    expect(await screen.findByTestId('body')).toHaveTextContent('a@x.com')
    rerender({ contact: id('f') })
    await waitFor(() => expect(screen.queryByTestId('body')).toBeNull())
  })

  it('hands the delete the contact it shows: its id, and its email when only that is known', async () => {
    const onDelete = vi.fn()
    const { rerender } = renderPage({ contact: id('a'), onDelete })
    fireEvent.click(await screen.findByRole('button', { name: 'delete a@x.com' }))
    expect(onDelete).toHaveBeenLastCalledWith({ id: id('a'), email: 'a@x.com' }, true)
    rerender({ contact: 'z@x.com', onDelete })
    fireEvent.click(await screen.findByRole('button', { name: 'delete z@x.com' }))
    expect(onDelete).toHaveBeenLastCalledWith({ email: 'z@x.com' }, true)
  })

  it('loads more rows on J at the last loaded row, then moves to the next one', async () => {
    const onNavigate = vi.fn()
    const onLoadMore = vi.fn()
    const { rerender } = renderPage({ contact: id('b'), onNavigate, onLoadMore })
    await waitFor(() => expect(position()).toBe('2 of 2+'))
    fireEvent.click(next())
    expect(onLoadMore).toHaveBeenCalled()
    expect(screen.getByText('Loading…')).toBeInTheDocument()
    expect(next()).toBeDisabled()
    expect(onNavigate).not.toHaveBeenCalled()
    // The page answers with limit + 50.
    rerender({ contact: id('b'), search: { limit: 52 }, onNavigate, onLoadMore })
    await waitFor(() => expect(onNavigate).toHaveBeenCalledWith(id('c')))
    expect(screen.queryByText('Loading…')).toBeNull()
  })

  it('moves to the next contact once when the URL is an external store, as the router is', async () => {
    // The router keeps the URL in a store read with useSyncExternalStore: each navigate, even to
    // the URL already shown, re-renders synchronously, ahead of the state the sheet set in its
    // effect. The sheet once navigated again from every such render and froze the tab.
    let url = { contact: id('b'), limit: 2 }
    const listeners = new Set<() => void>()
    let writes = 0
    const write = (next: Partial<typeof url>) => {
      // A loop breaker for the test itself: past a few writes the store stops notifying.
      if (++writes > 20) return
      url = { ...url, ...next }
      listeners.forEach((listener) => listener())
    }
    const onNavigate = vi.fn((contact: string) => write({ contact }))
    const onLoadMore = vi.fn(() => write({ limit: url.limit + 50 }))
    const subscribe = (listener: () => void) => {
      listeners.add(listener)
      return () => listeners.delete(listener)
    }
    function StorePage() {
      const current = React.useSyncExternalStore(subscribe, () => url)
      return (
        <Page
          contact={current.contact}
          search={{ limit: current.limit }}
          onNavigate={onNavigate}
          onLoadMore={onLoadMore}
        />
      )
    }
    render(
      <QueryClientProvider client={queryClient}>
        <App>
          <StorePage />
        </App>
      </QueryClientProvider>
    )
    await waitFor(() => expect(position()).toBe('2 of 2+'))
    fireEvent.keyDown(document, { key: 'j' })
    await waitFor(() => expect(position()).toBe('3 of 3'))
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 50))
    })
    expect(onLoadMore).toHaveBeenCalledTimes(1)
    expect(onNavigate).toHaveBeenCalledTimes(1)
    expect(onNavigate).toHaveBeenCalledWith(id('c'))
  })

  it('gives up waiting for more rows when they fail, when K is pressed, or when the sheet closes', async () => {
    const onNavigate = vi.fn()
    const { rerender } = renderPage({ contact: id('b'), onNavigate })
    await waitFor(() => expect(position()).toBe('2 of 2+'))

    fireEvent.click(next())
    state.fail = true
    rerender({ contact: id('b'), search: { limit: 52 }, onNavigate })
    await waitFor(() => expect(screen.queryByText('Loading…')).toBeNull())
    expect(onNavigate).not.toHaveBeenCalled()

    state.fail = false
    rerender({ contact: id('b'), search: { limit: 2 }, onNavigate })
    await waitFor(() => expect(position()).toBe('2 of 2+'))
    fireEvent.click(next())
    fireEvent.click(prev())
    expect(onNavigate).toHaveBeenLastCalledWith(id('a'))
    expect(screen.queryByText('Loading…')).toBeNull()

    // Closed while waiting: reopened later, it waits no more and moves nowhere by itself.
    rerender({ contact: id('b'), search: { limit: 2 }, onNavigate })
    fireEvent.click(next())
    expect(screen.getByText('Loading…')).toBeInTheDocument()
    rerender({ contact: undefined, search: { limit: 2 }, onNavigate })
    rerender({ contact: id('b'), search: { limit: 52 }, onNavigate })
    await waitFor(() => expect(screen.queryByText('Loading…')).toBeNull())
    await waitFor(() => expect(position()).toBe('2 of 3'))
    expect(onNavigate).toHaveBeenCalledTimes(1)
  })

  it('reads the rows from the page cache: opening and walking the sheet runs no contacts.list', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    const { rerender } = renderPage({})
    await waitFor(() => expect(contactsApi.list).toHaveBeenCalledTimes(1))
    // Past the table's 5 s staleTime: a new observer would refetch a stale query.
    act(() => vi.advanceTimersByTime(6000))
    rerender({ contact: id('a') })
    await waitFor(() => expect(position()).toBe('1 of 2+'))
    rerender({ contact: id('b') })
    await waitFor(() => expect(position()).toBe('2 of 2+'))
    expect(contactsApi.list).toHaveBeenCalledTimes(1)
  })

  it('mounts a fresh body per contact', async () => {
    const { rerender } = renderPage({ contact: id('a') })
    const first = await screen.findByTestId('body')
    rerender({ contact: id('b') })
    await waitFor(() => expect(screen.getByTestId('body')).toHaveTextContent('b@x.com'))
    expect(first.isConnected).toBe(false)
  })

  it('closes from the back button', async () => {
    const onClose = vi.fn()
    renderPage({ contact: id('a'), onClose })
    fireEvent.click(await screen.findByRole('button', { name: /Contacts/ }))
    expect(onClose).toHaveBeenCalled()
  })
})
