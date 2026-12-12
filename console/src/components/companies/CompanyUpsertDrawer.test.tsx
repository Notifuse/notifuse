import dayjs from 'dayjs'
import '../../__tests__/resizeObserverMock'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { App } from 'antd'
import type { Company } from '../../services/api/companies'
import { ApiError } from '../../services/api/errors'
import type { Workspace } from '../../services/api/types'

vi.mock('../../services/api/companies', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../services/api/companies')>()),
  companiesApi: { get: vi.fn(), upsert: vi.fn() }
}))

import { companiesApi } from '../../services/api/companies'
import { CompanyUpsertDrawer } from './CompanyUpsertDrawer'
import { companyInputOf } from './companyInput'

const workspace = { id: 'ws', settings: { company_custom_field_labels: { custom_string_1: 'Plan' } } } as unknown as Workspace

const existing = {
  id: 'cp',
  name: 'Clinique du Parc',
  external_id: 'crm-1',
  industry: 'Health',
  city: 'Lyon',
  domains: ['cdp.fr', 'cdp-lyon.fr'],
  primary_domain: 'cdp.fr',
  custom_string_1: 'Enterprise',
  created_at: '',
  updated_at: ''
} as Company

function renderDrawer(company?: Company) {
  const onSaved = vi.fn()
  const onOpenCompany = vi.fn()
  render(
    <App>
      <CompanyUpsertDrawer
        workspace={workspace}
        workspaceId="ws"
        company={company}
        onClose={vi.fn()}
        onSaved={onSaved}
        onOpenCompany={onOpenCompany}
      />
    </App>
  )
  return { onSaved, onOpenCompany }
}

const field = (label: string) => screen.getByLabelText(label) as HTMLInputElement

async function createWithName(name: string) {
  fireEvent.change(field('Name'), { target: { value: name } })
  fireEvent.click(screen.getByRole('button', { name: 'Create' }))
}

describe('companyInputOf', () => {
  it('sends an emptied field as null on edit, so that it is cleared', () => {
    const input = companyInputOf({ name: ' Acme ', domains: [], industry: '', employee_count: null, custom_string_1: '' }, ['custom_string_1'], 'cp')
    expect(input).toMatchObject({ id: 'cp', name: 'Acme', domains: [], industry: null, employee_count: null, custom_string_1: null })
  })

  it('leaves out what is empty on creation', () => {
    const input = companyInputOf({ name: 'Acme', domains: ['acme.com'], city: ' Lyon ', industry: '' }, [], undefined)
    expect(input).toEqual({ name: 'Acme', domains: ['acme.com'], city: 'Lyon' })
  })

  it('keeps the primary domain only when it is one of the domains', () => {
    expect(companyInputOf({ name: 'A', domains: ['a.fr', 'b.fr'], primary_domain: 'b.fr' }, [], undefined).primary_domain).toBe('b.fr')
    expect(companyInputOf({ name: 'A', domains: ['a.fr'], primary_domain: 'b.fr' }, [], undefined).primary_domain).toBeUndefined()
  })

  it('parses the JSON fields and sends dates as ISO', () => {
    const input = companyInputOf(
      { name: 'A', custom_json_1: '{"a":1}', custom_datetime_1: dayjs('2026-03-12T09:14:00Z') },
      ['custom_json_1', 'custom_datetime_1'],
      undefined
    )
    expect(input.custom_json_1).toEqual({ a: 1 })
    expect(input.custom_datetime_1).toBe('2026-03-12T09:14:00.000Z')
  })
})

describe('CompanyUpsertDrawer', () => {
  beforeEach(() => vi.clearAllMocks())

  it('creates with create_only, never updating a company that exists', async () => {
    const created = { ...existing, id: 'new', name: 'Acme' }
    vi.mocked(companiesApi.upsert).mockResolvedValue({ company: created, created: true })
    const { onSaved } = renderDrawer()
    await createWithName('Acme')
    await waitFor(() =>
      expect(companiesApi.upsert).toHaveBeenCalledWith({ workspace_id: 'ws', company: { name: 'Acme', domains: [] }, create_only: true })
    )
    expect(onSaved).toHaveBeenCalledWith(created, true)
  })

  it('edits by id, with the named custom field', async () => {
    vi.mocked(companiesApi.upsert).mockResolvedValue({ company: existing, created: false })
    renderDrawer(existing)
    expect(field("Plan").value).toBe("Enterprise")
    fireEvent.change(field('Industry'), { target: { value: '' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(companiesApi.upsert).toHaveBeenCalled())
    const call = vi.mocked(companiesApi.upsert).mock.calls[0][0]
    expect(call.create_only).toBe(false)
    expect(call.company).toEqual({ id: 'cp', industry: null })
  })

  it('sends only the changed phone on an edit, so that domains saved meanwhile by someone else are kept', async () => {
    vi.mocked(companiesApi.upsert).mockResolvedValue({ company: existing, created: false })
    renderDrawer(existing)
    fireEvent.change(field('Phone'), { target: { value: '+33 4 00 00 00 00' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(companiesApi.upsert).toHaveBeenCalled())
    expect(vi.mocked(companiesApi.upsert).mock.calls[0][0].company).toEqual({ id: 'cp', phone: '+33 4 00 00 00 00' })
  })

  it('shows the refusal of a primary domain that someone else removed meanwhile', async () => {
    vi.mocked(companiesApi.upsert).mockRejectedValue(new ApiError("primary_domain must be one of the company's domains", 400))
    renderDrawer(existing)
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText("primary_domain must be one of the company's domains")).toBeTruthy()
  })

  it('names the company that already exists and offers to open it', async () => {
    vi.mocked(companiesApi.upsert).mockRejectedValue(
      new ApiError('company already exists', 409, { error: 'company already exists', company_id: 'cp' })
    )
    vi.mocked(companiesApi.get).mockResolvedValue({ company: existing })
    const { onOpenCompany } = renderDrawer()
    await createWithName('Clinique')
    expect(await screen.findByText('A company with this external ID or domain already exists: Clinique du Parc.')).toBeTruthy()
    expect(companiesApi.get).toHaveBeenCalledWith({ workspace_id: 'ws', id: 'cp' })
    fireEvent.click(screen.getByRole('button', { name: 'Open it' }))
    expect(onOpenCompany).toHaveBeenCalledWith('cp')
  })

  it('says the company found is being deleted when it can no longer be read', async () => {
    vi.mocked(companiesApi.upsert).mockRejectedValue(
      new ApiError('company already exists', 409, { error: 'company already exists', company_id: 'cp' })
    )
    vi.mocked(companiesApi.get).mockRejectedValue(new ApiError('Company not found', 404))
    renderDrawer()
    await createWithName('Clinique')
    expect(await screen.findByText('A company with this external ID or domain is being deleted. Try again in a moment.')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Open it' })).toBeNull()
  })

  it('shows a domain taken by another company on the domains field, with its name', async () => {
    vi.mocked(companiesApi.upsert).mockRejectedValue(
      new ApiError('domain taken', 409, { error: 'domain taken', company_id: 'gh', domain: 'cdp.fr' })
    )
    vi.mocked(companiesApi.get).mockResolvedValue({ company: { ...existing, id: 'gh', name: 'Groupe Santé' } })
    const { onOpenCompany } = renderDrawer()
    await createWithName('Clinique')
    expect(await screen.findByText('cdp.fr already belongs to Groupe Santé.')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Open that company' }))
    expect(onOpenCompany).toHaveBeenCalledWith('gh')
  })

  it('explains an identity conflict', async () => {
    vi.mocked(companiesApi.upsert).mockRejectedValue(
      new ApiError('the identifiers designate different companies', 409, { error: 'the identifiers designate different companies' })
    )
    renderDrawer()
    await createWithName('Clinique')
    expect(await screen.findByText('The external ID and the first domain belong to two different companies.')).toBeTruthy()
  })

  it('says on an edit that another company has the external ID or the first domain', async () => {
    vi.mocked(companiesApi.upsert).mockRejectedValue(
      new ApiError('the identifiers designate different companies', 409, { error: 'the identifiers designate different companies' })
    )
    renderDrawer(existing)
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('Another company already has this external ID or this first domain.')).toBeTruthy()
  })

  it('says that a company deleted elsewhere during the edit no longer exists', async () => {
    vi.mocked(companiesApi.upsert).mockRejectedValue(new ApiError('Company not found', 404))
    renderDrawer(existing)
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByText('This company no longer exists.')).toBeTruthy()
  })

  it.each([
    ['this is a webmail domain shared by many people: a company cannot use it as its domain'],
    ['domains[0]: domain is required'],
    ['domains: at most 100 per company']
  ])('shows the 400 « %s » on the domains field', async (text) => {
    vi.mocked(companiesApi.upsert).mockRejectedValue(new ApiError(text, 400))
    renderDrawer()
    await createWithName('Clinique')
    const error = await screen.findByText(text)
    expect(error.closest('.ant-form-item')?.querySelector('label')?.textContent).toBe('Domains')
  })

  it('shows a refused name on the name field', async () => {
    vi.mocked(companiesApi.upsert).mockRejectedValue(new ApiError('name is required to create a company', 400))
    renderDrawer()
    await createWithName('x')
    const error = await screen.findByText('name is required to create a company')
    expect(error.closest('.ant-form-item')?.querySelector('label')?.textContent).toBe('Name')
  })

  it('asks for the primary domain only once there are two domains', async () => {
    renderDrawer({ ...existing, domains: ['cdp.fr'] })
    const item = () => screen.getByText('Primary domain').closest('.ant-form-item') as HTMLElement
    await waitFor(() => expect(item().className).toContain('ant-form-item-hidden'))
  })

  it('refuses an empty name before sending', async () => {
    renderDrawer()
    await createWithName('   ')
    expect(await screen.findByText('The company needs a name.')).toBeTruthy()
    expect(companiesApi.upsert).not.toHaveBeenCalled()
  })
})
