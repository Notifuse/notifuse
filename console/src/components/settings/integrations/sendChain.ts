import type { Integration, Workspace } from '../../../services/api/types'
import { isRetiredEmailProvider, roleChainIds, type EmailRole } from '../../../lib/emailRoles'
import type { EmailIntegration } from './EmailProviderCard'

/** The server keeps at most this many backups behind the main provider. */
export const MAX_BACKUPS = 3

export const isEmailIntegration = (integration: Integration): integration is EmailIntegration =>
  integration.type === 'email' && Boolean(integration.email_provider)

const emails = (integration: EmailIntegration) =>
  (integration.email_provider.senders ?? []).map((sender) => sender.email.trim().toLowerCase())

/** The sender addresses of the main provider that a backup does not have: the server refuses it then. */
export function missingSenders(main: EmailIntegration, backup: EmailIntegration): string[] {
  const known = emails(backup)
  return emails(main).filter((email) => !known.includes(email))
}

/** The providers of a role in their order, without the ones deleted since. */
export function roleChain(workspace: Workspace, role: EmailRole): EmailIntegration[] {
  const { primary, fallbacks } = roleChainIds(workspace, role)
  return [primary, ...fallbacks].flatMap((id) => {
    const integration = workspace.integrations?.find((candidate) => candidate.id === id)
    return integration && isEmailIntegration(integration) ? [integration] : []
  })
}

/** The providers a role can use. */
export const usableIntegrations = (workspace: Workspace): EmailIntegration[] =>
  (workspace.integrations ?? [])
    .filter(isEmailIntegration)
    .filter((integration) => !isRetiredEmailProvider(integration.email_provider.kind))

/** The settings that hold the providers of a role, in their order. */
export function chainSettings(role: EmailRole, ids: string[]): Partial<Workspace['settings']> {
  const [primary, ...fallbacks] = ids
  return role === 'marketing'
    ? { marketing_email_provider_id: primary, marketing_fallback_ids: fallbacks }
    : { transactional_email_provider_id: primary, transactional_fallback_ids: fallbacks }
}
