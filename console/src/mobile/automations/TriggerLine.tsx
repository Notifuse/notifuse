import type { TimelineTriggerConfig } from '../../services/api/automation'
import { describeTrigger, type TriggerNames } from '../../components/automations/describeTrigger'
import { TriggerText } from '../../components/automations/TriggerText'

/** What starts an automation, in the desktop list's words. */
export function TriggerLine({ trigger, names }: { trigger?: TimelineTriggerConfig; names: TriggerNames }) {
  return <TriggerText label={describeTrigger(trigger, names)} />
}
