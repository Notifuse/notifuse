import { useState } from 'react'
import { useLingui } from '@lingui/react/macro'
import type { Workspace } from '../../services/api/types'
import { labeledCompanyCustomFields, useCompanyFieldLabels } from './companyFields'

export const COMPANY_COLUMNS_STORAGE_KEY = 'company_columns_visibility'

/** The columns of the design, shown until the member chooses otherwise. */
export const DEFAULT_COMPANY_COLUMNS: Record<string, boolean> = {
  domains: true,
  contacts: true,
  industry: true,
  employee_count: true,
  city: true,
  annual_revenue: false,
  phone: false,
  external_id: true,
  created_at: true
}

function readStored(): Record<string, boolean> {
  try {
    const saved = localStorage.getItem(COMPANY_COLUMNS_STORAGE_KEY)
    return saved ? { ...DEFAULT_COMPANY_COLUMNS, ...JSON.parse(saved) } : DEFAULT_COMPANY_COLUMNS
  } catch {
    return DEFAULT_COMPANY_COLUMNS
  }
}

/**
 * The visible columns of the companies table, kept in local storage, and the choices of the
 * selector: the fixed columns and the custom fields the workspace named.
 */
export function useCompanyColumns(workspace: Workspace | undefined) {
  const { t } = useLingui()
  const labels = useCompanyFieldLabels(workspace)
  const [stored, setVisible] = useState<Record<string, boolean>>(readStored)
  // A custom field the workspace named shows until the member hides it, as « Plan » in the design.
  const visible: Record<string, boolean> = {
    ...Object.fromEntries(labeledCompanyCustomFields(workspace).map((key) => [key, true])),
    ...stored
  }
  const choices = [
    { key: 'domains', title: t`Domains` },
    { key: 'contacts', title: t`Contacts` },
    { key: 'industry', title: labels.fixed.industry },
    { key: 'employee_count', title: labels.fixed.employee_count },
    { key: 'city', title: labels.fixed.city },
    { key: 'annual_revenue', title: labels.fixed.annual_revenue },
    { key: 'phone', title: labels.fixed.phone },
    ...labeledCompanyCustomFields(workspace).map((key) => ({ key, title: labels.custom(key) })),
    { key: 'external_id', title: t`External ID` },
    { key: 'created_at', title: t`Added` }
  ].map((column) => ({ ...column, visible: !!visible[column.key] }))
  const setColumnVisible = (key: string, shown: boolean) =>
    setVisible((prev) => {
      const next = { ...prev, [key]: shown }
      try {
        localStorage.setItem(COMPANY_COLUMNS_STORAGE_KEY, JSON.stringify(next))
      } catch {
        // Storage refused (private window): the choice lasts for this visit.
      }
      return next
    })
  return { visible, choices, setColumnVisible }
}
