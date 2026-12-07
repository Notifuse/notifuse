import { SEGMENT_ITEM_CLASS, SEGMENT_TRACK } from './ui'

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

/** A row of toggle buttons sized for a finger, on the desktop Segmented's track. */
export function MobileSegmented<T extends string>({ label, value, options, onChange }: MobileSegmentedProps<T>) {
  return (
    <div role="group" aria-label={label} className={`shrink-0 ${SEGMENT_TRACK}`}>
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
          </button>
        )
      })}
    </div>
  )
}
