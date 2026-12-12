import '../../__tests__/resizeObserverMock'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { App } from 'antd'
import type { Contact } from '../../services/api/contacts'
import type { Company } from '../../services/api/companies'

const navigate = vi.fn()
vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useNavigate: () => navigate
}))
vi.mock('../../services/api/contacts', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../services/api/contacts')>()),
  contactsApi: { list: vi.fn() }
}))
vi.mock('../../services/api/companies', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../services/api/companies')>()),
  companiesApi: { link: vi.fn(), unlink: vi.fn(), setPrimary: vi.fn() }
}))

import { contactsApi } from '../../services/api/contacts'
import { companiesApi } from '../../services/api/companies'
import { CompanyContactsTab } from './CompanyContactsTab'
import { parseEmails } from './parseEmails'
import { ApiError } from '../../services/api/errors'

const company = { id: 'cp', name: 'Clinique du Parc', created_at: '', updated_at: '' } as Company

const link = (companyId: string, name: string, extra: Record<string, unknown> = {}) => ({
  company_id: companyId,
  name,
  is_primary: false,
  primary_explicit: false,
  source: 'api',
  created_at: '2026-03-12T09:00:00Z',
  ...extra
})

const claire = {
  id: 'id-claire',
  email: 'claire@cdp.fr',
  first_name: 'Claire',
  last_name: 'Martin',
  companies: [{ ...link('cp', 'Clinique du Parc'), role: 'Purchasing', is_primary: true, primary_explicit: true }]
} as unknown as Contact
const pauline = {
  id: 'id-pauline',
  email: 'pauline@rs.fr',
  full_name: 'Pauline Morel',
  companies: [
    { ...link('gh', 'Groupe Rhône Santé'), is_primary: true },
    { ...link('cp', 'Clinique du Parc'), role: 'Buyer', created_at: '2026-06-02T09:00:00Z' }
  ]
} as unknown as Contact
// The link was removed between the server's two reads: no entry for this company.
const gone = {
  id: 'id-gone',
  email: 'gone@x.fr',
  companies: [{ ...link('other', 'Other Co'), is_primary: true }]
} as unknown as Contact

const list = vi.mocked(contactsApi.list)

function renderTab(canWrite = true) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const invalidate = vi.spyOn(queryClient, 'invalidateQueries')
  render(
    <QueryClientProvider client={queryClient}>
      <App>
        <CompanyContactsTab workspaceId="ws" company={company} total={3} canWrite={canWrite} />
      </App>
    </QueryClientProvider>
  )
  return { invalidate }
}

const rowOf = (email: string) => screen.getByText(email).closest('tr') as HTMLElement

async function openMenu(email: string) {
  fireEvent.click(within(rowOf(email)).getByRole('button', { name: `Actions for ${email}` }))
  return screen.findByRole('menu')
}

describe('CompanyContactsTab', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    list.mockResolvedValue({ contacts: [claire, pauline, gone] })
  })

  it('reads the contacts of the company with their companies, by pages of 50', async () => {
    renderTab()
    await screen.findByText('claire@cdp.fr')
    expect(list).toHaveBeenCalledWith({
      workspace_id: 'ws',
      company_id: 'cp',
      with_companies: true,
      search: undefined,
      limit: 50,
      cursor: undefined
    })
  })

  it('searches on the server', async () => {
    renderTab()
    await screen.findByText('claire@cdp.fr')
    fireEvent.change(screen.getByPlaceholderText('Name or email'), { target: { value: ' claire ' } })
    await waitFor(() => expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ search: 'claire', company_id: 'cp' })))
  })

  it('shows the role, the date and « This one » or the name of the other primary company', async () => {
    renderTab()
    await screen.findByText('claire@cdp.fr')
    const claireRow = rowOf('claire@cdp.fr')
    expect(within(claireRow).getByText('Purchasing')).toBeTruthy()
    expect(within(claireRow).getByText('This one')).toBeTruthy()
    const paulineRow = rowOf('pauline@rs.fr')
    expect(within(paulineRow).getByText('Buyer')).toBeTruthy()
    expect(within(paulineRow).getByText('Groupe Rhône Santé')).toBeTruthy()
    expect(within(paulineRow).queryByText('This one')).toBeNull()
  })

  it('leaves role, primary company and date empty when the contact has no entry for this company', async () => {
    renderTab()
    await screen.findByText('gone@x.fr')
    const row = rowOf('gone@x.fr')
    expect(within(row).queryByText('This one')).toBeNull()
    expect(within(row).queryByText('Other Co')).toBeNull()
    expect(within(row).getAllByText('—')).toHaveLength(3)
  })

  it('makes the company primary by the contact id, then refreshes', async () => {
    vi.mocked(companiesApi.setPrimary).mockResolvedValue({ contact_id: 'id-pauline', status: 'updated' })
    const { invalidate } = renderTab()
    await screen.findByText('pauline@rs.fr')
    fireEvent.click(within(await openMenu('pauline@rs.fr')).getByText('Make it their primary company'))
    await waitFor(() =>
      expect(companiesApi.setPrimary).toHaveBeenCalledWith({ workspace_id: 'ws', company_id: 'cp', contact_id: 'id-pauline' })
    )
    await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: ['companies', 'ws'] }))
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['contacts', 'ws'] })
  })

  it('does not offer to make primary a company already chosen as primary', async () => {
    renderTab()
    await screen.findByText('claire@cdp.fr')
    const menu = await openMenu('claire@cdp.fr')
    expect(within(menu).getByText('Make it their primary company').closest('li')?.getAttribute('aria-disabled')).toBe('true')
  })

  it('removes the link by the contact id', async () => {
    vi.mocked(companiesApi.unlink).mockResolvedValue({ results: [{ contact_id: 'id-pauline', status: 'unlinked' }] })
    const { invalidate } = renderTab()
    await screen.findByText('pauline@rs.fr')
    fireEvent.click(within(await openMenu('pauline@rs.fr')).getByText('Remove from the company'))
    const confirm = await screen.findByRole('dialog')
    expect(within(confirm).getAllByText('Remove the link to Clinique du Parc?').length).toBeGreaterThan(0)
    expect(companiesApi.unlink).not.toHaveBeenCalled()
    fireEvent.click(within(confirm).getByRole('button', { name: 'Remove' }))
    await waitFor(() =>
      expect(companiesApi.unlink).toHaveBeenCalledWith({
        workspace_id: 'ws',
        company_id: 'cp',
        contacts: [{ contact_id: 'id-pauline' }]
      })
    )
    await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: ['contact', 'ws'] }))
  })

  it('says the company no longer exists when the unlink answers 404', async () => {
    vi.mocked(companiesApi.unlink).mockRejectedValue(new ApiError('Company not found', 404))
    renderTab()
    await screen.findByText('pauline@rs.fr')
    fireEvent.click(within(await openMenu('pauline@rs.fr')).getByText('Remove from the company'))
    const confirm = await screen.findByRole('dialog')
    fireEvent.click(within(confirm).getByRole('button', { name: 'Remove' }))
    expect(await screen.findByText('This company no longer exists.')).toBeTruthy()
  })

  it('edits the role without touching the primary company', async () => {
    vi.mocked(companiesApi.link).mockResolvedValue({ results: [{ contact_id: 'id-pauline', status: 'updated' }] })
    renderTab()
    await screen.findByText('pauline@rs.fr')
    fireEvent.click(within(await openMenu('pauline@rs.fr')).getByText('Edit the role…'))
    const input = await screen.findByDisplayValue('Buyer')
    fireEvent.change(input, { target: { value: 'Head buyer' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() =>
      expect(companiesApi.link).toHaveBeenCalledWith({
        workspace_id: 'ws',
        company_id: 'cp',
        contacts: [{ contact_id: 'id-pauline' }],
        role: 'Head buyer'
      })
    )
  })

  it('opens the contact sheet by its id, and the contacts of the company in Contacts', async () => {
    renderTab()
    await screen.findByText('claire@cdp.fr')
    fireEvent.click(screen.getByText('claire@cdp.fr'))
    expect(navigate).toHaveBeenLastCalledWith(expect.objectContaining({ search: { contact: 'id-claire' } }))
    fireEvent.click(screen.getByRole('button', { name: 'View in Contacts' }))
    expect(navigate).toHaveBeenLastCalledWith(expect.objectContaining({ search: { company_id: 'cp' } }))
  })

  it('links contacts by email and lists those it could not link', async () => {
    vi.mocked(companiesApi.link).mockResolvedValue({
      results: [
        { email: 'a@x.fr', contact_id: 'id-a', status: 'linked' },
        { email: 'nobody@x.fr', status: 'contact_not_found' },
        { email: 'busy@x.fr', contact_id: 'id-busy', status: 'too_many_companies' }
      ]
    })
    renderTab()
    await screen.findByText('claire@cdp.fr')
    fireEvent.click(screen.getByRole('button', { name: /Link contacts/ }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.change(within(dialog).getByPlaceholderText('claire.martin@example.com'), {
      target: { value: 'a@x.fr, nobody@x.fr\nbusy@x.fr A@X.fr' }
    })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Link' }))
    await waitFor(() =>
      expect(companiesApi.link).toHaveBeenCalledWith({
        workspace_id: 'ws',
        company_id: 'cp',
        contacts: [{ email: 'a@x.fr' }, { email: 'nobody@x.fr' }, { email: 'busy@x.fr' }]
      })
    )
    expect(await within(dialog).findByText('2 contacts were not linked:')).toBeTruthy()
    expect(within(dialog).getByText('nobody@x.fr').closest('li')?.textContent).toBe(
      'nobody@x.fr · No contact has this email.'
    )
    expect(within(dialog).getByText('busy@x.fr').closest('li')?.textContent).toBe(
      'busy@x.fr · This contact is already linked to the most companies a contact can have (50).'
    )
    // The field keeps only the emails it could not link.
    expect((within(dialog).getByPlaceholderText('claire.martin@example.com') as HTMLTextAreaElement).value).toBe(
      'nobody@x.fr\nbusy@x.fr'
    )
  })

  it('refuses more than 1,000 emails before sending', async () => {
    renderTab()
    await screen.findByText('claire@cdp.fr')
    fireEvent.click(screen.getByRole('button', { name: /Link contacts/ }))
    const dialog = await screen.findByRole('dialog')
    const many = Array.from({ length: 1001 }, (_, i) => `c${i}@x.fr`).join('\n')
    fireEvent.change(within(dialog).getByPlaceholderText('claire.martin@example.com'), { target: { value: many } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Link' }))
    expect(await within(dialog).findByText('1001 emails: at most 1000 at a time.')).toBeTruthy()
    expect(companiesApi.link).not.toHaveBeenCalled()
  })

  it('without contacts:write, offers neither linking nor the write actions', async () => {
    renderTab(false)
    await screen.findByText('claire@cdp.fr')
    expect(screen.queryByRole('button', { name: /Link contacts/ })).toBeNull()
    const menu = await openMenu('claire@cdp.fr')
    expect(within(menu).getByText('Open the contact')).toBeTruthy()
    expect(within(menu).queryByText('Remove from the company')).toBeNull()
    expect(within(menu).queryByText('Edit the role…')).toBeNull()
  })
})

describe('parseEmails', () => {
  it('splits on lines, commas, semicolons and spaces, keeps each email once and sets aside the rest', () => {
    expect(parseEmails('a@x.fr; b@x.fr\n\nA@x.fr, nope  c@x.fr')).toEqual({
      emails: ['a@x.fr', 'b@x.fr', 'c@x.fr'],
      invalid: ['nope']
    })
  })
})
