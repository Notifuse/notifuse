import { Tooltip } from 'antd'
import { useLingui } from '@lingui/react/macro'
import type { IntegrationSendingStatus, IntegrationStop } from '../../../services/api/sending_status'
import { Pill, type PillTone } from '../../layout'
import { formatLogDateTime } from '../../logs/logTime'

export interface ProviderStateProps {
  status?: IntegrationSendingStatus
  /** Said of a provider that can send. */
  ready: { label: string; tone: PillTone }
  timezone?: string
}

/** Whether a provider can send now, else why, with when it sends again on hover. */
export function ProviderState({ status, ready, timezone }: ProviderStateProps) {
  const { t } = useLingui()
  const stops: Record<IntegrationStop, { label: string; tone: PillTone }> = {
    integration_disabled: { label: t`Turned off`, tone: 'neutral' },
    cap_24h: { label: t`Cap reached`, tone: 'warning' },
    cap_month: { label: t`Cap reached`, tone: 'warning' },
    daily_quota: { label: t`Provider quota reached`, tone: 'warning' },
    circuit_open: { label: t`Not responding`, tone: 'danger' }
  }
  const { label, tone } = (status?.stopped && stops[status.stopped]) || ready
  const pill = <Pill tone={tone}>{label}</Pill>
  if (!status?.stopped || !status.until) return pill
  const until = formatLogDateTime(status.until, timezone)
  return (
    <Tooltip title={t`Tried again on ${until}`}>
      <span className="inline-flex cursor-help">{pill}</span>
    </Tooltip>
  )
}
