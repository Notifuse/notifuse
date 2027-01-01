import { Tooltip } from 'antd'
import { useLingui } from '@lingui/react/macro'
import type { EmailProviderKind } from '../../../services/api/types'
import { isRetiredEmailProvider, type RetiredEmailProviderKind } from '../../../lib/emailRoles'
import { Pill } from '../../layout'

/** "No longer supported" on a provider nothing leaves through, with the reason in a tooltip; nothing for the others. */
export function DeprecatedPill({ kind }: { kind: EmailProviderKind }) {
  const { t } = useLingui()
  if (!isRetiredEmailProvider(kind)) return null
  // One reason per retired provider: adding one to the list without its reason does not compile
  const reasons: Record<RetiredEmailProviderKind, string> = {
    sparkpost: t`No email leaves through SparkPost any more: it no longer accepts new customers.`,
    mailjet: t`No email leaves through Mailjet any more: it replaces the unsubscribe links.`
  }
  return (
    <Tooltip title={reasons[kind]}>
      <span className="inline-flex">
        <Pill tone="danger" dot={false}>
          {t`No longer supported`}
        </Pill>
      </span>
    </Tooltip>
  )
}
