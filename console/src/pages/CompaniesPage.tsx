import { useEffect, useRef, useState } from 'react'
import { useInfiniteQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { App, Button, Dropdown, Table, Tooltip } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import type { MenuProps } from 'antd'
import { ExternalLink, MoreHorizontal, Plus, RefreshCw, Trash2 } from 'lucide-react'
import { useNavigate, useParams, useSearch } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import { plural } from '@lingui/core/macro'
import dayjs from '../lib/dayjs'
import { useAuth, useWorkspacePermissions } from '../contexts/AuthContext'
import { companiesApi, type Company } from '../services/api/companies'
import { PageHeader, Panel, Pill, TableToolbar, useNumberFormat, useRelativeDate } from '../components/layout'
import { BlockError } from '../components/contacts/BlockError'
import { useCompaniesCountQuery } from '../components/contacts/useContactsLookups'
import { JsonViewer } from '../components/contacts/ContactColumnsSelector'
import { CompaniesRail } from '../components/companies/CompaniesRail'
import { CompanyAvatar } from '../components/companies/CompanyAvatar'
import { CompanyColumnsSelector } from '../components/companies/CompanyColumnsSelector'
import { useCompanyColumns } from '../components/companies/useCompanyColumns'
import { CompanySheet } from '../components/companies/CompanySheet'
import { CompanyUpsertDrawer } from '../components/companies/CompanyUpsertDrawer'
import { companyKeys, invalidateAfterCompanyChange } from '../components/companies/companyQueryKeys'
import { useCompanyWriteError } from '../components/companies/useCompanyLinkActions'
import { customFieldKind, labeledCompanyCustomFields, useCompanyFieldLabels } from '../components/companies/companyFields'

export const COMPANIES_PAGE_SIZE = 50
const SEARCH_DEBOUNCE_MS = 300
const ROUTE = '/console/workspace/$workspaceId/companies'

/** A value of a column, or a dash when it is empty. */
function Empty() {
  return <span className="text-ink-4">—</span>
}

/**
 * The companies of the workspace, beside the rail of the Contacts screen: a table that pages by
 * cursor, and the sheet of the open company.
 */
export function CompaniesPage() {
  const { t } = useLingui()
  const { int, decimal } = useNumberFormat()
  const relative = useRelativeDate()
  const { message, modal } = App.useApp()
  const { workspaceId } = useParams({ from: ROUTE })
  const search = useSearch({ from: ROUTE })
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const { workspaces } = useAuth()
  const workspace = workspaces.find((w) => w.id === workspaceId)
  const { permissions } = useWorkspacePermissions(workspaceId)
  const canRead = !!permissions?.contacts?.read
  const canWrite = !!permissions?.contacts?.write
  const labels = useCompanyFieldLabels(workspace)

  // The search, sent 300 ms after the last key.
  const [searchInput, setSearchInput] = useState('')
  const [query, setQuery] = useState('')
  const timer = useRef<number | undefined>(undefined)
  useEffect(() => {
    timer.current = window.setTimeout(() => setQuery(searchInput.trim()), SEARCH_DEBOUNCE_MS)
    return () => window.clearTimeout(timer.current)
  }, [searchInput])

  const list = useInfiniteQuery({
    queryKey: companyKeys.list(workspaceId, query),
    queryFn: ({ pageParam }) =>
      companiesApi.list({
        workspace_id: workspaceId,
        search: query || undefined,
        with_stats: true,
        // Counted once, on the first page.
        with_total: !pageParam,
        limit: COMPANIES_PAGE_SIZE,
        cursor: pageParam
      }),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_cursor || undefined,
    enabled: canRead
  })
  const rows = list.data?.pages.flatMap((page) => page.companies) ?? []
  const total = list.data?.pages[0]?.total
  const { data: count } = useCompaniesCountQuery(workspaceId, canRead)
  const refresh = () => {
    list.refetch()
    queryClient.invalidateQueries({ queryKey: companyKeys.count(workspaceId) })
  }

  const { visible, choices, setColumnVisible } = useCompanyColumns(workspace)
  const hidden = (key: string) => !visible[key]

  const open = (company?: string) =>
    navigate({ to: ROUTE, params: { workspaceId }, search: { company }, replace: !!company && !!search.company })

  const [editing, setEditing] = useState<{ company?: Company; focus?: 'domains' } | null>(null)

  const writeError = useCompanyWriteError()
  const deleteMutation = useMutation({
    mutationFn: (company: Company) => companiesApi.delete({ workspace_id: workspaceId, id: company.id }),
    onSuccess: (_, company) => {
      const name = company.name
      message.success(t`Deletion of ${name} in progress: its links are removed in the background.`)
      if (search.company === company.id) open(undefined)
      invalidateAfterCompanyChange(queryClient, workspaceId)
    },
    onError: (error: Error) => {
      message.error(writeError(error))
      // A 404: the company is already gone, and the list read again drops its row.
      invalidateAfterCompanyChange(queryClient, workspaceId)
    }
  })
  const confirmDelete = (company: Company) => {
    const name = company.name
    modal.confirm({
      title: t`Delete ${name}?`,
      content: t`The company is hidden at once and its links to contacts are removed. The contacts stay.`,
      okText: t`Delete`,
      okButtonProps: { danger: true },
      cancelText: t`Cancel`,
      // The failure is shown by onError: the window closes either way.
      onOk: () => deleteMutation.mutateAsync(company).catch(() => undefined)
    })
  }

  const rowMenu = (company: Company): MenuProps['items'] => [
    { key: 'open', icon: <ExternalLink size={14} aria-hidden="true" />, label: t({ message: 'Open', context: 'action' }), onClick: () => open(company.id) },
    ...(canWrite
      ? [
          { type: 'divider' as const },
          {
            key: 'delete',
            icon: <Trash2 size={14} aria-hidden="true" />,
            label: t`Delete`,
            danger: true,
            onClick: () => confirmDelete(company)
          }
        ]
      : [])
  ]

  // Counts and employees as whole numbers; revenue and custom numbers keep their decimals.
  const numberCell = (value: number | undefined, format: (n: number) => string = int) =>
    value === undefined || value === null ? <Empty /> : <span className="tabular-nums">{format(value)}</span>

  const customColumns: ColumnsType<Company> = labeledCompanyCustomFields(workspace).map((key) => ({
    title: labels.custom(key),
    key,
    hidden: hidden(key),
    render: (_: unknown, company: Company) => {
      const value = company[key]
      if (value === undefined || value === null || value === '') return <Empty />
      switch (customFieldKind(key)) {
        case 'number':
          return numberCell(value as number, decimal)
        case 'datetime':
          return <span className="whitespace-nowrap">{dayjs(value as string).format('ll')}</span>
        case 'json':
          return <JsonViewer json={value} title={labels.custom(key)} />
        default:
          return (
            <Pill tone="neutral" truncate>
              {String(value)}
            </Pill>
          )
      }
    }
  }))

  const columns: ColumnsType<Company> = [
    {
      title: t`Company`,
      key: 'company',
      fixed: 'left',
      render: (_, company) => (
        <div className="flex min-w-[240px] items-center gap-2.5">
          <CompanyAvatar name={company.name} />
          <span className="flex min-w-0 flex-col leading-tight">
            <span className="truncate font-medium text-ink">{company.name}</span>
            {company.primary_domain ? <span className="truncate text-xs text-ink-3">{company.primary_domain}</span> : null}
          </span>
        </div>
      )
    },
    {
      title: t`Domains`,
      key: 'domains',
      hidden: hidden('domains'),
      render: (_, company) =>
        company.domains?.length ? (
          <span className="flex items-center gap-1 whitespace-nowrap">
            {company.domains.map((domain) => (
              <span key={domain} className="rounded-sm bg-fill px-1.5 font-mono text-2xs text-ink-2">
                {domain}
              </span>
            ))}
          </span>
        ) : (
          <Empty />
        )
    },
    {
      title: t`Contacts`,
      key: 'contacts',
      align: 'right',
      hidden: hidden('contacts'),
      render: (_, company) => numberCell(company.stats?.contact_count ?? 0)
    },
    {
      title: labels.fixed.industry,
      key: 'industry',
      hidden: hidden('industry'),
      render: (_, company) => company.industry || <Empty />
    },
    {
      title: labels.fixed.employee_count,
      key: 'employee_count',
      align: 'right',
      hidden: hidden('employee_count'),
      render: (_, company) => numberCell(company.employee_count)
    },
    {
      title: labels.fixed.city,
      key: 'city',
      hidden: hidden('city'),
      render: (_, company) => {
        const place = [company.city, company.country].filter(Boolean).join(', ')
        return place ? <span className="whitespace-nowrap">{place}</span> : <Empty />
      }
    },
    {
      title: labels.fixed.annual_revenue,
      key: 'annual_revenue',
      align: 'right',
      hidden: hidden('annual_revenue'),
      render: (_, company) => numberCell(company.annual_revenue, decimal)
    },
    {
      title: labels.fixed.phone,
      key: 'phone',
      hidden: hidden('phone'),
      render: (_, company) => company.phone || <Empty />
    },
    ...customColumns,
    {
      title: t`External ID`,
      key: 'external_id',
      hidden: hidden('external_id'),
      render: (_, company) =>
        company.external_id ? <span className="font-mono text-xs">{company.external_id}</span> : <Empty />
    },
    {
      title: t`Added`,
      key: 'created_at',
      align: 'right',
      hidden: hidden('created_at'),
      render: (_, company) => (
        <Tooltip title={dayjs(company.created_at).format('lll')}>
          <span className="whitespace-nowrap text-ink-3">{relative(company.created_at)}</span>
        </Tooltip>
      )
    },
    {
      key: 'actions',
      width: 40,
      render: (_, company) => (
        // The menu opens without opening the row.
        <span onClick={(event) => event.stopPropagation()}>
          <Dropdown trigger={['click']} placement="bottomRight" menu={{ items: rowMenu(company) }}>
            <Button
              type="text"
              size="small"
              aria-label={t`Actions for ${company.name}`}
              icon={<MoreHorizontal size={14} aria-hidden="true" />}
            />
          </Dropdown>
        </span>
      )
    }
  ]

  const shownCount = int(rows.length)
  const footer =
    total === undefined ? null : (
      <span className="flex items-center gap-1">
        {list.hasNextPage
          ? plural(total, { one: `${shownCount} of # company`, other: `${shownCount} of # companies` })
          : plural(total, { one: '# company', other: '# companies' })}
        {list.hasNextPage ? (
          <>
            <span aria-hidden="true">·</span>
            <Button type="link" size="small" loading={list.isFetchingNextPage} onClick={() => list.fetchNextPage()}>
              {t`Load ${COMPANIES_PAGE_SIZE} more`}
            </Button>
          </>
        ) : null}
      </span>
    )

  const emptyText = query ? t`No company matches « ${query} ».` : t`No company yet.`

  const ids = rows.map((company) => company.id)
  const position = search.company ? ids.indexOf(search.company) : -1

  return (
    <div data-rail-content className="flex min-w-0 flex-col gap-3 px-5 pt-4 pb-6">
      <PageHeader
        title={t`All companies`}
        // The workspace's companies, as in the rail, whatever the search: the footer counts the matches.
        count={count ?? undefined}
        actions={
          canWrite ? (
            <Button type="primary" icon={<Plus size={14} aria-hidden="true" />} onClick={() => setEditing({})}>
              {t`New company`}
            </Button>
          ) : null
        }
      />
      <div className="flex items-start gap-3">
        <CompaniesRail workspaceId={workspaceId} permissions={permissions} />
        <div className="min-w-0 flex-1">
          <Panel flush footer={footer}>
            <TableToolbar
              start={
                <TableToolbar.Search
                  value={searchInput}
                  onChange={setSearchInput}
                  placeholder={t`Name, domain or external ID`}
                />
              }
              end={
                <>
                  <CompanyColumnsSelector choices={choices} onChange={setColumnVisible} />
                  <Tooltip title={t`Refresh`}>
                    <Button
                      type="text"
                      aria-label={t`Refresh`}
                      icon={<RefreshCw size={15} aria-hidden="true" />}
                      onClick={refresh}
                    />
                  </Tooltip>
                </>
              }
            />
            {list.isError ? (
              <BlockError onRetry={() => list.refetch()} />
            ) : (
              <Table
                columns={columns}
                dataSource={rows}
                rowKey="id"
                size="small"
                loading={list.isLoading}
                pagination={false}
                scroll={{ x: 'max-content' }}
                locale={{ emptyText }}
                onRow={(company) => ({ onClick: () => open(company.id), className: 'cursor-pointer' })}
              />
            )}
          </Panel>
        </div>
      </div>

      <CompanySheet
        workspace={workspace}
        companyId={search.company}
        permissions={permissions}
        nav={{
          position: position >= 0 ? position + 1 : undefined,
          total: position >= 0 ? total : undefined,
          context: t`All companies`,
          onPrev: position > 0 ? () => open(ids[position - 1]) : undefined,
          onNext: position >= 0 && position < ids.length - 1 ? () => open(ids[position + 1]) : undefined
        }}
        onClose={() => open(undefined)}
        onEdit={(company, focus) => setEditing({ company, focus })}
      />

      {editing ? (
        <CompanyUpsertDrawer
          workspace={workspace}
          workspaceId={workspaceId}
          company={editing.company}
          focus={editing.focus}
          onClose={() => setEditing(null)}
          onOpenCompany={(id) => {
            setEditing(null)
            open(id)
          }}
          onSaved={(company, created) => {
            setEditing(null)
            invalidateAfterCompanyChange(queryClient, workspaceId)
            if (created) open(company.id)
          }}
        />
      ) : null}
    </div>
  )
}
