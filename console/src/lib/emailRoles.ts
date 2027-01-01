import type { EmailProviderKind, Integration, Workspace } from '../services/api/types'

export type EmailRole = 'marketing' | 'transactional'

/** Notifuse no longer sends through them: their integrations stay listed, and nothing leaves by them. */
export const retiredEmailProviders = ['sparkpost', 'mailjet'] as const satisfies readonly EmailProviderKind[]
export type RetiredEmailProviderKind = (typeof retiredEmailProviders)[number]
export const isRetiredEmailProvider = (kind: EmailProviderKind | undefined): kind is RetiredEmailProviderKind =>
  (retiredEmailProviders as readonly (EmailProviderKind | undefined)[]).includes(kind)

/** The integrations of a role as its settings name them: the main one, then its backups in order. */
export function roleChainIds(workspace: Pick<Workspace, 'settings'> | null | undefined, role: EmailRole): { primary?: string; fallbacks: string[] } {
  const settings = workspace?.settings
  return role === 'marketing'
    ? { primary: settings?.marketing_email_provider_id || undefined, fallbacks: settings?.marketing_fallback_ids ?? [] }
    : { primary: settings?.transactional_email_provider_id || undefined, fallbacks: settings?.transactional_fallback_ids ?? [] }
}

const sends = (integration: Integration | undefined) =>
  integration?.type === 'email' &&
  !!integration.email_provider?.kind &&
  !isRetiredEmailProvider(integration.email_provider.kind) &&
  !integration.sending?.disabled

/** Whether a role has an integration in use, as the server checks before it schedules a broadcast. */
export function hasRoleProvider(workspace: Pick<Workspace, 'settings' | 'integrations'> | null | undefined, role: EmailRole): boolean {
  const { primary, fallbacks } = roleChainIds(workspace, role)
  if (!primary) return false
  return [primary, ...fallbacks].some((id) => sends(workspace?.integrations?.find((i) => i.id === id)))
}
