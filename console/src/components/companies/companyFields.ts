import { useLingui } from '@lingui/react/macro'
import type { Company, CompanyCustomFieldKey } from '../../services/api/companies'
import type { Workspace } from '../../services/api/types'

/** The company's fields besides its name, external ID and domains, in the order the screens show them. */
export const COMPANY_FIXED_FIELDS = [
  'industry',
  'employee_count',
  'annual_revenue',
  'phone',
  'address_line_1',
  'address_line_2',
  'postcode',
  'city',
  'state',
  'country'
] as const satisfies readonly (keyof Company)[]

export type CompanyFixedField = (typeof COMPANY_FIXED_FIELDS)[number]

const NUMBERS = [1, 2, 3, 4, 5] as const
export const COMPANY_CUSTOM_FIELDS: CompanyCustomFieldKey[] = [
  ...NUMBERS.map((n) => `custom_string_${n}` as const),
  ...NUMBERS.map((n) => `custom_number_${n}` as const),
  ...NUMBERS.map((n) => `custom_datetime_${n}` as const),
  ...NUMBERS.map((n) => `custom_json_${n}` as const)
]

export type CompanyCustomFieldKind = 'string' | 'number' | 'datetime' | 'json'

export function customFieldKind(key: CompanyCustomFieldKey): CompanyCustomFieldKind {
  return key.split('_')[1] as CompanyCustomFieldKind
}

/** The name the workspace gave a company custom field, if any. */
export function companyCustomLabel(key: string, workspace: Workspace | undefined): string | undefined {
  return workspace?.settings?.company_custom_field_labels?.[key] || undefined
}

/** The custom fields the workspace named, in their order. */
export function labeledCompanyCustomFields(workspace: Workspace | undefined): CompanyCustomFieldKey[] {
  return COMPANY_CUSTOM_FIELDS.filter((key) => companyCustomLabel(key, workspace))
}

/** The custom fields a sheet shows: the named ones, and any other that holds a value. */
export function shownCompanyCustomFields(company: Company, workspace: Workspace | undefined): CompanyCustomFieldKey[] {
  return COMPANY_CUSTOM_FIELDS.filter(
    (key) => companyCustomLabel(key, workspace) || (company[key] !== undefined && company[key] !== null)
  )
}

/** The labels of the fixed fields, and of a custom field (its name, else « Custom string 1 »). */
export function useCompanyFieldLabels(workspace: Workspace | undefined) {
  const { t } = useLingui()
  const fixed: Record<CompanyFixedField, string> = {
    industry: t`Industry`,
    employee_count: t`Employees`,
    annual_revenue: t`Annual revenue`,
    phone: t`Phone`,
    address_line_1: t`Address line 1`,
    address_line_2: t`Address line 2`,
    postcode: t`Postcode`,
    city: t`City`,
    state: t`State`,
    country: t`Country`
  }
  const custom = (key: CompanyCustomFieldKey): string => {
    const named = companyCustomLabel(key, workspace)
    if (named) return named
    const n = key.slice(-1)
    switch (customFieldKind(key)) {
      case 'string':
        return t`Custom string ${n}`
      case 'number':
        return t`Custom number ${n}`
      case 'datetime':
        return t`Custom date ${n}`
      default:
        return t`Custom JSON ${n}`
    }
  }
  return { fixed, custom }
}
