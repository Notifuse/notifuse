import '../../../__tests__/resizeObserverMock'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { App } from 'antd'
import { createFullPermissions } from '../../../services/api/permissions'
import type { UserPermissions, Workspace } from '../../../services/api/types'
import { ApiError } from '../../../services/api/errors'

const state = vi.hoisted(() => ({
  contacts: {} as Record<string, Record<string, unknown>>
}))

vi.mock('../../../services/api/contacts', () => ({
  contactsApi: {
    getByEmail: vi.fn(async ({ email }: { email: string }) => {
      const contact = state.contacts[email]
      if (!contact) {
        const { ApiError: Err } = await import('../../../services/api/errors')
        throw new Err('contact not found', 404)
      }
      return { contact }
    }),
    // As the server answers: the stored row, where a NULL field is absent (omitempty).
    upsert: vi.fn(async ({ contact }: { contact: Record<string, unknown> & { id?: string; email?: string } }) => {
      // The contact the request designates: by its id, else by its email.
      const current = contact.id
        ? Object.values(state.contacts).find((c) => c.id === contact.id)
        : state.contacts[contact.email!]
      const stored = { ...current, ...contact }
      return {
        action: 'update',
        email: stored.email as string,
        contact: Object.fromEntries(Object.entries(stored).filter(([, value]) => value !== null))
      }
    })
  }
}))
vi.mock('./useContactSheetQueries', () => ({
  useContactMessageStats: () => ({ data: { messages: 12 } }),
  useContactVisits: () => ({ data: { pages: [{ summary: { sessions: 4 } }] } })
}))
vi.mock('./ContactKpis', () => ({ ContactKpis: () => <div>kpis</div> }))
vi.mock('./ContactActivityTab', () => ({ ContactActivityTab: () => <div>activity tab</div> }))
vi.mock('./ContactMessagesTab', () => ({
  ContactMessagesTab: ({ contactId }: { contactId?: string }) => <div data-contact-id={contactId}>messages tab</div>
}))
vi.mock('../visits/ContactWebVisits', () => ({ ContactWebVisits: () => <div>visits tab</div> }))
vi.mock('../TrackingConsent', () => ({ TrackingConsentEditor: () => null }))
vi.mock('./ContactListsCard', () => ({
  ContactListsCard: () => <div>lists card</div>,
  ContactSegmentsCard: () => <div>segments card</div>
}))
vi.mock('./ContactCompaniesCard', () => ({
  ContactCompaniesCard: ({ canWrite }: { canWrite: boolean }) => <div>companies card {canWrite ? 'write' : 'read'}</div>
}))
vi.mock('./ContactProfileFields', () => ({
  ContactProfileFields: ({ onSave }: { onSave: (key: string, value: string | null) => Promise<void> }) => (
    <>
      <button type="button" onClick={() => onSave('first_name', 'Ann')}>
        save first name
      </button>
      <button type="button" onClick={() => onSave('job_title', null)}>
        clear job title
      </button>
    </>
  )
}))

import { contactsApi } from '../../../services/api/contacts'
import { ContactDetailsBody } from './ContactDetailsBody'
import { contactKey } from './contactKey'

const workspace = (webAnalytics = true) =>
  ({
    id: 'ws',
    settings: { timezone: 'UTC', web_analytics: { enabled: webAnalytics } }
  }) as unknown as Workspace

let queryClient: QueryClient

function renderBody(
  props: { id?: string; email?: string; permissions?: UserPermissions; webAnalytics?: boolean; onStale?: () => void } = {}
) {
  const onClose = vi.fn()
  render(
    <QueryClientProvider client={queryClient}>
      <App>
        <ContactDetailsBody
          workspace={workspace(props.webAnalytics ?? true)}
          id={props.id}
          email={props.email ?? 'ann@x.com'}
          onStale={props.onStale}
          lists={[]}
          segments={[]}
          permissions={props.permissions ?? createFullPermissions()}
          onClose={onClose}
        />
      </App>
    </QueryClientProvider>
  )
  return { onClose }
}

const withRights = (patch: Partial<UserPermissions>): UserPermissions => ({
  ...createFullPermissions(),
  ...patch
})

describe('ContactDetailsBody', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    state.contacts = {
      'ann@x.com': {
        email: 'ann@x.com',
        first_name: 'Ann',
        last_name: 'Lee',
        job_title: 'CTO',
        country: 'FR',
        created_at: '2026-01-01T00:00:00Z',
        updated_at: '2026-01-01T00:00:00Z',
        contact_lists: [{ list_id: 'news', status: 'active' }]
      },
      'joann@x.com': {
        email: 'joann@x.com',
        first_name: 'Joann',
        created_at: '2026-01-01T00:00:00Z',
        updated_at: '2026-01-01T00:00:00Z',
        contact_lists: []
      }
    }
  })

  it('reads the contact by its exact email and shows its header', async () => {
    renderBody()
    expect(await screen.findByRole('heading', { name: 'Ann Lee' })).toBeInTheDocument()
    expect(contactsApi.getByEmail).toHaveBeenCalledWith({ workspace_id: 'ws', email: 'ann@x.com' })
    expect(screen.getByText('ann@x.com')).toBeInTheDocument()
    expect(screen.getByText('CTO')).toBeInTheDocument()
    expect(screen.queryByText('Joann')).toBeNull()
  })

  it('saves a field by the id of the contact, whose table row may still show an older email', async () => {
    state.contacts['ann@x.com'].id = 'id-ann'
    queryClient.setQueryData(['contacts', 'ws', { limit: 50 }], {
      contacts: [
        { id: 'id-ann', email: 'ann@old.example', first_name: 'Old' },
        { id: 'id-jo', email: 'joann@x.com' }
      ]
    })
    renderBody()
    fireEvent.click(await screen.findByRole('button', { name: 'save first name' }))
    // No email in the request: an email alone would create a contact if this one changed address.
    await waitFor(() =>
      expect(contactsApi.upsert).toHaveBeenCalledWith({
        workspace_id: 'ws',
        contact: { id: 'id-ann', first_name: 'Ann' }
      })
    )
    await waitFor(() => {
      const table = queryClient.getQueryData<{ contacts: Record<string, unknown>[] }>([
        'contacts',
        'ws',
        { limit: 50 }
      ])
      expect(table?.contacts[0]).toMatchObject({ id: 'id-ann', email: 'ann@x.com', first_name: 'Ann' })
      expect(table?.contacts[1]).toEqual({ id: 'id-jo', email: 'joann@x.com' })
    })
  })

  it('saves a field on the contact it shows, and updates the table rows', async () => {
    queryClient.setQueryData(['contacts', 'ws', { limit: 50 }], {
      contacts: [
        { email: 'ann@x.com', first_name: 'Old', contact_lists: [{ list_id: 'news' }] },
        { email: 'joann@x.com' }
      ]
    })
    renderBody()
    fireEvent.click(await screen.findByRole('button', { name: 'save first name' }))
    await waitFor(() =>
      expect(contactsApi.upsert).toHaveBeenCalledWith({
        workspace_id: 'ws',
        contact: { email: 'ann@x.com', first_name: 'Ann' }
      })
    )
    await waitFor(() => {
      const table = queryClient.getQueryData<{ contacts: Record<string, unknown>[] }>([
        'contacts',
        'ws',
        { limit: 50 }
      ])
      expect(table?.contacts[0]).toMatchObject({
        email: 'ann@x.com',
        first_name: 'Ann',
        contact_lists: [{ list_id: 'news' }]
      })
      expect(table?.contacts[1]).toEqual({ email: 'joann@x.com' })
    })
    expect(queryClient.getQueryData(contactKey('ws', 'ann@x.com'))).toMatchObject({ first_name: 'Ann' })
  })

  it('cancels the reads still running before it writes the saved values', async () => {
    renderBody()
    await screen.findByRole('heading', { name: 'Ann Lee' })
    const cancel = vi.spyOn(queryClient, 'cancelQueries')
    const write = vi.spyOn(queryClient, 'setQueryData')
    fireEvent.click(screen.getByRole('button', { name: 'save first name' }))
    await waitFor(() => expect(write).toHaveBeenCalled())
    const cancelled = cancel.mock.calls.map(([filters]) => filters?.queryKey)
    expect(cancelled).toContainEqual(contactKey('ws', 'ann@x.com'))
    expect(cancelled).toContainEqual(['contacts', 'ws'])
    expect(Math.max(...cancel.mock.invocationCallOrder)).toBeLessThan(write.mock.invocationCallOrder[0])
  })

  it('clears a field in the sheet and the table rows, though the server omits it', async () => {
    queryClient.setQueryData(['contacts', 'ws', { limit: 50 }], {
      contacts: [{ email: 'ann@x.com', job_title: 'CTO' }]
    })
    renderBody()
    expect(await screen.findByText('CTO')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'clear job title' }))
    await waitFor(() => expect(screen.queryByText('CTO')).toBeNull())
    const table = queryClient.getQueryData<{ contacts: Record<string, unknown>[] }>([
      'contacts',
      'ws',
      { limit: 50 }
    ])
    expect(table?.contacts[0].job_title).toBeNull()
    expect(
      queryClient.getQueryData<Record<string, unknown>>(contactKey('ws', 'ann@x.com'))?.job_title
    ).toBeNull()
  })

  // The email came from rows read before the contact changed address: another contact holds it
  // now, or nobody. Neither is shown, and the drawer is told to read the contact by its id.
  it('shows nobody else when the email no longer designates the contact of its id', async () => {
    state.contacts['ann@x.com'].id = '00000000-0000-4000-8000-0000000000aa'
    const onStale = vi.fn()
    renderBody({ id: '00000000-0000-4000-8000-0000000000ff', email: 'ann@x.com', onStale })
    await waitFor(() => expect(onStale).toHaveBeenCalledTimes(1))
    expect(screen.queryByText('Ann Lee')).toBeNull()
    expect(screen.queryByText('Contact not found')).toBeNull()
  })

  it('shows the contact its email designates when that is the contact of its id', async () => {
    state.contacts['ann@x.com'].id = '00000000-0000-4000-8000-0000000000aa'
    const onStale = vi.fn()
    renderBody({ id: '00000000-0000-4000-8000-0000000000aa', email: 'ann@x.com', onStale })
    expect(await screen.findByRole('heading', { name: 'Ann Lee' })).toBeInTheDocument()
    expect(onStale).not.toHaveBeenCalled()
  })

  it('asks for the contact by its id when its email designates nobody now', async () => {
    const onStale = vi.fn()
    renderBody({ id: '00000000-0000-4000-8000-0000000000ff', email: 'nobody@x.com', onStale })
    await waitFor(() => expect(onStale).toHaveBeenCalledTimes(1))
    expect(screen.queryByText('Contact not found')).toBeNull()
  })

  it('says the contact was not found, with a Close button', async () => {
    const { onClose } = renderBody({ email: 'nobody@x.com' })
    expect(await screen.findByText('Contact not found')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    expect(onClose).toHaveBeenCalled()
  })

  it('offers a retry when the contact cannot load for another reason', { timeout: 15000 }, async () => {
    // Retried twice before the block gives up.
    vi.mocked(contactsApi.getByEmail)
      .mockRejectedValueOnce(new ApiError('down', 500))
      .mockRejectedValueOnce(new ApiError('down', 500))
      .mockRejectedValueOnce(new ApiError('down', 500))
    renderBody()
    fireEvent.click(await screen.findByRole('button', { name: 'Retry' }, { timeout: 6000 }))
    expect(await screen.findByRole('heading', { name: 'Ann Lee' })).toBeInTheDocument()
  })

  it('leaves Refresh and Delete to the drawer bar, and shows no menu without an external ID', async () => {
    renderBody()
    await screen.findByRole('heading', { name: 'Ann Lee' })
    expect(screen.queryByRole('button', { name: 'More actions' })).toBeNull()
    expect(screen.queryByText('Refresh')).toBeNull()
    expect(screen.queryByText('Delete contact')).toBeNull()
  })

  it('keeps « … » to copy the external ID', async () => {
    state.contacts['ann@x.com'] = { ...state.contacts['ann@x.com'], external_id: 'crm-42' }
    renderBody()
    fireEvent.click(await screen.findByRole('button', { name: 'More actions' }))
    expect(await screen.findByText('Copy external ID')).toBeInTheDocument()
    expect(screen.queryByText('Refresh')).toBeNull()
    expect(screen.queryByText('Delete contact')).toBeNull()
  })

  it('puts the place and the date on a second line under the name', async () => {
    renderBody()
    const heading = await screen.findByRole('heading', { name: 'Ann Lee' })
    const lines = heading.parentElement?.querySelectorAll(':scope > div') ?? []
    expect(lines).toHaveLength(2)
    expect(lines[0]).toHaveTextContent('ann@x.com')
    expect(lines[0]).toHaveTextContent('CTO')
    expect(lines[0]).not.toHaveTextContent('FR')
    expect(lines[1]).toHaveTextContent('FR')
    expect(lines[1]).toHaveTextContent(/Added on/)
  })

  it('dates the contact in the zone its activity is dated in, and names that zone', async () => {
    state.contacts['ann@x.com'] = { ...state.contacts['ann@x.com'], timezone: 'Asia/Tokyo' }
    renderBody()
    await screen.findByRole('heading', { name: 'Ann Lee' })
    // Midnight UTC is 9 AM in Tokyo, the zone the timeline says « Times in ».
    const created = screen.getByText('Created At').parentElement!
    expect(created).toHaveTextContent('Jan 1, 2026 9:00 AM')
    expect(created).toHaveTextContent('Asia/Tokyo')
    expect(screen.getByText('Updated At').parentElement!).toHaveTextContent('Asia/Tokyo')
  })

  it('shows the Messages and Web visits tabs with their counts', async () => {
    renderBody()
    expect(await screen.findByRole('tab', { name: /Messages\s*12/ })).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: /Web visits\s*4/ })).toBeInTheDocument()
  })

  it('gives the Messages tab the id of the contact, to list what it received at any address', async () => {
    state.contacts['ann@x.com'].id = 'id-ann'
    renderBody()
    fireEvent.click(await screen.findByRole('tab', { name: /Messages/ }))
    expect(await screen.findByText('messages tab')).toHaveAttribute('data-contact-id', 'id-ann')
  })

  it('hides Messages without message history read', async () => {
    renderBody({ permissions: withRights({ message_history: { read: false, write: false } }) })
    await screen.findByRole('heading', { name: 'Ann Lee' })
    expect(screen.queryByRole('tab', { name: /Messages/ })).toBeNull()
  })

  it.each([
    ['web analytics is off', true, false],
    ['the member cannot read web analytics', false, true]
  ])('hides Web visits when %s', async (_, readable, enabled) => {
    renderBody({
      permissions: withRights({ web_analytics: { read: readable, write: false } }),
      webAnalytics: enabled
    })
    await screen.findByRole('heading', { name: 'Ann Lee' })
    expect(screen.queryByRole('tab', { name: /Web visits/ })).toBeNull()
  })

  it('hides the Lists and Segments cards without their read rights', async () => {
    renderBody({
      permissions: withRights({
        lists: { read: false, write: false },
        segments: { read: false, write: false }
      })
    })
    await screen.findByRole('heading', { name: 'Ann Lee' })
    expect(screen.queryByText('lists card')).toBeNull()
    expect(screen.queryByText('segments card')).toBeNull()
    // The companies card needs contacts:read alone: the right column stays.
    expect(screen.getByText('companies card write')).toBeInTheDocument()
    expect(document.querySelector('[data-columns]')?.getAttribute('data-columns')).toBe('3')
  })

  it('shows no empty right column without contacts, lists or segments read', async () => {
    renderBody({
      permissions: withRights({
        contacts: { read: false, write: false },
        lists: { read: false, write: false },
        segments: { read: false, write: false }
      })
    })
    await screen.findByRole('heading', { name: 'Ann Lee' })
    expect(screen.queryByText(/companies card/)).toBeNull()
    expect(document.querySelector('[data-columns]')?.getAttribute('data-columns')).toBe('2')
  })

  it('writes the role and the primary company under the name, in place of the job title', async () => {
    state.contacts['ann@x.com'].companies = [
      { company_id: 'cp', name: 'Clinique du Parc', role: 'Purchasing', is_primary: true, primary_explicit: true, source: 'api', created_at: '' },
      { company_id: 'gh', name: 'Groupe Santé', is_primary: false, primary_explicit: false, source: 'api', created_at: '' }
    ]
    renderBody()
    await screen.findByRole('heading', { name: 'Ann Lee' })
    const line = screen.getByText('Clinique du Parc').parentElement as HTMLElement
    expect(line.textContent).toBe('Purchasing · Clinique du Parc')
    expect(screen.queryByText('CTO')).toBeNull()
  })

  it('writes the company alone when the link has no role', async () => {
    state.contacts['ann@x.com'].companies = [
      { company_id: 'cp', name: 'Clinique du Parc', is_primary: true, primary_explicit: false, source: 'api', created_at: '' }
    ]
    renderBody()
    await screen.findByRole('heading', { name: 'Ann Lee' })
    expect((screen.getByText('Clinique du Parc').parentElement as HTMLElement).textContent).toBe('Clinique du Parc')
  })

  it('keeps the job title without a company', async () => {
    renderBody()
    await screen.findByRole('heading', { name: 'Ann Lee' })
    expect(screen.getByText('CTO')).toBeInTheDocument()
  })

  it('hands the companies card the contacts write right', async () => {
    renderBody({ permissions: withRights({ contacts: { read: true, write: false } }) })
    expect(await screen.findByText('companies card read')).toBeInTheDocument()
  })

  it('shows the Lists and Segments cards with their read rights', async () => {
    renderBody()
    expect(await screen.findByText('lists card')).toBeInTheDocument()
    expect(screen.getByText('segments card')).toBeInTheDocument()
    expect(document.querySelector('[data-columns]')?.getAttribute('data-columns')).toBe('3')
  })
})
