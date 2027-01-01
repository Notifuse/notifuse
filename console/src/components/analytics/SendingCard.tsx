import { Link } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import { TriangleAlert } from 'lucide-react'
import { Panel } from '../layout'
import { emailProviders } from '../integrations/EmailProviders'
import type { Integration, Workspace } from '../../services/api/workspace'
import { isRetiredEmailProvider } from '../../lib/emailRoles'

interface SendingCardProps {
  workspace: Workspace
  /** Shows the « Configure » link to the integrations settings. */
  canConfigure: boolean
}

interface ProviderUse {
  key: string
  label: string
  providerId?: string
}

/** The provider and default sender of each kind of email, as the workspace settings choose them. */
export function SendingCard({ workspace, canConfigure }: SendingCardProps) {
  const { t } = useLingui()
  const uses: ProviderUse[] = [
    {
      key: 'marketing',
      label: t`Marketing`,
      providerId: workspace.settings?.marketing_email_provider_id
    },
    {
      key: 'transactional',
      label: t`Transactional`,
      providerId: workspace.settings?.transactional_email_provider_id
    }
  ]

  const provider = (id?: string): Integration | undefined =>
    id
      ? workspace.integrations?.find(
          (integration) => integration.id === id && !isRetiredEmailProvider(integration.email_provider?.kind)
        )
      : undefined

  const configure = (
    <Link
      to="/console/workspace/$workspaceId/settings/$section"
      params={{
        workspaceId: workspace.id,
        section: 'email-sending'
      }}
    >
      {t`Configure`}
    </Link>
  )
  // Neither kind of email has a provider: nothing can go out, which the rows alone do not say.
  const nothingSends = uses.every((use) => !provider(use.providerId))

  return (
    <Panel title={t({ message: 'Sending', context: 'section' })}>
      <div className="flex flex-col gap-3">
        {nothingSends ? (
          <div className="flex items-start gap-2 rounded-md bg-warning-bg px-2.5 py-2 text-sm text-warning-fg">
            <TriangleAlert size={14} aria-hidden="true" className="mt-0.5 shrink-0" />
            <span>
              {t`Nothing can be sent until an email provider is chosen for marketing or transactional emails.`}
              {canConfigure ? <> {configure}</> : null}
            </span>
          </div>
        ) : null}
        {uses.map((use) => {
          const integration = provider(use.providerId)
          const kind = integration?.email_provider?.kind
          const senders = integration?.email_provider?.senders ?? []
          const sender = senders.find((candidate) => candidate.is_default) ?? senders[0]
          return (
            <div key={use.key} className="grid grid-cols-[110px_minmax(0,1fr)] items-baseline gap-3 text-sm">
              <span className="text-ink-3">{use.label}</span>
              {integration ? (
                <div className="min-w-0">
                  <div className="truncate font-medium text-ink">
                    {emailProviders.find((info) => info.kind === kind)?.name ?? integration.name}
                  </div>
                  {sender ? <div className="truncate text-xs text-ink-3">{sender.email}</div> : null}
                </div>
              ) : (
                <div className="flex items-baseline gap-2">
                  <span className="text-ink-3">{t`Not configured`}</span>
                  {/* Said once, in the warning, when neither use has a provider. */}
                  {canConfigure && !nothingSends ? configure : null}
                </div>
              )}
            </div>
          )
        })}
      </div>
    </Panel>
  )
}
