import type { ReactNode } from 'react'
import { useLingui } from '@lingui/react/macro'
import { useLicense } from '../../hooks/useLicense'
import { LicenceBlock } from './LicenceBlock'
import { LICENSE_REQUIRED_TIER, type LicenseFeature } from '../../types/license'

export interface LicenceGateNoticeProps {
  feature: LicenseFeature
  /** Optional extra line rendered below the description (e.g. a lapsed-grant hint). */
  extra?: ReactNode
  className?: string
}

/**
 * Shown above a control the deployment is not licensed for, BEFORE it is pressed.
 *
 * The backend still refuses with 402, and client.ts still turns that into a sentence — this is
 * not a gate, and it never was one: has() answers true for an unknown licence, so a deployment
 * that has paid is never told otherwise because the console was not told anything.
 *
 * It is a block above the control and not a blur over the form: a deployment whose licence lapsed
 * still owns the custom roles and translations it made, and the backend lets it keep and remove
 * them. The wording leads with the plan needed and what still works, and links to the pricing page.
 */
export function LicenceGateNotice({
  feature,
  extra,
  className = 'mb-4'
}: LicenceGateNoticeProps) {
  const { t } = useLingui()
  const { has } = useLicense()

  if (has(feature)) return null

  const tier = LICENSE_REQUIRED_TIER[feature]

  // One sentence per capability rather than a template, so "a"/"an" follows the tier ("a Studio",
  // "an Enterprise", "an Agency") and plural subjects get a plural verb.
  const titles: Record<LicenseFeature, string> = {
    rbac: t`Custom permissions need a ${tier} licence.`,
    ses_tenant: t`SES tenant isolation needs a ${tier} licence.`,
    sso: t`Single sign-on needs an ${tier} licence.`,
    audit_logs: t`Audit logs need an ${tier} licence.`,
    template_i18n: t`Template translations need a ${tier} licence.`,
    data_retention: t`Data retention policies need an ${tier} licence.`,
    branding: t`Custom branding needs an ${tier} licence.`,
    fallback: t`Fallback providers and sending caps need a ${tier} licence.`
  }

  // What the deployment keeps. Each mirrors the rule the backend actually enforces.
  const stillWorks: Record<LicenseFeature, string> = {
    rbac: t`Full access is always available.`,
    ses_tenant: t`Sending through this integration is unaffected.`,
    sso: t`Everyone signs in with a login code meanwhile.`,
    audit_logs: t`Nothing is recorded meanwhile; past entries stay readable.`,
    template_i18n: t`Saved translations keep being sent.`,
    data_retention: t`Saved policies keep running; switching a category off stays allowed.`,
    branding: t`This instance shows the Notifuse identity; your saved brand comes back with a licence.`,
    fallback: t`Saved fallbacks and caps keep working; removing one stays allowed.`
  }

  return (
    <LicenceBlock
      title={titles[feature]}
      description={stillWorks[feature]}
      extra={extra}
      className={className}
    />
  )
}
