import { useQuery } from '@tanstack/react-query'
import { Button, Skeleton, Tabs, Tooltip } from 'antd'
import { Plus } from 'lucide-react'
import { useLingui } from '@lingui/react/macro'
import { plural } from '@lingui/core/macro'
import dayjs from '../../lib/dayjs'
import { companiesApi, type Company } from '../../services/api/companies'
import { ApiError } from '../../services/api/errors'
import type { UserPermissions, Workspace } from '../../services/api/types'
import {
  FullDrawer,
  KeyValueList,
  KpiStrip,
  MetaLine,
  Mono,
  useNumberFormat,
  useRelativeDate,
  type DrawerNav
} from '../layout'
import { BlockError } from '../contacts/BlockError'
import { JsonViewer } from '../contacts/ContactColumnsSelector'
import { SHEET_LABEL_WIDTH, SheetSection } from '../contacts/sheet/SheetSection'
import { CompanyAvatar } from './CompanyAvatar'
import { CompanyContactsTab } from './CompanyContactsTab'
import { companyKeys } from './companyQueryKeys'
import { COMPANY_FIXED_FIELDS, customFieldKind, shownCompanyCustomFields, useCompanyFieldLabels } from './companyFields'

export interface CompanySheetProps {
  workspace: Workspace | undefined
  /** The open company (`?company=`); absent, the sheet is closed. */
  companyId?: string
  permissions: UserPermissions | null
  nav: DrawerNav
  onClose: () => void
  /** Opens the edit drawer, on the domains from the « + » of the Domains section. */
  onEdit: (company: Company, focus?: 'domains') => void
}

/** The sheet of one company, built like the contact sheet: header and figures, attributes, its contacts. */
export function CompanySheet({ workspace, companyId, permissions, nav, onClose, onEdit }: CompanySheetProps) {
  const { t } = useLingui()
  const workspaceId = workspace?.id ?? ''
  const query = useQuery({
    queryKey: companyKeys.detail(workspaceId, companyId ?? ''),
    queryFn: async () => (await companiesApi.get({ workspace_id: workspaceId, id: companyId! })).company,
    enabled: !!companyId && !!workspace,
    retry: (count, error) => !(error instanceof ApiError && error.status === 404) && count < 2
  })
  const notFound = query.isError && query.error instanceof ApiError && query.error.status === 404

  const body = (() => {
    if (notFound) {
      return (
        <div className="flex flex-col items-center gap-3 py-16 text-sm">
          <span className="text-ink-2">{t`Company not found`}</span>
          <Button onClick={onClose}>{t`Close`}</Button>
        </div>
      )
    }
    if (query.isError) return <BlockError onRetry={() => query.refetch()} />
    if (!query.data || !workspace) return <Skeleton active avatar paragraph={{ rows: 8 }} />
    return (
      <CompanySheetBody
        key={query.data.id}
        workspace={workspace}
        company={query.data}
        canWrite={!!permissions?.contacts?.write}
        onEdit={onEdit}
      />
    )
  })()

  return (
    <FullDrawer
      open={!!companyId}
      onClose={onClose}
      backLabel={t`Companies`}
      ariaLabel={query.data?.name}
      nav={nav}
    >
      {companyId ? body : null}
    </FullDrawer>
  )
}

function CompanySheetBody({
  workspace,
  company,
  canWrite,
  onEdit
}: {
  workspace: Workspace
  company: Company
  canWrite: boolean
  onEdit: (company: Company, focus?: 'domains') => void
}) {
  const { t } = useLingui()
  const { int, decimal } = useNumberFormat()
  const relative = useRelativeDate()
  const labels = useCompanyFieldLabels(workspace)
  const stats = company.stats ?? { contact_count: 0, primary_contact_count: 0 }
  const domains = company.domains ?? []
  const place = [company.city, company.country].filter(Boolean).join(', ')
  const addedOn = dayjs(company.created_at).format('ll')
  const primaryCount = int(stats.primary_contact_count)
  const dash = <span className="text-ink-4">—</span>

  const fixedValue = (key: (typeof COMPANY_FIXED_FIELDS)[number]) => {
    const value = company[key]
    if (value === undefined || value === null || value === '') return null
    if (key === 'employee_count') {
      return plural(value as number, { one: '# employee', other: '# employees' })
    }
    if (key === 'annual_revenue') return decimal(value as number)
    return String(value)
  }
  // Name, industry, employees, city and country always; the other fields once filled.
  const always = new Set(['industry', 'employee_count', 'city', 'country'])
  const profile = [
    { key: 'name', label: t`Name`, value: company.name },
    ...COMPANY_FIXED_FIELDS.filter((key) => always.has(key) || fixedValue(key) !== null).map((key) => ({
      key,
      label: labels.fixed[key],
      value: fixedValue(key) ?? dash
    })),
    {
      key: 'external_id',
      label: t`External ID`,
      value: company.external_id ? <Mono copy>{company.external_id}</Mono> : dash
    }
  ]

  const customKeys = shownCompanyCustomFields(company, workspace)
  const customValue = (key: (typeof customKeys)[number]) => {
    const value = company[key]
    if (value === undefined || value === null || value === '') return dash
    switch (customFieldKind(key)) {
      case 'number':
        return decimal(value as number)
      case 'datetime':
        return dayjs(value as string).format('lll')
      case 'json':
        return <JsonViewer json={value} title={labels.custom(key)} />
      default:
        return String(value)
    }
  }

  return (
    <>
      <div
        data-company-header
        className="flex flex-wrap overflow-hidden rounded-lg border border-line bg-surface min-[900px]:flex-nowrap"
      >
        <div className="flex min-w-0 flex-1 items-center gap-3 px-4 py-3 min-[900px]:max-w-[40%] min-[900px]:flex-none">
          <CompanyAvatar name={company.name} size="lg" />
          <div className="flex min-w-0 flex-col gap-0.5">
            <h1 data-unreset className="m-0 truncate text-title font-semibold text-ink">
              {company.name}
            </h1>
            <MetaLine
              items={[
                company.primary_domain ? (
                  <Mono key="domain" copy>
                    {company.primary_domain}
                  </Mono>
                ) : null,
                company.industry || null
              ]}
            />
            <MetaLine items={[place || null, t`Added on ${addedOn}`]} />
          </div>
        </div>
        <div className="min-w-0 basis-full border-t border-line-soft min-[900px]:flex-1 min-[900px]:basis-auto min-[900px]:border-t-0 min-[900px]:border-l">
          <KpiStrip
            embedded
            items={[
              {
                key: 'contacts',
                label: t`Contacts`,
                value: int(stats.contact_count),
                sub: t`of which ${primaryCount} as primary`
              },
              {
                key: 'domains',
                label: t`Domains`,
                value: int(domains.length),
                sub: domains.length ? domains.join(', ') : undefined
              },
              {
                key: 'last-link',
                label: t`Last link`,
                value: stats.last_linked_at ? relative(stats.last_linked_at) : '—',
                // Past a week the value is already the date: no date under it.
                sub:
                  stats.last_linked_at && dayjs().diff(stats.last_linked_at, 'day') < 7
                    ? dayjs(stats.last_linked_at).format('ll')
                    : undefined
              }
            ]}
          />
        </div>
      </div>

      <div className="grid grid-cols-1 items-start gap-4 min-[900px]:grid-cols-[300px_minmax(0,1fr)]">
        <aside data-company-aside className="overflow-hidden rounded-lg border border-line bg-surface shadow-card">
          <SheetSection
            title={t`Profile`}
            extra={
              canWrite ? (
                <Button type="link" size="small" onClick={() => onEdit(company)}>
                  {t`Edit`}
                </Button>
              ) : null
            }
          >
            <KeyValueList labelWidth={SHEET_LABEL_WIDTH} items={profile} />
          </SheetSection>
          {customKeys.length > 0 ? (
            <SheetSection title={t`Custom fields`}>
              <KeyValueList
                labelWidth={SHEET_LABEL_WIDTH}
                items={customKeys.map((key) => ({ key, label: labels.custom(key), value: customValue(key) }))}
              />
            </SheetSection>
          ) : null}
          <SheetSection
            title={t`Domains`}
            extra={
              canWrite ? (
                <Tooltip title={t`Add a domain`}>
                  <Button
                    type="text"
                    size="small"
                    aria-label={t`Add a domain`}
                    icon={<Plus size={14} aria-hidden="true" />}
                    onClick={() => onEdit(company, 'domains')}
                  />
                </Tooltip>
              ) : null
            }
          >
            {domains.length ? (
              <ul className="m-0 flex list-none flex-col gap-1 p-0">
                {domains.map((domain) => (
                  <li key={domain} className="flex items-center justify-between gap-2 text-sm">
                    <span className="font-mono text-xs text-ink">{domain}</span>
                    {domain === company.primary_domain ? <span className="text-xs text-ink-3">{t`primary`}</span> : null}
                  </li>
                ))}
              </ul>
            ) : (
              <div className="text-sm text-ink-3">{t`No domain.`}</div>
            )}
            <div className="mt-2 text-xs text-ink-3">
              {t`Used for search and segments. A contact is linked by its domain only by an import that asks for it.`}
            </div>
          </SheetSection>
          <SheetSection title={t`System`}>
            <KeyValueList
              labelWidth={SHEET_LABEL_WIDTH}
              items={[
                { label: t`Created At`, value: dayjs(company.created_at).format('lll') },
                { label: t`Updated At`, value: dayjs(company.updated_at).format('lll') }
              ]}
            />
          </SheetSection>
        </aside>

        <div data-company-main className="min-w-0 rounded-lg border border-line bg-surface px-4 pb-4 shadow-card">
          <Tabs
            items={[
              {
                key: 'contacts',
                label: (
                  <span className="flex items-center gap-1.5">
                    {t`Contacts`}
                    <span className="text-xs text-ink-3 tabular-nums">{int(stats.contact_count)}</span>
                  </span>
                ),
                children: (
                  <CompanyContactsTab
                    workspaceId={workspace.id}
                    company={company}
                    total={stats.contact_count}
                    canWrite={canWrite}
                  />
                )
              }
            ]}
          />
        </div>
      </div>
    </>
  )
}
