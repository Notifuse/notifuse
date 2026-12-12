import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Select } from 'antd'
import { useLingui } from '@lingui/react/macro'
import { companiesApi, type Company } from '../../../services/api/companies'
import { ApiError } from '../../../services/api/errors'
import { companyKeys } from '../../companies/companyQueryKeys'

const SEARCH_DEBOUNCE_MS = 300

export interface TriggerCompanySelectProps {
  workspaceId: string
  /** The company id saved in the trigger, if any. */
  value?: string
  /** The picked company's id, or undefined once cleared. */
  onChange: (companyId: string | undefined) => void
  /** Contacts read: without it the saved id shows, locked, and the server is not asked. */
  canRead: boolean
  disabled?: boolean
}

const companyLabel = (company: Company) =>
  company.primary_domain ? `${company.name} · ${company.primary_domain}` : company.name

/**
 * The company a company.* trigger is limited to, picked by a search on the server. The server
 * checks only the id's format, so a company deleted since stays on screen by its id until the
 * user clears it.
 */
export function TriggerCompanySelect({ workspaceId, value, onChange, canRead, disabled }: TriggerCompanySelectProps) {
  const { t } = useLingui()
  const [open, setOpen] = useState(false)
  const [searchInput, setSearchInput] = useState('')
  const [search, setSearch] = useState('')
  useEffect(() => {
    const timer = window.setTimeout(() => setSearch(searchInput.trim()), SEARCH_DEBOUNCE_MS)
    return () => window.clearTimeout(timer)
  }, [searchInput])

  const saved = useQuery({
    queryKey: companyKeys.detail(workspaceId, value ?? ''),
    // The company itself, as the company sheet keeps it under the same key.
    queryFn: async () => (await companiesApi.get({ workspace_id: workspaceId, id: value as string })).company,
    enabled: canRead && !!value,
    retry: false
  })
  const found = useQuery({
    queryKey: companyKeys.trigger(workspaceId, search),
    queryFn: () => companiesApi.list({ workspace_id: workspaceId, search: search || undefined, limit: 20 }),
    enabled: canRead && open && !disabled
  })

  const deleted = saved.error instanceof ApiError && saved.error.status === 404
  // A 404 wins over a company still cached, read by the company sheet before it was deleted.
  const savedCompany = deleted ? undefined : saved.data
  const savedOption = value
    ? {
        value,
        label:
          canRead && savedCompany ? (
            companyLabel(savedCompany)
          ) : (
            <span>
              <span className="font-mono">{value}</span>
              {deleted ? <span className="ml-1 text-ink-3">{t`(deleted company)`}</span> : null}
            </span>
          )
      }
    : undefined
  const options = [
    ...(savedOption ? [savedOption] : []),
    ...(found.data?.companies ?? [])
      .filter((company) => company.id !== value)
      .map((company) => ({ value: company.id, label: companyLabel(company) }))
  ]

  return (
    <Select
      aria-label={t`Company`}
      showSearch
      allowClear
      filterOption={false}
      value={value}
      searchValue={searchInput}
      onSearch={setSearchInput}
      onOpenChange={setOpen}
      onChange={(next?: string) => onChange(next || undefined)}
      options={options}
      loading={found.isFetching || saved.isFetching}
      disabled={disabled || !canRead}
      placeholder={t`All companies`}
      notFoundContent={found.isFetching ? null : t`No company found.`}
      className="w-full"
    />
  )
}
