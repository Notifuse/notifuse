import { isComposing } from '../lib/isComposing'
import type { ReactNode } from 'react'
import { ChevronDown, ChevronLeft, Search, X } from 'lucide-react'

// The pieces the mobile pages repeat: the back link, the search box, a state card, a chip row, a
// skeleton list. Each mobile page writes its own text; these only carry the look.
//
// The controls stay native buttons and selects, sized for a finger, and take the desktop's look: the
// light primary track of antd's Segmented (CountTabs), the filled grey of the web analytics period
// button, the white box of the logs FilterChip.

export const FOCUS_RING = 'focus-visible:ring-2 focus-visible:ring-primary-500/18 focus-visible:outline-none'
export const CARD = 'flex flex-col gap-2 rounded-lg border border-line bg-surface px-3.5 py-3'
export const SECONDARY_BUTTON = `min-h-11 cursor-pointer rounded-md border border-line bg-surface px-4 text-base font-medium text-ink disabled:opacity-60 ${FOCUS_RING}`

/** The desktop Segmented's track: light primary, the pressed item raised on a white chip. */
export const SEGMENT_TRACK = 'inline-flex rounded-md bg-primary-100 p-0.5'

const SEGMENT_ITEM = `inline-flex min-h-9 shrink-0 cursor-pointer items-center gap-1.5 rounded-sm border-0 px-3 text-base font-medium whitespace-nowrap ${FOCUS_RING}`

/** An item of the track, by whether it is pressed. */
export const SEGMENT_ITEM_CLASS = {
  pressed: `${SEGMENT_ITEM} bg-surface text-ink shadow-card`,
  idle: `${SEGMENT_ITEM} bg-transparent text-ink-2`
} as const

export interface MobileSelectOption<T extends string> {
  value: T
  label: string
}

/**
 * A native select (the phone opens its own picker) drawn as the desktop's filled grey button, written
 * at 16px: iOS zooms into a field written smaller.
 */
export function MobileSelect<T extends string>({
  label,
  value,
  options,
  onChange
}: {
  label: string
  value: T
  options: MobileSelectOption<T>[]
  onChange: (value: T) => void
}) {
  return (
    <span className="relative inline-flex min-w-0">
      <select
        data-unreset
        aria-label={label}
        value={value}
        onChange={(event) => onChange(event.target.value as T)}
        className={`min-h-10 min-w-0 cursor-pointer appearance-none rounded-md border-0 bg-ink/5 py-0 pr-9 pl-3 text-touch font-medium text-ink ${FOCUS_RING}`}
      >
        {options.map((option) => (
          <option key={option.value} value={option.value}>
            {option.label}
          </option>
        ))}
      </select>
      <ChevronDown
        size={16}
        aria-hidden="true"
        className="pointer-events-none absolute top-1/2 right-3 -translate-y-1/2 text-ink-3"
      />
    </span>
  )
}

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
          if (event.key === 'Enter' && !isComposing(event)) onEnter?.()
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

/**
 * A row of filters, one pressed, on the desktop Segmented's track. The row bleeds into the right
 * gutter, so an item cut by the edge says it scrolls.
 */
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
    <div className="-mr-4 overflow-x-auto pr-4">
      <div role="group" aria-label={label} className={SEGMENT_TRACK}>
        {options.map((option) => {
          const pressed = option.value === value
          return (
            <button
              data-unreset
              key={option.value}
              type="button"
              aria-pressed={pressed}
              onClick={() => onChange(option.value)}
              className={SEGMENT_ITEM_CLASS[pressed ? 'pressed' : 'idle']}
            >
              {option.label}
              {option.count !== undefined ? (
                <span className={`font-normal tabular-nums ${pressed ? 'text-ink-2' : 'text-ink-3'}`}>{option.count}</span>
              ) : null}
            </button>
          )
        })}
      </div>
    </div>
  )
}

/**
 * A filter that came with the link, drawn as the desktop's filter chip (a grey label, then the value)
 * with a control beside it that removes it.
 */
export function MobileFilterChip({
  groupLabel,
  label,
  text,
  clearLabel,
  onClear
}: {
  groupLabel: string
  /** What the filter is on ("List"), written in grey before its value. */
  label?: string
  text: string
  clearLabel: string
  onClear: () => void
}) {
  return (
    <div role="group" aria-label={groupLabel} className="flex min-w-0 items-center gap-0.5">
      <span className="flex min-h-9 min-w-0 items-center gap-1.5 rounded-md border border-line bg-surface px-3 text-base">
        {label ? <span className="shrink-0 text-ink-3">{label}</span> : null}
        <span className="min-w-0 truncate text-ink">{text}</span>
      </span>
      <button
        data-unreset
        type="button"
        aria-label={clearLabel}
        onClick={onClear}
        className={`grid size-9 shrink-0 cursor-pointer place-items-center rounded-md border-0 bg-transparent text-ink-4 ${FOCUS_RING}`}
      >
        <X size={16} aria-hidden="true" />
      </button>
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
