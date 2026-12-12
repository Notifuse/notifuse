import '../../__tests__/resizeObserverMock'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { App } from 'antd'
import { createFullPermissions } from '../../services/api/permissions'
import type { Company } from '../../services/api/companies'
import { ApiError } from '../../services/api/errors'
import type { UserPermissions, Workspace } from '../../services/api/types'

vi.mock('../../services/api/companies', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../services/api/companies')>()),
  companiesApi: { get: vi.fn() }
}))
vi.mock('./CompanyContactsTab', () => ({
  CompanyContactsTab: (props: { total: number; canWrite: boolean }) => (
    <div>
      contacts tab {props.total} {props.canWrite ? 'write' : 'read'}
    </div>
  )
}))

import { companiesApi } from '../../services/api/companies'
import { CompanySheet } from './CompanySheet'

const workspace = { id: 'ws', settings: { company_custom_field_labels: { custom_string_1: 'Plan' } } } as unknown as Workspace

const company = {
  id: 'cp',
  name: 'Clinique du Parc',
  external_id: 'crm-10482',
  industry: 'Health',
  employee_count: 320,
  city: 'Lyon',
  country: 'France',
  domains: ['clinique-du-parc.fr', 'cdp-lyon.fr'],
  primary_domain: 'clinique-du-parc.fr',
  custom_string_1: 'Enterprise',
  custom_number_2: 0.4,
  annual_revenue: 1234.5,
  created_at: '2026-03-12T09:14:00Z',
  updated_at: '2026-11-28T14:02:00Z',
  stats: { contact_count: 38, primary_contact_count: 31, last_linked_at: '2026-06-02T09:00:00Z' }
} as Company

function renderSheet(permissions: UserPermissions = createFullPermissions()) {
  const onEdit = vi.fn()
  const onClose = vi.fn()
  render(
    <QueryClientProvider client={new QueryClient()}>
      <App>
        <CompanySheet
          workspace={workspace}
          companyId="cp"
          permissions={permissions}
          nav={{ position: 1, total: 9, context: 'All companies' }}
          onClose={onClose}
          onEdit={onEdit}
        />
      </App>
    </QueryClientProvider>
  )
  return { onEdit, onClose }
}

const aside = () => document.querySelector('[data-company-aside]') as HTMLElement
const header = () => document.querySelector('[data-company-header]') as HTMLElement

describe('CompanySheet', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(companiesApi.get).mockResolvedValue({ company })
  })

  it('shows the header and the figures of the company', async () => {
    renderSheet()
    expect(await screen.findByRole('heading', { name: 'Clinique du Parc' })).toBeTruthy()
    expect(companiesApi.get).toHaveBeenCalledWith({ workspace_id: 'ws', id: 'cp' })
    const head = within(header())
    expect(head.getByText('Lyon, France')).toBeTruthy()
    expect(head.getByText('Added on Mar 12, 2026')).toBeTruthy()
    expect(head.getByText('38')).toBeTruthy()
    expect(head.getByText('of which 31 as primary')).toBeTruthy()
    expect(head.getByText('clinique-du-parc.fr, cdp-lyon.fr')).toBeTruthy()
    // Past a week, the date once.
    expect(head.getAllByText('Jun 2, 2026')).toHaveLength(1)
  })

  it('shows the profile, the custom fields, the domains with the primary one, and the system dates', async () => {
    renderSheet()
    await screen.findByRole('heading', { name: 'Clinique du Parc' })
    const side = within(aside())
    expect(side.getByText('320 employees')).toBeTruthy()
    expect(side.getByText('crm-10482')).toBeTruthy()
    // The named field, and an unnamed one that holds a value.
    expect(side.getByText('Plan')).toBeTruthy()
    expect(side.getByText('Enterprise')).toBeTruthy()
    expect(side.getByText('Custom number 2')).toBeTruthy()
    // Numbers that are not counts keep their decimals.
    expect(side.getByText('0.4')).toBeTruthy()
    expect(side.getByText('1,234.5')).toBeTruthy()
    const primary = side.getByText('clinique-du-parc.fr').closest('li') as HTMLElement
    expect(within(primary).getByText('primary')).toBeTruthy()
    expect(within(side.getByText('cdp-lyon.fr').closest('li') as HTMLElement).queryByText('primary')).toBeNull()
    expect(side.getByText('Created At')).toBeTruthy()
    expect(side.getByText('Updated At')).toBeTruthy()
  })

  it('hands the contacts tab the count and the write right', async () => {
    renderSheet()
    expect(await screen.findByText('contacts tab 38 write')).toBeTruthy()
  })

  it('opens the edit drawer, on the domains from the « + »', async () => {
    const { onEdit } = renderSheet()
    await screen.findByRole('heading', { name: 'Clinique du Parc' })
    fireEvent.click(screen.getByRole('button', { name: 'Edit' }))
    expect(onEdit).toHaveBeenLastCalledWith(company)
    fireEvent.click(screen.getByRole('button', { name: 'Add a domain' }))
    expect(onEdit).toHaveBeenLastCalledWith(company, 'domains')
  })

  it('says the company is not found on a 404', async () => {
    vi.mocked(companiesApi.get).mockRejectedValue(new ApiError('Company not found', 404))
    const { onClose } = renderSheet()
    expect(await screen.findByText('Company not found')).toBeTruthy()
    fireEvent.click(screen.getAllByRole('button', { name: 'Close' }).at(-1)!)
    expect(onClose).toHaveBeenCalled()
  })

  it('without contacts:write, offers neither « Edit » nor « + »', async () => {
    const permissions = createFullPermissions()
    permissions.contacts = { read: true, write: false }
    renderSheet(permissions)
    await screen.findByRole('heading', { name: 'Clinique du Parc' })
    expect(screen.queryByRole('button', { name: 'Edit' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Add a domain' })).toBeNull()
    expect(screen.getByText('contacts tab 38 read')).toBeTruthy()
  })
})
