import { useId, type KeyboardEvent } from 'react'
import { Plus } from 'lucide-react'
import { useLingui } from '@lingui/react/macro'
import { useWorkspacePicker } from '../../components/workspace/useWorkspacePicker'
import { WorkspaceList, WorkspaceSearch } from '../../components/workspace/WorkspacePicker'
import type { WorkspaceSwitcherProps } from './WorkspaceSwitcher'

interface WorkspaceSearchPanelProps extends Pick<WorkspaceSwitcherProps, 'workspaces' | 'workspaceId' | 'isRoot' | 'onSelect' | 'onCreate'> {
  /** Closes the menu, which gives the focus back to its button. */
  onClose: () => void
}

/** What the workspace menu holds with many workspaces: a field, the ones opened last, then all of them. */
export default function WorkspaceSearchPanel({ workspaces, workspaceId, isRoot, onSelect, onCreate, onClose }: WorkspaceSearchPanelProps) {
  const { t } = useLingui()
  const listId = useId()
  const picker = useWorkspacePicker(workspaces, workspaceId)

  // Tab moves between the controls and leaves at the ends. Neither antd, which closes the menu on any Tab, nor the
  // browser does it: Chrome would stop on the list, as on any area that scrolls.
  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key !== 'Tab') return
    event.preventDefault()
    event.stopPropagation()
    // Without the cross of the field: Escape does the same.
    const controls = [...event.currentTarget.querySelectorAll<HTMLElement>('input, button:not([role="option"], .ant-input-clear-icon)')]
    const next = controls[controls.indexOf(event.target as HTMLElement) + (event.shiftKey ? -1 : 1)]
    if (next) next.focus()
    else onClose()
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col" onKeyDown={onKeyDown}>
      <div className="shrink-0 px-2 pt-2 pb-1">
        <WorkspaceSearch picker={picker} listId={listId} onSelect={onSelect} />
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto p-1">
        <WorkspaceList picker={picker} listId={listId} variant="menu" currentId={workspaceId} onSelect={onSelect} />
      </div>
      {isRoot ? (
        <div className="shrink-0 border-t border-line-soft p-1">
          <button
            type="button"
            onClick={onCreate}
            className="flex h-8.5 w-full cursor-pointer items-center gap-2.5 rounded-md border-0 bg-transparent px-2.5 text-left hover:bg-fill focus-visible:ring-2 focus-visible:ring-primary-500/40 focus-visible:outline-none focus-visible:ring-inset"
          >
            <Plus size={14} aria-hidden="true" />
            {t`New workspace`}
          </button>
        </div>
      ) : null}
    </div>
  )
}
