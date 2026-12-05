import { useState, useEffect } from 'react'
import { Button, App } from 'antd'
import { useLingui } from '@lingui/react/macro'
import { WorkspaceMember, UserPermissions } from '../../services/api/types'
import { workspaceService } from '../../services/api/workspace'
import {
  completePermissions,
  grantsFullPermissions
} from '../../services/api/permissions'
import { FullDrawer } from '../layout'
import { AccessEditor } from './AccessEditor'
import { useLicense } from '../../hooks/useLicense'
import { useOptionalAuth } from '../../contexts/AuthContext'
import { isRootUser } from '../../services/api/auth'
import { ResetTwoFactorButton } from '../two_factor/ResetTwoFactorButton'

interface EditPermissionsDrawerProps {
  open: boolean
  member: WorkspaceMember | null
  workspaceId: string
  onClose: () => void
  onSuccess: () => void
}

/** Root only: the reset of a member's two-factor authentication. */
function ResetTwoFactorSection({ memberEmail, userId }: { memberEmail: string; userId: string }) {
  const { t } = useLingui()
  return (
    <div data-reset-two-factor className="mt-6 flex items-start justify-between gap-4 rounded-md border border-line-soft p-4">
      <div className="flex flex-col gap-1">
        <span className="text-sm font-semibold text-ink">{t`Two-factor authentication`}</span>
        <span className="text-xs font-medium text-ink-3">{t`Platform administrator`}</span>
        <span className="text-sm text-ink-2">
          {t`Only the root account sees this. Use it when ${memberEmail} has lost both their phone and their recovery codes.`}
        </span>
      </div>
      <ResetTwoFactorButton target={{ user_id: userId }} email={memberEmail} />
    </div>
  )
}

export function EditPermissionsDrawer({
  open,
  member,
  workspaceId,
  onClose,
  onSuccess
}: EditPermissionsDrawerProps) {
  const { t } = useLingui()
  const [permissions, setPermissions] = useState<UserPermissions>(() => completePermissions())
  const [saving, setSaving] = useState(false)
  const { message } = App.useApp()
  const user = useOptionalAuth()?.user

  // The root user resets a person's two-factor authentication: never their own, never an API
  // key's (keys have none), never a pending invitation's.
  const canResetTwoFactor =
    isRootUser(user?.email) &&
    member?.type === 'user' &&
    !member.invitation_id &&
    member.user_id !== user?.id

  // Advisory, like every licence read in the console: the server still answers 402, and the
  // catch below still shows its sentence. Without the rbac licence the server accepts full access
  // and refuses anything narrower, so Full access stays live, the choices that would narrow the
  // set are greyed, and Save waits until the set is full access.
  const { has } = useLicense()
  const locked = !has('rbac')
  const savable = !locked || grantsFullPermissions(permissions)

  // Initialize permissions when the drawer opens
  useEffect(() => {
    if (member && open) {
      // Normalise to all 15 resources with explicit booleans and unenforced verbs granted, so
      // saving an untouched form never omits opt-in resources or freezes unenforced verbs off.
      setPermissions(completePermissions(member.permissions))
    }
  }, [member, open])

  const handleSavePermissions = async () => {
    if (!member) return

    setSaving(true)
    try {
      await workspaceService.setUserPermissions({
        workspace_id: workspaceId,
        user_id: member.user_id,
        permissions: completePermissions(permissions)
      })

      message.success(t`Permissions updated successfully`)
      onSuccess()
      onClose()
    } catch (error) {
      console.error('Failed to update permissions', error)
      // Keep the server's sentence verbatim (402 licence refusal, 403 permission denial),
      // falling back only when the failure carries no message.
      message.error(
        error instanceof Error && error.message ? error.message : t`Failed to update permissions`
      )
    } finally {
      setSaving(false)
    }
  }

  const title = member ? t`Edit Permissions for ${member.email}` : ''

  return (
    <FullDrawer
      open={open}
      onClose={onClose}
      backLabel={t`Team & API keys`}
      copyLink={false}
      ariaLabel={title}
      barTitle={
        <span data-drawer-title className="truncate text-sm font-semibold text-ink">
          {title}
        </span>
      }
      topActions={
        <>
          <Button onClick={onClose}>{t`Cancel`}</Button>
          <Button
            type="primary"
            onClick={handleSavePermissions}
            loading={saving}
            disabled={!savable}
          >
            {t`Save Permissions`}
          </Button>
        </>
      }
    >
      <section
        aria-label={t`Permissions`}
        className="w-full rounded-lg border border-line bg-surface px-6 py-5 shadow-card"
      >
        <AccessEditor
          value={permissions}
          onChange={setPermissions}
          help={t`The grant this member holds today, as stored.`}
          fullAccessOnly={locked}
          columns={3}
        />
        {canResetTwoFactor && member ? (
          <ResetTwoFactorSection memberEmail={member.email} userId={member.user_id} />
        ) : null}
      </section>
    </FullDrawer>
  )
}
