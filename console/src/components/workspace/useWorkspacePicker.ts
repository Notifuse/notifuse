import { useMemo, useState } from 'react'
import { useLingui } from '@lingui/react/macro'
import type { Workspace } from '../../services/api/types'
import { readRecentWorkspaces } from './recentWorkspaces'
import { searchWorkspaces, sortWorkspaces, WORKSPACE_SEARCH_FROM } from './workspaceSearch'

const RECENT_SHOWN = 3

export interface WorkspacePicker {
  /** False for a short list: every workspace is in sight, without a field nor recent ones. */
  searchable: boolean
  query: string
  setQuery: (query: string) => void
  /** The workspaces opened last; empty while searching. */
  recent: Workspace[]
  /** Every workspace by name, or the results of the search. */
  listed: Workspace[]
  /** The row Enter opens, counted over `recent` then `listed`; -1 for none. */
  active: number
  setActive: (index: number) => void
}

/** What the workspace lists show: the home page, the menu of the sidebar and the sheet of a phone. */
export function useWorkspacePicker(workspaces: Workspace[], currentId?: string): WorkspacePicker {
  const { i18n } = useLingui()
  const [query, setQueryState] = useState('')
  // Read once per opening, so the rows do not move under the pointer.
  const [recentIds] = useState(readRecentWorkspaces)
  const sorted = useMemo(() => sortWorkspaces(workspaces, i18n.locale), [workspaces, i18n.locale])

  const searchable = workspaces.length >= WORKSPACE_SEARCH_FROM
  const searching = searchable && query.trim() !== ''
  const recent =
    searchable && !searching
      ? recentIds
          .filter((id) => id !== currentId)
          .flatMap((id) => sorted.find((workspace) => workspace.id === id) ?? [])
          .slice(0, RECENT_SHOWN)
      : []
  const listed = useMemo(() => (searching ? searchWorkspaces(sorted, query) : sorted), [searching, sorted, query])

  // null until a key or the pointer moves it: then the first result, or the workspace opened last.
  const [moved, setMoved] = useState<number | null>(null)
  const first = searching ? (listed.length > 0 ? 0 : -1) : recent.length > 0 ? 0 : -1
  const count = recent.length + listed.length

  return {
    searchable,
    query,
    setQuery: (next) => {
      setQueryState(next)
      setMoved(null)
    },
    recent,
    listed,
    active: moved === null ? first : Math.min(moved, count - 1),
    setActive: setMoved
  }
}
