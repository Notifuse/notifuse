import { describe, it, expect, vi, beforeEach } from 'vitest'

vi.mock('./client', () => ({
  api: { post: vi.fn(async () => ({})), get: vi.fn(async () => ({})) }
}))

import { api } from './client'
import { companiesApi, COMPANY_LINK_SUCCESS } from './companies'

const lastGet = () => new URL(String(vi.mocked(api.get).mock.calls.at(-1)?.[0]), 'https://x.test')
const lastPost = () => vi.mocked(api.post).mock.calls.at(-1)

describe('companies API calls, as the Go handlers read them', () => {
  beforeEach(() => {
    vi.mocked(api.get).mockClear()
    vi.mocked(api.post).mockClear()
  })

  it('lists with the search, the stats, the total and the cursor as query parameters', async () => {
    await companiesApi.list({ workspace_id: 'ws', search: 'ac', with_stats: true, with_total: true, limit: 50 })
    const url = lastGet()
    expect(url.pathname).toBe('/api/companies.list')
    expect(Object.fromEntries(url.searchParams)).toEqual({
      workspace_id: 'ws',
      search: 'ac',
      with_stats: 'true',
      with_total: 'true',
      limit: '50'
    })
    await companiesApi.list({ workspace_id: 'ws', search: '', with_total: false, cursor: 'c1' })
    expect(Object.fromEntries(lastGet().searchParams)).toEqual({ workspace_id: 'ws', cursor: 'c1' })
  })

  it('gets one company by its id', async () => {
    await companiesApi.get({ workspace_id: 'ws', id: 'co1' })
    expect(lastGet().pathname).toBe('/api/companies.get')
    expect(Object.fromEntries(lastGet().searchParams)).toEqual({ workspace_id: 'ws', id: 'co1' })
  })

  it('upserts, with create_only only when asked', async () => {
    await companiesApi.upsert({ workspace_id: 'ws', company: { name: 'Acme', domains: ['acme.com'], city: null }, create_only: true })
    expect(lastPost()).toEqual([
      '/api/companies.upsert',
      { workspace_id: 'ws', company: { name: 'Acme', domains: ['acme.com'], city: null }, create_only: true }
    ])
    await companiesApi.upsert({ workspace_id: 'ws', company: { id: 'co1', name: 'Acme' } })
    expect(lastPost()).toEqual(['/api/companies.upsert', { workspace_id: 'ws', company: { id: 'co1', name: 'Acme' } }])
  })

  it('deletes by id', async () => {
    await companiesApi.delete({ workspace_id: 'ws', id: 'co1' })
    expect(lastPost()).toEqual(['/api/companies.delete', { workspace_id: 'ws', id: 'co1' }])
  })

  it('links without role nor set_primary when they are not given', async () => {
    await companiesApi.link({ workspace_id: 'ws', company_id: 'co1', contacts: [{ contact_id: 'c1' }] })
    expect(lastPost()).toEqual(['/api/companies.link', { workspace_id: 'ws', company_id: 'co1', contacts: [{ contact_id: 'c1' }] }])
  })

  it('sends a role as trimmed text, and an empty or null role as null', async () => {
    await companiesApi.link({ workspace_id: 'ws', company_id: 'co1', contacts: [{ email: 'a@x.com' }], role: '  Buyer ', set_primary: true })
    expect(lastPost()?.[1]).toEqual({ workspace_id: 'ws', company_id: 'co1', contacts: [{ email: 'a@x.com' }], role: 'Buyer', set_primary: true })
    await companiesApi.link({ workspace_id: 'ws', company_id: 'co1', contacts: [{ contact_id: 'c1' }], role: ' ' })
    expect(lastPost()?.[1]).toEqual({ workspace_id: 'ws', company_id: 'co1', contacts: [{ contact_id: 'c1' }], role: null })
    await companiesApi.link({ workspace_id: 'ws', company_id: 'co1', contacts: [{ contact_id: 'c1' }], role: null, set_primary: false })
    expect(lastPost()?.[1]).toEqual({ workspace_id: 'ws', company_id: 'co1', contacts: [{ contact_id: 'c1' }], role: null, set_primary: false })
  })

  it('reads the link results', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ results: [{ contact_id: 'c1', status: 'too_many_companies' }] })
    const response = await companiesApi.link({ workspace_id: 'ws', company_id: 'co1', contacts: [{ contact_id: 'c1' }] })
    expect(response.results[0].status).toBe('too_many_companies')
    expect(COMPANY_LINK_SUCCESS).not.toContain('too_many_companies')
    expect(COMPANY_LINK_SUCCESS).toEqual(['linked', 'updated', 'unchanged', 'unlinked', 'not_linked'])
  })

  it('unlinks the contacts', async () => {
    await companiesApi.unlink({ workspace_id: 'ws', company_id: 'co1', contacts: [{ contact_id: 'c1' }] })
    expect(lastPost()).toEqual(['/api/companies.unlink', { workspace_id: 'ws', company_id: 'co1', contacts: [{ contact_id: 'c1' }] }])
  })

  it('sets the primary company of one contact, answered as one result', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ contact_id: 'c1', status: 'updated' })
    const result = await companiesApi.setPrimary({ workspace_id: 'ws', company_id: 'co1', contact_id: 'c1' })
    expect(lastPost()).toEqual(['/api/companies.setPrimary', { workspace_id: 'ws', company_id: 'co1', contact_id: 'c1' }])
    expect(result.status).toBe('updated')
  })
})
