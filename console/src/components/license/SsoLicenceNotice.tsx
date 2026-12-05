import { useLingui } from '@lingui/react/macro'
import { useLicense } from '../../hooks/useLicense'
import { LicenceBlock } from './LicenceBlock'
import { LICENSE_REQUIRED_TIER } from '../../types/license'

/**
 * Told to an operator who has switched single sign-on on without a licence that covers it.
 *
 * SSO is the one licensed capability with no control of its own to refuse: the sign-in page is
 * unauthenticated, so the SSO gate simply hides the button instead of publishing the deployment's
 * commercial status. This block tells the operator right in the drawer where they switched it on.
 */
export function SsoLicenceNotice({ oidcEnabled }: { oidcEnabled: boolean }) {
  const { t } = useLingui()
  const { has } = useLicense()

  // has() answers true for an unknown licence, like every advisory read in this console.
  if (!oidcEnabled || has('sso')) return null

  const tier = LICENSE_REQUIRED_TIER.sso

  return (
    <LicenceBlock
      title={t`Single sign-on needs an ${tier} licence.`}
      description={t`The SSO button stays hidden; everyone signs in with a login code.`}
    />
  )
}
