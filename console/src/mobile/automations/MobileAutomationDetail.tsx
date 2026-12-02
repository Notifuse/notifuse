import { useLingui } from '@lingui/react/macro'
import type { Automation, JourneyCounts } from '../../services/api/automation'
import type { AutomationsSearch } from '../../router'
import { Pill } from '../../components/layout/Pill'
import { useNumberFormat } from '../../components/layout/format'
import { NODE_TYPES } from '../../components/automations/nodeTypes'
import { useNodeStats } from '../../components/automations/useNodeStats'
import { periodFromParam, type StatsPeriodParam } from '../../components/automations/stats/periodParam'
import { CARD, MobileBack, MobileChips } from '../ui'
import { automationStatusLabel, stepFigures, stepsInOrder, stepTitle } from './automationSteps'
import { TriggerLine } from './TriggerLine'
import type { TriggerNames } from '../../components/automations/describeTrigger'

type PeriodChip = '7d' | '30d' | 'all'

export interface MobileAutomationDetailProps {
  automation: Automation
  counts?: JourneyCounts
  timezone: string
  names: TriggerNames
  period?: StatsPeriodParam
  onPeriod: (period: AutomationsSearch['period']) => void
  onBack: () => void
}

/**
 * An automation on a phone, read only: its steps as a vertical list in the order a journey meets them,
 * each with its figures over the editor's period. The canvas and the editor are for a computer.
 */
export function MobileAutomationDetail({ automation, counts, timezone, names, period, onPeriod, onBack }: MobileAutomationDetailProps) {
  const { t, i18n } = useLingui()
  const { int, percent } = useNumberFormat()
  const status = automationStatusLabel(automation.status, i18n)
  // As the editor: a saved automation some contact entered has figures; a draft nobody entered has none.
  const available = automation.status !== 'draft' || (counts?.total ?? 0) > 0
  const nodeStats = useNodeStats({
    workspaceId: automation.workspace_id,
    automationId: automation.id,
    timezone,
    period: periodFromParam(period),
    available,
    watched: true,
    live: automation.status === 'live'
  })
  const steps = stepsInOrder(automation)
  const listName = (id: string) => names.lists?.find((list) => list.id === id)?.name ?? id

  const periodLabels: Record<PeriodChip, string> = { '7d': t`7 days`, '30d': t`30 days`, all: t`All time` }
  const chip: PeriodChip = period ?? '30d'

  return (
    <div className="flex flex-col gap-3">
      <MobileBack label={t`Automations`} onBack={onBack} />
      <div className="flex items-start justify-between gap-2">
        <h1 data-unreset className="m-0 min-w-0 text-title font-semibold break-words text-ink">
          {automation.name}
        </h1>
        <Pill tone={status.tone} pulse={automation.status === 'live'}>
          {status.label}
        </Pill>
      </div>
      <MobileChips
        label={t`Period`}
        options={(['7d', '30d', 'all'] as const).map((value) => ({ value, label: periodLabels[value] }))}
        value={chip}
        onChange={(value) => onPeriod(value === '30d' ? undefined : value)}
      />
      <ol data-unreset aria-label={t`Steps`} className={`m-0 list-none p-0 ${CARD}`}>
        {steps.map((node, index) => {
          const meta = NODE_TYPES[node.type]
          const Icon = meta?.icon
          const kind = meta ? i18n._(meta.label) : node.type
          const title = node.type === 'trigger' ? null : stepTitle(node, i18n, listName)
          const figures = stepFigures(node, nodeStats.data?.nodes?.[node.id], i18n, { int, percent })
          const last = index === steps.length - 1
          return (
            <li key={node.id} className="flex gap-3">
              <span className="flex flex-col items-center">
                <span
                  aria-hidden="true"
                  className={`grid size-8 shrink-0 place-items-center rounded-full ${meta?.chip ?? 'bg-neutral-bg text-neutral-fg'}`}
                >
                  {Icon ? <Icon size={16} /> : index + 1}
                </span>
                {last ? null : <span aria-hidden="true" className="w-px flex-1 bg-line" />}
              </span>
              <span className={`flex min-w-0 flex-1 flex-col gap-0.5 ${last ? '' : 'pb-4'}`}>
                <span className="text-sm font-medium break-words text-ink">
                  {node.type === 'trigger' ? <TriggerLine trigger={automation.trigger} names={names} /> : (title ?? kind)}
                </span>
                <span data-step-kind className="text-xs text-ink-3">
                  {kind}
                </span>
                {figures ? (
                  <span className="text-sm text-ink-2 tabular-nums">
                    {figures.text}
                    {figures.failed ? <span className="text-danger-fg"> · {figures.failed}</span> : null}
                  </span>
                ) : null}
              </span>
            </li>
          )
        })}
      </ol>
      <p data-unreset className="m-0 text-center text-sm text-ink-3">
        {t`The canvas and the editor are on a computer.`}
      </p>
    </div>
  )
}
