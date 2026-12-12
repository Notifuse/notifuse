import { describe, it, expect } from 'vitest'
import { QueryClient } from '@tanstack/react-query'
import { companyKeys, invalidateAfterCompanyChange } from './companyQueryKeys'
import { contactKey } from '../contacts/sheet/contactKey'
import { contactsTableKey } from '../contacts/useContactsTableQuery'

describe('invalidateAfterCompanyChange', () => {
  it('refreshes every view a link shows in, of this workspace only', async () => {
    const client = new QueryClient()
    const keys = {
      companyList: companyKeys.list('ws', ''),
      companyDetail: companyKeys.detail('ws', 'co1'),
      triggerPicker: companyKeys.trigger('ws', ''),
      companyContacts: companyKeys.contacts('ws', 'co1', ''),
      sheetByEmail: contactKey('ws', 'ann@x.com'),
      sheetById: ['contact-by-id', 'ws', 'c1'],
      timeline: ['contact_timeline', 'ws', 'ann@x.com'],
      table: contactsTableKey('ws', {}, true),
      segments: ['segments', 'ws', { with_count: true }],
      otherWorkspace: companyKeys.list('other', '')
    }
    for (const key of Object.values(keys)) client.setQueryData(key, 1)
    await invalidateAfterCompanyChange(client, 'ws')
    const stale = (key: readonly unknown[]) => client.getQueryState(key)?.isInvalidated
    for (const [name, key] of Object.entries(keys)) {
      expect(stale(key), name).toBe(name !== 'otherWorkspace')
    }
  })
})
