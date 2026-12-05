import { useRef, useState, type ReactNode } from 'react'
import { Popconfirm } from 'antd'
import { useLingui } from '@lingui/react/macro'
import type { Broadcast } from '../../services/api/broadcast'

export interface DeleteBroadcastConfirmProps {
  /** The broadcast whose delete is asked; null keeps the confirmation closed. */
  broadcast: Broadcast | null
  onClose: () => void
  /** Deletes the broadcast; says why itself when it fails. */
  onDelete: (broadcast: Broadcast) => Promise<unknown>
  /** The button the confirmation points at: the "…" menu, which keeps its own trigger. */
  children: ReactNode
}

/**
 * Confirms the delete of a broadcast, anchored on its "…" menu. Always the same tree around the
 * menu, so that opening or closing it does not remount the menu; only Delete opens it.
 */
export function DeleteBroadcastConfirm({ broadcast, onClose, onDelete, children }: DeleteBroadcastConfirmProps) {
  const { t } = useLingui()
  const [deleting, setDeleting] = useState(false)
  // Read by the close handlers in the same click that starts the delete, before a render.
  const running = useRef(false)

  const confirm = async () => {
    if (!broadcast || running.current) return
    running.current = true
    setDeleting(true)
    try {
      await onDelete(broadcast)
    } catch {
      // onDelete says why itself.
    } finally {
      running.current = false
      setDeleting(false)
      onClose()
    }
  }

  return (
    <Popconfirm
      open={broadcast !== null}
      // A click on the menu's button opens the menu, not this; it closes unless a delete runs.
      onOpenChange={(open) => {
        if (!open && !running.current) onClose()
      }}
      title={t`Delete this broadcast?`}
      description={
        <div className="max-w-72">
          {broadcast?.started_at
            ? t`The emails already sent and their logs are kept, but the broadcast and its statistics are deleted for good.`
            : t`This cannot be undone.`}
        </div>
      }
      okText={t`Delete`}
      cancelText={t`Cancel`}
      okButtonProps={{ danger: true, loading: deleting }}
      cancelButtonProps={{ disabled: deleting }}
      placement="bottomRight"
      // Not returned: confirm() keeps the confirmation open and its button loading (the close antd
      // asks for in the same click is ignored while it runs), and closes it once the delete ends.
      // A returned promise would let antd close it a second time.
      // Cancel closes through onOpenChange, as Escape and a click outside do.
      onConfirm={() => void confirm()}
    >
      <span className="inline-flex">{children}</span>
    </Popconfirm>
  )
}
