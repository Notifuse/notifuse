import { describe, it, expect, vi, beforeEach } from 'vitest'
import { api } from './client'
import { contactsApi } from './contacts'

vi.mock('./client', () => ({
  api: { post: vi.fn(), get: vi.fn() }
}))

beforeEach(() => {
  vi.mocked(api.post).mockReset()
  vi.mocked(api.post).mockResolvedValue({ operations: [], linked_by_email_domain: 2 })
})

const sentBody = (): Record<string, unknown> => JSON.parse(JSON.stringify(vi.mocked(api.post).mock.calls[0][1]))

describe('contactsApi.batchImport', () => {
  it('sends the companies of the rows and the domain option when it is on', async () => {
    const result = await contactsApi.batchImport({
      workspace_id: 'ws1',
      contacts: [{ email: 'a@b.c', companies: [{ domain: 'acme.com', role: 'CTO', set_primary: true }] }],
      subscribe_to_lists: ['news'],
      link_companies_by_email_domain: true
    })
    expect(vi.mocked(api.post).mock.calls[0][0]).toBe('/api/contacts.import')
    expect(sentBody()).toEqual({
      workspace_id: 'ws1',
      contacts: [{ email: 'a@b.c', companies: [{ domain: 'acme.com', role: 'CTO', set_primary: true }] }],
      subscribe_to_lists: ['news'],
      link_companies_by_email_domain: true
    })
    expect(result.linked_by_email_domain).toBe(2)
  })

  it('leaves the domain option out when it is off', async () => {
    await contactsApi.batchImport({ workspace_id: 'ws1', contacts: [{ email: 'a@b.c' }], link_companies_by_email_domain: false })
    expect(sentBody()).toEqual({ workspace_id: 'ws1', contacts: [{ email: 'a@b.c' }] })
  })
})
