import { useMemo, useState } from 'react'
import { useInfiniteQuery } from '@tanstack/react-query'
import { useParams, useSearch } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import { plural } from '@lingui/core/macro'
import { useAuth, useWorkspacePermissions } from '../../contexts/AuthContext'
import type { MessageFilterParams, MessageHistory } from '../../services/api/messages_history'
import type { Workspace } from '../../services/api/types'
import type { UserPermissions } from '../../services/api/workspace'
import { listMessages } from '../readApi'
import { isFullEmail } from '../../lib/email'
import { useDebouncedUrlValue } from '../../lib/useDebouncedUrlValue'
import { Pill } from '../../components/layout/Pill'
import { MESSAGE_ORIGIN_LABELS } from '../../components/logs/labels'
import { formatLogTime } from '../../components/logs/logTime'
import { ERASED_EMAIL, messageOrigin } from '../../components/logs/messageProvider'
import { LOGS_PERIODS, MESSAGE_FLAGS, type LivePeriod, type LogsSearch, type MessageFlag } from '../../components/logs/logsSearch'
import { defaultMessagesPeriod, periodBounds } from '../../components/logs/period'
import { usePeriodLabels } from '../../components/logs/periodLabels'
import { useLogsUrl } from '../../components/logs/useLogsUrl'
import { useConsoleMode } from '../consoleMode'
import { MobileDesktopOnly } from '../MobileDesktopOnly'
import { MobileMessageDetail } from '../logs/MobileMessageDetail'
import { messageStatusLabel } from '../logs/messageStatusLabel'
import { useSenderNames } from '../logs/useSenderNames'
import {
  FOCUS_RING,
  MobileChips,
  MobileFilterChip,
  MobilePermissionsLoading,
  MobileSearch,
  MobileSkeletonList,
  MobileStateCard,
  MobileTitle,
  SECONDARY_BUTTON
} from '../ui'

const ROUTE = '/console/workspace/$workspaceId/logs'

// The desktop's page size: the list's query key leaves the size out, so both must ask for the same.
const PAGE_SIZE = 50

/** The filters a desktop link may carry that the phone does not offer: kept, counted, and clearable. */
const LINK_FILTERS = [
  'id',
  'external_id',
  'origin',
  'channel',
  'list_id',
  'template_id',
  'broadcast_id',
  'automation_id',
  'transactional_notification_id',
  'clicked_url'
] as const satisfies readonly (keyof LogsSearch)[]

/** What messages.list receives from the URL, as the desktop Messages tab sends it. */
const FILTER_KEYS = ['contact_email', ...LINK_FILTERS] as const

/** The states offered as chips: the desktop counters' flags. */
const STATE_FLAGS = ['is_delivered', 'is_opened', 'is_clicked', 'is_bounced', 'is_failed'] as const
type StateChip = 'all' | (typeof STATE_FLAGS)[number] | 'other'

/** The chip pressed for the URL's flags: All with none, one flag set to true, else none of them. */
function stateOf(search: LogsSearch): StateChip {
  const set = MESSAGE_FLAGS.filter((flag) => search[flag] !== undefined)
  if (set.length === 0) return 'all'
  const only = set[0]
  if (set.length === 1 && search[only] === true && (STATE_FLAGS as readonly MessageFlag[]).includes(only))
    return only as StateChip
  return 'other'
}

/**
 * The logs on a phone: the Messages tab, with the desktop's URL (period, state, recipient, the filters
 * of a link) and the detail of the message in `?message=`. The other tabs are for a computer.
 */
export function MobileLogsPage() {
  const { t } = useLingui()
  const { workspaceId } = useParams({ from: ROUTE })
  const raw = useSearch({ strict: false }) as Record<string, unknown>
  const { preferFull } = useConsoleMode()
  const { workspaces } = useAuth()
  const { permissions, loading: permissionsLoading } = useWorkspacePermissions(workspaceId)
  const workspace = workspaces.find((candidate) => candidate.id === workspaceId)
  const { search, update } = useLogsUrl(workspaceId, 'messages')

  if (raw.tab !== undefined && raw.tab !== 'messages') return <MobileDesktopOnly onFullConsole={preferFull} />
  if (!workspace) return null
  if (permissionsLoading) return <MobilePermissionsLoading title={t`Logs`} />
  if (!permissions?.message_history?.read) {
    return (
      <div className="flex flex-col gap-3">
        <MobileTitle>{t`Logs`}</MobileTitle>
        <MobileStateCard title={t`You don't have access to the message logs`} />
      </div>
    )
  }
  if (search.message) {
    return (
      <MobileMessageDetail
        key={search.message}
        workspace={workspace}
        permissions={permissions}
        messageId={search.message}
        onBack={() => update({ message: undefined })}
      />
    )
  }
  return <MessageList workspace={workspace} permissions={permissions} />
}

function MessageList({ workspace, permissions }: { workspace: Workspace; permissions: UserPermissions }) {
  const { t } = useLingui()
  const { search, update, clear } = useLogsUrl(workspace.id, 'messages')
  const senderName = useSenderNames(workspace.id, permissions)
  const periodLabels = usePeriodLabels()
  const period: LivePeriod = (search.period as LivePeriod | undefined) ?? defaultMessagesPeriod(search)

  // The clock of the period, as on the desktop: set when the filters change, never by a re-render.
  const withoutFlags: Record<string, unknown> = { ...search, message: undefined }
  for (const flag of MESSAGE_FLAGS) delete withoutFlags[flag]
  const filtersKey = JSON.stringify(withoutFlags)
  const flagsKey = JSON.stringify(MESSAGE_FLAGS.map((flag) => search[flag]))
  const [clock, setClock] = useState(() => ({ key: filtersKey, now: Date.now() }))
  if (clock.key !== filtersKey) setClock({ key: filtersKey, now: Date.now() })
  const now = clock.key === filtersKey ? clock.now : Date.now()

  const filters = useMemo(() => {
    const out: MessageFilterParams = {}
    for (const key of FILTER_KEYS) {
      const value = search[key]
      if (value !== undefined) Object.assign(out, { [key]: value })
    }
    const bounds = periodBounds(period, now, { from: search.from, to: search.to })
    if (bounds.from) out.created_after = bounds.from
    if (bounds.to) out.created_before = bounds.to
    return out
    // `search` is new on every render; its content is the key.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [filtersKey, period, now])
  const flags = useMemo(() => {
    const out: Partial<Record<MessageFlag, boolean>> = {}
    for (const flag of MESSAGE_FLAGS) if (search[flag] !== undefined) out[flag] = search[flag]
    return out
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [flagsKey])

  // Under the desktop Messages tab's key, so a phone and a computer share the pages they load.
  const listQuery = useInfiniteQuery({
    queryKey: ['logs', 'messages', workspace.id, { ...filters, ...flags }],
    queryFn: ({ pageParam }) => listMessages(workspace.id, { ...filters, ...flags, cursor: pageParam, limit: PAGE_SIZE }),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => (last.has_more ? last.next_cursor : undefined),
    staleTime: 30_000
  })
  const rows = useMemo(() => listQuery.data?.pages.flatMap((page) => page.messages) ?? [], [listQuery.data])

  // The server answers 400 to a partial address: only a whole one reaches the URL.
  const [recipient, setRecipient, flushRecipient] = useDebouncedUrlValue(search.contact_email ?? '', (value) => {
    if (!value) update({ contact_email: undefined }, { replace: true })
    else if (isFullEmail(value)) update({ contact_email: value }, { replace: true })
  })
  const partialRecipient = recipient.trim() !== '' && !isFullEmail(recipient.trim())

  const stateLabels: Record<Exclude<StateChip, 'other'>, string> = {
    all: t`All`,
    is_delivered: t`Delivered`,
    is_opened: t`Opened`,
    is_clicked: t`Clicked`,
    is_bounced: t`Bounced`,
    is_failed: t`Failed`
  }
  const state = stateOf(search)
  const setState = (next: StateChip) => {
    const patch: Partial<LogsSearch> = {}
    for (const flag of MESSAGE_FLAGS) patch[flag] = undefined
    if (next !== 'all' && next !== 'other') patch[next] = true
    update(patch)
  }

  const periods = LOGS_PERIODS.filter((value) => value !== 'custom' || period === 'custom')
  const linkFilters = LINK_FILTERS.filter((key) => search[key] !== undefined).length
  const clearLinkFilters = () => clear(['period', 'from', 'to', 'contact_email', ...MESSAGE_FLAGS])
  const anyFilter = linkFilters > 0 || state !== 'all' || search.contact_email !== undefined
  const clearAll = () => {
    setRecipient('')
    clear(['period', 'from', 'to'])
  }

  const content = (() => {
    if (listQuery.isLoading) return <MobileSkeletonList testId="mobile-logs-loading" />
    if (listQuery.isError && !listQuery.data) {
      return (
        <MobileStateCard
          title={t`Couldn't load the messages`}
          action={{ label: t`Retry`, onClick: () => void listQuery.refetch() }}
        />
      )
    }
    if (rows.length === 0) {
      return anyFilter ? (
        <MobileStateCard title={t`No messages match`} action={{ label: t`Clear filters`, onClick: clearAll }} />
      ) : (
        <MobileStateCard title={t`No messages in this period`} />
      )
    }
    return (
      <>
        <ul data-unreset className="m-0 flex list-none flex-col overflow-hidden rounded-lg border border-line bg-surface p-0">
          {rows.map((row) => (
            <li key={row.id} className="border-t border-line first:border-t-0">
              <MessageRow
                message={row}
                name={senderName(row)}
                timezone={workspace.settings?.timezone}
                onOpen={() => update({ message: row.id })}
              />
            </li>
          ))}
        </ul>
        {listQuery.hasNextPage ? (
          <div className="flex justify-center py-1">
            <button
              data-unreset
              type="button"
              disabled={listQuery.isFetchingNextPage}
              onClick={() => void listQuery.fetchNextPage()}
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
      <div className="flex items-center justify-between gap-2">
        <MobileTitle>{t`Logs`}</MobileTitle>
        <select
          data-unreset
          aria-label={t`Period`}
          value={period}
          onChange={(event) => update({ period: event.target.value as LivePeriod, from: undefined, to: undefined })}
          className={`min-h-9 cursor-pointer rounded-full border border-line bg-surface px-3 text-touch text-ink-2 ${FOCUS_RING}`}
        >
          {periods.map((value) => (
            <option key={value} value={value}>
              {periodLabels[value]}
            </option>
          ))}
        </select>
      </div>
      <div className="flex flex-col gap-1">
        <MobileSearch label={t`Search a recipient`} value={recipient} onChange={setRecipient} onEnter={flushRecipient} />
        {partialRecipient ? <span className="text-xs text-ink-3">{t`Type the whole email address`}</span> : null}
      </div>
      <MobileChips
        label={t`State`}
        options={(Object.keys(stateLabels) as Exclude<StateChip, 'other'>[]).map((value) => ({
          value,
          label: stateLabels[value]
        }))}
        value={state === 'other' ? undefined : state}
        onChange={setState}
      />
      {linkFilters > 0 ? (
        <MobileFilterChip
          groupLabel={t`Filters`}
          text={plural(linkFilters, { one: '# filter from the link', other: '# filters from the link' })}
          clearLabel={t`Clear filters`}
          onClear={clearLinkFilters}
        />
      ) : null}
      {content}
      <p data-unreset className="m-0 text-center text-sm text-ink-3">
        {t`Webhooks and the audit log are on a computer.`}
      </p>
    </div>
  )
}

interface MessageRowProps {
  message: MessageHistory
  name?: string
  timezone?: string
  onOpen: () => void
}

/** One message: its recipient and status, then what sent it and when. */
function MessageRow({ message, name, timezone, onOpen }: MessageRowProps) {
  const { t, i18n } = useLingui()
  const status = messageStatusLabel(message, i18n)
  const origin = i18n._(MESSAGE_ORIGIN_LABELS[messageOrigin(message)])
  const meta = [origin, name, formatLogTime(i18n, message.created_at, timezone)].filter(Boolean).join(' · ')
  const recipient = message.contact_email === ERASED_EMAIL ? t`Erased contact` : message.contact_email
  return (
    <button
      data-unreset
      type="button"
      onClick={onOpen}
      className={`flex w-full cursor-pointer flex-col gap-1 border-0 bg-transparent px-3.5 py-3 text-left ${FOCUS_RING}`}
    >
      <span className="flex w-full items-center justify-between gap-2">
        <span className="min-w-0 truncate text-base font-medium text-ink">{recipient}</span>
        <Pill tone={status.tone}>{status.label}</Pill>
      </span>
      <span className="truncate text-sm text-ink-3">{meta}</span>
    </button>
  )
}
