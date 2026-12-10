import '../../../__tests__/resizeObserverMock'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { App } from 'antd'
import type { Contact } from '../../../services/api/contacts'
import type { Company, ContactCompany } from '../../../services/api/companies'
import { ApiError } from '../../../services/api/errors'
import type { Workspace } from '../../../services/api/types'

const navigate = vi.fn()
vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useNavigate: () => navigate
}))
vi.mock('../../../services/api/companies', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../../services/api/companies')>()),
  companiesApi: { list: vi.fn(), get: vi.fn(), upsert: vi.fn(), link: vi.fn(), unlink: vi.fn(), setPrimary: vi.fn() }
}))

import { companiesApi } from '../../../services/api/companies'
import { ContactCompaniesCard } from './ContactCompaniesCard'

const workspace = { id: 'ws', settings: { timezone: 'UTC' } } as unknown as Workspace

const link = (id: string, name: string, extra: Partial<ContactCompany> = {}): ContactCompany => ({
  company_id: id,
  name,
  is_primary: false,
  primary_explicit: false,
  source: 'api',
  created_at: '2026-03-12T09:00:00Z',
  ...extra
})

const contactWith = (companies: ContactCompany[]) =>
  ({ id: 'id-claire', email: 'claire@cdp.fr', first_name: 'Claire', last_name: 'Martin', companies }) as unknown as Contact

const company = (id: string, name: string, contacts = 3): Company =>
  ({ id, name, primary_domain: `${id}.fr`, created_at: '', updated_at: '', stats: { contact_count: contacts, primary_contact_count: 0 } }) as Company

function renderCard(contact: Contact, canWrite = true) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const invalidate = vi.spyOn(queryClient, 'invalidateQueries')
  render(
    <QueryClientProvider client={queryClient}>
      <App>
        <ContactCompaniesCard workspace={workspace} contact={contact} canWrite={canWrite} />
      </App>
    </QueryClientProvider>
  )
  return { invalidate }
}

const item = (id: string) => document.querySelector(`[data-contact-company="${id}"]`) as HTMLElement

async function openMenu(name: string) {
  fireEvent.click(screen.getByRole('button', { name: `Actions for ${name}` }))
  return screen.findByRole('menu')
}

async function openLinkModal() {
  fireEvent.click(screen.getAllByRole('button', { name: 'Link to a company' })[0])
  return screen.findByRole('dialog')
}

async function pick(dialog: HTMLElement, name: string) {
  fireEvent.mouseDown(within(dialog).getByRole('combobox'))
  fireEvent.click(await screen.findByText(name, { selector: '.ant-select-item-option-content *' }))
}

describe('ContactCompaniesCard', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(companiesApi.list).mockResolvedValue({
      companies: [company('cp', 'Clinique du Parc'), company('bl', 'Banque Lumen', 12)]
    })
  })

  it('shows the companies in the order of the API, the primary marked, with role and date', () => {
    renderCard(
      contactWith([
        link('cp', 'Clinique du Parc', { is_primary: true, primary_explicit: true, role: 'Purchasing' }),
        link('gh', 'Groupe Rhône Santé')
      ])
    )
    const names = Array.from(document.querySelectorAll('[data-contact-company]')).map((li) => li.getAttribute('data-contact-company'))
    expect(names).toEqual(['cp', 'gh'])
    expect(within(item('cp')).getByText('Primary')).toBeTruthy()
    expect(within(item('cp')).getByText('Purchasing')).toBeTruthy()
    expect(within(item('cp')).getByText('since Mar 12, 2026')).toBeTruthy()
    expect(within(item('gh')).queryByText('Primary')).toBeNull()
    expect(within(item('gh')).getByText('No role')).toBeTruthy()
  })

  it('offers to set as primary an effective primary taken as the oldest link, not one already chosen', async () => {
    renderCard(contactWith([link('cp', 'Clinique du Parc', { is_primary: true })]))
    expect(within(await openMenu('Clinique du Parc')).getByText('Set as primary')).toBeTruthy()
  })

  it('does not offer to set as primary the chosen primary company', async () => {
    renderCard(contactWith([link('cp', 'Clinique du Parc', { is_primary: true, primary_explicit: true })]))
    expect(within(await openMenu('Clinique du Parc')).queryByText('Set as primary')).toBeNull()
  })

  it('sets the primary company by the contact id', async () => {
    vi.mocked(companiesApi.setPrimary).mockResolvedValue({ contact_id: 'id-claire', status: 'updated' })
    const { invalidate } = renderCard(
      contactWith([link('cp', 'Clinique du Parc', { is_primary: true, primary_explicit: true }), link('gh', 'Groupe Rhône Santé')])
    )
    fireEvent.click(within(await openMenu('Groupe Rhône Santé')).getByText('Set as primary'))
    await waitFor(() =>
      expect(companiesApi.setPrimary).toHaveBeenCalledWith({ workspace_id: 'ws', company_id: 'gh', contact_id: 'id-claire' })
    )
    await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: ['contact', 'ws'] }))
  })

  it('says the company is gone when setPrimary answers 404 Company not found', async () => {
    vi.mocked(companiesApi.setPrimary).mockRejectedValue(new ApiError('Company not found', 404))
    renderCard(contactWith([link('gh', 'Groupe Rhône Santé')]))
    fireEvent.click(within(await openMenu('Groupe Rhône Santé')).getByText('Set as primary'))
    expect(await screen.findByText('This company no longer exists.')).toBeTruthy()
  })

  it('edits the role without set_primary, and sends an emptied role as null', async () => {
    vi.mocked(companiesApi.link).mockResolvedValue({ results: [{ contact_id: 'id-claire', status: 'updated' }] })
    renderCard(contactWith([link('cp', 'Clinique du Parc', { role: 'Purchasing', is_primary: true })]))
    fireEvent.click(within(await openMenu('Clinique du Parc')).getByText('Edit the role…'))
    fireEvent.change(await screen.findByDisplayValue('Purchasing'), { target: { value: '  ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() =>
      expect(companiesApi.link).toHaveBeenCalledWith({
        workspace_id: 'ws',
        company_id: 'cp',
        contacts: [{ contact_id: 'id-claire' }],
        role: null
      })
    )
    expect(Object.keys(vi.mocked(companiesApi.link).mock.calls[0][0])).not.toContain('set_primary')
  })

  it('warns that a link removed meanwhile is created again with the role', async () => {
    vi.mocked(companiesApi.link).mockResolvedValue({ results: [{ contact_id: 'id-claire', status: 'linked' }] })
    renderCard(contactWith([link('cp', 'Clinique du Parc', { role: 'Purchasing' })]))
    fireEvent.click(within(await openMenu('Clinique du Parc')).getByText('Edit the role…'))
    fireEvent.change(await screen.findByDisplayValue('Purchasing'), { target: { value: 'Head' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(
      await screen.findByText('The link had been removed in the meantime: it is created again, with this role.')
    ).toBeTruthy()
  })

  it('removes a link after confirming', async () => {
    vi.mocked(companiesApi.unlink).mockResolvedValue({ results: [{ contact_id: 'id-claire', status: 'not_linked' }] })
    renderCard(contactWith([link('cp', 'Clinique du Parc')]))
    fireEvent.click(within(await openMenu('Clinique du Parc')).getByText('Remove the link'))
    const confirm = await screen.findByRole('dialog')
    fireEvent.click(within(confirm).getByRole('button', { name: 'Remove' }))
    await waitFor(() =>
      expect(companiesApi.unlink).toHaveBeenCalledWith({
        workspace_id: 'ws',
        company_id: 'cp',
        contacts: [{ contact_id: 'id-claire' }]
      })
    )
    // not_linked: already gone, which is what was asked.
    expect(await screen.findByText('Link to Clinique du Parc removed.')).toBeTruthy()
  })

  it('opens the company sheet', async () => {
    renderCard(contactWith([link('cp', 'Clinique du Parc')]))
    fireEvent.click(screen.getByRole('button', { name: 'Clinique du Parc' }))
    expect(navigate).toHaveBeenCalledWith(expect.objectContaining({ search: { company: 'cp' } }))
  })

  it('shows the empty state with a link button', () => {
    renderCard(contactWith([]))
    expect(screen.getByText('This contact is not linked to any company.')).toBeTruthy()
    expect(screen.getAllByRole('button', { name: 'Link to a company' })).toHaveLength(2)
  })

  it('without contacts:write, shows the companies and only the action that opens them', async () => {
    renderCard(contactWith([link('cp', 'Clinique du Parc')]), false)
    expect(screen.queryByRole('button', { name: 'Link to a company' })).toBeNull()
    const menu = await openMenu('Clinique du Parc')
    expect(within(menu).getByText('Open the company')).toBeTruthy()
    expect(within(menu).queryByText('Set as primary')).toBeNull()
    expect(within(menu).queryByText('Edit the role…')).toBeNull()
    expect(within(menu).queryByText('Remove the link')).toBeNull()
  })
})

describe('LinkCompanyModal', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(companiesApi.list).mockResolvedValue({
      companies: [company('cp', 'Clinique du Parc'), company('bl', 'Banque Lumen', 12)]
    })
  })

  it('searches the companies with their stats, and marks those already linked', async () => {
    renderCard(contactWith([link('cp', 'Clinique du Parc', { is_primary: true })]))
    const dialog = await openLinkModal()
    fireEvent.mouseDown(within(dialog).getByRole('combobox'))
    await waitFor(() =>
      expect(companiesApi.list).toHaveBeenCalledWith({ workspace_id: 'ws', search: undefined, with_stats: true, limit: 20 })
    )
    const linked = await screen.findByText('Clinique du Parc', { selector: '.ant-select-item-option-content *' })
    expect(linked.closest('.ant-select-item-option')?.className).toContain('ant-select-item-option-disabled')
    expect(screen.getByText('bl.fr · 12 contacts')).toBeTruthy()
    expect(screen.getByText('cp.fr · 3 contacts · already linked')).toBeTruthy()
  })

  it('links with the role and without set_primary when the box is unchecked', async () => {
    vi.mocked(companiesApi.link).mockResolvedValue({ results: [{ contact_id: 'id-claire', status: 'linked' }] })
    const { invalidate } = renderCard(contactWith([link('cp', 'Clinique du Parc', { is_primary: true })]))
    const dialog = await openLinkModal()
    expect(within(dialog).getByText(/Today: Clinique du Parc\. The primary company fills \{\{ contact\.company \}\} in emails\./)).toBeTruthy()
    await pick(dialog, 'Banque Lumen')
    fireEvent.change(within(dialog).getByPlaceholderText('e.g. Head of purchasing'), { target: { value: 'GDPR consultant' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Link' }))
    await waitFor(() =>
      expect(companiesApi.link).toHaveBeenCalledWith({
        workspace_id: 'ws',
        company_id: 'bl',
        contacts: [{ contact_id: 'id-claire' }],
        role: 'GDPR consultant',
        set_primary: undefined
      })
    )
    await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: ['companies', 'ws'] }))
  })

  it('makes it the primary company when the box is checked', async () => {
    vi.mocked(companiesApi.link).mockResolvedValue({ results: [{ contact_id: 'id-claire', status: 'linked' }] })
    renderCard(contactWith([]))
    const dialog = await openLinkModal()
    await pick(dialog, 'Banque Lumen')
    fireEvent.click(within(dialog).getByRole('checkbox'))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Link' }))
    await waitFor(() =>
      expect(companiesApi.link).toHaveBeenCalledWith(expect.objectContaining({ company_id: 'bl', set_primary: true }))
    )
  })

  it('keeps the window open on a failed result', async () => {
    vi.mocked(companiesApi.link).mockResolvedValue({ results: [{ contact_id: 'id-claire', status: 'too_many_companies' }] })
    renderCard(contactWith([]))
    const dialog = await openLinkModal()
    await pick(dialog, 'Banque Lumen')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Link' }))
    expect(
      await screen.findByText('This contact is already linked to the most companies a contact can have (50).')
    ).toBeTruthy()
    expect(screen.getByRole('dialog')).toBeTruthy()
  })

  it('says the company is gone on a 404', async () => {
    vi.mocked(companiesApi.link).mockRejectedValue(new ApiError('Company not found', 404))
    renderCard(contactWith([]))
    const dialog = await openLinkModal()
    await pick(dialog, 'Banque Lumen')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Link' }))
    expect(await screen.findByText('This company no longer exists.')).toBeTruthy()
  })

  it('refuses before sending when the contact already has 50 companies', async () => {
    renderCard(contactWith(Array.from({ length: 50 }, (_, i) => link(`c${i}`, `Company ${i}`))))
    const dialog = await openLinkModal()
    expect(within(dialog).getByText(/already linked to the most companies a contact can have \(50\)/)).toBeTruthy()
    expect(within(dialog).getByRole('button', { name: 'Link' }).hasAttribute('disabled')).toBe(true)
    expect(companiesApi.list).not.toHaveBeenCalled()
  })
})
