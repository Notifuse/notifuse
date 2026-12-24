import { useLingui } from '@lingui/react/macro'
import { isContactID, type ContactCompanyImportEntry, type ContactImportRow } from '../../../services/api/contacts'
import { useAuth } from '../../../contexts/AuthContext'
import { getCustomFieldLabel } from '../../../hooks/useCustomFieldLabel'

export type ContactFieldGroup = 'required' | 'basic' | 'company' | 'custom'

/** The columns that describe the row's company: sent as one entry of `companies`, never as fields. */
const COMPANY_FIELDS = ['company_domain', 'company_external_id', 'company_role', 'company_set_primary'] as const

export interface ContactImportField {
  key: string
  label: string
  group: ContactFieldGroup
}

/** A contact field key → the CSV column imported into it. */
export type ColumnMappings = Record<string, string>

const CUSTOM_KINDS = ['string', 'number', 'datetime', 'json'] as const

/** The contact fields a CSV column can be imported into, custom ones under the workspace's labels. */
export function useContactImportFields(workspaceId: string): ContactImportField[] {
  const { t } = useLingui()
  const { workspaces } = useAuth()
  const workspace = workspaces.find((w) => w.id === workspaceId)

  const basic: Array<[string, string]> = [
    ['id', t`Contact ID`],
    ['external_id', t`External ID`],
    ['first_name', t`First Name`],
    ['last_name', t`Last Name`],
    ['full_name', t`Full Name`],
    ['phone', t`Phone`],
    ['country', t`Country`],
    ['timezone', t`Timezone`],
    ['language', t`Language`],
    ['address_line_1', t`Address Line 1`],
    ['address_line_2', t`Address Line 2`],
    ['postcode', t`Postcode`],
    ['state', t`State`],
    ['job_title', t`Job Title`],
    ['tracking_opens_consent', t`Opens tracking consent (granted or denied)`],
    ['tracking_clicks_consent', t`Clicks tracking consent (granted or denied)`]
  ]
  const company: Array<[(typeof COMPANY_FIELDS)[number], string]> = [
    ['company_domain', t`Company domain`],
    ['company_external_id', t`Company external ID`],
    ['company_role', t`Role in the company`],
    ['company_set_primary', t`Main company (true/false)`]
  ]
  const custom = CUSTOM_KINDS.flatMap((kind) =>
    [1, 2, 3, 4, 5].map((n) => {
      const key = `custom_${kind}_${n}`
      return { key, label: getCustomFieldLabel(key, workspace), group: 'custom' as const }
    })
  )
  return [
    { key: 'email', label: t`Email`, group: 'required' },
    ...basic.map(([key, label]) => ({ key, label, group: 'basic' as const })),
    ...company.map(([key, label]) => ({ key, label, group: 'company' as const })),
    ...custom
  ]
}

/** The fields that designate a contact: a file needs a column for one of them. */
const IDENTIFIER_FIELDS = ['email', 'id', 'external_id'] as const

/** Whether the mappings give each row a way to designate its contact. */
export const hasIdentifierColumn = (mappings: ColumnMappings): boolean =>
  IDENTIFIER_FIELDS.some((field) => !!mappings[field])

/** Whether a row designates a contact: by its email, its id or its external ID. */
export const designatesContact = (contact: ContactImportRow): boolean =>
  IDENTIFIER_FIELDS.some((field) => {
    const value = contact[field]
    return typeof value === 'string' ? value.trim() !== '' : value !== undefined && value !== null
  })

/**
 * Columns named like a field are mapped to it: its key or its label, whatever the case and the
 * spaces, underscores, hyphens or dots (« firstName », « first-name » and « First Name » all name
 * first_name). A later column wins. A column named like a common other name for the email
 * (« primaryEmail », « Email address ») is mapped to Email only when no column is named Email.
 * The contact's id is the exception: a file's « id » column is most often another tool's own id,
 * which would be refused on every row, so only « contact_id » or the label is mapped to it.
 */
export function autoMapColumns(headers: string[], fields: ContactImportField[]): ColumnMappings {
  const mappings: ColumnMappings = {}
  for (const header of headers) {
    const name = columnName(header)
    const field = fields.find(
      (f) => columnName(f.key === 'id' ? 'contact_id' : f.key) === name || columnName(f.label) === name
    )
    if (field) mappings[field.key] = header
  }
  if (!mappings.email && fields.some((f) => f.key === 'email')) {
    const header = headers.find((h) => EMAIL_ALIASES.includes(columnName(h)))
    if (header && !Object.values(mappings).includes(header)) mappings.email = header
  }
  return mappings
}

/** A column or field name compared without case, spaces, underscores, hyphens or dots. */
const columnName = (name: string) => name.toLowerCase().replace(/[\s_.-]+/g, '')

/** Other names files give the email column, as columnName writes them. */
const EMAIL_ALIASES = ['emailaddress', 'primaryemail', 'mail']

/** The mappings whose column is in this file: a saved mapping may name a column that is gone. */
export function mappingsForHeaders(mappings: ColumnMappings, headers: string[]): ColumnMappings {
  const kept: ColumnMappings = {}
  for (const [field, column] of Object.entries(mappings)) {
    if (typeof column === 'string' && headers.includes(column)) kept[field] = column
  }
  return kept
}

/**
 * Whether the column mapped to Contact ID holds, in these rows, a value that is not a contact ID:
 * most often another tool's own id, which the server refuses on every row that carries it.
 */
export function idColumnHoldsForeignIds(rows: unknown[][], headers: string[], mappings: ColumnMappings): boolean {
  const index = mappings.id ? headers.indexOf(mappings.id) : -1
  if (index === -1) return false
  return rows.some((row) => {
    const value = row[index]
    if (value === undefined || value === null) return false
    const text = String(value).trim()
    return text !== '' && !isContactID(text)
  })
}

/** Maps `column` to `field`, or to nothing when `field` is undefined; a column feeds one field. */
export function assignColumn(mappings: ColumnMappings, column: string, field: string | undefined): ColumnMappings {
  const next: ColumnMappings = {}
  for (const [key, value] of Object.entries(mappings)) {
    if (value !== column) next[key] = value
  }
  if (field) next[field] = column
  return next
}

/** Why a row's company cells are refused, the console's own check before anything is sent. */
export type CompanyEntryError = 'both_designators' | 'no_designator' | 'invalid_primary'

const TRUE_CELLS = ['true', '1', 'yes', 'oui']
const FALSE_CELLS = ['false', '0', 'no', 'non']

/**
 * The company a row's company cells describe: none when they are all empty, an entry designated
 * by its domain or its external ID otherwise, or why the row is refused. Cells are trimmed, and
 * an empty role is left out so that it keeps the stored one.
 */
export function companyEntryOfRow(
  row: unknown[],
  headers: string[],
  mappings: ColumnMappings
): { entry?: ContactCompanyImportEntry } | { error: CompanyEntryError } {
  const cell = (field: (typeof COMPANY_FIELDS)[number]) => {
    const column = mappings[field]
    const index = column ? headers.indexOf(column) : -1
    const value = index === -1 ? undefined : row[index]
    return value === undefined || value === null ? '' : String(value).trim()
  }
  const domain = cell('company_domain')
  const externalId = cell('company_external_id')
  const role = cell('company_role')
  const primary = cell('company_set_primary').toLowerCase()

  if (domain && externalId) return { error: 'both_designators' }
  if (!domain && !externalId) return role || primary ? { error: 'no_designator' } : {}
  let setPrimary: boolean | undefined
  if (TRUE_CELLS.includes(primary)) setPrimary = true
  else if (FALSE_CELLS.includes(primary)) setPrimary = false
  else if (primary) return { error: 'invalid_primary' }

  return {
    entry: {
      ...(domain ? { domain } : { external_id: externalId }),
      ...(role ? { role } : {}),
      ...(setPrimary !== undefined ? { set_primary: setPrimary } : {})
    }
  }
}

/**
 * One CSV row as a contact: values converted for typed fields, empty cells sent as null. The
 * company cells become one entry of `companies` when they describe a company; a refused one is
 * left out here, the run reports it.
 */
export function rowToContact(row: unknown[], headers: string[], mappings: ColumnMappings): ContactImportRow {
  const contact: Record<string, unknown> = {}
  for (const [field, column] of Object.entries(mappings)) {
    if ((COMPANY_FIELDS as readonly string[]).includes(field)) continue
    const index = headers.indexOf(column)
    if (index === -1 || row[index] === undefined) continue
    let value: unknown = row[index]
    if (field.startsWith('custom_json_') && value) {
      try {
        value = JSON.parse(String(value))
      } catch {
        value = null
      }
    } else if ((field === 'tracking_opens_consent' || field === 'tracking_clicks_consent') && typeof value === 'string') {
      // "Granted" and " denied " are what spreadsheets hold; an empty cell stays empty and keeps
      // the stored consent.
      value = value.trim().toLowerCase()
    } else if (field.startsWith('custom_number_')) {
      if (typeof value === 'string' && value.trim() !== '') {
        const number = Number(value)
        value = Number.isNaN(number) ? null : number
      } else {
        value = null
      }
    }
    contact[field] = value !== '' ? value : null
  }
  const company = companyEntryOfRow(row, headers, mappings)
  if ('entry' in company && company.entry) contact.companies = [company.entry]
  return contact as ContactImportRow
}
