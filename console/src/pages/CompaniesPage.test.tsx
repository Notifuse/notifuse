import '../__tests__/resizeObserverMock'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { App } from 'antd'
import { createFullPermissions } from '../services/api/permissions'
import type { Company } from '../services/api/companies'
import type { UserPermissions } from '../services/api/types'

const state = vi.hoisted(() => ({
  search: {} as Record<string, unknown>,
  navigate: vi.fn(),
  permissions: null as UserPermissions | null,
  workspace: {
    id: 'ws',
    name: 'Workspace',
    settings: { timezone: 'UTC', company_custom_field_labels: { custom_string_1: 'Plan' } as Record<string, string> }
  }
}))

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useNavigate: () => state.navigate,
  useParams: () => ({ workspaceId: 'ws' }),
  useSearch: () => state.search
}))
vi.mock('../contexts/AuthContext', () => ({
  useAuth: () => ({ workspaces: [state.workspace] }),
  useWorkspacePermissions: () => ({ permissions: state.permissions, loading: false })
}))
vi.mock('../services/api/companies', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../services/api/companies')>()),
  companiesApi: { list: vi.fn(), delete: vi.fn(), get: vi.fn() }
}))
// The sheet, the rail and the drawer have their own tests.
vi.mock('../components/companies/CompanySheet', () => ({
  CompanySheet: (props: { companyId?: string; nav: { position?: number; total?: number } }) =>
    props.companyId ? (
      <div>
        sheet {props.companyId} {props.nav.position}/{props.nav.total}
      </div>
    ) : null
}))
vi.mock('../components/companies/CompaniesRail', () => ({
  CompaniesRail: () => <nav>rail</nav>
}))
vi.mock('../components/companies/CompanyUpsertDrawer', () => ({
  CompanyUpsertDrawer: () => <div>upsert drawer</div>
}))

import { companiesApi } from '../services/api/companies'
import { ApiError } from '../services/api/errors'
import { CompaniesPage } from './CompaniesPage'

const company = (id: string, name: string, extra: Partial<Company> = {}): Company =>
  ({
    id,
    name,
    domains: [`${id}.fr`],
    primary_domain: `${id}.fr`,
    created_at: '2026-03-12T09:00:00Z',
    updated_at: '2026-03-12T09:00:00Z',
    stats: { contact_count: 3, primary_contact_count: 2 },
    ...extra
  }) as Company

const list = vi.mocked(companiesApi.list)

function renderPage() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const invalidate = vi.spyOn(queryClient, 'invalidateQueries')
  render(
    <QueryClientProvider client={queryClient}>
      <App>
        <CompaniesPage />
      </App>
    </QueryClientProvider>
  )
  return { invalidate }
}

const rowOf = (name: string) => screen.getByText(name).closest('tr') as HTMLElement

describe('CompaniesPage', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    localStorage.clear()
    state.search = {}
    state.permissions = createFullPermissions()
    list.mockResolvedValue({
      companies: [
        company('cp', 'Clinique du Parc', { industry: 'Health', employee_count: 1850, city: 'Lyon', country: 'FR', custom_string_1: 'Enterprise', external_id: 'crm-1' }),
        company('gh', 'Groupe Santé')
      ],
      total: 2
    })
  })

  it('reads the first page with the stats and the total, and shows the count', async () => {
    renderPage()
    await screen.findByText('Clinique du Parc')
    expect(list).toHaveBeenCalledWith({
      workspace_id: 'ws',
      search: undefined,
      with_stats: true,
      with_total: true,
      limit: 50,
      cursor: undefined
    })
    expect(screen.getByText('2 companies')).toBeTruthy()
  })

  it('shows the default columns, the named custom field included', async () => {
    renderPage()
    await screen.findByText('Clinique du Parc')
    const headers = screen.getAllByRole('columnheader').map((th) => th.textContent)
    expect(headers).toEqual(
      expect.arrayContaining(['Company', 'Domains', 'Contacts', 'Industry', 'Employees', 'City', 'Plan', 'External ID', 'Added'])
    )
    expect(headers).not.toContain('Phone')
    const row = within(rowOf('Clinique du Parc'))
    expect(row.getByText('Health')).toBeTruthy()
    expect(row.getByText('1,850')).toBeTruthy()
    expect(row.getByText('Lyon, FR')).toBeTruthy()
    expect(row.getByText('Enterprise')).toBeTruthy()
    expect(row.getByText('crm-1')).toBeTruthy()
  })

  it('shows a fractional revenue and custom number with their decimals', async () => {
    state.workspace = {
      ...state.workspace,
      settings: { ...state.workspace.settings, company_custom_field_labels: { custom_number_1: 'Score' } }
    }
    localStorage.setItem('company_columns_visibility', JSON.stringify({ annual_revenue: true }))
    list.mockResolvedValue({
      companies: [company('cp', 'Clinique du Parc', { annual_revenue: 0.4, custom_number_1: 2.75, employee_count: 12 })],
      total: 1
    })
    try {
      renderPage()
      await screen.findByText('Clinique du Parc')
      const row = within(rowOf('Clinique du Parc'))
      expect(row.getByText('0.4')).toBeTruthy()
      expect(row.getByText('2.75')).toBeTruthy()
      expect(row.getByText('12')).toBeTruthy()
    } finally {
      state.workspace = {
        ...state.workspace,
        settings: { ...state.workspace.settings, company_custom_field_labels: { custom_string_1: 'Plan' } }
      }
    }
  })

  it('searches on the server after a pause', async () => {
    renderPage()
    await screen.findByText('Clinique du Parc')
    fireEvent.change(screen.getByPlaceholderText('Name, domain or external ID'), { target: { value: 'clin' } })
    await waitFor(() => expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ search: 'clin', with_total: true })))
  })

  it('loads the next page by its cursor, without counting again', async () => {
    list.mockResolvedValueOnce({ companies: [company('cp', 'Clinique du Parc')], next_cursor: 'c2', total: 2 })
    list.mockResolvedValueOnce({ companies: [company('gh', 'Groupe Santé')] })
    renderPage()
    expect(await screen.findByText('1 of 2 companies')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Load 50 more' }))
    await screen.findByText('Groupe Santé')
    expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ cursor: 'c2', with_total: false }))
    expect(screen.getByText('2 companies')).toBeTruthy()
  })

  it('keeps the count of every company next to the title during a search', async () => {
    list.mockImplementation(async (params) =>
      params.search ? { companies: [company('cp', 'Clinique du Parc')], total: 1 } : { companies: [company('gh', 'Groupe Santé')], total: 48 }
    )
    renderPage()
    const title = await screen.findByRole('heading', { name: 'All companies' })
    await waitFor(() => expect(title.parentElement).toHaveTextContent('All companies48'))
    fireEvent.change(screen.getByPlaceholderText('Name, domain or external ID'), { target: { value: 'clin' } })
    expect(await screen.findByText('1 company')).toBeTruthy()
    expect(title.parentElement).toHaveTextContent('All companies48')
  })

  it('says when there is no company yet, or none matching', async () => {
    list.mockResolvedValue({ companies: [], total: 0 })
    renderPage()
    expect(await screen.findByText('No company yet.')).toBeTruthy()
    fireEvent.change(screen.getByPlaceholderText('Name, domain or external ID'), { target: { value: 'zzz' } })
    expect(await screen.findByText('No company matches « zzz ».')).toBeTruthy()
  })

  it('offers to retry when the list fails', async () => {
    list.mockRejectedValue(new Error('boom'))
    renderPage()
    expect(await screen.findByRole('button', { name: /Retry/ })).toBeTruthy()
  })

  it('opens a company from its row, with its place among the loaded ones', async () => {
    renderPage()
    await screen.findByText('Groupe Santé')
    fireEvent.click(screen.getByText('Groupe Santé'))
    expect(state.navigate).toHaveBeenCalledWith(expect.objectContaining({ search: { company: 'gh' } }))
  })

  it('shows the sheet of the company in the URL', async () => {
    state.search = { company: 'gh' }
    renderPage()
    expect(await screen.findByText('sheet gh 2/2')).toBeTruthy()
  })

  it('deletes after confirming, then says the deletion is in progress', async () => {
    vi.mocked(companiesApi.delete).mockResolvedValue({ status: 'deleting' })
    const { invalidate } = renderPage()
    await screen.findByText('Groupe Santé')
    fireEvent.click(within(rowOf('Groupe Santé')).getByRole('button', { name: 'Actions for Groupe Santé' }))
    fireEvent.click(within(await screen.findByRole('menu')).getByText('Delete'))
    const confirm = await screen.findByRole('dialog')
    expect(within(confirm).getAllByText('Delete Groupe Santé?').length).toBeGreaterThan(0)
    fireEvent.click(within(confirm).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(companiesApi.delete).toHaveBeenCalledWith({ workspace_id: 'ws', id: 'gh' }))
    expect(
      await screen.findByText('Deletion of Groupe Santé in progress: its links are removed in the background.')
    ).toBeTruthy()
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['companies', 'ws'] })
  })

  it('says a company deleted elsewhere no longer exists, and reads the list again', async () => {
    vi.mocked(companiesApi.delete).mockRejectedValue(new ApiError('Company not found', 404))
    const { invalidate } = renderPage()
    await screen.findByText('Groupe Santé')
    fireEvent.click(within(rowOf('Groupe Santé')).getByRole('button', { name: 'Actions for Groupe Santé' }))
    fireEvent.click(within(await screen.findByRole('menu')).getByText('Delete'))
    const confirm = await screen.findByRole('dialog')
    fireEvent.click(within(confirm).getByRole('button', { name: 'Delete' }))
    expect(await screen.findByText('This company no longer exists.')).toBeTruthy()
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['companies', 'ws'] })
  })

  it('opens the creation drawer', async () => {
    renderPage()
    await screen.findByText('Clinique du Parc')
    fireEvent.click(screen.getByRole('button', { name: /New company/ }))
    expect(screen.getByText('upsert drawer')).toBeTruthy()
  })

  it('without contacts:write, offers neither « New company » nor « Delete »', async () => {
    state.permissions = createFullPermissions()
    state.permissions.contacts = { read: true, write: false }
    renderPage()
    await screen.findByText('Groupe Santé')
    expect(screen.queryByRole('button', { name: /New company/ })).toBeNull()
    fireEvent.click(within(rowOf('Groupe Santé')).getByRole('button', { name: 'Actions for Groupe Santé' }))
    const menu = await screen.findByRole('menu')
    expect(within(menu).getByText('Open')).toBeTruthy()
    expect(within(menu).queryByText('Delete')).toBeNull()
  })
})
