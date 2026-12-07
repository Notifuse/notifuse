import { useQuery } from '@tanstack/react-query'
import { useNavigate, useParams, useSearch } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import { plural } from '@lingui/core/macro'
import { useAuth, useWorkspacePermissions } from '../../contexts/AuthContext'
import type { Contact } from '../../services/api/contacts'
import type { UserPermissions } from '../../services/api/workspace'
import type { ContactsSearch } from '../../router'
import { countContacts } from '../readApi'
import { useNumberFormat } from '../../components/layout/format'
import { useContactsTableQuery } from '../../components/contacts/useContactsTableQuery'
import { useListsQuery, useSegmentsQuery } from '../../components/contacts/useContactsLookups'
import { CONTACTS_PAGE_SIZE, hasRowFilters, toTableSearch } from '../../components/contacts/contactsView'
import { contactDisplayName, contactInitials } from '../../components/contacts/contactDisplay'
import { useDebouncedUrlValue } from '../../lib/useDebouncedUrlValue'
import { MobileContactSheet } from '../contacts/MobileContactSheet'
import {
  FOCUS_RING,
  MobileFilterChip,
  MobilePermissionsLoading,
  MobileSearch,
  MobileSkeletonList,
  MobileStateCard,
  MobileTitle,
  SECONDARY_BUTTON
} from '../ui'

const ROUTE = '/console/workspace/$workspaceId/contacts'

/** What « Clear filters » removes: the search and the row filters a link may carry, not the view. */
const ROW_FILTER_RESET: Partial<ContactsSearch> = {
  search: undefined,
  email: undefined,
  external_id: undefined,
  first_name: undefined,
  last_name: undefined,
  full_name: undefined,
  phone: undefined,
  country: undefined,
  language: undefined,
  tracking_opens_consent: undefined,
  tracking_clicks_consent: undefined,
  segments: undefined,
  limit: undefined
}

/**
 * The contacts on a phone: the desktop's rows for the same URL (search, list or segment view, filters),
 * and the sheet of the one in `?contact=`. Nothing is written here.
 */
export function MobileContactsPage() {
  const { t } = useLingui()
  const { workspaceId } = useParams({ from: ROUTE })
  const search = useSearch({ from: ROUTE }) as ContactsSearch
  const navigate = useNavigate({ from: ROUTE })
  const { workspaces } = useAuth()
  const { permissions, loading: permissionsLoading } = useWorkspacePermissions(workspaceId)
  const workspace = workspaces.find((candidate) => candidate.id === workspaceId)

  if (!workspace) return null
  if (permissionsLoading) return <MobilePermissionsLoading title={t`Contacts`} />
  // Without contacts.read, a contact's link opens the list, which says so and reads nothing.
  if (search.contact && permissions?.contacts?.read) {
    return (
      <MobileContactSheet
        key={search.contact}
        workspace={workspace}
        permissions={permissions}
        email={search.contact}
        onBack={() => void navigate({ search: (previous) => ({ ...previous, contact: undefined }) })}
      />
    )
  }
  return <ContactList workspaceId={workspaceId} permissions={permissions} />
}

/** Given the page's permissions: a second caller of the hook would wait for its own answer, and say « no access » meanwhile. */
function ContactList({ workspaceId, permissions }: { workspaceId: string; permissions: UserPermissions | null }) {
  const { t } = useLingui()
  const { int } = useNumberFormat()
  const search = useSearch({ from: ROUTE }) as ContactsSearch
  const navigate = useNavigate({ from: ROUTE })
  const canReadContacts = Boolean(permissions?.contacts?.read)
  const canReadLists = Boolean(permissions?.lists?.read)
  const canReadSegments = Boolean(permissions?.segments?.read)

  // A view the member may not read falls back to every contact, as on the desktop.
  const listId = canReadLists ? search.list_id : undefined
  const segmentId = !listId && canReadSegments ? search.segment_id : undefined
  const tableSearch = toTableSearch({
    ...search,
    list_id: listId,
    contact_list_status: listId ? search.contact_list_status : undefined,
    segment_id: segmentId
  })

  const listsQuery = useListsQuery(workspaceId, canReadContacts && canReadLists && Boolean(listId))
  const segmentsQuery = useSegmentsQuery(workspaceId, canReadContacts && canReadSegments && Boolean(segmentId))
  const totalQuery = useQuery({
    queryKey: ['total-contacts', workspaceId],
    queryFn: () => countContacts({ workspace_id: workspaceId }),
    enabled: canReadContacts
  })
  const table = useContactsTableQuery(workspaceId, tableSearch, { enabled: canReadContacts })

  const [searchInput, setSearchInput, flushSearch] = useDebouncedUrlValue(search.search ?? '', (value) =>
    void navigate({
      replace: true,
      search: (previous) => ({ ...previous, search: value || undefined, limit: undefined })
    })
  )

  const header = (
    <div className="flex flex-col gap-0.5">
      <MobileTitle>{t`Contacts`}</MobileTitle>
      {totalQuery.data ? (
        <span className="text-sm text-ink-3">{t`${int(totalQuery.data.total_contacts)} in total`}</span>
      ) : null}
    </div>
  )

  if (!canReadContacts) {
    return (
      <div className="flex flex-col gap-3">
        <MobileTitle>{t`Contacts`}</MobileTitle>
        <MobileStateCard title={t`You don't have access to contacts`} />
      </div>
    )
  }

  const showAll = () =>
    void navigate({
      search: (previous) => ({
        ...previous,
        list_id: undefined,
        contact_list_status: undefined,
        segment_id: undefined,
        limit: undefined
      })
    })
  const clearFilters = () => {
    setSearchInput('')
    void navigate({ search: (previous) => ({ ...previous, ...ROW_FILTER_RESET }) })
  }
  const openContact = (email: string) => void navigate({ search: (previous) => ({ ...previous, contact: email }) })

  const view = listId
    ? { label: t`List`, name: listsQuery.data?.lists?.find((list) => list.id === listId)?.name ?? listId }
    : segmentId
      ? {
          label: t`Segment`,
          name: segmentsQuery.data?.segments?.find((segment) => segment.id === segmentId)?.name ?? segmentId
        }
      : undefined
  const viewChip = view ? (
    <MobileFilterChip
      groupLabel={t`View`}
      label={view.label}
      text={view.name}
      clearLabel={t`Show all contacts`}
      onClear={showAll}
    />
  ) : null

  const rows = table.data?.contacts ?? []
  const hasMore = Boolean(table.data?.next_cursor)
  const filtered = hasRowFilters(tableSearch)

  const content = (() => {
    if (table.isLoading) return <MobileSkeletonList testId="mobile-contacts-loading" />
    if (table.isError && !table.data) {
      return (
        <MobileStateCard
          title={t`Couldn't load the contacts`}
          action={{ label: t`Retry`, onClick: () => void table.refetch() }}
        />
      )
    }
    if (rows.length === 0) {
      if (filtered) {
        return <MobileStateCard title={t`No contacts match`} action={{ label: t`Clear filters`, onClick: clearFilters }} />
      }
      if (view) {
        return (
          <MobileStateCard title={t`No contacts in this view`} action={{ label: t`Show all contacts`, onClick: showAll }} />
        )
      }
      return <MobileStateCard title={t`No contacts yet`} detail={t`Contacts appear here once they are added`} />
    }
    const shown = rows.length
    return (
      <>
        <span className="text-sm text-ink-3">
          {hasMore ? plural(shown, { one: '#+ contact', other: '#+ contacts' }) : plural(shown, { one: '# contact', other: '# contacts' })}
        </span>
        <ul data-unreset className="m-0 flex list-none flex-col gap-2 p-0">
          {rows.map((row) => (
            <li key={row.email}>
              <ContactRow contact={row} onOpen={() => openContact(row.email)} />
            </li>
          ))}
        </ul>
        {hasMore ? (
          <div className="flex justify-center py-1">
            <button
              data-unreset
              type="button"
              disabled={table.isFetching}
              onClick={() =>
                void navigate({
                  search: (previous) => ({ ...previous, limit: (previous.limit ?? CONTACTS_PAGE_SIZE) + CONTACTS_PAGE_SIZE })
                })
              }
              className={SECONDARY_BUTTON}
            >
              {t`Load more`}
            </button>
          </div>
        ) : null}
      </>
    )
  })()

  return (
    <div className="flex flex-col gap-3">
      {header}
      <MobileSearch label={t`Search by email or name`} value={searchInput} onChange={setSearchInput} onEnter={flushSearch} />
      {viewChip}
      {content}
    </div>
  )
}

/** One contact of the list: initials, then the name (or the email when there is none) over the email. */
function ContactRow({ contact, onOpen }: { contact: Contact; onOpen: () => void }) {
  const { t } = useLingui()
  const name = contactDisplayName(contact)
  return (
    <button
      data-unreset
      type="button"
      onClick={onOpen}
      className={`flex w-full cursor-pointer items-center gap-3 rounded-lg border border-line bg-surface px-3.5 py-3 text-left ${FOCUS_RING}`}
    >
      <span
        aria-hidden="true"
        className="grid size-10 shrink-0 place-items-center rounded-full bg-primary-100 text-sm font-semibold text-primary-700"
      >
        {contactInitials(contact)}
      </span>
      <span className="flex min-w-0 flex-col">
        <span className="truncate text-base font-semibold text-ink">{name || contact.email}</span>
        <span className="truncate text-sm text-ink-3">{name ? contact.email : t`No name`}</span>
      </span>
    </button>
  )
}
