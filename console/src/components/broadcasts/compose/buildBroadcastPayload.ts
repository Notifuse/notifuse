import type {
  CreateBroadcastRequest,
  UpdateBroadcastRequest,
  UTMParameters
} from '../../../services/api/broadcast'
import { VARIANT_LETTERS, type ComposeValues } from './composeValues'

export interface PayloadContext {
  workspaceId: string
  /** The broadcast once created. */
  id?: string
}

// Always an object, empty when every field is: the server keeps the stored parameters when the key
// is absent, so clearing them all has to be sent.
const definedOnly = (utm: UTMParameters): UTMParameters =>
  Object.fromEntries(Object.entries(utm).filter(([, v]) => v !== undefined && v !== '')) as UTMParameters

/**
 * The broadcasts.create or broadcasts.update request of the composer. Each variation carries only
 * variation_name, template_id and sender_id: a joined template sent back would be stored in the
 * test_settings JSONB. metadata is never sent, so the server keeps the stored value. Nor is the date:
 * broadcasts.schedule sets it.
 */
export function buildBroadcastPayload(
  values: ComposeValues,
  { workspaceId, id }: PayloadContext
): CreateBroadcastRequest | UpdateBroadcastRequest {
  const variants = values.abEnabled ? values.variants : values.variants.slice(0, 1)
  const autoSendWinner = values.abEnabled && values.autoSendWinner && !values.noTracking
  const common = {
    workspace_id: workspaceId,
    name: values.name.trim(),
    commercial: values.commercial,
    audience: { list: values.list, segments: values.segments },
    test_settings: {
      enabled: values.abEnabled,
      sample_percentage: values.samplePercentage,
      auto_send_winner: autoSendWinner,
      ...(autoSendWinner && values.winnerMetric ? { auto_send_winner_metric: values.winnerMetric } : {}),
      ...(autoSendWinner && values.testDurationHours ? { test_duration_hours: values.testDurationHours } : {}),
      variations: variants.map((variant, index) => ({
        variation_name: values.abEnabled ? variant.variation_name || VARIANT_LETTERS[index] : 'A',
        template_id: variant.template_id,
        ...(variant.sender_id ? { sender_id: variant.sender_id } : {})
      }))
    },
    utm_parameters: definedOnly({
      source: values.utmSource,
      medium: values.utmMedium,
      campaign: values.utmCampaign,
      term: values.utmTerm,
      content: values.utmContent
    }),
    tracking_mode: values.noTracking ? ('no_tracking' as const) : ('inherit' as const),
    // Both feeds always: the server reads an absent feed as "keep what is stored", so a feed
    // just switched off would keep being called.
    data_feed: { global_feed: values.globalFeed, recipient_feed: values.recipientFeed }
  }

  return id ? { ...common, id } : common
}
