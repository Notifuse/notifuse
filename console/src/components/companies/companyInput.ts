import type { Dayjs } from 'dayjs'
import { isEqual } from 'lodash'
import dayjs from '../../lib/dayjs'
import type { Company, CompanyCustomFieldKey, CompanyInput } from '../../services/api/companies'
import { COMPANY_FIXED_FIELDS, customFieldKind, type CompanyFixedField } from './companyFields'

export const NUMBER_FIELDS: CompanyFixedField[] = ['employee_count', 'annual_revenue']

export type CompanyFormValues = Record<string, unknown> & {
  name?: string
  external_id?: string
  domains?: string[]
  primary_domain?: string
}

export const empty = (value: unknown) => value === undefined || value === null || value === ''

/** The form's values for a company: what the drawer opens with. */
export function companyFormValuesOf(company: Company | undefined, customKeys: CompanyCustomFieldKey[]): CompanyFormValues {
  if (!company) return { domains: [] }
  const values: CompanyFormValues = {
    name: company.name,
    external_id: company.external_id,
    domains: company.domains ?? [],
    primary_domain: company.primary_domain
  }
  for (const key of COMPANY_FIXED_FIELDS) values[key] = company[key]
  for (const key of customKeys) {
    const value = company[key]
    if (empty(value)) continue
    const kind = customFieldKind(key)
    values[key] = kind === 'datetime' ? dayjs(value as string) : kind === 'json' ? JSON.stringify(value, null, 2) : value
  }
  return values
}

/**
 * The upsert body. A creation sends what is filled in. An edit given the values the drawer opened with
 * (`initial`) sends only what the user changed, so that a field someone else saved meanwhile is kept; an
 * emptied field goes as null so that it is cleared. The domains are compared as a set, since the server
 * keeps no order, and the primary domain goes with them.
 */
export function companyInputOf(
  values: CompanyFormValues,
  customKeys: CompanyCustomFieldKey[],
  id: string | undefined,
  initial?: CompanyFormValues
): CompanyInput {
  const input = fullInputOf(values, customKeys, id)
  if (!id || !initial) return input
  const before = fullInputOf(initial, customKeys, id) as Record<string, unknown>
  const after = input as Record<string, unknown>
  const changed: Record<string, unknown> = { id }
  const domainsChanged = !isEqual([...(before.domains as string[])].sort(), [...(after.domains as string[])].sort())
  for (const key of Object.keys(after)) {
    if (key === 'id' || key === 'domains' || key === 'primary_domain') continue
    if (!isEqual(before[key], after[key])) changed[key] = after[key]
  }
  if (domainsChanged) changed.domains = after.domains
  if ((domainsChanged || before.primary_domain !== after.primary_domain) && after.primary_domain !== undefined) {
    changed.primary_domain = after.primary_domain
  }
  return changed as unknown as CompanyInput
}

function fullInputOf(values: CompanyFormValues, customKeys: CompanyCustomFieldKey[], id: string | undefined): CompanyInput {
  const input: Record<string, unknown> = id ? { id } : {}
  input.name = values.name?.trim()
  const domains = values.domains ?? []
  input.domains = domains
  if (values.primary_domain && domains.includes(values.primary_domain)) input.primary_domain = values.primary_domain
  const text = (value: unknown) => (empty(value) || String(value).trim() === '' ? null : String(value).trim())
  input.external_id = text(values.external_id)
  for (const key of COMPANY_FIXED_FIELDS) {
    input[key] = NUMBER_FIELDS.includes(key) ? (empty(values[key]) ? null : values[key]) : text(values[key])
  }
  for (const key of customKeys) {
    const value = values[key]
    switch (customFieldKind(key)) {
      case 'number':
        input[key] = empty(value) ? null : value
        break
      case 'datetime':
        input[key] = empty(value) ? null : (value as Dayjs).toISOString()
        break
      case 'json':
        input[key] = empty(value) || String(value).trim() === '' ? null : JSON.parse(String(value))
        break
      default:
        input[key] = text(value)
    }
  }
  // A creation leaves out what is empty: nothing to clear.
  if (!id) for (const key of Object.keys(input)) if (input[key] === null) delete input[key]
  return input as CompanyInput
}
