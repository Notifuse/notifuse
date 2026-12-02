export interface MobileSegmentedOption<T extends string> {
  value: T
  label: string
}

export interface MobileSegmentedProps<T extends string> {
  /** Names the group for assistive technologies ("Period"). */
  label: string
  value: T
  options: MobileSegmentedOption<T>[]
  onChange: (value: T) => void
}

/** A row of toggle buttons sized for a finger, the pressed one raised on a white chip. */
export function MobileSegmented<T extends string>({ label, value, options, onChange }: MobileSegmentedProps<T>) {
  return (
    <div role="group" aria-label={label} className="flex shrink-0 rounded-lg bg-fill p-0.5">
      {options.map((option) => {
        const pressed = option.value === value
        return (
          <button
            data-plain-button=""
            key={option.value}
            type="button"
            aria-pressed={pressed}
            onClick={() => onChange(option.value)}
            className={`min-h-9 cursor-pointer rounded-md border-0 px-3 text-base focus-visible:ring-2 focus-visible:ring-primary-500/18 focus-visible:outline-none ${
              pressed ? 'bg-surface font-semibold text-ink shadow-card' : 'bg-transparent font-medium text-ink-2'
            }`}
          >
            {option.label}
          </button>
        )
      })}
    </div>
  )
}
