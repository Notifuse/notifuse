import { useEffect, useId, useRef, useState, type KeyboardEvent, type MouseEvent, type ReactNode } from 'react'
import { Button, Input } from 'antd'
import { Link } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import { plural } from '@lingui/core/macro'
import { Check, CornerDownLeft, Search } from 'lucide-react'
import type { Workspace } from '../../services/api/types'
import { WorkspaceBadge } from '../../layouts/app-shell/WorkspaceBadge'
import { isComposing } from '../../lib/isComposing'
import { MatchedText } from './MatchedText'
import { matchRange } from './workspaceSearch'
import type { WorkspacePicker } from './useWorkspacePicker'

const optionId = (listId: string, index: number) => `${listId}-${index}`
const fieldId = (listId: string) => `${listId}-field`

export interface WorkspaceSearchProps {
  picker: WorkspacePicker
  /** The id given to the list, which the arrow keys move in while the field keeps the focus. */
  listId: string
  onSelect: (workspaceId: string) => void
  size?: 'middle' | 'large'
}

/** The field above a long list of workspaces. The arrows and Enter act on the list without leaving it. */
export function WorkspaceSearch({ picker, listId, onSelect, size }: WorkspaceSearchProps) {
  const { t } = useLingui()
  const { query, setQuery, recent, listed, active, setActive } = picker
  const rows = [...recent, ...listed]
  // On a touch screen the focus would open the keyboard over the list.
  const [autoFocus] = useState(() => !window.matchMedia?.('(pointer: coarse)').matches)

  const onKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    if (isComposing(event)) return
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault()
      if (rows.length === 0) return
      setActive(event.key === 'ArrowDown' ? Math.min(active + 1, rows.length - 1) : Math.max(active - 1, 0))
    } else if (event.key === 'Enter') {
      event.preventDefault()
      if (rows[active]) onSelect(rows[active].id)
    } else if (event.key === 'Escape' && query) {
      // The first Escape empties the field; the next one closes the menu around it.
      event.stopPropagation()
      setQuery('')
    }
  }

  return (
    <Input
      id={fieldId(listId)}
      role="combobox"
      aria-label={t`Search workspaces`}
      aria-autocomplete="list"
      aria-expanded
      aria-controls={listId}
      aria-activedescendant={active >= 0 ? optionId(listId, active) : undefined}
      placeholder={t`Search by name or ID`}
      prefix={<Search size={14} aria-hidden="true" className="mr-1 text-ink-3" />}
      size={size}
      allowClear
      autoFocus={autoFocus}
      autoComplete="off"
      spellCheck={false}
      value={query}
      onChange={(event) => setQuery(event.target.value)}
      onKeyDown={onKeyDown}
    />
  )
}

export interface WorkspaceListProps {
  picker: WorkspacePicker
  listId: string
  /** `page` links to each workspace and shows its ID; `menu` is the denser list of the sidebar. */
  variant: 'page' | 'menu'
  currentId?: string
  /** Called on a click in the menu; the page follows its links. */
  onSelect?: (workspaceId: string) => void
}

/** The workspaces, under the ones opened last. */
export function WorkspaceList({ picker, listId, variant, currentId, onSelect }: WorkspaceListProps) {
  const { t } = useLingui()
  const { searchable, query, setQuery, recent, listed, active, setActive } = picker
  const headingId = useId()
  const listRef = useRef<HTMLDivElement>(null)
  const searching = searchable && query.trim() !== ''
  const page = variant === 'page'

  // Only a move of the keys: the pointer is already on the row it marks.
  const byPointer = useRef(false)
  const pointer = useRef<{ x: number; y: number } | null>(null)
  useEffect(() => {
    if (!byPointer.current && active >= 0) {
      listRef.current?.querySelector('[aria-selected="true"]')?.scrollIntoView?.({ block: 'nearest' })
    }
    byPointer.current = false
  }, [active, query])

  const clearSearch = () => {
    setQuery('')
    // The button goes away with the message, and would take the focus with it.
    document.getElementById(fieldId(listId))?.focus()
  }

  const row = (workspace: Workspace, index: number) => {
    const marked = searchable && index === active
    const current = workspace.id === currentId
    // The menu leaves the ID out, unless it is what the search found.
    const showId = page || (searching && !matchRange(workspace.name, query))
    const content: ReactNode = (
      <>
        <WorkspaceBadge workspace={workspace} small={!page} medium={page} />
        <span className="min-w-0 flex-1 truncate font-medium text-ink">
          {searching ? <MatchedText text={workspace.name} query={query} /> : workspace.name}
        </span>
        {showId ? (
          <span data-workspace-id className="max-w-[45%] truncate font-mono text-2xs text-ink-3">
            {searching ? <MatchedText text={workspace.id} query={query} /> : workspace.id}
          </span>
        ) : null}
        {current ? <Check size={14} aria-label={t`Current workspace`} className="shrink-0 text-primary-600" /> : null}
        {marked ? <CornerDownLeft size={13} aria-hidden="true" className="shrink-0 text-primary-600" /> : null}
      </>
    )
    const common = {
      id: searchable ? optionId(listId, index) : undefined,
      role: searchable ? 'option' : undefined,
      'aria-selected': searchable ? marked : undefined,
      // The field keeps the focus and the arrows move the mark: Tab does not go through every row.
      tabIndex: searchable ? -1 : undefined,
      onMouseMove: (event: MouseEvent) => {
        // Safari also sends a move when the rows scroll under a still pointer: the arrows keep their row.
        const last = pointer.current
        pointer.current = { x: event.clientX, y: event.clientY }
        const still = !last || (last.x === event.clientX && last.y === event.clientY)
        if (!searchable || marked || still) return
        byPointer.current = true
        setActive(index)
      },
      className: `flex w-full cursor-pointer items-center border-0 text-left focus-visible:ring-2 focus-visible:ring-primary-500/40 focus-visible:outline-none focus-visible:ring-inset ${
        // Scrolled back to, the first row brings its heading along.
        index === 0 ? 'scroll-mt-8' : ''
      } ${
        page ? 'h-11 gap-2.5 px-3' : 'h-8.5 gap-2 rounded-md px-2'
      }`
    }
    const background = marked ? 'bg-primary-50' : searchable ? 'bg-transparent' : 'bg-transparent hover:bg-fill'
    return page ? (
      // The row carries the background: inside antd's App an anchor is transparent whatever its classes.
      <div key={workspace.id} role="presentation" className={background}>
        <Link
          to="/console/workspace/$workspaceId"
          params={{ workspaceId: workspace.id }}
          // Inside antd's App an anchor takes the link colour over its classes (antd-overrides.css).
          data-plain-link=""
          aria-label={workspace.name}
          {...common}
        >
          {content}
        </Link>
      </div>
    ) : (
      <button
        key={workspace.id}
        type="button"
        // The field keeps the focus, so nothing moves before the menu closes.
        onMouseDown={(event) => event.preventDefault()}
        onClick={() => onSelect?.(workspace.id)}
        {...common}
        className={`${common.className} ${background}`}
      >
        {content}
      </button>
    )
  }

  const heading = (id: string, label: string, count?: number) => (
    <div role="presentation" className={`flex justify-between text-xs text-ink-3 ${page ? 'mb-1.5' : 'px-2 pt-1.5 pb-1'}`}>
      <span id={id}>{label}</span>
      {count === undefined ? null : <span>{count}</span>}
    </div>
  )
  const rowsClass = page ? 'divide-y divide-line-soft overflow-hidden rounded-lg border border-line bg-surface' : ''

  if (!searchable) {
    return <div className={rowsClass}>{listed.map(row)}</div>
  }

  const results = plural(listed.length, { one: '# result', other: '# results' })
  const name = query.trim()
  return (
    <div ref={listRef}>
      {/* Outside the listbox, and always there, so a screen reader hears it change. */}
      <div role="status" className={searching && listed.length > 0 ? 'sr-only' : undefined}>
        {!searching ? null : listed.length > 0 ? (
          results
        ) : (
          <div className="px-3 py-9 text-center text-ink-2">
            <p data-unreset className="m-0 mb-1 font-medium break-words text-ink">{t`No workspace matches “${name}”`}</p>
            <p data-unreset className="m-0 mb-2">{t`Check the spelling, or search by ID.`}</p>
            <Button type="link" size="small" onClick={clearSearch}>
              {t`Clear search`}
            </Button>
          </div>
        )}
      </div>
      <div id={listId} role="listbox" aria-label={t`Workspaces`}>
        {recent.length > 0 ? (
          <div role="group" aria-labelledby={`${headingId}-recent`} className={page ? 'mb-4.5' : 'mb-1'}>
            {heading(`${headingId}-recent`, t`Recent`)}
            <div role="presentation" className={rowsClass}>
              {recent.map(row)}
            </div>
          </div>
        ) : null}
        {listed.length > 0 ? (
          <div role="group" aria-labelledby={`${headingId}-all`}>
            {searching
              ? heading(`${headingId}-all`, results)
              : heading(`${headingId}-all`, t`All workspaces`, listed.length)}
            <div role="presentation" className={rowsClass}>
              {listed.map((workspace, index) => row(workspace, recent.length + index))}
            </div>
          </div>
        ) : null}
      </div>
    </div>
  )
}
