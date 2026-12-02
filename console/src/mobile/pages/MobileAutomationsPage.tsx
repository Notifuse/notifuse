import { useQuery } from '@tanstack/react-query'
import { useNavigate, useParams, useSearch } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import { plural } from '@lingui/core/macro'
import { useAuth, useWorkspacePermissions } from '../../contexts/AuthContext'
import type { Automation, JourneyCounts } from '../../services/api/automation'
import type { AutomationsSearch, AutomationStatusFilter } from '../../router'
import { listAutomations, listSegments } from '../readApi'
import { Pill } from '../../components/layout/Pill'
import { useNumberFormat } from '../../components/layout/format'
import { useListsQuery } from '../../components/contacts/useContactsLookups'
import type { TriggerNames } from '../../components/automations/describeTrigger'
import { useConsoleMode } from '../consoleMode'
import { MobileDesktopOnly } from '../MobileDesktopOnly'
import { MobileAutomationDetail } from '../automations/MobileAutomationDetail'
import { TriggerLine } from '../automations/TriggerLine'
import { automationStatusLabel, stepsInOrder } from '../automations/automationSteps'
import { FOCUS_RING, MobileChips, MobilePermissionsLoading, MobileSkeletonList, MobileStateCard, MobileTitle } from '../ui'

const ROUTE = '/console/workspace/$workspaceId/automations'

type StatusChip = 'all' | AutomationStatusFilter

/**
 * The automations on a phone: the list with the desktop's status filter, and the steps of the one in
 * `?automation=`. Building one (`?automation=new`) and editing are for a computer.
 */
export function MobileAutomationsPage() {
  const { t } = useLingui()
  const { workspaceId } = useParams({ from: ROUTE })
  const search = useSearch({ from: ROUTE }) as AutomationsSearch
  const navigate = useNavigate({ from: ROUTE })
  const { preferFull } = useConsoleMode()
  const { workspaces } = useAuth()
  const { permissions, loading: permissionsLoading } = useWorkspacePermissions(workspaceId)
  const workspace = workspaces.find((candidate) => candidate.id === workspaceId)
  const canRead = Boolean(permissions?.automations?.read)

  // Under the desktop page's keys.
  const list = useQuery({
    queryKey: ['automations', workspaceId],
    queryFn: () => listAutomations({ workspace_id: workspaceId, with_journey_counts: true }),
    enabled: canRead && search.automation !== 'new',
    staleTime: 30_000
  })
  const lists = useListsQuery(workspaceId, canRead && Boolean(permissions?.lists?.read))
  const segments = useQuery({
    queryKey: ['segments', workspaceId],
    queryFn: () => listSegments({ workspace_id: workspaceId }),
    enabled: canRead && Boolean(permissions?.segments?.read)
  })
  const names: TriggerNames = { lists: lists.data?.lists, segments: segments.data?.segments }

  if (search.automation === 'new') return <MobileDesktopOnly onFullConsole={preferFull} />
  if (!workspace) return null
  if (permissionsLoading) return <MobilePermissionsLoading title={t`Automations`} />
  if (!canRead) {
    return (
      <div className="flex flex-col gap-3">
        <MobileTitle>{t`Automations`}</MobileTitle>
        <MobileStateCard title={t`You don't have access to automations`} />
      </div>
    )
  }

  const back = () =>
    void navigate({ search: (previous) => ({ ...previous, automation: undefined, stats: undefined, period: undefined }) })

  if (search.automation) {
    const automation = list.data?.automations?.find((candidate) => candidate.id === search.automation)
    if (automation) {
      return (
        <MobileAutomationDetail
          key={automation.id}
          automation={automation}
          counts={list.data?.journey_counts?.[automation.id]}
          timezone={workspace.settings?.timezone || 'UTC'}
          names={names}
          period={search.period}
          onPeriod={(period) => void navigate({ search: (previous) => ({ ...previous, period }) })}
          onBack={back}
        />
      )
    }
    if (list.isLoading) return <MobileSkeletonList testId="mobile-automation-loading" rows={3} />
    if (list.isError && !list.data) {
      return (
        <MobileStateCard
          title={t`Couldn't load this automation`}
          action={{ label: t`Retry`, onClick: () => void list.refetch() }}
        />
      )
    }
    return (
      <MobileStateCard title={t`Automation not found`} action={{ label: t`Back to automations`, onClick: back }} />
    )
  }

  const all = list.data?.automations ?? []
  const status: StatusChip = search.status ?? 'all'
  const shown = status === 'all' ? all : all.filter((automation) => automation.status === status)
  const counts = list.data?.journey_counts
  const countOf = (value: AutomationStatusFilter) => all.filter((automation) => automation.status === value).length
  const chips = (
    <StatusChips
      value={status}
      total={all.length}
      countOf={countOf}
      ready={list.isSuccess}
      onChange={(value) => void navigate({ search: (previous) => ({ ...previous, status: value === 'all' ? undefined : value }) })}
    />
  )

  const content = (() => {
    if (list.isLoading) return <MobileSkeletonList testId="mobile-automations-loading" />
    if (list.isError && !list.data) {
      return (
        <MobileStateCard
          title={t`Couldn't load the automations`}
          action={{ label: t`Retry`, onClick: () => void list.refetch() }}
        />
      )
    }
    if (all.length === 0) {
      return <MobileStateCard title={t`No automations yet`} detail={t`Automations are built on a computer`} />
    }
    if (shown.length === 0) {
      return (
        <MobileStateCard
          title={t`No automations match`}
          action={{
            label: t`Show all`,
            onClick: () => void navigate({ search: (previous) => ({ ...previous, status: undefined }) })
          }}
        />
      )
    }
    return (
      <ul data-unreset className="m-0 flex list-none flex-col gap-2 p-0">
        {shown.map((automation) => (
          <li key={automation.id}>
            <AutomationCard
              automation={automation}
              counts={counts?.[automation.id]}
              names={names}
              onOpen={() => void navigate({ search: (previous) => ({ ...previous, automation: automation.id }) })}
            />
          </li>
        ))}
      </ul>
    )
  })()

  return (
    <div className="flex flex-col gap-3">
      <MobileTitle>{t`Automations`}</MobileTitle>
      {chips}
      {content}
    </div>
  )
}

interface StatusChipsProps {
  value: StatusChip
  total: number
  countOf: (status: AutomationStatusFilter) => number
  ready: boolean
  onChange: (value: StatusChip) => void
}

function StatusChips({ value, total, countOf, ready, onChange }: StatusChipsProps) {
  const { t } = useLingui()
  const { int } = useNumberFormat()
  const count = (n: number) => (ready ? int(n) : undefined)
  return (
    <MobileChips
      label={t`Status`}
      options={[
        { value: 'all', label: t`All`, count: count(total) },
        { value: 'live', label: t`Live`, count: count(countOf('live')) },
        { value: 'paused', label: t`Paused`, count: count(countOf('paused')) },
        { value: 'draft', label: t`Drafts`, count: count(countOf('draft')) }
      ]}
      value={value}
      onChange={onChange}
    />
  )
}

interface AutomationCardProps {
  automation: Automation
  counts?: JourneyCounts
  names: TriggerNames
  onOpen: () => void
}

/** One automation: its name and status, what starts it, then its journeys in progress and its steps. */
function AutomationCard({ automation, counts, names, onOpen }: AutomationCardProps) {
  const { t, i18n } = useLingui()
  const { int } = useNumberFormat()
  const status = automationStatusLabel(automation.status, i18n)
  const steps = stepsInOrder(automation).filter((node) => node.type !== 'trigger').length
  const stepsText = plural(steps, { one: '# step', other: '# steps' })
  const started = automation.status !== 'draft' || (counts?.total ?? 0) > 0
  const active = int(counts?.active ?? 0)
  const meta = started ? t`${active} in progress · ${stepsText}` : t`Never started`
  return (
    <button
      data-unreset
      type="button"
      onClick={onOpen}
      className={`flex w-full cursor-pointer flex-col gap-1 rounded-lg border border-line bg-surface px-3.5 py-3 text-left ${FOCUS_RING}`}
    >
      <span className="flex w-full items-center justify-between gap-2">
        <span className="min-w-0 truncate text-base font-semibold text-ink">{automation.name}</span>
        <Pill tone={status.tone} pulse={automation.status === 'live'}>
          {status.label}
        </Pill>
      </span>
      <span className="text-sm break-words text-ink-2">
        <TriggerLine trigger={automation.trigger} names={names} />
      </span>
      <span className="text-sm text-ink-3">{meta}</span>
    </button>
  )
}
