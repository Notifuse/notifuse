import type { ReactNode } from 'react'
import { ChevronLeft, Search, X } from 'lucide-react'

// The pieces the mobile pages repeat: the back link, the search box, a state card, a chip row, a
// skeleton list. Each mobile page writes its own text; these only carry the look.

export const FOCUS_RING = 'focus-visible:ring-2 focus-visible:ring-primary-500/18 focus-visible:outline-none'
export const CARD = 'flex flex-col gap-2 rounded-lg border border-line bg-surface px-3.5 py-3'
export const SECONDARY_BUTTON = `min-h-11 cursor-pointer rounded-md border border-line bg-surface px-4 text-base font-medium text-ink disabled:opacity-60 ${FOCUS_RING}`

export function MobileTitle({ children }: { children: ReactNode }) {
  return (
    <h1 data-unreset className="m-0 text-title font-semibold text-ink">
      {children}
    </h1>
  )
}

/** Back to the list a detail was opened from. */
export function MobileBack({ label, onBack }: { label: string; onBack: () => void }) {
  return (
    <button
      data-unreset
      type="button"
      onClick={onBack}
      className={`-ml-1.5 flex min-h-11 cursor-pointer items-center gap-1 self-start border-0 bg-transparent px-1.5 text-sm font-medium text-primary-600 ${FOCUS_RING}`}
    >
      <ChevronLeft size={18} aria-hidden="true" />
      {label}
    </button>
  )
}

/** A search field written at 16px: iOS zooms into a field written smaller. */
export function MobileSearch({
  label,
  value,
  onChange,
  onEnter
}: {
  label: string
  value: string
  onChange: (value: string) => void
  onEnter?: () => void
}) {
  return (
    <label className="flex min-h-11 items-center gap-2 rounded-md border border-line bg-surface px-3 focus-within:ring-2 focus-within:ring-primary-500/18">
      <Search size={18} aria-hidden="true" className="shrink-0 text-ink-4" />
      <input
        data-unreset
        type="search"
        aria-label={label}
        placeholder={label}
        value={value}
        onChange={(event) => onChange(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === 'Enter') onEnter?.()
        }}
        className="min-w-0 flex-1 border-0 bg-transparent text-touch text-ink outline-none"
      />
    </label>
  )
}

/** A card that stands for the page's content: an error, an empty list, a missing right. */
export function MobileStateCard({
  title,
  detail,
  action
}: {
  title: string
  detail?: string
  action?: { label: string; onClick: () => void }
}) {
  return (
    <div className="flex flex-col items-center gap-1 rounded-lg border border-line bg-surface px-4 py-8 text-center">
      <p data-unreset className="m-0 text-base font-medium text-ink">
        {title}
      </p>
      {detail ? (
        <p data-unreset className="m-0 text-sm text-ink-3">
          {detail}
        </p>
      ) : null}
      {action ? (
        <button data-unreset type="button" onClick={action.onClick} className={`mt-2 ${SECONDARY_BUTTON}`}>
          {action.label}
        </button>
      ) : null}
    </div>
  )
}

export interface ChipOption<T extends string> {
  value: T
  label: string
  count?: string
}

/** A row of chips, one pressed; it bleeds into the right gutter so a chip cut by the edge says it scrolls. */
export function MobileChips<T extends string>({
  label,
  options,
  value,
  onChange
}: {
  label: string
  options: ChipOption<T>[]
  /** Undefined presses none: a state the chips cannot show. */
  value: T | undefined
  onChange: (value: T) => void
}) {
  return (
    <div role="group" aria-label={label} className="-mr-4 flex gap-1.5 overflow-x-auto pr-4">
      {options.map((option) => {
        const pressed = option.value === value
        return (
          <button
            data-unreset
            key={option.value}
            type="button"
            aria-pressed={pressed}
            onClick={() => onChange(option.value)}
            className={`min-h-9 shrink-0 cursor-pointer rounded-full border px-3 text-sm font-medium whitespace-nowrap ${FOCUS_RING} ${
              pressed ? 'border-primary-300 bg-primary-100 text-primary-600' : 'border-line bg-surface text-ink-2'
            }`}
          >
            {option.label}
            {option.count !== undefined ? <span className="ml-1 tabular-nums opacity-70">{option.count}</span> : null}
          </button>
        )
      })}
    </div>
  )
}

/** A filter that came with the link, shown as a pressed chip with a control that removes it. */
export function MobileFilterChip({
  groupLabel,
  text,
  clearLabel,
  onClear
}: {
  groupLabel: string
  text: string
  clearLabel: string
  onClear: () => void
}) {
  return (
    <div role="group" aria-label={groupLabel} className="flex">
      <span className="flex min-h-9 max-w-full items-center gap-1 rounded-full border border-primary-300 bg-primary-100 pl-3 text-sm font-medium text-primary-600">
        <span className="min-w-0 truncate">{text}</span>
        <button
          data-unreset
          type="button"
          aria-label={clearLabel}
          onClick={onClear}
          className={`grid size-9 shrink-0 cursor-pointer place-items-center rounded-full border-0 bg-transparent text-primary-600 ${FOCUS_RING}`}
        >
          <X size={16} aria-hidden="true" />
        </button>
      </span>
    </div>
  )
}

/**
 * A page while the member's permissions are not answered yet: its title over grey rows, so that a
 * member who may read it never sees « no access » first.
 */
export function MobilePermissionsLoading({ title }: { title: string }) {
  return (
    <div className="flex flex-col gap-3">
      <MobileTitle>{title}</MobileTitle>
      <MobileSkeletonList testId="mobile-permissions-loading" />
    </div>
  )
}

/** Grey rows while a list loads. */
export function MobileSkeletonList({ testId, rows = 4 }: { testId: string; rows?: number }) {
  return (
    <ul data-unreset data-testid={testId} aria-busy="true" className="m-0 flex list-none flex-col gap-2 p-0">
      {Array.from({ length: rows }, (_, key) => (
        <li key={key} className="flex flex-col gap-2 rounded-lg border border-line bg-surface px-3.5 py-3">
          <span className="h-3.5 w-40 rounded-sm bg-line" />
          <span className="h-2.5 w-56 rounded-sm bg-fill" />
        </li>
      ))}
    </ul>
  )
}

/** A heading of a section inside a detail. */
export function MobileSectionTitle({ id, children }: { id: string; children: ReactNode }) {
  return (
    <h2 data-unreset id={id} className="m-0 text-subtitle font-semibold text-ink">
      {children}
    </h2>
  )
}

/** A figure tile of a detail's key figures. */
export function MobileFigure({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex min-w-0 flex-col gap-0.5 rounded-lg border border-line bg-surface px-3 py-2.5">
      <span className="truncate text-xs text-ink-2">{label}</span>
      <span className="text-kpi font-semibold text-ink tabular-nums">{value}</span>
    </div>
  )
}
