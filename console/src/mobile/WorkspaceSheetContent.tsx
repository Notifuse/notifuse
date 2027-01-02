import { useRef } from 'react'
import { useLingui } from '@lingui/react/macro'
import { plural } from '@lingui/core/macro'
import { Check } from 'lucide-react'
import type { Workspace } from '../services/api/workspace'
import { WorkspaceBadge } from '../layouts/app-shell/WorkspaceBadge'
import { MatchedText } from '../components/workspace/MatchedText'
import { useWorkspacePicker } from '../components/workspace/useWorkspacePicker'
import { matchRange } from '../components/workspace/workspaceSearch'
import { MobileSheetHeader } from './MobileSheet'
import { FOCUS_RING, MobileSearch } from './ui'

export interface WorkspaceSheetContentProps {
  workspaces: Workspace[]
  workspaceId: string
  onClose: () => void
  onSelect: (workspaceId: string) => void
}

/** The sheet that switches workspace: a field and the ones opened last above a long list. */
export function WorkspaceSheetContent({ workspaces, workspaceId, onClose, onSelect }: WorkspaceSheetContentProps) {
  const { t } = useLingui()
  const { searchable, query, setQuery, recent, listed } = useWorkspacePicker(workspaces, workspaceId)
  const content = useRef<HTMLDivElement>(null)
  const name = query.trim()
  const searching = searchable && name !== ''

  const open = (id: string) => {
    onClose()
    if (id !== workspaceId) onSelect(id)
  }

  const row = (workspace: Workspace) => {
    const selected = workspace.id === workspaceId
    // The ID shows when it is what the search found.
    const byId = searching && !matchRange(workspace.name, query)
    return (
      <button
        data-unreset
        key={workspace.id}
        type="button"
        aria-current={selected ? 'page' : undefined}
        onClick={() => open(workspace.id)}
        className={`flex min-h-14 cursor-pointer items-center gap-3 rounded-lg border-0 px-2 text-left text-ink ${
          selected ? 'bg-primary-50' : 'bg-transparent'
        } ${FOCUS_RING}`}
      >
        <WorkspaceBadge workspace={workspace} medium />
        <span className="flex min-w-0 flex-1 flex-col">
          <span className="truncate text-subtitle font-medium">
            {searching ? <MatchedText text={workspace.name} query={query} /> : workspace.name}
          </span>
          {byId ? (
            <span className="truncate font-mono text-xs text-ink-3">
              <MatchedText text={workspace.id} query={query} />
            </span>
          ) : null}
        </span>
        {selected ? <Check size={18} aria-label={t`Current workspace`} className="shrink-0 text-primary-600" /> : null}
      </button>
    )
  }

  const header = <MobileSheetHeader id="mobile-workspaces-title" title={t`Workspaces`} onClose={onClose} />
  if (!searchable) {
    return (
      <>
        {header}
        {listed.map(row)}
      </>
    )
  }

  const label = 'flex justify-between px-2 pt-2 pb-1 text-xs text-ink-3'
  return (
    <div ref={content} className="flex shrink-0 flex-col gap-1">
      <div className="sticky top-0 z-10 flex flex-col gap-1 bg-surface pb-1">
        {header}
        <MobileSearch
          label={t`Search by name or ID`}
          value={query}
          onChange={(next) => {
            setQuery(next)
            // The results start at the top, wherever the list was scrolled to.
            content.current?.closest('[role="dialog"]')?.scrollTo?.({ top: 0 })
          }}
          onEnter={() => {
            if (searching && listed.length > 0) open(listed[0].id)
          }}
        />
      </div>
      <div role="status" className={searching ? 'px-2 pt-2 pb-1 text-xs text-ink-3' : undefined}>
        {!searching ? null : listed.length > 0 ? (
          plural(listed.length, { one: '# result', other: '# results' })
        ) : (
          <div className="py-8 text-center text-sm text-ink-2">
            <p data-unreset className="m-0 mb-1 text-base font-medium break-words text-ink">{t`No workspace matches “${name}”`}</p>
            <p data-unreset className="m-0">{t`Check the spelling, or search by ID.`}</p>
          </div>
        )}
      </div>
      {recent.length > 0 ? (
        <>
          <div className={label}>{t`Recent`}</div>
          {recent.map(row)}
        </>
      ) : null}
      {searching ? null : (
        <div className={label}>
          <span>{t`All workspaces`}</span>
          <span>{listed.length}</span>
        </div>
      )}
      {listed.map(row)}
    </div>
  )
}
