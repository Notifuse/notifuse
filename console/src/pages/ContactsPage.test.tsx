import '../__tests__/resizeObserverMock'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, within, act } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { App } from 'antd'
import { createFullPermissions } from '../services/api/permissions'
import type { UserPermissions } from '../services/api/types'

type Search = Record<string, unknown>
interface NavigateCall {
  search: (prev: Search) => Search
  replace?: boolean
  resetScroll?: boolean
}

const state = vi.hoisted(() => {
  // A contact's id never changes; its email can.
  const idOf = (email: string) => `id-${email.split('@')[0]}`
  const contact = (email: string) => ({
    id: idOf(email),
    email,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    contact_lists: []
  })
  return {
    contact,
    search: {} as Search,
    navigate: vi.fn(),
    flush: vi.fn(),
    permissions: null as UserPermissions | null,
    permissionsLoading: false,
    contacts: [] as { id: string; email: string }[],
    nextCursor: undefined as string | undefined,
    lists: [] as Record<string, unknown>[],
    segments: [] as Record<string, unknown>[],
    openImport: vi.fn(),
    openImportToList: vi.fn(),
    workspace: {
      id: 'ws',
      name: 'Workspace',
      settings: { timezone: 'UTC', custom_field_labels: {} }
    }
  }
})

vi.mock('@tanstack/react-router', async () => {
  const actual = await vi.importActual('@tanstack/react-router')
  return {
    ...actual,
    useNavigate: () => state.navigate,
    useRouter: () => ({ history: { flush: state.flush } }),
    useParams: () => ({ workspaceId: 'ws' }),
    useSearch: () => state.search,
    Link: ({ children }: { children?: ReactNode }) => <a>{children}</a>
  }
})
vi.mock('../router', () => ({
  workspaceContactsRoute: {
    id: '/console/workspace/$workspaceId/contacts',
    to: '/console/workspace/$workspaceId/contacts'
  }
}))
vi.mock('../contexts/AuthContext', () => ({
  useAuth: () => ({ workspaces: [state.workspace] }),
  useWorkspacePermissions: () => ({ permissions: state.permissions, loading: state.permissionsLoading })
}))
vi.mock('../components/contacts/ContactsCsvUploadProvider', () => ({
  useContactsCsvUpload: () => ({
    openDrawer: state.openImport,
    openDrawerWithSelectedList: state.openImportToList
  })
}))

// The table, the sheet and the drawers have their own tests: here they are thin stand-ins that
// show what the page hands them.
vi.mock('../components/contacts/ContactsTable', async () => {
  const actual = await vi.importActual<typeof import('../components/contacts/ContactsTable')>(
    '../components/contacts/ContactsTable'
  )
  return {
    ...actual,
    ContactsTable: (props: {
      contacts: { id: string; email: string }[]
      selectedIds: string[]
      emptyText: ReactNode
      onOpen: (id: string) => void
      onSelectionChange: (ids: string[]) => void
      onEdit: (contact: { id: string; email: string }) => void
      onDelete: (contact: { id: string; email: string }) => void
    }) =>
      props.contacts.length === 0 ? (
        <div>{props.emptyText}</div>
      ) : (
        <div data-rows={props.contacts.length}>
          {props.contacts.slice(0, 3).map((row) => (
            <div key={row.id} data-row={row.id}>
              <button type="button" onClick={() => props.onOpen(row.id)}>
                {row.email}
              </button>
              <input
                type="checkbox"
                aria-label={`select ${row.email}`}
                checked={props.selectedIds.includes(row.id)}
                onChange={() => props.onSelectionChange([...props.selectedIds, row.id])}
              />
              <button type="button" onClick={() => props.onEdit(row)}>
                edit {row.email}
              </button>
              {/* The row's popconfirm, already confirmed. */}
              <button type="button" onClick={() => props.onDelete(row)}>
                delete {row.email}
              </button>
            </div>
          ))}
        </div>
      )
  }
})
vi.mock('../components/contacts/ContactDetailsDrawer', () => ({
  ContactDetailsDrawer: (props: {
    // What the URL holds: the contact's id, or an email in an older link.
    contact?: string
    viewName: string
    exactTotal?: number
    onDelete: (contact: { id?: string; email: string }) => void
    onNavigate: (id: string) => void
    onLoadMore: () => void
    onClose: () => void
  }) =>
    props.contact ? (
      <div data-testid="sheet">
        {props.contact} · {props.viewName} · {String(props.exactTotal)}
        <button
          type="button"
          onClick={() =>
            // The sheet names the contact it resolved: by id, or by the email of an older link.
            props.onDelete(
              props.contact!.includes('@')
                ? { email: props.contact! }
                : { id: props.contact, email: `${props.contact!.slice(3)}@example.com` }
            )
          }
        >
          delete from sheet
        </button>
        <button type="button" onClick={() => props.onNavigate('id-bob')}>
          next contact
        </button>
        <button type="button" onClick={() => props.onLoadMore()}>
          load more contacts
        </button>
        <button type="button" onClick={() => props.onClose()}>
          close sheet
        </button>
      </div>
    ) : null
}))
vi.mock('../components/contacts/ContactUpsertDrawer', () => ({
  ContactUpsertDrawer: ({
    buttonProps,
    contact,
    onContactUpdate
  }: {
    buttonProps?: { buttonContent?: ReactNode }
    contact?: { id: string; email: string }
    onContactUpdate?: (contact: { id: string; email: string }) => void
  }) =>
    buttonProps ? (
      <button type="button">{buttonProps.buttonContent}</button>
    ) : contact ? (
      // The edit drawer, saved with another email for the same contact.
      <button type="button" onClick={() => onContactUpdate?.({ ...contact, email: `new-${contact.email}` })}>
        save {contact.email} with a new email
      </button>
    ) : null
}))
vi.mock('../components/contacts/BulkUpdateDrawer', () => ({
  BulkUpdateDrawer: ({ open }: { open?: boolean }) => (open ? <div>bulk update drawer</div> : null)
}))
vi.mock('../components/contacts/ExportContactsModal', () => ({
  ExportContactsModal: ({ visible }: { visible: boolean }) => (visible ? <div>export modal</div> : null)
}))
vi.mock('../components/segment/button_upsert', () => ({
  DrawerSegment: ({
    segment,
    canReadTemplates,
    initialTree
  }: {
    segment?: { name: string }
    canReadTemplates: boolean
    initialTree?: unknown
  }) => (
    <div data-can-read-templates={String(canReadTemplates)} data-initial-tree={JSON.stringify(initialTree ?? null)}>
      {segment ? `edit segment ${segment.name}` : 'new segment drawer'}
    </div>
  )
}))
vi.mock('../components/lists/ListDrawer', () => ({
  CreateListDrawer: ({
    open,
    list,
    canReadTemplates,
    onCreated
  }: {
    open?: boolean
    list?: unknown
    canReadTemplates: boolean
    onCreated?: (list: { id: string }) => void
  }) =>
    open ? (
      <div data-can-read-templates={String(canReadTemplates)}>
        {list ? 'edit list drawer' : 'new list drawer'}
        <button onClick={() => onCreated?.({ id: 'beta' })}>list created</button>
      </div>
    ) : null
}))

vi.mock('../services/api/contacts', async () => ({
  ...(await vi.importActual<typeof import('../services/api/contacts')>('../services/api/contacts')),
  contactsApi: {
    list: vi.fn(async () => ({ contacts: [...state.contacts], next_cursor: state.nextCursor })),
    delete: vi.fn(async ({ contact_id, email }: { contact_id?: string; email?: string }) => {
      state.contacts = state.contacts.filter((c) => (contact_id ? c.id !== contact_id : c.email !== email))
      return {}
    }),
    getTotalContacts: vi.fn(async () => ({ total_contacts: 1288 })),
    batchImport: vi.fn()
  }
}))
vi.mock('../services/api/list', () => ({
  listsApi: {
    list: vi.fn(async () => ({ lists: state.lists })),
    stats: vi.fn(async () => ({
      list_id: 'news',
      stats: {
        total_active: 80,
        total_pending: 10,
        total_unsubscribed: 6,
        total_bounced: 3,
        total_complained: 1
      }
    }))
  }
}))
vi.mock('../services/api/segment', () => ({
  listSegments: vi.fn(async () => ({ segments: state.segments })),
  rebuildSegment: vi.fn(async () => ({ message: 'started' })),
  deleteSegment: vi.fn(async () => ({}))
}))
vi.mock('../services/api/contact_list', () => ({
  contactListApi: { updateStatus: vi.fn(), removeContact: vi.fn() }
}))
vi.mock('../services/api/task', () => ({
  taskApi: { findBySegmentId: vi.fn(async () => null) }
}))
vi.mock('../services/api/template', () => ({
  templatesApi: { get: vi.fn(async () => ({ template: { id: 'optin', name: 'Confirm' } })) }
}))

import { ContactsPage } from './ContactsPage'
import { contactsApi, type BatchImportContactsResponse } from '../services/api/contacts'
import { contactListApi } from '../services/api/contact_list'
import { deleteSegment, rebuildSegment } from '../services/api/segment'

let queryClient: QueryClient

function renderPage(search: Search = {}) {
  state.search = { limit: 50, ...search }
  const ui = () => (
    <QueryClientProvider client={queryClient}>
      <App>
        <ContactsPage />
      </App>
    </QueryClientProvider>
  )
  const result = render(ui())
  return { rerender: (next: Search) => ((state.search = { limit: 50, ...next }), result.rerender(ui())) }
}

/** The search the page's last navigate leads to, and whether it replaced the history entry. */
function lastNavigation() {
  const call = state.navigate.mock.calls.at(-1)?.[0] as NavigateCall | undefined
  if (!call) throw new Error('no navigation')
  return { search: call.search(state.search), replace: !!call.replace }
}

const listCall = (index = 0) => vi.mocked(contactsApi.list).mock.calls[index][0]

describe('ContactsPage', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } })
    state.permissions = createFullPermissions()
    state.permissionsLoading = false
    state.contacts = [state.contact('alice@example.com'), state.contact('bob@example.com')]
    state.nextCursor = undefined
    state.lists = [
      {
        id: 'news',
        name: 'Newsletter',
        description: 'Monthly news',
        is_public: true,
        is_double_optin: false
      },
      { id: 'beta', name: 'Beta testers', is_public: false, is_double_optin: false }
    ]
    state.segments = [
      {
        id: 'pro',
        name: 'Plan Pro',
        color: '#7c3aed',
        status: 'active',
        users_count: 42,
        timezone: 'UTC',
        db_updated_at: '2026-01-01T00:00:00Z',
        tree: {
          kind: 'leaf',
          leaf: {
            source: 'contacts',
            contact: {
              filters: [{ field_name: 'country', field_type: 'string', operator: 'equals', string_values: ['FR'] }]
            }
          }
        }
      },
      { id: 'fr', name: 'France', color: '#000', status: 'active', users_count: 5, timezone: 'UTC', tree: {} }
    ]
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  describe('views from the URL', () => {
    it('shows all contacts with Import, Export, New contact and the bulk update in the menu', async () => {
      renderPage()
      expect(await screen.findByText('alice@example.com')).toBeInTheDocument()
      expect(screen.getByRole('heading', { name: 'All contacts' })).toBeInTheDocument()
      expect(screen.getByRole('button', { name: /Import/ })).toBeInTheDocument()
      expect(screen.getByRole('button', { name: /New contact/ })).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: /Export/ })).toBeNull()
      fireEvent.click(screen.getByRole('button', { name: 'More actions' }))
      fireEvent.click(await screen.findByText('Export'))
      expect(screen.getByText('export modal')).toBeInTheDocument()
      fireEvent.click(screen.getByRole('button', { name: 'More actions' }))
      fireEvent.click(await screen.findByText('Bulk update (CSV)'))
      expect(screen.getByText('bulk update drawer')).toBeInTheDocument()
      expect(listCall()).toMatchObject({ workspace_id: 'ws', limit: 50, with_contact_lists: true })
      expect(listCall().list_id).toBeUndefined()
    })

    it('shows a list with its KPIs and actions, without status tabs', async () => {
      renderPage({ list_id: 'news' })
      expect(await screen.findByRole('heading', { name: 'Newsletter' })).toBeInTheDocument()
      expect(screen.getByText('Monthly news')).toBeInTheDocument()
      expect(listCall()).toMatchObject({ list_id: 'news' })
      expect(screen.getByRole('button', { name: /Import to list/ })).toBeInTheDocument()
      // The status KPIs drive contact_list_status.
      fireEvent.click(await screen.findByRole('button', { name: /Bounced/ }))
      expect(screen.queryByRole('radio', { name: /Bounced/ })).toBeNull()
      expect(lastNavigation().search).toMatchObject({ list_id: 'news', contact_list_status: 'bounced' })
      fireEvent.click(screen.getByRole('button', { name: 'More actions' }))
      expect(await screen.findByText('Delete list')).toBeInTheDocument()
    })

    it('removes the status filter on a second click of its KPI', async () => {
      renderPage({ list_id: 'news', contact_list_status: 'bounced' })
      const bounced = await screen.findByRole('button', { name: /Bounced/ })
      await waitFor(() => expect(bounced).toHaveAttribute('aria-pressed', 'true'))
      fireEvent.click(bounced)
      expect(lastNavigation().search).toMatchObject({ list_id: 'news' })
      expect(lastNavigation().search.contact_list_status).toBeUndefined()
    })

    it('sends the list status with the list', async () => {
      renderPage({ list_id: 'news', contact_list_status: 'bounced' })
      await waitFor(() => expect(contactsApi.list).toHaveBeenCalled())
      expect(listCall()).toMatchObject({ list_id: 'news', contact_list_status: 'bounced' })
    })

    it('shows a segment with what defines it, Recompute and Edit segment', async () => {
      renderPage({ segment_id: 'pro' })
      expect(await screen.findByRole('heading', { name: 'Plan Pro' })).toBeInTheDocument()
      expect(listCall()).toMatchObject({ segments: ['pro'] })
      expect(screen.getByText('Defined by')).toBeInTheDocument()
      fireEvent.click(screen.getByRole('button', { name: /Recompute/ }))
      fireEvent.click(await screen.findByRole('button', { name: 'Yes' }))
      await waitFor(() => expect(rebuildSegment).toHaveBeenCalledWith({ workspace_id: 'ws', segment_id: 'pro' }))
      fireEvent.click(screen.getByRole('button', { name: /Edit segment/ }))
      expect(screen.getByText('edit segment Plan Pro')).toBeInTheDocument()
    })

    it('summarises a company condition of the segment with the company field labels', async () => {
      const settings = state.workspace.settings
      state.workspace.settings = { ...settings, company_custom_field_labels: { custom_string_1: 'Tier' } } as typeof settings
      state.segments = [
        {
          ...state.segments[0],
          tree: {
            kind: 'leaf',
            leaf: {
              source: 'companies',
              company: {
                operator: 'in',
                scope: 'any',
                filters: [
                  { field_name: 'custom_string_1', field_type: 'string', operator: 'equals', string_values: ['Gold'] }
                ]
              }
            }
          }
        }
      ]
      try {
        renderPage({ segment_id: 'pro' })
        expect(await screen.findByText(/A company: Tier/)).toBeInTheDocument()
      } finally {
        state.workspace.settings = settings
      }
    })

    it('says when the list or the segment no longer exists, with a way back to all contacts', async () => {
      renderPage({ list_id: 'gone' })
      expect(await screen.findByText('This list no longer exists')).toBeInTheDocument()
      fireEvent.click(screen.getByRole('button', { name: 'All contacts' }))
      expect(lastNavigation().search).toMatchObject({ list_id: undefined, segment_id: undefined })
    })

    it('deletes the open segment and goes back to all contacts', async () => {
      renderPage({ segment_id: 'pro' })
      fireEvent.click(await screen.findByRole('button', { name: 'More actions' }))
      fireEvent.click(await screen.findByText('Delete segment'))
      // One object: a popconfirm that warns, with Cancel and a red Delete.
      const confirm = await screen.findByRole('tooltip')
      expect(
        within(confirm).getByText('"Plan Pro" will be deleted. Its contacts stay in the workspace. This action cannot be undone.')
      ).toBeInTheDocument()
      expect(within(confirm).getByRole('button', { name: 'Cancel' })).toBeInTheDocument()
      const deleteButton = within(confirm).getByRole('button', { name: 'Delete' })
      expect(deleteButton.className).toContain('ant-btn-dangerous')
      fireEvent.click(deleteButton)
      await waitFor(() => expect(deleteSegment).toHaveBeenCalledWith({ workspace_id: 'ws', id: 'pro' }))
      await waitFor(() =>
        expect(lastNavigation()).toEqual({
          search: expect.objectContaining({ segment_id: undefined }),
          replace: true
        })
      )
    })

    it('says when the segment no longer exists', async () => {
      renderPage({ segment_id: 'gone' })
      expect(await screen.findByText('This segment no longer exists')).toBeInTheDocument()
    })

    it('reads the table again when the segment it shows has been computed', async () => {
      state.segments = [{ ...state.segments[0], status: 'building' }]
      renderPage({ segment_id: 'pro' })
      expect((await screen.findAllByRole('img', { name: 'Computing this segment…' })).length).toBeGreaterThan(0)
      await waitFor(() => expect(contactsApi.list).toHaveBeenCalledTimes(1))
      act(() => {
        queryClient.setQueryData(['segments', 'ws', { with_count: true }], {
          segments: [{ ...state.segments[0], status: 'active' }]
        })
      })
      await waitFor(() => expect(contactsApi.list).toHaveBeenCalledTimes(2))
    })
  })

  describe('navigation', () => {
    it('opens another view from the rail, keeping the search and emptying the rest', async () => {
      renderPage({ search: 'ann', segments: ['a', 'b'], contact: 'x@y.z', limit: 150 })
      fireEvent.click(await screen.findByRole('button', { name: /Beta testers/ }))
      const { search, replace } = lastNavigation()
      expect(replace).toBe(false)
      expect(search).toMatchObject({
        list_id: 'beta',
        segment_id: undefined,
        segments: undefined,
        contact: undefined,
        limit: undefined,
        contact_list_status: undefined,
        search: 'ann'
      })
    })

    it('sends the search to the URL 300 ms after typing, replacing the entry', async () => {
      vi.useFakeTimers({ shouldAdvanceTime: true })
      renderPage()
      fireEvent.change(screen.getByPlaceholderText('Email, name or external ID'), {
        target: { value: 'ann ' }
      })
      expect(state.navigate).not.toHaveBeenCalled()
      act(() => vi.advanceTimersByTime(300))
      const { search, replace } = lastNavigation()
      expect(replace).toBe(true)
      expect(search).toMatchObject({ search: 'ann', limit: undefined })
      expect(state.navigate).toHaveBeenCalledTimes(1)
    })

    it('lands a pending search before opening a sheet, so closing it keeps the search', async () => {
      renderPage()
      const row = await screen.findByRole('button', { name: 'bob@example.com' })
      vi.useFakeTimers()
      fireEvent.change(screen.getByPlaceholderText('Email, name or external ID'), {
        target: { value: 'bob ' }
      })
      fireEvent.click(row)
      const calls = state.navigate.mock.calls.map((c) => c[0] as NavigateCall)
      expect(calls.map((c) => !!c.replace)).toEqual([true, false])
      // The search replaces the current entry; the sheet is pushed on top of it.
      const before = calls[0].search(state.search)
      expect(before).toMatchObject({ search: 'bob' })
      expect(before.contact).toBeUndefined()
      expect(calls[1].search(before)).toMatchObject({ search: 'bob', contact: 'id-bob' })
      // The replace reaches the browser before the push: a push in the same tick would take its place
      const [replaceAt, pushAt] = state.navigate.mock.invocationCallOrder
      expect(state.flush).toHaveBeenCalledTimes(1)
      expect(state.flush.mock.invocationCallOrder[0]).toBeGreaterThan(replaceAt)
      expect(state.flush.mock.invocationCallOrder[0]).toBeLessThan(pushAt)
      act(() => vi.advanceTimersByTime(300))
      expect(state.navigate).toHaveBeenCalledTimes(2)
    })

    it('keeps the rows loaded while the sheet was open when Back closes it', async () => {
      const { rerender } = renderPage()
      fireEvent.click(await screen.findByRole('button', { name: 'bob@example.com' }))
      rerender(lastNavigation().search)
      // J loaded more rows into the sheet's entry, then Back returns to the entry before it
      rerender({ ...state.search, limit: 100 })
      const calls = state.navigate.mock.calls.length
      rerender({ ...state.search, contact: undefined, limit: 50 })
      await waitFor(() => expect(state.navigate.mock.calls.length).toBe(calls + 1))
      expect(lastNavigation()).toEqual({ search: expect.objectContaining({ limit: 100 }), replace: true })
    })

    it('starts over when the sheet closes onto other filters', async () => {
      const { rerender } = renderPage()
      fireEvent.click(await screen.findByRole('button', { name: 'bob@example.com' }))
      rerender(lastNavigation().search)
      rerender({ ...state.search, limit: 100 })
      const calls = state.navigate.mock.calls.length
      rerender({ country: 'FR' })
      await new Promise((resolve) => setTimeout(resolve, 20))
      expect(state.navigate).toHaveBeenCalledTimes(calls)
    })

    it('closes a sheet opened from a row with Back, and a linked one by replacing the entry', async () => {
      const back = vi.spyOn(window.history, 'back').mockImplementation(() => {})
      const { rerender } = renderPage()
      fireEvent.click(await screen.findByRole('button', { name: 'bob@example.com' }))
      rerender(lastNavigation().search)
      const calls = state.navigate.mock.calls.length
      fireEvent.click(screen.getByRole('button', { name: 'close sheet' }))
      expect(back).toHaveBeenCalledTimes(1)
      expect(state.navigate).toHaveBeenCalledTimes(calls)
      back.mockClear()

      // Opened from a row again, then closed by the browser's Back, not by the sheet.
      rerender({})
      fireEvent.click(screen.getByRole('button', { name: 'bob@example.com' }))
      rerender(lastNavigation().search)
      rerender({})
      // A contact then opened from a link closes in place.
      rerender({ contact: 'alice@example.com' })
      fireEvent.click(screen.getByRole('button', { name: 'close sheet' }))
      expect(back).not.toHaveBeenCalled()
      const { search, replace } = lastNavigation()
      expect(replace).toBe(true)
      expect(search.contact).toBeUndefined()
      back.mockRestore()
    })

    it('sends the search to contacts.list', async () => {
      renderPage({ search: 'ann' })
      await waitFor(() => expect(contactsApi.list).toHaveBeenCalled())
      expect(listCall()).toMatchObject({ search: 'ann' })
    })

    it('opens the sheet from a row, in a new history entry, and keeps the selection', async () => {
      const { rerender } = renderPage()
      fireEvent.click(await screen.findByLabelText('select alice@example.com'))
      expect(await screen.findByText('1 contact selected')).toBeInTheDocument()
      fireEvent.click(screen.getByRole('button', { name: 'bob@example.com' }))
      const { search, replace } = lastNavigation()
      expect(replace).toBe(false)
      // The URL holds the contact's id: the link still opens it once its email has changed.
      expect(search).toMatchObject({ contact: 'id-bob' })
      rerender(search)
      expect(screen.getByTestId('sheet')).toHaveTextContent('id-bob · All contacts · 1288')
      expect(screen.getByText('1 contact selected')).toBeInTheDocument()
      expect(contactsApi.list).toHaveBeenCalledTimes(1)
    })

    it('walks the sheet and loads more rows in place', async () => {
      renderPage({ contact: 'id-alice' })
      fireEvent.click(await screen.findByRole('button', { name: 'next contact' }))
      expect(lastNavigation()).toEqual({
        search: expect.objectContaining({ contact: 'id-bob' }),
        replace: true
      })
      fireEvent.click(screen.getByRole('button', { name: 'load more contacts' }))
      expect(lastNavigation()).toEqual({ search: expect.objectContaining({ limit: 100 }), replace: true })
    })

    it('gives the sheet the list total, and no total once a filter applies', async () => {
      const { rerender } = renderPage({ list_id: 'news', contact: 'alice@example.com' })
      await waitFor(() => expect(screen.getByTestId('sheet')).toHaveTextContent('Newsletter · 100'))
      rerender({ list_id: 'news', contact: 'alice@example.com', contact_list_status: 'bounced' })
      await waitFor(() => expect(screen.getByTestId('sheet')).toHaveTextContent('Newsletter · 3'))
      rerender({ list_id: 'news', contact: 'alice@example.com', search: 'ann' })
      await waitFor(() => expect(screen.getByTestId('sheet')).toHaveTextContent('Newsletter · undefined'))
    })

    it('clears the selection when the filters change, not when more rows load', async () => {
      const { rerender } = renderPage()
      fireEvent.click(await screen.findByLabelText('select alice@example.com'))
      await screen.findByText('1 contact selected')
      rerender({ limit: 100 })
      expect(screen.getByText('1 contact selected')).toBeInTheDocument()
      rerender({ limit: 100, country: 'FR' })
      await waitFor(() => expect(screen.queryByText('1 contact selected')).toBeNull())
    })

    it('swaps the toolbar for the selection bar, and brings it back', async () => {
      renderPage({ list_id: 'news' })
      fireEvent.click(await screen.findByLabelText('select alice@example.com'))
      expect(await screen.findByText('1 selected')).toBeInTheDocument()
      expect(screen.queryByPlaceholderText('Email, name or external ID')).toBeNull()
      fireEvent.click(screen.getByRole('button', { name: 'Clear selection' }))
      expect(await screen.findByPlaceholderText('Email, name or external ID')).toBeInTheDocument()
      await waitFor(() => expect(document.activeElement?.id).toBe('contacts-search'))
    })

    it('counts the rows against the total, or with « + » while it is unknown', async () => {
      state.nextCursor = 'next'
      const { rerender } = renderPage()
      const footer = () => document.querySelector('[data-contacts-footer] span')?.textContent
      await waitFor(() => expect(footer()).toMatch(/^50 of 1,?288 contacts$/))
      // A filter makes the total unknown: the rows loaded, and more to come.
      rerender({ country: 'FR' })
      await waitFor(() => expect(footer()).toBe('50+ contacts'))
    })

    it('says « + » when a segment count lags behind the rows, and the singular for one contact', async () => {
      state.contacts = Array.from({ length: 10 }, (_, i) => state.contact(`c${i}@x.com`))
      state.nextCursor = 'next'
      const { rerender } = renderPage({ segment_id: 'fr' })
      const footer = () => document.querySelector('[data-contacts-footer] span')?.textContent
      // The segment counts 5 contacts and a page of rows is already loaded: its count cannot be trusted.
      expect(state.segments[1]).toMatchObject({ id: 'fr', users_count: 5 })
      await waitFor(() => expect(footer()).toBe('50+ contacts'))
      state.contacts = [state.contact('alice@example.com')]
      state.nextCursor = undefined
      state.segments = [{ ...state.segments[1], users_count: 1 }]
      queryClient.clear()
      rerender({ segment_id: 'fr', search: 'alice' })
      await waitFor(() => expect(footer()).toBe('1 contact'))
    })

    it('says « + » when the total equals the rows but more remain, and the rows once all are loaded', async () => {
      state.nextCursor = 'next'
      state.segments = [{ ...state.segments[1], users_count: 50 }]
      const { rerender } = renderPage({ segment_id: 'fr' })
      const footer = () => document.querySelector('[data-contacts-footer] span')?.textContent
      await waitFor(() => expect(footer()).toBe('50+ contacts'))
      // Every row loaded: the rows are the count, whatever a cached total says.
      state.contacts = Array.from({ length: 10 }, (_, i) => state.contact(`c${i}@x.com`))
      state.nextCursor = undefined
      queryClient.clear()
      rerender({ segment_id: 'fr', search: 'c' })
      await waitFor(() => expect(footer()).toBe('10 contacts'))
    })

    it('counts the rows once all are loaded, even when the view total says more', async () => {
      state.contacts = Array.from({ length: 10 }, (_, i) => state.contact(`c${i}@x.com`))
      state.segments = [{ ...state.segments[1], users_count: 12 }]
      renderPage({ segment_id: 'fr' })
      const footer = () => document.querySelector('[data-contacts-footer] span')?.textContent
      await waitFor(() => expect(footer()).toBe('10 contacts'))
    })

    it('keeps the view total next to the title whatever the status or the search', async () => {
      const heading = () => screen.getByRole('heading', { level: 1 })
      const badge = () => heading().nextElementSibling?.textContent
      const { rerender } = renderPage({ list_id: 'news' })
      await waitFor(() => expect(heading()).toHaveTextContent('Newsletter'))
      await waitFor(() => expect(badge()).toBe('100'))
      rerender({ list_id: 'news', contact_list_status: 'bounced' })
      await waitFor(() =>
        expect(screen.getByRole('button', { name: /Bounced/ })).toHaveAttribute('aria-pressed', 'true')
      )
      expect(badge()).toBe('100')
      rerender({ list_id: 'news', search: 'ann' })
      await waitFor(() => expect(listCall(vi.mocked(contactsApi.list).mock.calls.length - 1).search).toBe('ann'))
      expect(badge()).toBe('100')
      rerender({ segment_id: 'pro', country: 'FR' })
      await waitFor(() => expect(badge()).toBe('42'))
    })

    it('loads 50 more rows in place while a cursor remains', async () => {
      state.nextCursor = 'next'
      renderPage()
      fireEvent.click(await screen.findByRole('button', { name: 'Load 50 more' }))
      expect(lastNavigation()).toEqual({ search: expect.objectContaining({ limit: 100 }), replace: true })
      // The router scrolls to the top on a navigation unless told not to: the rows load in place.
      expect(state.navigate.mock.calls.at(-1)?.[0]).toMatchObject({ resetScroll: false })
    })

    it('starts a new view at the top of the page', async () => {
      state.lists = [{ id: 'news', name: 'Newsletter' }]
      renderPage()
      fireEvent.click(await screen.findByRole('button', { name: /Newsletter/ }))
      expect(state.navigate.mock.calls.at(-1)?.[0]).toMatchObject({ resetScroll: true })
    })

    it('stops at 10,000 rows and says so', async () => {
      state.contacts = Array.from({ length: 100 }, (_, i) => state.contact(`c${i}@x.com`))
      state.nextCursor = 'next'
      renderPage({ limit: 10000 })
      expect(
        await screen.findByText(
          'Showing the first 10,000 contacts. Refine your filters to see more.',
          {},
          { timeout: 5000 }
        )
      ).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'Load 50 more' })).toBeNull()
    })
  })

  describe('filters', () => {
    it('shows the old segments filter as one chip, removed as a whole', async () => {
      renderPage({ segments: ['pro', 'fr'] })
      expect(await screen.findByText('In any of: Plan Pro, France')).toBeInTheDocument()
      fireEvent.click(screen.getByRole('button', { name: 'Remove filter Segments' }))
      expect(lastNavigation()).toEqual({ search: expect.objectContaining({ segments: undefined }), replace: true })
    })

    it('offers the contact fields, not the list, its status or the segments', async () => {
      renderPage()
      fireEvent.click(await screen.findByRole('button', { name: 'Filter' }))
      expect(await screen.findByRole('button', { name: 'Country' })).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'List' })).toBeNull()
      expect(screen.queryByRole('button', { name: 'List Status' })).toBeNull()
    })

    it('applies a filter in a new history entry, keeping the view and the search', async () => {
      renderPage({ list_id: 'news', search: 'ann', limit: 100 })
      fireEvent.click(await screen.findByRole('button', { name: 'Filter' }))
      fireEvent.click(await screen.findByRole('button', { name: 'Email' }))
      fireEvent.change(screen.getByPlaceholderText('Filter by Email'), { target: { value: 'acme' } })
      fireEvent.click(screen.getByRole('button', { name: 'Apply' }))
      const { search, replace } = lastNavigation()
      expect(replace).toBe(false)
      expect(search).toMatchObject({ list_id: 'news', search: 'ann', email: 'acme', limit: undefined })
    })

    it('keeps the segment view when a filter applies', async () => {
      renderPage({ segment_id: 'pro' })
      fireEvent.click(await screen.findByRole('button', { name: 'Filter' }))
      fireEvent.click(await screen.findByRole('button', { name: 'Phone' }))
      fireEvent.change(screen.getByPlaceholderText('Filter by Phone'), { target: { value: '+33' } })
      fireEvent.keyDown(screen.getByPlaceholderText('Filter by Phone'), { key: 'Enter', code: 'Enter', keyCode: 13 })
      expect(lastNavigation().search).toMatchObject({ segment_id: 'pro', phone: '+33' })
    })

    it('starts a segment from Advanced conditions with the view and the filters on screen', async () => {
      state.lists = [{ id: 'news', name: 'Newsletter' }]
      renderPage({ list_id: 'news', contact_list_status: 'active', country: 'FR', tracking_opens_consent: 'unknown' })
      fireEvent.click(await screen.findByRole('button', { name: 'Filter' }))
      fireEvent.click(await screen.findByText('Advanced conditions: create a segment'))
      const drawer = await screen.findByText('new segment drawer')
      expect(JSON.parse(drawer.getAttribute('data-initial-tree')!)).toEqual({
        kind: 'branch',
        branch: {
          operator: 'and',
          leaves: [
            {
              kind: 'leaf',
              leaf: { source: 'contact_lists', contact_list: { operator: 'in', list_id: 'news', status: 'active' } }
            },
            {
              kind: 'leaf',
              leaf: {
                source: 'contacts',
                contact: {
                  filters: [{ field_name: 'country', field_type: 'string', operator: 'contains', string_values: ['FR'] }]
                }
              }
            },
            {
              kind: 'leaf',
              leaf: {
                source: 'contacts',
                contact: {
                  filters: [{ field_name: 'tracking_opens_consent', field_type: 'string', operator: 'is_not_set' }]
                }
              }
            }
          ]
        }
      })
    })

    it('does not start a segment from the contacts of one company, and says why', async () => {
      renderPage({ company_id: 'co1', country: 'FR' })
      fireEvent.click(await screen.findByRole('button', { name: 'Filter' }))
      const action = await screen.findByRole('button', { name: /Advanced conditions: create a segment/ })
      expect(action).toBeDisabled()
      expect(
        screen.getByText('Remove the company filter to create a segment: a segment cannot select a single company yet.')
      ).toBeInTheDocument()
      fireEvent.click(action)
      expect(screen.queryByText('new segment drawer')).toBeNull()
    })

    it('starts an empty segment from the rail', async () => {
      renderPage({ country: 'FR' })
      fireEvent.click(await screen.findByRole('button', { name: 'New segment' }))
      expect((await screen.findByText('new segment drawer')).getAttribute('data-initial-tree')).toBe('null')
    })

    it('shows the active filters as pills and clears them', async () => {
      renderPage({ country: 'FR', search: 'ann' })
      // The server matches the country as a substring, as every text field.
      expect(await screen.findByText('Country contains FR - France')).toBeInTheDocument()
      fireEvent.click(screen.getByRole('button', { name: 'Clear' }))
      expect(lastNavigation()).toEqual({
        search: expect.objectContaining({ country: undefined, search: undefined }),
        replace: true
      })
    })
  })

  // A list created from the rail opens: its view, in a new history entry.
  it('opens the list the drawer created', async () => {
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: 'New list' }))
    fireEvent.click(screen.getByRole('button', { name: 'list created' }))
    expect(lastNavigation()).toEqual({
      search: expect.objectContaining({ list_id: 'beta', segment_id: undefined }),
      replace: false
    })
  })

  describe('Templates read', () => {
    // Without it templates.list answers 403: the drawers show a template's ID, locked.
    it.each([true, false])('passes Templates read %s to the list and segment drawers', async (read) => {
      state.permissions = { ...createFullPermissions(), templates: { read, write: false } }
      renderPage()
      fireEvent.click(await screen.findByRole('button', { name: 'New list' }))
      expect(screen.getByText('new list drawer').getAttribute('data-can-read-templates')).toBe(String(read))
      fireEvent.click(screen.getByRole('button', { name: 'New segment' }))
      expect(screen.getByText('new segment drawer').getAttribute('data-can-read-templates')).toBe(String(read))
    })
  })

  describe('states', () => {
    it('shows ten skeleton rows on the first load', async () => {
      vi.mocked(contactsApi.list).mockImplementationOnce(() => new Promise(() => {}))
      renderPage()
      const skeleton = await screen.findByText((_, el) => el?.hasAttribute('data-contacts-skeleton') ?? false)
      expect(skeleton.querySelectorAll('.ant-skeleton-paragraph > li')).toHaveLength(10)
    })

    it('says the table could not load, and retries', async () => {
      vi.mocked(contactsApi.list).mockRejectedValueOnce(new Error('boom'))
      renderPage()
      fireEvent.click(await screen.findByRole('button', { name: 'Retry' }))
      await waitFor(() => expect(contactsApi.list).toHaveBeenCalledTimes(2))
      expect(await screen.findByText('alice@example.com')).toBeInTheDocument()
    })

    it.each([
      [{}, 'No contacts yet'],
      [{ list_id: 'news' }, 'No contacts in this list yet'],
      [{ segment_id: 'pro' }, 'No contacts match this segment'],
      [{ country: 'FR' }, 'No contacts match your filters']
    ])('says why the table is empty (%o)', async (search, text) => {
      state.contacts = []
      renderPage(search)
      expect(await screen.findByText(text)).toBeInTheDocument()
    })

    it('says a segment being computed has no rows yet', async () => {
      state.contacts = []
      state.segments = [{ ...state.segments[0], status: 'building' }]
      renderPage({ segment_id: 'pro' })
      expect(await screen.findByText('Computing this segment…')).toBeInTheDocument()
    })

    it('clears the filters from the empty table', async () => {
      state.contacts = []
      renderPage({ country: 'FR' })
      fireEvent.click(await screen.findByRole('button', { name: 'Clear filters' }))
      expect(lastNavigation()).toEqual({
        search: expect.objectContaining({ country: undefined }),
        replace: true
      })
    })
  })

  describe('delete', () => {
    it('removes a deleted contact from the selection', async () => {
      renderPage()
      fireEvent.click(await screen.findByLabelText('select alice@example.com'))
      fireEvent.click(screen.getByLabelText('select bob@example.com'))
      await screen.findByText('2 contacts selected')
      fireEvent.click(screen.getByRole('button', { name: 'delete alice@example.com' }))
      await waitFor(() => expect(contactsApi.delete).toHaveBeenCalledWith({ workspace_id: 'ws', contact_id: 'id-alice' }))
      expect(await screen.findByText('1 contact selected')).toBeInTheDocument()
    })

    it('removes the row from every table of the workspace while the delete runs', async () => {
      renderPage()
      await screen.findByText('alice@example.com')
      // The cached rows of another page size, which the table may show next
      const other = ['contacts', 'ws', { limit: 100 }]
      // Kept without an observer (the client collects at once otherwise)
      queryClient.setQueryDefaults(other, { gcTime: Infinity })
      queryClient.setQueryData(other, {
        contacts: [state.contact('alice@example.com'), state.contact('bob@example.com')]
      })
      vi.mocked(contactsApi.delete).mockImplementationOnce(() => new Promise(() => {}))
      fireEvent.click(screen.getByRole('button', { name: 'delete alice@example.com' }))
      await waitFor(() =>
        expect(queryClient.getQueryData<{ contacts: { email: string }[] }>(other)?.contacts).toEqual([
          state.contact('bob@example.com')
        ])
      )
      await waitFor(() =>
        expect(screen.queryByRole('button', { name: 'delete alice@example.com' })).not.toBeInTheDocument()
      )
    })

    it('removes the row while the delete runs, when more rows are loading', async () => {
      const { rerender } = renderPage()
      await screen.findByRole('button', { name: 'delete alice@example.com' })
      // Load more: the next page size is still loading, so the table shows the rows it had
      vi.mocked(contactsApi.list).mockImplementationOnce(() => new Promise(() => {}))
      rerender({ limit: 100 })
      await waitFor(() => expect(contactsApi.list).toHaveBeenCalledTimes(2))
      vi.mocked(contactsApi.delete).mockImplementationOnce(() => new Promise(() => {}))
      fireEvent.click(screen.getByRole('button', { name: 'delete alice@example.com' }))
      await waitFor(() =>
        expect(screen.queryByRole('button', { name: 'delete alice@example.com' })).not.toBeInTheDocument()
      )
      expect(screen.getByRole('button', { name: 'delete bob@example.com' })).toBeInTheDocument()
    })

    it('shows a contact created again with a deleted email while more rows load', async () => {
      const { rerender } = renderPage()
      // The delete succeeds and she is created anew with that email before the next read
      vi.mocked(contactsApi.delete).mockImplementationOnce(async () => ({ success: true }))
      fireEvent.click(await screen.findByRole('button', { name: 'delete alice@example.com' }))
      await waitFor(() => expect(contactsApi.delete).toHaveBeenCalled())
      await waitFor(() => expect(contactsApi.list).toHaveBeenCalledTimes(2))
      await screen.findByRole('button', { name: 'delete alice@example.com' })
      // Load more: the next page size is still loading, so the table shows the rows it had
      vi.mocked(contactsApi.list).mockImplementationOnce(() => new Promise(() => {}))
      rerender({ limit: 100 })
      await waitFor(() => expect(contactsApi.list).toHaveBeenCalledTimes(3))
      expect(screen.getByRole('button', { name: 'delete alice@example.com' })).toBeInTheDocument()
    })

    it('closes the sheet of a contact deleted from it, with no second confirmation', async () => {
      renderPage({ contact: 'id-alice' })
      fireEvent.click(await screen.findByRole('button', { name: 'delete from sheet' }))
      expect(screen.queryByRole('dialog')).toBeNull()
      await waitFor(() => expect(contactsApi.delete).toHaveBeenCalledWith({ workspace_id: 'ws', contact_id: 'id-alice' }))
      await waitFor(() =>
        expect(lastNavigation()).toEqual({
          search: expect.objectContaining({ contact: undefined }),
          replace: true
        })
      )
      await waitFor(() => expect(screen.queryByRole('button', { name: 'alice@example.com' })).toBeNull())
    })

    // An older link names the contact by its email: the sheet deletes by it, and closes all the same.
    it('deletes by email the contact of a sheet opened by a link that names an email', async () => {
      renderPage({ contact: 'alice@example.com' })
      fireEvent.click(await screen.findByRole('button', { name: 'delete from sheet' }))
      await waitFor(() =>
        expect(contactsApi.delete).toHaveBeenCalledWith({ workspace_id: 'ws', email: 'alice@example.com' })
      )
      await waitFor(() =>
        expect(lastNavigation()).toEqual({
          search: expect.objectContaining({ contact: undefined }),
          replace: true
        })
      )
      await waitFor(() => expect(screen.queryByRole('button', { name: 'alice@example.com' })).toBeNull())
    })
  })

  describe('a contact whose email changes', () => {
    it('shows the new email in its row at once, and keeps the contact selected', async () => {
      renderPage()
      fireEvent.click(await screen.findByLabelText('select alice@example.com'))
      await screen.findByText('1 contact selected')
      vi.mocked(contactsApi.list).mockImplementationOnce(() => new Promise(() => {}))
      fireEvent.click(screen.getByRole('button', { name: 'edit alice@example.com' }))
      fireEvent.click(screen.getByRole('button', { name: 'save alice@example.com with a new email' }))
      expect(await screen.findByRole('button', { name: 'new-alice@example.com' })).toBeInTheDocument()
      expect(screen.getByLabelText('select new-alice@example.com')).toBeChecked()
      expect(screen.getByText('1 contact selected')).toBeInTheDocument()
    })
  })

  describe('bulk actions', () => {
    const select = async (...emails: string[]) => {
      for (const email of emails) fireEvent.click(await screen.findByLabelText(`select ${email}`))
    }
    const pickList = async (name: string) => {
      const dialog = await screen.findByRole('dialog')
      fireEvent.mouseDown(within(dialog).getByRole('combobox'))
      fireEvent.click(await screen.findByTitle(name))
      fireEvent.click(within(dialog).getByRole('button', { name: 'Confirm' }))
    }

    it('deletes the selected contacts by id, and reports each one by its email', async () => {
      vi.mocked(contactsApi.delete).mockImplementation(async ({ contact_id }) => {
        if (contact_id === 'id-bob') throw new Error('boom')
        return { success: true }
      })
      renderPage()
      await select('alice@example.com', 'bob@example.com')
      fireEvent.click(await screen.findByRole('button', { name: 'Delete' }))
      const dialog = await screen.findByRole('dialog')
      fireEvent.change(within(dialog).getByRole('textbox'), { target: { value: '2' } })
      fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
      await waitFor(() => expect(contactsApi.delete).toHaveBeenCalledTimes(2))
      expect(vi.mocked(contactsApi.delete).mock.calls.map(([params]) => params)).toEqual([
        { workspace_id: 'ws', contact_id: 'id-alice', forget_opt_outs: false },
        { workspace_id: 'ws', contact_id: 'id-bob', forget_opt_outs: false }
      ])
      expect(await screen.findByText('Operation complete')).toBeInTheDocument()
      const report = screen.getByText('Results:').parentElement!.parentElement!
      expect(within(report).getByText('alice@example.com')).toBeInTheDocument()
      expect(within(report).getByText('bob@example.com')).toBeInTheDocument()
      expect(within(report).queryByText(/id-/)).toBeNull()
    })

    it('adds the selected contacts to a list by id, a refused one told by its place in the answer', async () => {
      // The second row is refused: an error carries no contact id, only its place.
      vi.mocked(contactsApi.batchImport).mockResolvedValue({
        operations: [
          { email: 'alice@example.com', contact_id: 'id-alice', action: 'update' },
          { email: '', action: 'error', error: 'contact not found' }
        ]
      } as BatchImportContactsResponse)
      renderPage()
      await select('alice@example.com', 'bob@example.com')
      fireEvent.click(await screen.findByRole('button', { name: 'Add to list' }))
      await pickList('Beta testers')
      await waitFor(() =>
        expect(contactsApi.batchImport).toHaveBeenCalledWith({
          workspace_id: 'ws',
          contacts: [{ id: 'id-alice' }, { id: 'id-bob' }],
          subscribe_to_lists: ['beta']
        })
      )
      expect(await screen.findByText('Operation complete')).toBeInTheDocument()
      expect(screen.getByText('Successful: 1')).toBeInTheDocument()
      expect(screen.getByText('Failed: 1')).toBeInTheDocument()
      const report = screen.getByText('Results:').parentElement!.parentElement!
      expect(within(report).getByText('alice@example.com')).toBeInTheDocument()
      expect(within(report).getByText('bob@example.com')).toBeInTheDocument()
    })

    it.each([
      ['Remove from list', 'removeContact', {}],
      ['Unsubscribe from list', 'updateStatus', { status: 'unsubscribed' }]
    ] as const)('%s designates each selected contact by its id', async (label, method, extra) => {
      vi.mocked(contactListApi[method]).mockResolvedValue({ success: true })
      renderPage()
      await select('alice@example.com')
      fireEvent.click(await screen.findByRole('button', { name: label }))
      await pickList('Beta testers')
      await waitFor(() =>
        expect(contactListApi[method]).toHaveBeenCalledWith({
          workspace_id: 'ws',
          contact_id: 'id-alice',
          list_id: 'beta',
          ...extra
        })
      )
    })
  })

  describe('rights', () => {
    const without = (patch: Partial<UserPermissions>) => {
      state.permissions = { ...createFullPermissions(), ...patch }
    }

    it('hides the write actions without contacts write', async () => {
      without({ contacts: { read: true, write: false } })
      renderPage()
      await screen.findByText('alice@example.com')
      expect(screen.queryByRole('button', { name: /Import/ })).toBeNull()
      expect(screen.queryByRole('button', { name: /New contact/ })).toBeNull()
      // Reading actions only: the export, no bulk update.
      fireEvent.click(screen.getByRole('button', { name: 'More actions' }))
      expect(await screen.findByText('Export')).toBeInTheDocument()
      expect(screen.queryByText('Bulk update (CSV)')).toBeNull()
    })

    it('opens the first list for a member who can read lists only', async () => {
      without({ contacts: { read: false, write: false } })
      renderPage()
      expect(await screen.findByRole('heading', { name: 'Beta testers' })).toBeInTheDocument()
      expect(screen.getByText("You don't have access to contacts")).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: /Export/ })).toBeNull()
      expect(screen.queryByText('All contacts')).toBeNull()
      expect(contactsApi.list).not.toHaveBeenCalled()
    })

    it('shows nothing but a message without contacts and lists read', async () => {
      without({ contacts: { read: false, write: false }, lists: { read: false, write: false } })
      renderPage()
      expect(screen.getByText("You don't have access to contacts")).toBeInTheDocument()
      expect(screen.queryByRole('heading')).toBeNull()
    })

    it('falls back to all contacts for a list without lists read, keeping the URL', async () => {
      without({ lists: { read: false, write: false } })
      renderPage({ list_id: 'news' })
      expect(await screen.findByRole('heading', { name: 'All contacts' })).toBeInTheDocument()
      await waitFor(() => expect(contactsApi.list).toHaveBeenCalled())
      expect(listCall().list_id).toBeUndefined()
      expect(state.navigate).not.toHaveBeenCalled()
    })

    it('falls back to all contacts for a segment without segments read', async () => {
      without({ segments: { read: false, write: false } })
      renderPage({ segment_id: 'pro' })
      expect(await screen.findByRole('heading', { name: 'All contacts' })).toBeInTheDocument()
      await waitFor(() => expect(contactsApi.list).toHaveBeenCalled())
      expect(listCall().segments).toBeUndefined()
    })

    it('waits for the rights before reading anything', () => {
      state.permissions = null
      state.permissionsLoading = true
      renderPage({ list_id: 'news' })
      expect(document.querySelector('[data-contacts-loading]')).not.toBeNull()
      expect(contactsApi.list).not.toHaveBeenCalled()
      expect(state.navigate).not.toHaveBeenCalled()
    })
  })
})
