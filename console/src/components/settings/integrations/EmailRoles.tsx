import { Alert } from 'antd'
import { useLingui } from '@lingui/react/macro'
import { hasRoleProvider, type EmailRole } from '../../../lib/emailRoles'
import type { Workspace } from '../../../services/api/types'
import { LicenceGateNotice } from '../../license/LicenceGateNotice'
import { RoleChain } from './RoleChain'
import { usableIntegrations } from './sendChain'

export type { EmailRole }

export interface EmailRolesProps {
  workspace: Workspace
  isOwner: boolean
  onSaveSettings: (settings: Partial<Workspace['settings']>) => Promise<void>
  onSaved: () => Promise<void>
}

/**
 * Which providers send what: a box for each kind of email, with its main provider, the backups that
 * take over and their caps. A kind without a provider shows "Not set" in an orange picker.
 */
export function EmailRoles({ workspace, isOwner, onSaveSettings, onSaved }: EmailRolesProps) {
  const { t } = useLingui()
  const hasProviders = usableIntegrations(workspace).length > 0
  const chain = { workspace, isOwner, onSaveSettings, onSaved }

  return (
    <>
      {/* Untitled: the Who sends what section of Settings › Email sending titles them. */}
      <RoleChain role="marketing" {...chain} />
      <RoleChain role="transactional" {...chain} />
      {hasProviders && !hasRoleProvider(workspace, 'transactional') ? (
        <Alert
          type="warning"
          showIcon
          title={t`Without a transactional provider, subscription confirmations don't leave and broadcasts can't be sent.`}
        />
      ) : null}
      {/* Once for both boxes, under them: without the licence they still choose the main provider. */}
      {hasProviders ? <LicenceGateNotice feature="fallback" className="" /> : null}
    </>
  )
}
