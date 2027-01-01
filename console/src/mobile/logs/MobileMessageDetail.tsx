import { useQuery } from '@tanstack/react-query'
import { useLingui } from '@lingui/react/macro'
import type { MessageHistory } from '../../services/api/messages_history'
import type { Workspace } from '../../services/api/types'
import type { UserPermissions } from '../../services/api/workspace'
import { listMessages } from '../readApi'
import dayjs from '../../lib/dayjs'
import { Pill } from '../../components/layout/Pill'
import { MESSAGE_ORIGIN_LABELS } from '../../components/logs/labels'
import { ERASED_EMAIL, messageOrigin } from '../../components/logs/messageProvider'
import { useNotSentReason } from '../../components/logs/useNotSentReason'
import { CARD, MobileBack, MobileSectionTitle, MobileStateCard } from '../ui'
import { messageStatusLabel } from './messageStatusLabel'
import { useSenderNames } from './useSenderNames'

export interface MobileMessageDetailProps {
  workspace: Workspace
  permissions?: UserPermissions | null
  messageId: string
  onBack: () => void
}

/**
 * One message on a phone, read only: its status, recipient, the provider's error, its events and the
 * provider that sent it. The template and the content sent are for a computer.
 */
export function MobileMessageDetail({ workspace, permissions, messageId, onBack }: MobileMessageDetailProps) {
  const { t, i18n } = useLingui()
  const ws = workspace.id
  const senderName = useSenderNames(ws, permissions)
  const notSentReason = useNotSentReason(workspace)
  // Under the desktop detail's key.
  const messageQuery = useQuery({
    queryKey: ['logs', 'message', ws, messageId],
    queryFn: async () => (await listMessages(ws, { id: messageId, limit: 1 })).messages[0] ?? null
  })
  const back = <MobileBack label={t`Messages`} onBack={onBack} />

  if (messageQuery.isLoading) {
    return (
      <div className="flex flex-col gap-3">
        {back}
        <div data-testid="mobile-message-loading" aria-busy="true" className="flex flex-col gap-2">
          <span className="h-5 w-48 rounded-sm bg-line" />
          <span className="h-3 w-60 rounded-sm bg-fill" />
        </div>
      </div>
    )
  }
  const message = messageQuery.data
  if (messageQuery.isError || !message) {
    const notFound = !messageQuery.isError
    return (
      <div className="flex flex-col gap-3">
        {back}
        <MobileStateCard
          title={notFound ? t`Message not found` : t`Couldn't load this message`}
          action={
            notFound
              ? { label: t`Back to messages`, onClick: onBack }
              : { label: t`Retry`, onClick: () => void messageQuery.refetch() }
          }
        />
      </div>
    )
  }

  const origin = messageOrigin(message)
  const originLabel = i18n._(MESSAGE_ORIGIN_LABELS[origin])
  const status = messageStatusLabel(message, i18n)
  const recipient = message.contact_email === ERASED_EMAIL ? t`Erased contact` : message.contact_email
  const reason = notSentReason(message) ?? (message.bounced_at ? message.status_info : undefined)
  const quiet = message.status === 'skipped' || message.status === 'cancelled'

  return (
    <div className="flex flex-col gap-3">
      {back}
      <div className="flex flex-col gap-1">
        <div className="flex items-start justify-between gap-2">
          <h1 data-unreset className="m-0 min-w-0 text-title font-semibold break-words text-ink">
            {senderName(message) ?? originLabel}
          </h1>
          <Pill tone={status.tone}>{status.label}</Pill>
        </div>
        <span className="text-sm break-words text-ink-2">{t`To ${recipient} · ${originLabel}`}</span>
      </div>
      {reason ? (
        <p
          data-unreset
          className={`m-0 rounded-lg px-3.5 py-3 text-sm break-words ${
            quiet ? 'bg-info-bg text-info-fg' : 'bg-danger-bg text-danger-fg'
          }`}
        >
          {reason}
        </p>
      ) : null}
      <section aria-labelledby="mobile-message-history" className={CARD}>
        <MobileSectionTitle id="mobile-message-history">{t`History`}</MobileSectionTitle>
        <Events message={message} timezone={workspace.settings?.timezone} />
      </section>
      <Details message={message} workspace={workspace} />
    </div>
  )
}

// Whole class names: Tailwind only generates the classes it finds written out.
const DOT = {
  neutral: 'bg-ink-4',
  danger: 'bg-danger-fg',
  success: 'bg-success-fg',
  warning: 'bg-warning-fg',
  info: 'bg-info-fg',
  primary: 'bg-primary'
} as const

/** The message's events, the oldest first, as the desktop detail orders them. */
function Events({ message, timezone }: { message: MessageHistory; timezone?: string }) {
  const { t } = useLingui()
  const candidates: { key: string; at?: string; title: string; tone: keyof typeof DOT }[] = [
    { key: 'created', at: message.created_at, title: t`Created`, tone: 'neutral' },
    { key: 'sent', at: message.failed_at ? undefined : message.sent_at, title: t`Sent`, tone: 'neutral' },
    { key: 'failed', at: message.failed_at, title: t`Failed`, tone: 'danger' },
    { key: 'delivered', at: message.delivered_at, title: t`Delivered`, tone: 'success' },
    { key: 'bounced', at: message.bounced_at, title: t`Bounced`, tone: 'warning' },
    { key: 'complained', at: message.complained_at, title: t`Marked as spam`, tone: 'danger' },
    { key: 'opened', at: message.opened_at, title: t`Opened`, tone: 'info' },
    { key: 'clicked', at: message.clicked_at, title: t`Clicked`, tone: 'primary' },
    { key: 'unsubscribed', at: message.unsubscribed_at, title: t`Unsubscribed`, tone: 'warning' }
  ]
  const events = candidates
    .map((event, order) => ({ ...event, order }))
    .filter((event): event is typeof event & { at: string } => Boolean(event.at))
    .sort((a, b) => new Date(a.at).getTime() - new Date(b.at).getTime() || a.order - b.order)
  const zoned = (value: string) => (timezone ? dayjs(value).tz(timezone) : dayjs(value))
  const createdDay = zoned(message.created_at)

  return (
    <ol data-unreset aria-label={t`Events`} className="m-0 flex list-none flex-col gap-2.5 p-0">
      {events.map((event) => {
        const time = zoned(event.at)
        return (
          <li key={event.key} className="flex items-center gap-2.5">
            <span aria-hidden="true" className={`size-2 shrink-0 rounded-full ${DOT[event.tone]}`} />
            <span className="min-w-0 flex-1 text-sm text-ink">{event.title}</span>
            <span className="shrink-0 text-xs text-ink-3 tabular-nums">
              {time.isSame(createdDay, 'day') ? time.format('HH:mm:ss') : time.format('D MMM, HH:mm:ss')}
            </span>
          </li>
        )
      })}
    </ol>
  )
}

/**
 * The provider the message names, else the one it most likely went through: a notification through the transactional one,
 * a newsletter or an automation through the marketing one. A message of no origin does not say.
 */
function providerName(workspace: Workspace, message: MessageHistory): string | undefined {
  const named = workspace.integrations?.find((integration) => integration.id === message.integration_id)
  if (named) return named.name
  const origin = messageOrigin(message)
  if (origin === 'other' || message.channel !== 'email') return undefined
  const id =
    origin === 'transactional'
      ? workspace.settings?.transactional_email_provider_id
      : workspace.settings?.marketing_email_provider_id
  return workspace.integrations?.find((integration) => integration.id === id)?.name
}

function Details({ message, workspace }: { message: MessageHistory; workspace: Workspace }) {
  const { t } = useLingui()
  const provider = providerName(workspace, message)
  const rows: { label: string; value: string }[] = []
  if (provider) rows.push({ label: t`Provider`, value: provider })
  rows.push({ label: t`ID`, value: message.id })
  if (message.external_id) rows.push({ label: t`External ID`, value: message.external_id })
  return (
    <section aria-labelledby="mobile-message-details" className={CARD}>
      <MobileSectionTitle id="mobile-message-details">{t`Details`}</MobileSectionTitle>
      <dl data-unreset className="m-0 flex flex-col">
        {rows.map((row) => (
          <div key={row.label} className="flex items-baseline justify-between gap-3 border-t border-line py-2 first:border-t-0">
            <dt className="shrink-0 text-sm text-ink-3">{row.label}</dt>
            <dd className="m-0 min-w-0 text-right text-sm break-all text-ink">{row.value}</dd>
          </div>
        ))}
      </dl>
    </section>
  )
}
