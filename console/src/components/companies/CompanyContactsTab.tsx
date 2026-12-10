import { useEffect, useRef, useState } from 'react'
import { useInfiniteQuery } from '@tanstack/react-query'
import { Button, Dropdown, Table, Tooltip } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import type { MenuProps } from 'antd'
import { ExternalLink, Link2, MoreHorizontal, Pencil, Star, Unlink } from 'lucide-react'
import { useNavigate } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import { plural } from '@lingui/core/macro'
import dayjs from '../../lib/dayjs'
import { contactsApi, type Contact } from '../../services/api/contacts'
import type { Company, ContactCompany } from '../../services/api/companies'
import { Pill, TableToolbar, useNumberFormat } from '../layout'
import { BlockError } from '../contacts/BlockError'
import { contactDisplayName, contactInitials } from '../contacts/contactDisplay'
import { CompanyAvatar } from './CompanyAvatar'
import { companyKeys } from './companyQueryKeys'
import { LinkContactsModal } from './LinkContactsModal'
import { useCompanyLinkActions, type LinkTarget } from './useCompanyLinkActions'

export const COMPANY_CONTACTS_PAGE_SIZE = 50
const SEARCH_DEBOUNCE_MS = 300
/** The Liquid tag of the primary company, outside the message: braces are ICU syntax. */
const COMPANY_TAG = '{{ contact.company }}'

export interface CompanyContactsTabProps {
  workspaceId: string
  company: Company
  /** The company's contact count, from its stats. */
  total: number
  canWrite: boolean
}

function Empty() {
  return <span className="text-ink-4">—</span>
}

/**
 * The contacts linked to a company, with their role, their primary company and the date of the
 * link. The role and the date come from this company's entry in the contact's companies: when the
 * link was removed between the server's two reads, the entry is missing and both stay empty.
 */
export function CompanyContactsTab({ workspaceId, company, total, canWrite }: CompanyContactsTabProps) {
  const { t } = useLingui()
  const { int } = useNumberFormat()
  const navigate = useNavigate()
  const actions = useCompanyLinkActions(workspaceId)
  const [linking, setLinking] = useState(false)

  const [searchInput, setSearchInput] = useState('')
  const [query, setQuery] = useState('')
  const timer = useRef<number | undefined>(undefined)
  useEffect(() => {
    timer.current = window.setTimeout(() => setQuery(searchInput.trim()), SEARCH_DEBOUNCE_MS)
    return () => window.clearTimeout(timer.current)
  }, [searchInput])

  const list = useInfiniteQuery({
    queryKey: companyKeys.contacts(workspaceId, company.id, query),
    queryFn: ({ pageParam }) =>
      contactsApi.list({
        workspace_id: workspaceId,
        company_id: company.id,
        with_companies: true,
        search: query || undefined,
        limit: COMPANY_CONTACTS_PAGE_SIZE,
        cursor: pageParam
      }),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_cursor || undefined
  })
  const rows = list.data?.pages.flatMap((page) => page.contacts) ?? []

  const entryOf = (contact: Contact): ContactCompany | undefined =>
    contact.companies?.find((entry) => entry.company_id === company.id)
  // The API answers the effective primary first.
  const primaryOf = (contact: Contact): ContactCompany | undefined => contact.companies?.find((entry) => entry.is_primary)

  const targetOf = (contact: Contact): LinkTarget => ({
    companyId: company.id,
    companyName: company.name,
    contactId: contact.id,
    contactLabel: contactDisplayName(contact) || contact.email,
    role: entryOf(contact)?.role
  })

  const openContact = (contact: Contact) =>
    navigate({
      to: '/console/workspace/$workspaceId/contacts',
      params: { workspaceId },
      search: { contact: contact.id }
    })

  const rowMenu = (contact: Contact): MenuProps['items'] => {
    const entry = entryOf(contact)
    const items: MenuProps['items'] = [
      {
        key: 'open',
        icon: <ExternalLink size={14} aria-hidden="true" />,
        label: t`Open the contact`,
        onClick: () => openContact(contact)
      }
    ]
    if (!canWrite) return items
    return [
      ...items,
      {
        key: 'primary',
        icon: <Star size={14} aria-hidden="true" />,
        label: t`Make it their primary company`,
        // Already chosen: nothing to do. Taken as the oldest link, choosing it makes it stay.
        disabled: !!entry?.is_primary && entry.primary_explicit,
        onClick: () => actions.setPrimary(targetOf(contact))
      },
      {
        key: 'role',
        icon: <Pencil size={14} aria-hidden="true" />,
        label: t`Edit the role…`,
        onClick: () => actions.editRole(targetOf(contact))
      },
      { type: 'divider' as const },
      {
        key: 'unlink',
        icon: <Unlink size={14} aria-hidden="true" />,
        label: t`Remove from the company`,
        danger: true,
        onClick: () => actions.confirmUnlink(targetOf(contact))
      }
    ]
  }

  const columns: ColumnsType<Contact> = [
    {
      title: t`Contact`,
      key: 'contact',
      render: (_, contact) => {
        const name = contactDisplayName(contact)
        return (
          <div className="flex min-w-[220px] items-center gap-2.5">
            <span
              aria-hidden="true"
              className="flex size-6 shrink-0 items-center justify-center rounded-full bg-primary-50 text-2xs font-semibold text-primary-700"
            >
              {contactInitials(contact)}
            </span>
            <span className="flex min-w-0 flex-col leading-tight">
              {name ? <span className="truncate font-medium text-ink">{name}</span> : null}
              <span className={`truncate ${name ? 'text-xs text-ink-3' : 'text-ink'}`}>{contact.email}</span>
            </span>
          </div>
        )
      }
    },
    {
      title: t`Role`,
      key: 'role',
      render: (_, contact) => entryOf(contact)?.role || <Empty />
    },
    {
      title: (
        <Tooltip title={t`The company of the emails (${COMPANY_TAG}) and of the « primary company » conditions.`}>
          <span>{t`Primary company`}</span>
        </Tooltip>
      ),
      key: 'primary',
      render: (_, contact) => {
        if (!entryOf(contact)) return <Empty />
        const primary = primaryOf(contact)
        if (!primary) return <Empty />
        if (primary.company_id === company.id) {
          return (
            <Pill tone="primary" dot={false} icon={<Star size={12} aria-hidden="true" />}>
              {t`This one`}
            </Pill>
          )
        }
        return (
          <span className="flex items-center gap-1.5 text-ink-3">
            <CompanyAvatar name={primary.name} />
            <span className="truncate">{primary.name}</span>
          </span>
        )
      }
    },
    {
      title: t`Linked since`,
      key: 'since',
      render: (_, contact) => {
        const entry = entryOf(contact)
        return entry ? (
          <span className="whitespace-nowrap text-ink-3">{dayjs(entry.created_at).format('ll')}</span>
        ) : (
          <Empty />
        )
      }
    },
    {
      key: 'actions',
      width: 40,
      render: (_, contact) => (
        // The menu opens without opening the row.
        <span onClick={(event) => event.stopPropagation()}>
          <Dropdown trigger={['click']} placement="bottomRight" menu={{ items: rowMenu(contact) }}>
            <Button
              type="text"
              size="small"
              aria-label={t`Actions for ${contact.email}`}
              icon={<MoreHorizontal size={14} aria-hidden="true" />}
            />
          </Dropdown>
        </span>
      )
    }
  ]

  const shownCount = int(rows.length)
  const loadedCount = rows.length
  const emptyText = query ? t`No linked contact matches « ${query} ».` : t`No contact is linked to this company.`

  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <TableToolbar.Search value={searchInput} onChange={setSearchInput} placeholder={t`Name or email`} />
        <span className="flex items-center gap-2">
          {canWrite ? (
            <Button icon={<Link2 size={14} aria-hidden="true" />} onClick={() => setLinking(true)}>
              {t`Link contacts`}
            </Button>
          ) : null}
          <Button
            onClick={() =>
              navigate({
                to: '/console/workspace/$workspaceId/contacts',
                params: { workspaceId },
                search: { company_id: company.id }
              })
            }
          >
            {t`View in Contacts`}
          </Button>
        </span>
      </div>
      {list.isError ? (
        <BlockError onRetry={() => list.refetch()} />
      ) : (
        <div className="overflow-hidden rounded-md border border-line-soft">
          <Table
            columns={columns}
            dataSource={rows}
            rowKey="id"
            size="small"
            loading={list.isLoading}
            pagination={false}
            scroll={{ x: 'max-content' }}
            locale={{ emptyText }}
            onRow={(contact) => ({ onClick: () => openContact(contact), className: 'cursor-pointer' })}
          />
        </div>
      )}
      {rows.length > 0 && !query ? (
        <div className="flex items-center gap-1 text-xs text-ink-3">
          {list.hasNextPage
            ? plural(total, { one: `${shownCount} of # contact`, other: `${shownCount} of # contacts` })
            : plural(loadedCount, { one: '# contact', other: '# contacts' })}
          {list.hasNextPage ? (
            <>
              <span aria-hidden="true">·</span>
              <Button type="link" size="small" loading={list.isFetchingNextPage} onClick={() => list.fetchNextPage()}>
                {t`Load ${COMPANY_CONTACTS_PAGE_SIZE} more`}
              </Button>
            </>
          ) : null}
        </div>
      ) : list.hasNextPage ? (
        <div className="flex items-center gap-1 text-xs text-ink-3">
          <Button type="link" size="small" loading={list.isFetchingNextPage} onClick={() => list.fetchNextPage()}>
            {t`Load ${COMPANY_CONTACTS_PAGE_SIZE} more`}
          </Button>
        </div>
      ) : null}
      {actions.roleModal}
      {canWrite ? (
        <LinkContactsModal
          open={linking}
          workspaceId={workspaceId}
          companyId={company.id}
          companyName={company.name}
          onClose={() => setLinking(false)}
        />
      ) : null}
    </div>
  )
}
