import { useEffect, useRef, useState } from 'react'
import { useNavigate, useParams, useSearch } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import { plural } from '@lingui/core/macro'
import { Search } from 'lucide-react'
import { useAuth, useWorkspacePermissions } from '../../contexts/AuthContext'
import type { Broadcast } from '../../services/api/broadcast'
import { BROADCAST_STATUS_GROUPS } from '../readApi'
import type { BroadcastsSearch } from '../../router'
import { useNumberFormat } from '../../components/layout/format'
import { BroadcastStatusPill } from '../../components/broadcasts/BroadcastStatusPill'
import { getRemainingTestTime } from '../../components/broadcasts/broadcastStatus'
import { workspaceTimezone } from '../../components/broadcasts/access'
import { scheduledInstant, useBroadcastDates } from '../../components/broadcasts/useBroadcastDates'
import { useBroadcastPageStats, type PageStats } from '../../components/broadcasts/useBroadcastPageStats'
import { PAGE_SIZE, groupCount, useBroadcastsList } from '../../components/broadcasts/useBroadcastsList'
import type { Workspace } from '../../services/api/types'
import { useConsoleMode } from '../consoleMode'
import { MobileDesktopOnly } from '../MobileDesktopOnly'
import { MobileBroadcastDetail } from '../broadcasts/MobileBroadcastDetail'

type StatusGroup = 'all' | keyof typeof BROADCAST_STATUS_GROUPS

// The desktop's status groups and search delay: a link opens the same list on both.
const STATUS_GROUP_VALUES: StatusGroup[] = ['all', 'draft', 'scheduled', 'sending', 'sent', 'failed', 'cancelled']
const SEARCH_DELAY_MS = 300
const ROUTE = '/console/workspace/$workspaceId/broadcasts'

const FOCUS_RING = 'focus-visible:ring-2 focus-visible:ring-primary-500/18 focus-visible:outline-none'

/**
 * The broadcasts on a phone: the list with the desktop's status filter and search, and the detail of
 * the one in `?broadcast=`. Nothing is written here: the composer (`?compose=`) is for a computer.
 */
export function MobileBroadcastsPage() {
  const { workspaceId } = useParams({ from: ROUTE })
  const search = useSearch({ from: ROUTE }) as BroadcastsSearch
  const navigate = useNavigate({ from: ROUTE })
  const { preferFull } = useConsoleMode()
  const { workspaces } = useAuth()
  const { permissions } = useWorkspacePermissions(workspaceId)
  const workspace = workspaces.find((candidate) => candidate.id === workspaceId)

  if (search.compose) return <MobileDesktopOnly onFullConsole={preferFull} />
  if (!workspace) return null
  if (search.broadcast) {
    return (
      <MobileBroadcastDetail
        key={search.broadcast}
        workspace={workspace}
        permissions={permissions}
        broadcastId={search.broadcast}
        onBack={() => void navigate({ search: (previous) => ({ ...previous, broadcast: undefined }) })}
      />
    )
  }
  return <BroadcastList workspace={workspace} canReadHistory={Boolean(permissions?.message_history?.read)} />
}

function BroadcastList({ workspace, canReadHistory }: { workspace: Workspace; canReadHistory: boolean }) {
  const { t } = useLingui()
  const { int } = useNumberFormat()
  const search = useSearch({ from: ROUTE }) as BroadcastsSearch
  const navigate = useNavigate({ from: ROUTE })

  const statusGroup: StatusGroup =
    search.status && STATUS_GROUP_VALUES.includes(search.status as StatusGroup) ? (search.status as StatusGroup) : 'all'
  const searchTerm = search.q ?? ''
  const hasActiveFilter = statusGroup !== 'all' || searchTerm !== ''

  // An unknown status lingers in shared links while the screen reads it as All: strip it, as the desktop does.
  useEffect(() => {
    if (search.status && !STATUS_GROUP_VALUES.includes(search.status as StatusGroup)) {
      void navigate({ replace: true, search: (previous) => ({ ...previous, status: undefined }) })
    }
  }, [search.status, navigate])

  // The box follows typing at once and the URL after a pause; the last value written lets the
  // URL-to-box sync ignore the echo of its own writes.
  const [searchInput, setSearchInput] = useState(searchTerm)
  const debounceRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const lastNavigatedQRef = useRef<string | undefined>(searchTerm)
  useEffect(() => {
    if (searchTerm !== lastNavigatedQRef.current) {
      if (debounceRef.current) clearTimeout(debounceRef.current)
      setSearchInput(searchTerm)
      lastNavigatedQRef.current = searchTerm
    }
  }, [searchTerm])
  useEffect(() => () => clearTimeout(debounceRef.current), [])

  const handleSearchChange = (value: string) => {
    setSearchInput(value)
    if (debounceRef.current) clearTimeout(debounceRef.current)
    debounceRef.current = setTimeout(() => {
      const trimmed = value.trim()
      lastNavigatedQRef.current = trimmed
      void navigate({ replace: true, search: (previous) => ({ ...previous, q: trimmed || undefined }) })
    }, SEARCH_DELAY_MS)
  }
  const clearFilters = () => {
    if (debounceRef.current) clearTimeout(debounceRef.current)
    lastNavigatedQRef.current = ''
    setSearchInput('')
    void navigate({ search: (previous) => ({ ...previous, status: undefined, q: undefined }) })
  }

  const [verdictLive, setVerdictLive] = useState(false)
  const list = useBroadcastsList({ workspaceId: workspace.id, statusGroup, q: searchTerm, verdictLive })
  const rows = list.rows
  // The phone shows no website visits: their query is left out.
  const pageStats = useBroadcastPageStats({ workspace, rows, canReadHistory, canReadWeb: false })
  useEffect(() => setVerdictLive(pageStats.verdictLive), [pageStats.verdictLive])

  const counts = list.statusCounts
  const allCount = groupCount(counts, undefined)
  const filters: { value: StatusGroup; label: string; count?: number }[] = [
    { value: 'all', label: t({ message: 'All', context: 'newsletter filter' }), count: allCount },
    { value: 'draft', label: t`Drafts`, count: groupCount(counts, BROADCAST_STATUS_GROUPS.draft) },
    {
      value: 'scheduled',
      label: t({ message: 'Scheduled', context: 'newsletter filter' }),
      count: groupCount(counts, BROADCAST_STATUS_GROUPS.scheduled)
    },
    {
      value: 'sending',
      label: t({ message: 'Sending', context: 'newsletter filter' }),
      count: groupCount(counts, BROADCAST_STATUS_GROUPS.sending)
    },
    {
      value: 'sent',
      label: t({ message: 'Sent', context: 'newsletter filter' }),
      count: groupCount(counts, BROADCAST_STATUS_GROUPS.sent)
    }
  ]
  const failedCount = groupCount(counts, BROADCAST_STATUS_GROUPS.failed) ?? 0
  if (failedCount > 0 || statusGroup === 'failed')
    filters.push({ value: 'failed', label: t({ message: 'Failed', context: 'newsletter filter' }), count: failedCount })
  const cancelledCount = groupCount(counts, BROADCAST_STATUS_GROUPS.cancelled) ?? 0
  if (cancelledCount > 0 || statusGroup === 'cancelled')
    filters.push({
      value: 'cancelled',
      label: t({ message: 'Cancelled', context: 'newsletter filter' }),
      count: cancelledCount
    })

  const workspaceEmpty = list.isSuccess && !searchTerm && (allCount ?? list.total) === 0
  const openDetail = (id: string) => void navigate({ search: (previous) => ({ ...previous, broadcast: id }) })

  const header = <h1 data-unreset className="m-0 text-title font-semibold text-ink">{t`Broadcasts`}</h1>

  if (list.isError && !list.data) {
    return (
      <div className="flex flex-col gap-3">
        {header}
        <div className="flex flex-col items-center gap-3 rounded-lg border border-line bg-surface px-4 py-8 text-center">
          <p data-unreset className="m-0 text-base font-medium text-ink">{t`Couldn't load the broadcasts`}</p>
          <button
            data-unreset
            type="button"
            onClick={() => void list.refetch()}
            className={`min-h-11 cursor-pointer rounded-md border border-line bg-surface px-4 text-base font-medium text-ink ${FOCUS_RING}`}
          >
            {t`Retry`}
          </button>
        </div>
      </div>
    )
  }

  if (workspaceEmpty) {
    return (
      <div className="flex flex-col gap-3">
        {header}
        <div className="flex flex-col items-center gap-1 rounded-lg border border-line bg-surface px-4 py-8 text-center">
          <p data-unreset className="m-0 text-base font-medium text-ink">{t`No broadcasts yet`}</p>
          <p data-unreset className="m-0 text-sm text-ink-3">{t`Send your first newsletter to a list`}</p>
        </div>
      </div>
    )
  }

  const shown = rows.length

  return (
    <div className="flex flex-col gap-3">
      {header}
      <label className="flex min-h-11 items-center gap-2 rounded-md border border-line bg-surface px-3 focus-within:ring-2 focus-within:ring-primary-500/18">
        <Search size={18} aria-hidden="true" className="shrink-0 text-ink-4" />
        <input
          data-unreset
          type="search"
          aria-label={t`Search by name`}
          placeholder={t`Search by name`}
          value={searchInput}
          onChange={(event) => handleSearchChange(event.target.value)}
          // text-touch (16px): iOS zooms into a field written smaller.
          className="min-w-0 flex-1 border-0 bg-transparent text-touch text-ink outline-none"
        />
      </label>
      {/* Bleeds into the right gutter so a chip cut by the edge says the row scrolls. */}
      <div role="group" aria-label={t`Status`} className="-mr-4 flex gap-1.5 overflow-x-auto pr-4">
        {filters.map((filter) => {
          const pressed = filter.value === statusGroup
          return (
            <button
              data-unreset
              key={filter.value}
              type="button"
              aria-pressed={pressed}
              onClick={() =>
                void navigate({
                  search: (previous) => ({ ...previous, status: filter.value === 'all' ? undefined : filter.value })
                })
              }
              className={`min-h-9 shrink-0 cursor-pointer rounded-full border px-3 text-sm font-medium whitespace-nowrap ${FOCUS_RING} ${
                pressed ? 'border-primary-300 bg-primary-100 text-primary-600' : 'border-line bg-surface text-ink-2'
              }`}
            >
              {filter.label}
              {filter.count !== undefined ? <span className="ml-1 tabular-nums opacity-70">{int(filter.count)}</span> : null}
            </button>
          )
        })}
      </div>

      {list.isLoading ? (
        <ul data-unreset data-testid="mobile-broadcasts-loading" aria-busy="true" className="m-0 flex list-none flex-col gap-2 p-0">
          {[0, 1, 2, 3].map((key) => (
            <li key={key} className="flex flex-col gap-2 rounded-lg border border-line bg-surface px-3.5 py-3">
              <span className="h-3.5 w-40 rounded-sm bg-line" />
              <span className="h-2.5 w-56 rounded-sm bg-fill" />
            </li>
          ))}
        </ul>
      ) : shown === 0 && hasActiveFilter ? (
        <div className="flex flex-col items-center gap-3 rounded-lg border border-line bg-surface px-4 py-8 text-center">
          <p data-unreset className="m-0 text-sm text-ink-3">{t`No broadcasts match`}</p>
          <button
            data-unreset
            type="button"
            onClick={clearFilters}
            className={`min-h-11 cursor-pointer rounded-md border border-line bg-surface px-4 text-base font-medium text-ink ${FOCUS_RING}`}
          >
            {t`Clear filters`}
          </button>
        </div>
      ) : (
        <ul data-unreset className="m-0 flex list-none flex-col gap-2 p-0">
          {rows.map((row) => (
            <li key={row.id}>
              <BroadcastCard broadcast={row} workspace={workspace} pageStats={pageStats} onOpen={() => openDetail(row.id)} />
            </li>
          ))}
        </ul>
      )}

      {shown > 0 ? (
        <div className="flex flex-col items-center gap-2 py-1 text-sm text-ink-3">
          <span>{t`${int(shown)} of ${plural(list.total, { one: '# broadcast', other: '# broadcasts' })}`}</span>
          {list.hasNextPage ? (
            <button
              data-unreset
              type="button"
              disabled={list.isFetchingNextPage}
              onClick={() => void list.fetchNextPage()}
              className={`min-h-11 cursor-pointer rounded-md border border-line bg-surface px-4 text-base font-medium text-ink disabled:opacity-60 ${FOCUS_RING}`}
            >
              {t`Load ${PAGE_SIZE} more`}
            </button>
          ) : null}
        </div>
      ) : null}
    </div>
  )
}

interface BroadcastCardProps {
  broadcast: Broadcast
  workspace: Workspace
  pageStats: PageStats
  onOpen: () => void
}

/** One broadcast of the list: its name and status, then where it stands in one line. */
function BroadcastCard({ broadcast, workspace, pageStats, onOpen }: BroadcastCardProps) {
  const { t } = useLingui()
  const { int, percent } = useNumberFormat()
  const dates = useBroadcastDates()
  const timezone = workspaceTimezone(workspace)
  const verdict = pageStats.verdicts.get(broadcast.id)
  const stats = pageStats.stats.get(broadcast.id)

  const meta = ((): string[] => {
    if (broadcast.status === 'draft') {
      const ago = dates.relative(broadcast.updated_at)
      return [t({ message: `Edited ${ago}`, context: 'newsletter status' })]
    }
    if (broadcast.status === 'scheduled') {
      const scheduled = scheduledInstant(broadcast.schedule, timezone)
      if (!scheduled) return []
      const iso = scheduled.instant.toISOString()
      return [`${dates.date(iso, scheduled.timezone)} ${dates.time(iso, scheduled.timezone)} ${dates.zone(iso, scheduled.timezone)}`]
    }
    if (broadcast.status === 'testing') {
      const duration = getRemainingTestTime(broadcast)
      if (duration) return [t`Test ends in ${duration}`]
    }
    const progress = pageStats.progress.get(broadcast.id)
    const enqueued = pageStats.tasks.get(broadcast.id)?.state?.send_broadcast?.enqueued_count
    if (broadcast.status === 'processed' && verdict?.kind === 'sending' && progress && enqueued) {
      const sent = int(progress.sentCount)
      const total = int(enqueued)
      return [t`${sent} of ${total} sent`]
    }
    const parts: string[] = []
    if (broadcast.started_at) parts.push(dates.date(broadcast.started_at, timezone))
    if (stats) {
      const sent = int(stats.sent)
      parts.push(t`${plural(stats.sent, { one: `${sent} recipient`, other: `${sent} recipients` })}`)
      if (stats.opensTracked > 0) {
        const rate = percent(stats.opened / stats.opensTracked)
        parts.push(t`Open rate ${rate}`)
      }
    }
    return parts
  })()

  return (
    <button
      data-unreset
      type="button"
      onClick={onOpen}
      className={`flex w-full cursor-pointer flex-col gap-1.5 rounded-lg border border-line bg-surface px-3.5 py-3 text-left ${FOCUS_RING}`}
    >
      <span className="flex w-full items-center justify-between gap-2">
        <span className="min-w-0 truncate text-base font-semibold text-ink">{broadcast.name}</span>
        <BroadcastStatusPill broadcast={broadcast} verdict={verdict} l2Failed={stats?.failed} />
      </span>
      {meta.length > 0 ? <span className="text-sm text-ink-2">{meta.join(' · ')}</span> : null}
    </button>
  )
}
