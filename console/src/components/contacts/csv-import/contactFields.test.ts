import { describe, it, expect, vi } from 'vitest'
import { renderHook } from '@testing-library/react'
import {
  assignColumn,
  autoMapColumns,
  companyEntryOfRow,
  designatesContact,
  hasIdentifierColumn,
  idColumnHoldsForeignIds,
  mappingsForHeaders,
  rowToContact,
  useContactImportFields,
  type ContactImportField
} from './contactFields'

vi.mock('../../../contexts/AuthContext', () => ({
  useAuth: () => ({
    workspaces: [{ id: 'ws1', settings: { custom_field_labels: { custom_string_1: 'Company' } } }]
  })
}))

const fields: ContactImportField[] = [
  { key: 'email', label: 'Email', group: 'required' },
  { key: 'first_name', label: 'First Name', group: 'basic' },
  { key: 'custom_string_1', label: 'Company', group: 'custom' }
]

describe('useContactImportFields', () => {
  it('puts email first, then the standard fields, then the custom ones under their workspace label', () => {
    const { result } = renderHook(() => useContactImportFields('ws1'))
    const list = result.current
    expect(list[0]).toEqual({ key: 'email', label: 'Email', group: 'required' })
    // The contact's id is offered among them: a row can designate its contact by it.
    expect(list.filter((f) => f.group === 'basic').map((f) => f.key)).toContain('id')
    expect(list.find((f) => f.key === 'id')?.label).toBe('Contact ID')
    expect(list.filter((f) => f.group === 'custom')).toHaveLength(20)
    expect(list.find((f) => f.key === 'custom_string_1')?.label).toBe('Company')
  })

  it('offers every contact field the export writes, so an exported file imports whole', () => {
    const { result } = renderHook(() => useContactImportFields('ws1'))
    const exported = [
      'email', 'external_id', 'first_name', 'last_name', 'full_name', 'phone', 'timezone', 'language', 'country',
      'address_line_1', 'address_line_2', 'state', 'postcode', 'job_title', 'tracking_opens_consent',
      'tracking_clicks_consent'
    ]
    expect(Object.keys(autoMapColumns(exported, result.current)).sort()).toEqual([...exported].sort())
  })
})

describe('autoMapColumns', () => {
  it('maps a column named like a field key or label, whatever its case', () => {
    expect(autoMapColumns(['EMAIL', 'first name', 'company', 'Plan'], fields)).toEqual({
      email: 'EMAIL',
      first_name: 'first name',
      custom_string_1: 'company'
    })
  })

  it('maps camelCase, snake_case, kebab-case and dotted names alike', () => {
    expect(autoMapColumns(['firstName', 'e-mail'], fields)).toEqual({ first_name: 'firstName', email: 'e-mail' })
    expect(autoMapColumns(['first.name'], fields)).toEqual({ first_name: 'first.name' })
  })

  it('maps another name of the email column only when no column is named Email', () => {
    expect(autoMapColumns(['primaryEmail', 'firstName'], fields)).toEqual({
      email: 'primaryEmail',
      first_name: 'firstName'
    })
    expect(autoMapColumns(['Email address'], fields)).toEqual({ email: 'Email address' })
    expect(autoMapColumns(['primaryEmail', 'email'], fields)).toEqual({ email: 'email' })
  })
})

describe('the contact id column', () => {
  const withID: ContactImportField[] = [...fields, { key: 'id', label: 'Contact ID', group: 'basic' }]

  it('is mapped from « contact_id » or its label, never from a bare « id »', () => {
    expect(autoMapColumns(['id', 'email'], withID)).toEqual({ email: 'email' })
    expect(autoMapColumns(['contact_id'], withID)).toEqual({ id: 'contact_id' })
    expect(autoMapColumns(['Contact ID'], withID)).toEqual({ id: 'Contact ID' })
    expect(autoMapColumns(['contactId', 'ID'], withID)).toEqual({ id: 'contactId' })
  })
})

describe('hasIdentifierColumn', () => {
  it('asks for a column that designates the contact: email, contact id or external ID', () => {
    expect(hasIdentifierColumn({ email: 'Email' })).toBe(true)
    expect(hasIdentifierColumn({ id: 'contact_id' })).toBe(true)
    expect(hasIdentifierColumn({ external_id: 'ref' })).toBe(true)
    expect(hasIdentifierColumn({ first_name: 'Name' })).toBe(false)
    expect(hasIdentifierColumn({})).toBe(false)
  })
})

describe('designatesContact', () => {
  it('holds for a row with an email, an id or an external ID, blank cells aside', () => {
    expect(designatesContact({ email: 'a@x.co' })).toBe(true)
    expect(designatesContact({ id: '00000000-0000-4000-8000-00000000000a' })).toBe(true)
    expect(designatesContact({ external_id: 'crm-1' })).toBe(true)
    expect(designatesContact({ email: '  ', first_name: 'Ann' })).toBe(false)
    expect(designatesContact({ email: null, external_id: null } as never)).toBe(false)
    expect(designatesContact({})).toBe(false)
  })
})

describe('mappingsForHeaders', () => {
  it('drops a saved mapping whose column this file does not have', () => {
    expect(mappingsForHeaders({ email: 'Email', first_name: 'Prénom' }, ['Email', 'Name'])).toEqual({ email: 'Email' })
  })
})

describe('idColumnHoldsForeignIds', () => {
  const headers = ['id', 'primaryEmail']
  const contactID = '0190a1b2-c3d4-7e5f-8a6b-0c1d2e3f4a5b'

  it('finds another tool\'s id in the column mapped to Contact ID', () => {
    const rows = [[contactID, 'a@x.com'], ['0V2GOPNvwqVskBbmNjoXQmvQfCn1', 'b@x.com']]
    expect(idColumnHoldsForeignIds(rows, headers, { id: 'id', email: 'primaryEmail' })).toBe(true)
  })

  it('accepts contact IDs and empty cells', () => {
    const rows = [[contactID, 'a@x.com'], ['', 'b@x.com'], [null, 'c@x.com'], [` ${contactID.toUpperCase()} `, 'd@x.com']]
    expect(idColumnHoldsForeignIds(rows, headers, { id: 'id', email: 'primaryEmail' })).toBe(false)
  })

  it('says nothing when no column is mapped to Contact ID', () => {
    const rows = [['0V2GOPNvwqVskBbmNjoXQmvQfCn1', 'a@x.com']]
    expect(idColumnHoldsForeignIds(rows, headers, { external_id: 'id', email: 'primaryEmail' })).toBe(false)
  })
})

describe('assignColumn', () => {
  it('moves a column to a new field and frees its old one', () => {
    expect(assignColumn({ email: 'A', first_name: 'B' }, 'B', 'last_name')).toEqual({ email: 'A', last_name: 'B' })
  })

  it('stops importing a column when no field is given', () => {
    expect(assignColumn({ email: 'A', first_name: 'B' }, 'B', undefined)).toEqual({ email: 'A' })
  })
})

describe('rowToContact', () => {
  const headers = ['email', 'opens', 'json', 'n', 'blank']
  const mappings = {
    email: 'email',
    tracking_opens_consent: 'opens',
    custom_json_1: 'json',
    custom_number_1: 'n',
    first_name: 'blank'
  }

  it('converts consent, JSON and numbers, and sends an empty cell as null', () => {
    expect(rowToContact(['a@b.co', ' Granted ', '{"x":1}', '49.5', ''], headers, mappings)).toEqual({
      email: 'a@b.co',
      tracking_opens_consent: 'granted',
      custom_json_1: { x: 1 },
      custom_number_1: 49.5,
      first_name: null
    })
  })

  it('sends invalid JSON and a non-number as null', () => {
    const contact = rowToContact(['a@b.co', '', '{oops', 'abc', 'x'], headers, mappings)
    expect(contact.custom_json_1).toBeNull()
    expect(contact.custom_number_1).toBeNull()
    expect(contact.tracking_opens_consent).toBeNull()
  })

  it('leaves out a field whose cell the row does not have', () => {
    expect(rowToContact(['a@b.co'], headers, { email: 'email', first_name: 'blank' })).toEqual({ email: 'a@b.co' })
  })
})

describe('the company columns', () => {
  it('are offered under their own group and auto-mapped by their key or label', () => {
    const { result } = renderHook(() => useContactImportFields('ws1'))
    const company = result.current.filter((f) => f.group === 'company')
    expect(company.map((f) => [f.key, f.label])).toEqual([
      ['company_domain', 'Company domain'],
      ['company_external_id', 'Company external ID'],
      ['company_role', 'Role in the company'],
      ['company_set_primary', 'Main company (true/false)']
    ])
    expect(
      autoMapColumns(['Company_Domain', 'company external id', 'company_role', 'COMPANY_SET_PRIMARY'], result.current)
    ).toEqual({
      company_domain: 'Company_Domain',
      company_external_id: 'company external id',
      company_role: 'company_role',
      company_set_primary: 'COMPANY_SET_PRIMARY'
    })
  })
})

describe('companyEntryOfRow', () => {
  const headers = ['email', 'domain', 'ext', 'role', 'primary']
  const mappings = {
    email: 'email',
    company_domain: 'domain',
    company_external_id: 'ext',
    company_role: 'role',
    company_set_primary: 'primary'
  }
  const entry = (domain: unknown, ext: unknown, role: unknown, primary: unknown) =>
    companyEntryOfRow(['a@b.c', domain, ext, role, primary], headers, mappings)

  it('designates the company by its domain or its external ID, cells trimmed', () => {
    expect(entry(' acme.com ', '', ' Purchasing ', ' yes ')).toEqual({
      entry: { domain: 'acme.com', role: 'Purchasing', set_primary: true }
    })
    expect(entry('', 'crm-1', '', '')).toEqual({ entry: { external_id: 'crm-1' } })
  })

  it('gives no entry when no company cell holds anything', () => {
    expect(entry('', '  ', '', '')).toEqual({})
    expect(entry(undefined, null, undefined, undefined)).toEqual({})
    expect(companyEntryOfRow(['a@b.c'], ['email'], { email: 'email' })).toEqual({})
  })

  it.each([
    ['true', true],
    ['1', true],
    ['Oui', true],
    ['YES', true],
    ['false', false],
    ['0', false],
    ['non', false],
    ['No', false]
  ])('reads the main company cell %s as %s', (cell, expected) => {
    expect(entry('acme.com', '', '', cell)).toEqual({ entry: { domain: 'acme.com', set_primary: expected } })
  })

  it('refuses a main company cell of another value', () => {
    expect(entry('acme.com', '', '', 'maybe')).toEqual({ error: 'invalid_primary' })
  })

  it('refuses a role or a main company without a company', () => {
    expect(entry('', '', 'Purchasing', '')).toEqual({ error: 'no_designator' })
    expect(entry('', '', '', 'true')).toEqual({ error: 'no_designator' })
  })

  it('refuses a row that names its company twice', () => {
    expect(entry('acme.com', 'crm-1', '', '')).toEqual({ error: 'both_designators' })
  })
})

describe('rowToContact with company columns', () => {
  const headers = ['email', 'domain', 'role', 'primary']
  const mappings = { email: 'email', company_domain: 'domain', company_role: 'role', company_set_primary: 'primary' }

  it('sends the company as one entry of companies, never as flat company_* keys', () => {
    const contact = rowToContact(['a@b.c', 'acme.com', 'CTO', 'true'], headers, mappings)
    expect(contact).toEqual({ email: 'a@b.c', companies: [{ domain: 'acme.com', role: 'CTO', set_primary: true }] })
  })

  it('leaves companies out when the company cells are empty or refused', () => {
    expect(rowToContact(['a@b.c', ' ', '', ''], headers, mappings)).toEqual({ email: 'a@b.c' })
    expect(rowToContact(['a@b.c', 'acme.com', '', 'maybe'], headers, mappings)).toEqual({ email: 'a@b.c' })
  })
})
