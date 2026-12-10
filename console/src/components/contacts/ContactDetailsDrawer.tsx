import { useEffect, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Button, Skeleton } from 'antd'
import { useLingui } from '@lingui/react/macro'
import { contactsApi, isContactID } from '../../services/api/contacts'
import { ApiError } from '../../services/api/errors'
import type { Segment } from '../../services/api/segment'
import type { List, UserPermissions, Workspace } from '../../services/api/types'
import { FullDrawer, useNumberFormat, type DrawerNav } from '../layout'
import { BlockError } from './BlockError'
import { contactNavigation } from './contactNavigation'
import { MAX_CONTACT_ROWS, type ContactsTableSearch } from './contactsView'
import { ContactDetailsBody } from './sheet/ContactDetailsBody'
import { ContactSheetTopActions } from './sheet/ContactSheetTopActions'
import { useContactsTableQuery } from './useContactsTableQuery'

/** The contact a sheet shows: the email it holds, and its id once known. */
export interface ShownContact {
  id?: string
  email: string
}

export interface ContactDetailsDrawerProps {
  workspace: Workspace
  /**
   * The open contact (`?contact=`): its id, or an email in a link written before contacts had an
   * id. Absent, the sheet is closed.
   */
  contact?: string
  /** The table's search: the sheet walks the table's loaded rows. */
  tableSearch: ContactsTableSearch
  tableEnabled: boolean
  /** The table reads each contact's companies (its « Company » column shows): same query key. */
  tableWithCompanies?: boolean
  /** « All contacts », the list's or the segment's name. */
  viewName: string
  /** The view's real total, when no search or filter applies. */
  exactTotal?: number
  lists: List[]
  segments: Segment[]
  permissions: UserPermissions | null
  onClose: () => void
  /** Shows the contact that has this id, replacing the current history entry. */
  onNavigate: (id: string) => void
  /** Loads 50 more rows, as « Load 50 more » does. */
  onLoadMore: () => void
  /** Deletes the contact, once confirmed in the bar's popconfirm. */
  onDelete: (contact: ShownContact, forgetOptOuts: boolean) => void
}

interface PendingNext {
  /** The id of the contact J was pressed on. */
  key: string
  /** The table's limit when J asked for more rows: the request is answered once it changes. */
  fromLimit: number | undefined
}

/** The contact sheet, a full-width drawer opened by the URL, with J and K through the table's rows. */
export function ContactDetailsDrawer({
  workspace,
  contact,
  tableSearch,
  tableEnabled,
  tableWithCompanies,
  viewName,
  exactTotal,
  lists,
  segments,
  permissions,
  onClose,
  onNavigate,
  onLoadMore,
  onDelete
}: ContactDetailsDrawerProps) {
  const { t } = useLingui()
  const { int } = useNumberFormat()
  // Always called, with the page's key and options: the page already fetched it, so opening or
  // walking the sheet reads the cache and never runs contacts.list again.
  const table = useContactsTableQuery(workspace.id, tableSearch, {
    enabled: tableEnabled,
    withCompanies: tableWithCompanies
  })

  const queryClient = useQueryClient()
  const rows = table.data?.contacts ?? []
  // The body found that the email of a loaded row is no longer this contact's (it changed
  // address elsewhere since the rows were read): the contact is read by its id again. For a
  // link that names an email, that row is left aside: the email goes on designating its holder.
  const [staleFor, setStaleFor] = useState<string | null>(null)
  const row = contact
    ? rows.find((r) => r.id === contact || (r.email === contact && r.id !== staleFor))
    : undefined
  const stale = !!contact && staleFor === contact
  // An id the loaded rows do not hold (a link, a row the filters leave out): the contact is read
  // for the email it holds now, which is what the sheet's queries go by. Not before the rows have
  // answered: they hold most contacts a sheet opens on.
  const lookup = useQuery({
    queryKey: ['contact-by-id', workspace.id, contact],
    queryFn: async () => (await contactsApi.getByID({ workspace_id: workspace.id, id: contact! })).contact,
    enabled: !!contact && isContactID(contact) && (!row || stale) && !table.isLoading,
    // An id that is nobody's answers 404 at once; any other failure offers Retry.
    retry: false
  })
  const resolved: ShownContact | undefined = !contact
    ? undefined
    : stale
      ? lookup.data
        ? { id: lookup.data.id, email: lookup.data.email }
        : undefined
      : row
        ? { id: row.id, email: row.email }
        : !isContactID(contact)
          ? { email: contact }
          : lookup.data
            ? { id: lookup.data.id, email: lookup.data.email }
            : undefined
  // Once the rows, read again, agree with the contact read by id, they are used again.
  // State adjusted during render, as for lastShown below.
  if (stale && row && lookup.data && !lookup.isFetching && row.email === lookup.data.email) setStaleFor(null)
  const onStale = (staleID: string) => {
    setStaleFor(staleID)
    queryClient.invalidateQueries({ queryKey: ['contact-by-id', workspace.id, staleID] })
    queryClient.invalidateQueries({ queryKey: ['contacts', workspace.id] })
  }

  // While the drawer closes, keep showing the contact it showed, not an empty body.
  // State adjusted during render (React's pattern for deriving from a changed prop).
  const [lastShown, setLastShown] = useState(resolved)
  if (resolved && (resolved.id !== lastShown?.id || resolved.email !== lastShown?.email)) setLastShown(resolved)
  // An id still being read shows its own loading state, not the contact shown before it.
  const shown = contact ? resolved : lastShown

  const keys = rows.map((r) => r.id)
  const hasMore = !!table.data?.next_cursor && rows.length < MAX_CONTACT_ROWS
  const position = shown?.id
    ? contactNavigation({ keys, key: shown.id, hasMore, exactTotal })
    : { needsMore: false }

  const [pendingNext, setPendingNext] = useState<PendingNext | null>(null)
  const keysJoined = keys.join('\n')
  // Given up when the sheet closes or the rows fail: adjusted during render, as for lastShown.
  if (pendingNext && (!contact || table.isError)) setPendingNext(null)
  // The request already answered. The router's store re-renders synchronously on every navigate,
  // ahead of the setPendingNext(null) below: without this the effect would see the request again
  // from that render and navigate again, forever (the tab froze).
  const answered = useRef<PendingNext | null>(null)
  useEffect(() => {
    if (!pendingNext || !contact || table.isError) return
    if (answered.current === pendingNext) return
    if (tableSearch.limit === pendingNext.fromLimit || table.isPlaceholderData || table.isFetching) return
    answered.current = pendingNext
    // The rows can shift while they load (newest first): look the contact up again.
    const current = keysJoined.split('\n')
    const index = current.indexOf(pendingNext.key)
    // Cleared with the navigation it triggers, once the larger page has settled.
    // eslint-disable-next-line react-hooks/set-state-in-effect
    setPendingNext(null)
    if (index !== -1 && index < current.length - 1) onNavigate(current[index + 1])
  }, [
    pendingNext,
    contact,
    table.isError,
    table.isPlaceholderData,
    table.isFetching,
    tableSearch.limit,
    keysJoined,
    onNavigate
  ])

  const loading = pendingNext !== null
  const nav: DrawerNav = {
    buttons: position.position !== undefined,
    position: position.position,
    total: position.total,
    totalLabel: position.more && position.total !== undefined ? `${int(position.total)}+` : undefined,
    context: loading ? t`Loading…` : viewName,
    onPrev: position.prevKey
      ? () => {
          setPendingNext(null)
          onNavigate(position.prevKey!)
        }
      : undefined,
    onNext: loading
      ? undefined
      : position.nextKey
        ? () => onNavigate(position.nextKey!)
        : position.needsMore && shown?.id
          ? () => {
              setPendingNext({ key: shown.id!, fromLimit: tableSearch.limit })
              onLoadMore()
            }
          : undefined
  }

  // The id of the URL is nobody's, or could not be read.
  const unresolved = (() => {
    if (!contact || shown) return null
    if (lookup.isError && lookup.error instanceof ApiError && lookup.error.status === 404) {
      return (
        <div className="flex flex-col items-center gap-3 py-16 text-sm">
          <span className="text-ink-2">{t`Contact not found`}</span>
          <Button onClick={onClose}>{t`Close`}</Button>
        </div>
      )
    }
    if (lookup.isError) return <BlockError onRetry={() => lookup.refetch()} />
    return <Skeleton active avatar paragraph={{ rows: 8 }} />
  })()

  return (
    <FullDrawer
      open={!!contact}
      onClose={onClose}
      backLabel={t`Contacts`}
      nav={nav}
      topActions={
        shown ? (
          <ContactSheetTopActions
            key={shown.email}
            workspaceId={workspace.id}
            id={shown.id}
            email={shown.email}
            canWriteContacts={!!permissions?.contacts?.write}
            onDelete={(_email, forgetOptOuts) => onDelete(shown, forgetOptOuts)}
          />
        ) : undefined
      }
    >
      {shown ? (
        <ContactDetailsBody
          key={shown.email}
          workspace={workspace}
          id={shown.id}
          email={shown.email}
          onStale={shown.id ? () => onStale(shown.id!) : undefined}
          lists={lists}
          segments={segments}
          permissions={permissions}
          onClose={onClose}
        />
      ) : (
        unresolved
      )}
    </FullDrawer>
  )
}
