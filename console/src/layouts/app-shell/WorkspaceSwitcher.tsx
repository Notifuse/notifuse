import { lazy, Suspense, useState } from 'react'
import { Dropdown, Tooltip, type MenuProps } from 'antd'
import { ChevronsUpDown, Plus } from 'lucide-react'
import { useLingui } from '@lingui/react/macro'
import type { Workspace } from '../../services/api/types'
import { layout } from '../../theme/tokens'
import { LazyLoadBoundary } from '../../components/common/LazyLoadBoundary'
import { sortWorkspaces, WORKSPACE_SEARCH_FROM } from '../../components/workspace/workspaceSearch'
import { useFocusBack } from './useFocusBack'
import { WorkspaceBadge } from './WorkspaceBadge'

const NEW_WORKSPACE_KEY = '__new_workspace__'

export interface WorkspaceSwitcherProps {
  workspaces: Workspace[]
  workspaceId: string
  /** Only the root user creates workspaces. */
  isRoot: boolean
  collapsed: boolean
  onSelect: (workspaceId: string) => void
  onCreate: () => void
  /** Reports the menu opening and closing: an open menu holds the sidebar open. */
  onMenuOpenChange?: (open: boolean) => void
  getPopupContainer: () => HTMLElement
}

// Only a long list needs it, and every page would carry it in the first load.
const WorkspaceSearchPanel = lazy(() => import('./WorkspaceSearchPanel'))

/** The current workspace, and the menu that switches to another one. */
export function WorkspaceSwitcher({
  workspaces,
  workspaceId,
  isRoot,
  collapsed,
  onSelect,
  onCreate,
  onMenuOpenChange,
  getPopupContainer
}: WorkspaceSwitcherProps) {
  const { t, i18n } = useLingui()
  const [menuOpen, setMenuOpen] = useState(false)
  const { ref, focusBack } = useFocusBack<HTMLButtonElement>()
  const current = workspaces.find((workspace) => workspace.id === workspaceId)
  // A workspace id the list does not hold still leaves the button a name
  const name = current?.name ?? t`Workspace`

  const searchable = workspaces.length >= WORKSPACE_SEARCH_FROM

  const changeOpen = (open: boolean) => {
    setMenuOpen(open)
    onMenuOpenChange?.(open)
    if (!open) focusBack()
  }
  const closeThen = (act: () => void) => {
    changeOpen(false)
    act()
  }

  const items: MenuProps['items'] = [
    ...sortWorkspaces(workspaces, i18n.locale).map((workspace) => ({
      key: workspace.id,
      label: (
        <span className="flex min-w-0 items-center gap-2">
          <WorkspaceBadge workspace={workspace} small />
          <span className="truncate">{workspace.name}</span>
        </span>
      )
    })),
    // Never greyed by the licence. The workspace ceiling is a quota, not a capability: how many a
    // deployment already holds decides whether the next one is refused, and the server answers
    // that with a 402 naming the number. Guessing it here would grey the control out on a
    // deployment that has room.
    ...(isRoot
      ? [
          { type: 'divider' as const },
          {
            key: NEW_WORKSPACE_KEY,
            icon: <Plus size={14} aria-hidden="true" />,
            label: t`New workspace`
          }
        ]
      : [])
  ]

  const button = (
    <button
      ref={ref}
      type="button"
      aria-haspopup={searchable ? 'dialog' : 'menu'}
      aria-expanded={menuOpen}
      aria-label={collapsed ? name : undefined}
      className={
        collapsed
          ? 'grid size-9 cursor-pointer place-items-center rounded-md border-0 bg-transparent hover:bg-fill focus-visible:ring-2 focus-visible:ring-primary-500/18 focus-visible:outline-none'
          : 'flex h-9 w-full cursor-pointer items-center gap-2 rounded-md border border-line bg-surface pr-2 pl-1.5 text-left hover:bg-fill focus-visible:ring-2 focus-visible:ring-primary-500/18 focus-visible:outline-none'
      }
    >
      <WorkspaceBadge workspace={current} />
      {collapsed ? null : (
        <>
          <span className="min-w-0 flex-1 truncate text-sm font-semibold text-ink">{name}</span>
          <ChevronsUpDown size={14} aria-hidden="true" className="shrink-0 text-ink-3" />
        </>
      )}
    </button>
  )

  return (
    <Dropdown
      trigger={['click']}
      open={menuOpen}
      onOpenChange={changeOpen}
      // The search starts empty at each opening.
      destroyOnHidden={searchable}
      popupRender={
        searchable
          ? () => (
              <div
                role="dialog"
                aria-label={t`Select workspace`}
                className="flex flex-col overflow-hidden rounded-lg bg-surface shadow-popup"
                // Under the button, and never past the bottom of a short window.
                style={{ width: layout.aside, maxHeight: 'min(520px, calc(100vh - 120px))' }}
              >
                <LazyLoadBoundary>
                  <Suspense fallback={<div className="h-80" />}>
                    <WorkspaceSearchPanel
                      workspaces={workspaces}
                      workspaceId={workspaceId}
                      isRoot={isRoot}
                      onSelect={(id) => closeThen(() => onSelect(id))}
                      onCreate={() => closeThen(onCreate)}
                      onClose={() => changeOpen(false)}
                    />
                  </Suspense>
                </LazyLoadBoundary>
              </div>
            )
          : undefined
      }
      placement={collapsed ? 'rightTop' : 'bottomLeft'}
      getPopupContainer={getPopupContainer}
      // A long name is cut, rather than widening the menu
      styles={{ root: { minWidth: layout.sidebar - 20, maxWidth: layout.aside } }}
      menu={{
        items,
        selectable: true,
        selectedKeys: [workspaceId],
        style: { maxHeight: 360, overflowY: 'auto' },
        onClick: ({ key }) => (key === NEW_WORKSPACE_KEY ? onCreate() : onSelect(key))
      }}
    >
      {/* Always mounted, titled only when folded: swapping the wrapper would remount the button and
          drop its focus when the sidebar opens. The name shows when the sidebar folds under a
          still pointer, after a click on an entry. */}
      <Tooltip
        title={collapsed ? name : undefined}
        placement="right"
        getPopupContainer={getPopupContainer}
        // A tooltip left over the menu it opened would cover its first or last row.
        open={menuOpen ? false : undefined}
      >
        {button}
      </Tooltip>
    </Dropdown>
  )
}
