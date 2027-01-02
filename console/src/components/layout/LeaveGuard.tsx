import { Modal } from 'antd'
import { useBlocker } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'

export interface LeaveGuardProps {
  /** True while leaving the page would lose something. */
  active: boolean
  /** Body of the confirmation: what would be lost. */
  warning: string
}

/**
 * Asks before a route change, or closing the tab, loses edits that are not saved. A link to a section
 * of the same page loses nothing, and goes through.
 */
export function LeaveGuard({ active, warning }: LeaveGuardProps) {
  const { t } = useLingui()
  const blocker = useBlocker({
    shouldBlockFn: ({ current, next }) =>
      active && (current.pathname !== next.pathname || JSON.stringify(current.search) !== JSON.stringify(next.search)),
    enableBeforeUnload: () => active,
    withResolver: true
  })

  return (
    <Modal
      open={blocker.status === 'blocked'}
      title={t`Discard unsaved changes?`}
      okText={t`Discard changes`}
      cancelText={t`Keep editing`}
      okButtonProps={{ danger: true }}
      onOk={() => blocker.proceed?.()}
      onCancel={() => blocker.reset?.()}
    >
      <p>{warning}</p>
    </Modal>
  )
}
