import { describe, it, expect } from 'vitest'
import dayjs from '../../lib/dayjs'
import type { Company, CompanyCustomFieldKey } from '../../services/api/companies'
import { companyFormValuesOf, companyInputOf, type CompanyFormValues } from './companyInput'

const company = {
  id: 'cp',
  name: 'Clinique du Parc',
  external_id: 'crm-1',
  industry: 'Health',
  city: 'Lyon',
  phone: null,
  employee_count: 120,
  domains: ['cdp.fr', 'cdp-lyon.fr'],
  primary_domain: 'cdp.fr',
  custom_string_1: 'Enterprise',
  custom_datetime_1: '2026-03-12T09:14:00.123456Z',
  custom_json_1: '',
  created_at: '',
  updated_at: ''
} as unknown as Company

const customKeys: CompanyCustomFieldKey[] = ['custom_string_1', 'custom_datetime_1', 'custom_json_1']

/** The edit body for the values the drawer opened with, changed by `change`. */
function editBody(change: (values: CompanyFormValues) => void) {
  const initial = companyFormValuesOf(company, customKeys)
  const values = { ...companyFormValuesOf(company, customKeys) }
  change(values)
  return companyInputOf(values, customKeys, 'cp', initial)
}

describe('companyInputOf, on an edit', () => {
  it('sends only the field the user changed', () => {
    expect(editBody((v) => (v.phone = '+33 4 00 00 00 00'))).toEqual({ id: 'cp', phone: '+33 4 00 00 00 00' })
  })

  it('sends only the id when nothing changed', () => {
    expect(editBody(() => {})).toEqual({ id: 'cp' })
  })

  it('leaves out the domains when only their order changed', () => {
    expect(editBody((v) => (v.domains = ['cdp-lyon.fr', 'cdp.fr']))).toEqual({ id: 'cp' })
  })

  it('sends the whole list and the primary domain when a domain is added', () => {
    expect(editBody((v) => (v.domains = ['cdp.fr', 'cdp-lyon.fr', 'cdp-paris.fr']))).toEqual({
      id: 'cp',
      domains: ['cdp.fr', 'cdp-lyon.fr', 'cdp-paris.fr'],
      primary_domain: 'cdp.fr'
    })
  })

  it('sends the primary domain alone when only it changed', () => {
    expect(editBody((v) => (v.primary_domain = 'cdp-lyon.fr'))).toEqual({ id: 'cp', primary_domain: 'cdp-lyon.fr' })
  })

  it('sends an emptied field as null, and leaves out a field that stayed empty', () => {
    expect(
      editBody((v) => {
        v.industry = ''
        v.phone = ''
      })
    ).toEqual({ id: 'cp', industry: null })
  })

  it('leaves out an untouched date whose stored value is finer than milliseconds', () => {
    expect(editBody((v) => (v.city = 'Paris'))).toEqual({ id: 'cp', city: 'Paris' })
  })

  it('sends a changed date as ISO', () => {
    expect(editBody((v) => (v.custom_datetime_1 = dayjs('2026-04-01T08:00:00Z')))).toEqual({
      id: 'cp',
      custom_datetime_1: '2026-04-01T08:00:00.000Z'
    })
  })

  it('leaves out an untouched JSON field stored as an empty string, and parses an edited one', () => {
    expect(editBody(() => {})).not.toHaveProperty('custom_json_1')
    expect(editBody((v) => (v.custom_json_1 = '{"tier":"gold"}'))).toEqual({ id: 'cp', custom_json_1: { tier: 'gold' } })
  })

  it('trims before comparing, so that added spaces change nothing', () => {
    expect(editBody((v) => (v.name = ' Clinique du Parc '))).toEqual({ id: 'cp' })
  })
})

describe('companyInputOf, on a creation', () => {
  it('builds the same body with or without initial values', () => {
    const values: CompanyFormValues = { name: 'Acme', domains: ['acme.com'], city: ' Lyon ', industry: '' }
    expect(companyInputOf(values, [], undefined)).toEqual({ name: 'Acme', domains: ['acme.com'], city: 'Lyon' })
    expect(companyInputOf(values, [], undefined, { domains: [] })).toEqual({ name: 'Acme', domains: ['acme.com'], city: 'Lyon' })
  })
})
