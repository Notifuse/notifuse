import type { I18n } from '@lingui/core'
import { msg, plural } from '@lingui/core/macro'
import type {
  AddToListNodeConfig,
  Automation,
  AutomationNode,
  AutomationStatus,
  DelayNodeConfig,
  EmailNodeConfig,
  ListStatusBranchNodeConfig,
  NodeStats,
  RemoveFromListNodeConfig,
  WebhookNodeConfig
} from '../../services/api/automation'
import type { PillTone } from '../../components/layout/Pill'
import { nextNodeIds } from '../../components/automations/stepIcons'
import { outputHandles } from '../../components/automations/stats/stepSplits'
import { edgeBaseLabel } from '../../components/automations/edges/edgeLabel'
import { branchKeysOfEdge, branchShare } from '../../components/automations/branchKeys'

const STATUS: Record<AutomationStatus, { label: ReturnType<typeof msg>; tone: PillTone }> = {
  live: { label: msg`Live`, tone: 'success' },
  paused: { label: msg`Paused`, tone: 'warning' },
  draft: { label: msg`Draft`, tone: 'neutral' }
}

/** An automation's status as the desktop pill names it; a status it does not know reads as a draft. */
export function automationStatusLabel(status: AutomationStatus, i18n: I18n): { label: string; tone: PillTone } {
  const known = STATUS[status] ?? STATUS.draft
  return { label: i18n._(known.label), tone: known.tone }
}

/**
 * Every node of an automation, the trigger first, in the order a journey meets them: breadth-first
 * from the root, each node once; nodes no path reaches follow in their stored order.
 */
export function stepsInOrder(automation: Pick<Automation, 'nodes' | 'root_node_id'>): AutomationNode[] {
  const nodes = automation.nodes ?? []
  const byId = new Map(nodes.map((node) => [node.id, node]))
  const seen = new Set<string>()
  const order: AutomationNode[] = []
  const queue = automation.root_node_id ? [automation.root_node_id] : []
  while (queue.length) {
    const node = byId.get(queue.shift()!)
    if (!node || seen.has(node.id)) continue
    seen.add(node.id)
    order.push(node)
    queue.push(...nextNodeIds(node))
  }
  for (const node of nodes) if (!seen.has(node.id)) order.push(node)
  const trigger = order.filter((node) => node.type === 'trigger')
  return [...trigger, ...order.filter((node) => node.type !== 'trigger')]
}

/** The host of a webhook's URL, or nothing when it does not parse. */
function hostOf(url: string | undefined): string | undefined {
  try {
    return url ? new URL(url).host || undefined : undefined
  } catch {
    return undefined
  }
}

/**
 * What a step does, in words: its description when it has one, else what its settings say (the
 * list it changes, the wait, the webhook's host); null for a step its type names well enough.
 */
export function stepTitle(node: AutomationNode, i18n: I18n, listName: (id: string) => string): string | null {
  const config = (node.config ?? {}) as Record<string, unknown>
  const description = typeof config.description === 'string' ? config.description.trim() : ''
  if (description) return description
  switch (node.type) {
    case 'email':
      return (config as Partial<EmailNodeConfig>).subject_override || null
    case 'delay': {
      const { duration, unit } = config as Partial<DelayNodeConfig>
      if (typeof duration !== 'number') return null
      if (unit === 'minutes') return i18n._(msg`Wait ${plural(duration, { one: '# minute', other: '# minutes' })}`)
      if (unit === 'hours') return i18n._(msg`Wait ${plural(duration, { one: '# hour', other: '# hours' })}`)
      if (unit === 'days') return i18n._(msg`Wait ${plural(duration, { one: '# day', other: '# days' })}`)
      return null
    }
    case 'add_to_list': {
      const list = listName((config as Partial<AddToListNodeConfig>).list_id ?? '')
      return i18n._(msg`Add to ${list}`)
    }
    case 'remove_from_list': {
      const list = listName((config as Partial<RemoveFromListNodeConfig>).list_id ?? '')
      return i18n._(msg`Remove from ${list}`)
    }
    case 'list_status_branch': {
      const list = listName((config as Partial<ListStatusBranchNodeConfig>).list_id ?? '')
      return i18n._(msg`Status in ${list}`)
    }
    case 'webhook':
      return hostOf((config as Partial<WebhookNodeConfig>).url) ?? null
    default:
      return null
  }
}

export interface StepFigures {
  text: string
  /** Journeys that ended failed on the step. */
  failed?: string
}

/** A step's figures in one line, as the mock-up writes them; undefined without its stats. */
export function stepFigures(
  node: AutomationNode,
  stats: NodeStats | undefined,
  i18n: I18n,
  format: { int: (value: number) => string; percent: (ratio: number) => string }
): StepFigures | undefined {
  if (!stats) return undefined
  const { int, percent } = format
  const rate = (count: number, tracked: number) => (tracked > 0 ? percent(count / tracked) : '—')
  const failed =
    stats.failed_journeys > 0 ? i18n._(msg`${int(stats.failed_journeys)} failed`) : undefined
  const done = (text: string): StepFigures => ({ text, failed })

  if (node.type === 'trigger') return done(i18n._(msg`${int(stats.visits)} entered`))
  if (node.type === 'email' && stats.email) {
    const email = stats.email
    const sent = int(email.sent)
    const opens = rate(email.opened, email.opens_tracked)
    const clicks = rate(email.clicked, email.clicks_tracked)
    return done(i18n._(msg`${sent} sent · Open rate ${opens} · Click rate ${clicks}`))
  }
  if (node.type === 'delay') {
    const waiting = int(stats.waiting)
    const passed = int(stats.completed)
    return done(i18n._(msg`${waiting} waiting · ${passed} passed`))
  }
  const config = node.config as Record<string, unknown> | undefined
  const splits = outputHandles(node.type, config).flatMap((handle) => {
    const label = edgeBaseLabel(i18n, node.type, handle, config)
    const share = branchShare(stats, branchKeysOfEdge(node.type, handle, config))
    return label && share ? [`${label.text} ${int(share.count)}`] : []
  })
  if (splits.length > 0) return done(splits.join(' · '))
  const reached = int(stats.visits)
  const completed = int(stats.completed)
  return done(i18n._(msg`${reached} reached · ${completed} completed`))
}
