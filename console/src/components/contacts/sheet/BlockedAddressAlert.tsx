import { Alert, App, Button } from 'antd'
import { useQueryClient } from '@tanstack/react-query'
import { useLingui } from '@lingui/react/macro'
import { suppressionsApi, type SuppressionCause } from '../../../services/api/suppressions'
import { suppressionsKey, useBlockedAddress } from '../useBlockedAddress'

export interface BlockedAddressAlertProps {
  workspaceId: string
  email: string
  timezone: string
  canWrite: boolean
}

/** Why emails no longer go to the contact's address, and the button that lets them go again. */
export function BlockedAddressAlert({ workspaceId, email, timezone, canWrite }: BlockedAddressAlertProps) {
  const { t } = useLingui()
  const { message, modal } = App.useApp()
  const queryClient = useQueryClient()
  const { blocks, failed } = useBlockedAddress(workspaceId, email, timezone)

  const unblock = async (cause: SuppressionCause) => {
    try {
      await suppressionsApi.lift(workspaceId, email, cause)
      message.success(t`Block removed`)
    } catch (error) {
      message.error(error instanceof Error ? error.message : t`Couldn't unblock the address`)
    } finally {
      await queryClient.invalidateQueries({ queryKey: suppressionsKey(workspaceId, email) })
    }
  }
  const confirm = (cause: SuppressionCause) =>
    modal.confirm({
      title: t`Unblock ${email}?`,
      content:
        cause === 'complaint'
          ? t`Someone marked an email as spam at this address. Only unblock it if they asked you to.`
          : t`Only unblock the address if it works again. It is blocked again if emails keep bouncing.`,
      okText: t`Unblock`,
      cancelText: t`Cancel`,
      onOk: () => unblock(cause)
    })

  if (failed) return <Alert type="warning" showIcon title={t`Couldn't check whether this address is blocked`} />
  if (blocks.length === 0) return null
  return (
    <div data-blocked-address className="flex flex-col gap-2">
      {blocks.map(({ cause, text }) => (
        <Alert
          key={cause}
          type="error"
          showIcon
          title={text}
          action={canWrite ? <Button onClick={() => confirm(cause)}>{t`Unblock`}</Button> : undefined}
        />
      ))}
    </div>
  )
}
