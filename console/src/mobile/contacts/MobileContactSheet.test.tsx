import { i18n } from '@lingui/core'
import { describe, expect, it, vi, beforeEach } from 'vitest'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { Contact } from '../../services/api/contacts'
import type { ContactTimelineEntry } from '../../services/api/contact_timeline'
import type { UserPermissions } from '../../services/api/workspace'
import type { Workspace } from '../../services/api/types'

class NotFound extends Error {
  status = 404
}

const state = vi.hoisted(() => ({
  getContact: vi.fn(),
  getContactByID: vi.fn(),
  suppressions: [] as object[],
  suppressionsFail: false,
  statsEmails: [] as string[],
  timelineEmails: [] as string[],
  stats: undefined as Record<string, number> | undefined,
  statsEnabled: [] as boolean[],
  listsEnabled: [] as boolean[],
  timeline: {
    entries: [] as ContactTimelineEntry[],
    isLoading: false,
    isError: false,
    hasNextPage: false,
    fetchNextPage: vi.fn(),
    refetch: vi.fn()
  },
  visitsCalled: false
}))

vi.mock('../readApi', () => ({
  getContactByEmail: (...args: unknown[]) => state.getContact(...args),
  getContactByID: (...args: unknown[]) => state.getContactByID(...args),
  isContactID: (value: string) => /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(value),
  isNotFound: (error: unknown) => (error as { status?: number } | undefined)?.status === 404
}))
vi.mock('../../components/contacts/useContactsLookups', () => ({
  useListsQuery: (_ws: string, enabled = true) => {
    state.listsEnabled.push(enabled)
    return {
      data: enabled
        ? {
            lists: [
              { id: 'l1', name: 'Loyal customers' },
              { id: 'l2', name: 'Partner offers' }
            ]
          }
        : undefined
    }
  }
}))
vi.mock('../../components/contacts/sheet/useContactSheetQueries', () => ({
  useContactMessageStats: (_ws: string, email: string, enabled: boolean) => {
    state.statsEnabled.push(enabled)
    if (enabled) state.statsEmails.push(email)
    return { data: enabled ? state.stats : undefined, isLoading: false }
  },
  useContactTimeline: (_ws: string, email: string) => {
    state.timelineEmails.push(email)
    return {
      data: state.timeline.isLoading || state.timeline.isError ? undefined : { pages: [{ timeline: state.timeline.entries }] },
      isLoading: state.timeline.isLoading,
      isError: state.timeline.isError,
      hasNextPage: state.timeline.hasNextPage,
      isFetchingNextPage: false,
      fetchNextPage: state.timeline.fetchNextPage,
      refetch: state.timeline.refetch
    }
  },
  useContactVisits: () => {
    state.visitsCalled = true
    return {}
  }
}))

vi.mock('../../services/api/suppressions', () => ({
  suppressionsApi: {
    get: async () => {
      if (state.suppressionsFail) throw new Error('down')
      return { suppressions: state.suppressions }
    }
  }
}))

import { MobileContactSheet } from './MobileContactSheet'

const workspace = { id: 'ws1', name: 'Acme', settings: { timezone: 'UTC' } } as unknown as Workspace

const allRights = {
  contacts: { read: true, write: true },
  lists: { read: true, write: true },
  message_history: { read: true, write: false },
  web_analytics: { read: true, write: false }
} as UserPermissions

const CLAIRE_ID = '00000000-0000-4000-8000-00000000000c'

const claire = (overrides: Partial<Contact> = {}): Contact => ({
  id: CLAIRE_ID,
  email: 'claire.martin@example.com',
  first_name: 'Claire',
  last_name: 'Martin',
  country: 'FR',
  language: 'fr',
  timezone: 'Europe/Paris',
  created_at: '2025-03-12T09:00:00Z',
  updated_at: '2025-03-12T09:00:00Z',
  contact_lists: [
    { email: 'claire.martin@example.com', list_id: 'l1', status: 'active', created_at: '', updated_at: '' },
    { email: 'claire.martin@example.com', list_id: 'l2', status: 'unsubscribed', created_at: '', updated_at: '' }
  ],
  ...overrides
})

const entry = (overrides: Partial<ContactTimelineEntry> = {}): ContactTimelineEntry => ({
  id: 'e1',
  email: 'claire.martin@example.com',
  operation: 'update',
  entity_type: 'message_history',
  kind: 'email.link_clicked',
  changes: { clicked_at: { new: '2025-06-01T09:00:00Z' } },
  entity_data: { template_name: 'Newsletter' } as ContactTimelineEntry['entity_data'],
  created_at: '2025-06-01T09:00:00Z',
  db_created_at: '2025-06-01T09:00:00Z',
  ...overrides
})

function renderSheet(
  permissions: UserPermissions | null = allRights,
  onBack = vi.fn(),
  // What `?contact=` holds: an email in an older link, the contact's id otherwise.
  contact = 'claire.martin@example.com'
) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MobileContactSheet workspace={workspace} permissions={permissions} contact={contact} onBack={onBack} />
    </QueryClientProvider>
  )
  return onBack
}

beforeEach(() => {
  state.getContact.mockReset()
  state.getContact.mockResolvedValue({ contact: claire() })
  state.getContactByID.mockReset()
  state.suppressions = []
  state.suppressionsFail = false
  state.statsEmails = []
  state.timelineEmails = []
  state.stats = { sent: 38, opened: 23, opensTracked: 38, clicked: 5, clicksTracked: 38, messages: 40, sentLast30Days: 2 }
  state.statsEnabled = []
  state.listsEnabled = []
  state.timeline.entries = [entry()]
  state.timeline.isLoading = false
  state.timeline.isError = false
  state.timeline.hasNextPage = false
  state.timeline.fetchNextPage.mockReset()
  state.timeline.refetch.mockReset()
  state.visitsCalled = false
})

describe('MobileContactSheet', () => {
  it('shows the contact with its figures, profile, lists and activity', async () => {
    renderSheet()
    expect(await screen.findByRole('heading', { level: 1, name: 'Claire Martin' })).toBeInTheDocument()
    expect(screen.getByText('claire.martin@example.com')).toBeInTheDocument()
    expect(state.getContact).toHaveBeenCalledWith({ workspace_id: 'ws1', email: 'claire.martin@example.com' })

    const figures = screen.getByRole('region', { name: 'Key figures' })
    expect(figures).toHaveTextContent('Received38')
    expect(figures).toHaveTextContent('Opened60.5%')
    expect(figures).toHaveTextContent('Clicked13.2%')

    const profile = screen.getByRole('region', { name: 'Profile' })
    expect(profile).toHaveTextContent('CountryFrance')
    expect(profile).toHaveTextContent('LanguageFrench')
    expect(profile).toHaveTextContent('TimezoneEurope/Paris')
    expect(profile).toHaveTextContent('CreatedMar 12, 2025')

    const lists = screen.getByRole('region', { name: 'Lists' })
    expect(within(lists).getByText('Loyal customers')).toBeInTheDocument()
    expect(within(lists).getByText('Active')).toBeInTheDocument()
    expect(within(lists).getByText('Partner offers')).toBeInTheDocument()
    expect(within(lists).getByText('Unsubscribed')).toBeInTheDocument()

    const activity = screen.getByRole('region', { name: 'Activity' })
    expect(activity).toHaveTextContent('Click · Newsletter')
    expect(activity).toHaveTextContent('Jun 1')
  })

  it('reads a contact opened by its id, then its figures and activity by the email it holds', async () => {
    let answer: (value: { contact: Contact }) => void = () => {}
    state.getContactByID.mockImplementation(() => new Promise((resolve) => (answer = resolve)))
    renderSheet(allRights, vi.fn(), CLAIRE_ID)
    expect(await screen.findByTestId('mobile-contact-loading')).toBeInTheDocument()
    expect(state.getContactByID).toHaveBeenCalledWith({ workspace_id: 'ws1', id: CLAIRE_ID })
    expect(state.getContact).not.toHaveBeenCalled()
    // Nothing is read about the contact before the email it holds is known.
    expect(state.statsEmails).toEqual([])
    expect(state.timelineEmails).toEqual([])

    await act(async () => answer({ contact: claire({ email: 'claire@new.example' }) }))
    expect(await screen.findByRole('heading', { level: 1, name: 'Claire Martin' })).toBeInTheDocument()
    expect(screen.getByText('claire@new.example')).toBeInTheDocument()
    expect(screen.getByRole('region', { name: 'Key figures' })).toHaveTextContent('Received38')
    expect(new Set(state.statsEmails)).toEqual(new Set(['claire@new.example']))
    expect(new Set(state.timelineEmails)).toEqual(new Set(['claire@new.example']))
  })

  it('says an id that is nobody’s is not found', async () => {
    state.getContactByID.mockRejectedValue(new NotFound('gone'))
    renderSheet(allRights, vi.fn(), CLAIRE_ID)
    expect(await screen.findByText('Contact not found')).toBeInTheDocument()
    expect(state.getContactByID).toHaveBeenCalledTimes(1)
  })

  it('names a contact without a name by the email, and shows a raw country or language it cannot name', async () => {
    state.getContact.mockResolvedValue({
      contact: claire({ first_name: undefined, last_name: undefined, country: 'Atlantis', language: 'zz-unknown-tag' })
    })
    renderSheet()
    expect(await screen.findByRole('heading', { level: 1, name: 'claire.martin@example.com' })).toBeInTheDocument()
    const profile = screen.getByRole('region', { name: 'Profile' })
    expect(profile).toHaveTextContent('CountryAtlantis')
    // The code as stored, not capitalised as a name would be.
    expect(profile).toHaveTextContent('Languagezz-unknown-tag')
  })

  it('capitalises a language it can name, in a console language that writes it in lower case', async () => {
    // French names languages in lower case (« français »); the catalogue stays empty, so the labels
    // keep their English source.
    i18n.load('fr', {})
    i18n.activate('fr')
    try {
      state.getContact.mockResolvedValue({ contact: claire({ language: 'fr' }) })
      renderSheet()
      const profile = await screen.findByRole('region', { name: 'Profile' })
      expect(profile).toHaveTextContent('LanguageFrançais')
    } finally {
      i18n.activate('en')
    }
  })

  it('shows phone and external ID only when the contact has them', async () => {
    state.getContact.mockResolvedValue({ contact: claire({ phone: '+33 6 12 34 56 78', external_id: 'crm-42' }) })
    renderSheet()
    const profile = await screen.findByRole('region', { name: 'Profile' })
    expect(profile).toHaveTextContent('Phone+33 6 12 34 56 78')
    expect(profile).toHaveTextContent('External IDcrm-42')
  })

  it('reads no website visits: their endpoint is not part of the permission model', async () => {
    renderSheet()
    await screen.findByRole('heading', { level: 1, name: 'Claire Martin' })
    expect(state.visitsCalled).toBe(false)
  })

  it('hides the figures without message_history.read and the lists without lists.read', async () => {
    renderSheet({ contacts: { read: true, write: false } } as UserPermissions)
    await screen.findByRole('heading', { level: 1, name: 'Claire Martin' })
    expect(screen.queryByRole('region', { name: 'Key figures' })).toBeNull()
    expect(screen.queryByRole('region', { name: 'Lists' })).toBeNull()
    expect(state.statsEnabled.every((enabled) => !enabled)).toBe(true)
    expect(state.listsEnabled.every((enabled) => !enabled)).toBe(true)
  })

  it('shows a dash for a rate nothing tracked', async () => {
    state.stats = { sent: 3, opened: 0, opensTracked: 0, clicked: 0, clicksTracked: 0, messages: 3, sentLast30Days: 0 }
    renderSheet()
    const figures = await screen.findByRole('region', { name: 'Key figures' })
    expect(figures).toHaveTextContent('Opened—')
    expect(figures).toHaveTextContent('Clicked—')
  })

  it('says when the contact is in no list and has no activity', async () => {
    state.getContact.mockResolvedValue({ contact: claire({ contact_lists: [] }) })
    state.timeline.entries = []
    renderSheet()
    expect(await screen.findByText('Not in any list')).toBeInTheDocument()
    expect(screen.getByText('No activity yet')).toBeInTheDocument()
  })

  it('shows the companies, the primary one marked, read only', async () => {
    state.getContact.mockResolvedValue({
      contact: claire({
        companies: [
          { company_id: 'cp', name: 'Clinique du Parc', role: 'Purchasing', is_primary: true, primary_explicit: true, source: 'api', created_at: '' },
          { company_id: 'gh', name: 'Groupe Santé', is_primary: false, primary_explicit: false, source: 'api', created_at: '' }
        ]
      })
    })
    renderSheet()
    const primary = (await screen.findByText('Clinique du Parc')).closest('li') as HTMLElement
    expect(within(primary).getByText('Purchasing')).toBeInTheDocument()
    expect(within(primary).getByText('Primary')).toBeInTheDocument()
    expect(within(screen.getByText('Groupe Santé').closest('li') as HTMLElement).queryByText('Primary')).toBeNull()
  })

  it('says when the contact is linked to no company', async () => {
    renderSheet()
    expect(await screen.findByText('Not linked to any company')).toBeInTheDocument()
  })

  it('loads more activity', async () => {
    state.timeline.hasNextPage = true
    renderSheet()
    fireEvent.click(await screen.findByRole('button', { name: 'Load more' }))
    expect(state.timeline.fetchNextPage).toHaveBeenCalled()
  })

  it('offers Retry when the activity cannot load', async () => {
    state.timeline.isError = true
    renderSheet()
    expect(await screen.findByText("Couldn't load the activity")).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(state.timeline.refetch).toHaveBeenCalled()
  })

  it('says a contact that does not exist is not found, and goes back', async () => {
    state.getContact.mockRejectedValue(new NotFound('gone'))
    const onBack = renderSheet()
    expect(await screen.findByText('Contact not found')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Back to contacts' }))
    expect(onBack).toHaveBeenCalled()
  })

  it('offers Retry when the contact cannot load', { timeout: 10000 }, async () => {
    state.getContact.mockRejectedValue(new Error('down'))
    renderSheet()
    // A failure other than a 404 is tried twice more first, as on the desktop.
    expect(await screen.findByText("Couldn't load this contact", undefined, { timeout: 5000 })).toBeInTheDocument()
    expect(state.getContact).toHaveBeenCalledTimes(3)
    state.getContact.mockResolvedValue({ contact: claire() })
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByRole('heading', { level: 1, name: 'Claire Martin' })).toBeInTheDocument()
  })

  it('goes back to the list', async () => {
    const onBack = renderSheet()
    fireEvent.click(await screen.findByRole('button', { name: 'Contacts' }))
    expect(onBack).toHaveBeenCalled()
  })
})

describe('MobileContactSheet, a blocked address', () => {
  it('says why no email goes to it, and offers nothing to change', async () => {
    state.suppressions = [{ cause: 'hard_bounce', active: true, suppressed_at: '2025-06-01T09:00:00Z' }]
    renderSheet()
    expect(await screen.findByText('No email goes to this address: it bounced on Jun 1, 2025')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Unblock/ })).toBeNull()
  })

  it('says when it could not be read, rather than let the address pass for open', async () => {
    state.suppressionsFail = true
    renderSheet()
    expect(await screen.findByText("Couldn't check whether this address is blocked")).toBeInTheDocument()
  })

  it('says nothing once the block is lifted', async () => {
    state.suppressions = [{ cause: 'hard_bounce', active: false, suppressed_at: '2025-06-01T09:00:00Z' }]
    renderSheet()
    await screen.findByText('Claire Martin')
    expect(screen.queryByText(/goes to this address/)).toBeNull()
  })
})
