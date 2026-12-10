import { useLingui } from '@lingui/react/macro'
import { isContactID, type Contact } from '../../../services/api/contacts'
import { useAuth } from '../../../contexts/AuthContext'
import { getCustomFieldLabel } from '../../../hooks/useCustomFieldLabel'

export type ContactFieldGroup = 'required' | 'basic' | 'custom'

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
  const custom = CUSTOM_KINDS.flatMap((kind) =>
    [1, 2, 3, 4, 5].map((n) => {
      const key = `custom_${kind}_${n}`
      return { key, label: getCustomFieldLabel(key, workspace), group: 'custom' as const }
    })
  )
  return [
    { key: 'email', label: t`Email`, group: 'required' },
    ...basic.map(([key, label]) => ({ key, label, group: 'basic' as const })),
    ...custom
  ]
}

/** The fields that designate a contact: a file needs a column for one of them. */
const IDENTIFIER_FIELDS = ['email', 'id', 'external_id'] as const

/** Whether the mappings give each row a way to designate its contact. */
export const hasIdentifierColumn = (mappings: ColumnMappings): boolean =>
  IDENTIFIER_FIELDS.some((field) => !!mappings[field])

/** Whether a row designates a contact: by its email, its id or its external ID. */
export const designatesContact = (contact: Partial<Contact>): boolean =>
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

/** One CSV row as a contact: values converted for typed fields, empty cells sent as null. */
export function rowToContact(row: unknown[], headers: string[], mappings: ColumnMappings): Partial<Contact> {
  const contact: Record<string, unknown> = {}
  for (const [field, column] of Object.entries(mappings)) {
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
  return contact as Partial<Contact>
}
