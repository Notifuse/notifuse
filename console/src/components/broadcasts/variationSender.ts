import type { Broadcast, BroadcastVariation } from '../../services/api/broadcast'
import type { Sender, Workspace } from '../../services/api/types'

// A broadcast always sends through the workspace's marketing email integration, whatever the
// category of its templates, so a variation's sender is one of that integration's.
export function getMarketingSenders(workspace?: Workspace | null): Sender[] {
  const id = workspace?.settings?.marketing_email_provider_id
  if (!id) return []
  return workspace?.integrations?.find((i) => i.id === id)?.email_provider?.senders ?? []
}

export interface ResolvedVariationSender {
  // The sender the variation leaves from, when it is one of the integration's.
  sender?: Sender
  // The variation chooses its own sender rather than the template's.
  chosen: boolean
  // The sender, chosen or the template's, is no longer one of the integration's: the server
  // refuses to send.
  missing: boolean
  // The ID of a missing sender.
  missingId?: string
}

// resolveVariationSender mirrors the server: the variation's sender wins over the template's,
// a template without one sends from the integration's default sender.
export function resolveVariationSender(
  senders: Sender[],
  variationSenderId?: string,
  templateSenderId?: string
): ResolvedVariationSender {
  const chosen = !!variationSenderId
  const wanted = variationSenderId || templateSenderId
  if (!wanted) return { sender: senders.find((s) => s.is_default), chosen, missing: false }
  const sender = senders.find((s) => s.id === wanted)
  return sender ? { sender, chosen, missing: false } : { chosen, missing: true, missingId: wanted }
}

export const formatSender = (sender: Sender) => `${sender.name} <${sender.email}>`

// variationsWithMissingSender returns the variations whose sender, chosen or their template's, is no
// longer one of the marketing integration's. The server refuses to schedule or to resume while a
// variation still to send has one. A template's sender is known only when the broadcast was read
// with its templates.
export function variationsWithMissingSender(
  workspace: Workspace,
  broadcast: Broadcast
): BroadcastVariation[] {
  const senders = getMarketingSenders(workspace)
  return (broadcast.test_settings?.variations || []).filter(
    (variation) => resolveVariationSender(senders, variation.sender_id, variation.template?.email?.sender_id).missing
  )
}
