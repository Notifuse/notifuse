import type { ReactNode } from 'react'
import type { Dayjs } from 'dayjs'
import { useLingui } from '@lingui/react/macro'
import { plural } from '@lingui/core/macro'
import dayjs from '../../../lib/dayjs'
import { templateUnsubscribeCheck } from '../../../lib/unsubscribeLink'
import type { Template } from '../../../services/api/template'
import type { ComposeEstimate } from '../useAudienceEstimates'
import { useBroadcastDates } from '../useBroadcastDates'
import { VARIANT_LETTERS, type ComposeValues } from './composeValues'
import { useIssueText } from './useIssueText'
import { feedIssues, type DraftIssue } from './validateDraft'

// Issues the summary already words on lines of their own: the data feeds get one line each.
const COVERED: DraftIssue['code'][] = [
  'list_missing',
  'variant_no_template',
  'sender_gone',
  'feed_url_missing',
  'feed_url_invalid',
  'feed_header_incomplete'
]

export type CheckLevel = 'ok' | 'warning' | 'error'

/** What the lines of the summary are worded from. */
export interface CheckTextInput {
  values: ComposeValues
  listName?: string
  segmentNames: string[]
  workspaceId: string
}

export type SummaryCheck =
  | { key: 'audience'; level: CheckLevel; count?: number }
  | { key: 'content'; level: CheckLevel }
  | {
      key: 'when'
      level: CheckLevel
      at?: { iso: string; timezone: string }
      missingDate?: boolean
    }
  | { key: `unsubscribe-${string}`; level: 'warning'; variant: string; languages: string[] }
  | { key: 'provider' | 'transactional-provider'; level: 'error' }
  | { key: `sender-${string}`; level: 'error'; variant: string; senderId: string }
  | { key: 'issue' | `feed-${string}`; level: 'error'; issue: DraftIssue }
  | { key: 'untracked'; level: 'ok' }

export interface SummaryInput {
  values: ComposeValues
  estimate: ComposeEstimate
  templates: Record<string, Template | undefined>
  hasMarketingProvider: boolean
  /** The confirmations of the lists are sent by it: the server asks for both. */
  hasTransactionalProvider: boolean
  senderIds: string[]
  /** The first reason validateDraft gives, or null. */
  issue: DraftIssue | null
  /** A scheduled broadcast shows its booking, never checked against now. */
  booked: boolean
  now?: Dayjs
}

/** The checks of the send summary, in their order. An error blocks the send; a warning does not. */
export function summaryChecks({
  values,
  estimate,
  templates,
  hasMarketingProvider,
  hasTransactionalProvider,
  senderIds,
  issue,
  booked,
  now = dayjs()
}: SummaryInput): SummaryCheck[] {
  const checks: SummaryCheck[] = []
  const variants = values.abEnabled ? values.variants : values.variants.slice(0, 1)
  const letter = (index: number) => VARIANT_LETTERS[index] ?? String(index + 1)

  checks.push({
    key: 'audience',
    level: !values.list ? 'error' : estimate.count === 0 ? 'warning' : 'ok',
    count: estimate.available ? estimate.count : undefined
  })
  checks.push({ key: 'content', level: variants.some((v) => !v.template_id) ? 'error' : 'ok' })

  if (values.sendChoice === 'schedule' && !booked) {
    const at = values.scheduledDate
      ? dayjs.tz(`${values.scheduledDate} ${values.scheduledTime}`, 'YYYY-MM-DD HH:mm', values.timezone)
      : null
    checks.push(
      at
        ? {
            key: 'when',
            level: at.isBefore(now) ? 'error' : 'ok',
            at: { iso: at.toISOString(), timezone: values.timezone }
          }
        : { key: 'when', level: 'error', missingDate: true }
    )
  } else if (!booked) {
    checks.push({ key: 'when', level: 'ok' })
  }

  variants.forEach((variant, index) => {
    const template = variant.template_id ? templates[variant.template_id] : undefined
    if (!template) return
    const languages = templateUnsubscribeCheck(template)
    if (languages.length)
      checks.push({
        key: `unsubscribe-${index}`,
        level: 'warning',
        variant: letter(index),
        languages
      })
  })

  if (!hasMarketingProvider) checks.push({ key: 'provider', level: 'error' })
  if (!hasTransactionalProvider) checks.push({ key: 'transactional-provider', level: 'error' })

  variants.forEach((variant, index) => {
    // The sender of the variant, or those of its template and its translations, which the server refuses alike.
    const template = variant.template_id ? templates[variant.template_id] : undefined
    const used = variant.sender_id
      ? [variant.sender_id]
      : [template?.email, ...Object.values(template?.translations ?? {}).map((translation) => translation.email)].map((email) => email?.sender_id)
    const senderId = used.find((id) => id && !senderIds.includes(id))
    if (senderId) {
      checks.push({
        key: `sender-${index}`,
        level: 'error',
        variant: letter(index),
        senderId
      })
    }
  })

  if (issue && !COVERED.includes(issue.code)) checks.push({ key: 'issue', level: 'error', issue })
  // Every data feed in trouble, not only the first one validateDraft stops at.
  for (const feed of feedIssues(values)) {
    if ('feed' in feed) checks.push({ key: `feed-${feed.feed}`, level: 'error', issue: feed })
  }
  if (values.noTracking) checks.push({ key: 'untracked', level: 'ok' })
  return checks
}

export const errorCount = (checks: SummaryCheck[]) =>
  checks.filter((c) => c.level === 'error').length

/** The words of each check. */
export function useCheckText({ values, listName, segmentNames, workspaceId }: CheckTextInput) {
  const { t, i18n } = useLingui()
  const dates = useBroadcastDates()
  const issueText = useIssueText()
  // The issue words follow "Incomplete:" in the bar; a line of the summary starts with a capital.
  const sentence = (text: string) => text.charAt(0).toLocaleUpperCase(i18n.locale) + text.slice(1)
  return (check: SummaryCheck): ReactNode => {
    switch (check.key) {
      case 'audience': {
        if (!values.list) return t`No list chosen`
        const list = listName ?? values.list
        const who = segmentNames.length ? `${list}, ${segmentNames.join(', ')}` : list
        if (check.count === undefined) return who
        const count = check.count
        return `${who} · ≈ ${t`${plural(count, { one: '# recipient', other: '# recipients' })}`}`
      }
      case 'content': {
        if (!values.abEnabled)
          return values.variants[0]?.template_id ? t`1 template` : t`No template chosen`
        const n = values.variants.length
        const p = values.samplePercentage
        if (values.autoSendWinner && !values.noTracking && values.testDurationHours) {
          const h = values.testDurationHours
          return t`${n} variants, test on ${p} % for ${h} h`
        }
        return t`${n} variants, test on ${p} %`
      }
      case 'when': {
        if (check.missingDate) return t`Choose a date to schedule`
        if (!check.at) return t({ message: 'Now', context: 'send' })
        const weekday = dates.weekday(check.at.iso, check.at.timezone)
        const time = dates.time(check.at.iso, check.at.timezone)
        const zone = dates.zone(check.at.iso, check.at.timezone)
        return check.level === 'error'
          ? t`${weekday} at ${time} ${zone} is past`
          : t`${weekday} at ${time} ${zone}`
      }
      case 'provider':
      case 'transactional-provider':
        return (
          <>
            {check.key === 'provider' ? t`No marketing email provider` : t`No transactional email provider`}{' '}
            <a
              href={`/console/workspace/${workspaceId}/settings/email-sending`}
            >{t`Configure provider`}</a>
          </>
        )
      case 'issue':
        return sentence(issueText(check.issue))
      case 'untracked':
        return t`Opens and clicks not tracked`
      default: {
        if ('issue' in check) return sentence(issueText(check.issue))
        if ('languages' in check) {
          const languages = check.languages
            .map((l) => (l === 'default' ? t`default` : l))
            .join(', ')
          const variant = check.variant
          return values.abEnabled
            ? t`Variant ${variant} has no unsubscribe link (${languages})`
            : t`The template has no unsubscribe link (${languages})`
        }
        if ('senderId' in check) {
          const variant = check.variant
          const senderId = check.senderId
          return values.abEnabled
            ? t`Variant ${variant}: sender ${senderId} no longer exists. Choose another one.`
            : t`Sender ${senderId} no longer exists. Choose another one.`
        }
        return null
      }
    }
  }
}
