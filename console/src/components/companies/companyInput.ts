import type { Dayjs } from 'dayjs'
import type { CompanyCustomFieldKey, CompanyInput } from '../../services/api/companies'
import { COMPANY_FIXED_FIELDS, customFieldKind, type CompanyFixedField } from './companyFields'

export const NUMBER_FIELDS: CompanyFixedField[] = ['employee_count', 'annual_revenue']

export type CompanyFormValues = Record<string, unknown> & {
  name?: string
  external_id?: string
  domains?: string[]
  primary_domain?: string
}

export const empty = (value: unknown) => value === undefined || value === null || value === ''

/** The upsert body: every field the form shows, an emptied one sent as null so that it is cleared. */
export function companyInputOf(
  values: CompanyFormValues,
  customKeys: CompanyCustomFieldKey[],
  id: string | undefined
): CompanyInput {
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
