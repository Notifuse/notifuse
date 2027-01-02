import { useEffect, useRef, type ReactNode } from 'react'
import { useLingui } from '@lingui/react/macro'
import { X } from 'lucide-react'

export interface MobileSheetProps {
  /** The id of the element that names the sheet, inside `children`. */
  labelledBy: string
  onClose: () => void
  /** As tall as a sheet gets, whatever it holds: a list that a search shortens does not move the field. */
  tall?: boolean
  children: ReactNode
}

/**
 * A panel that slides up from the bottom of a phone over a dimmed page. Escape and a tap on the page
 * close it; focus moves into it and goes back to what opened it.
 */
export function MobileSheet({ labelledBy, onClose, tall, children }: MobileSheetProps) {
  const panel = useRef<HTMLElement>(null)
  // Kept fresh in a ref, so the effect below runs once per opening and not on each render.
  const close = useRef(onClose)
  useEffect(() => {
    close.current = onClose
  })

  useEffect(() => {
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null
    panel.current?.focus()
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') close.current()
    }
    document.addEventListener('keydown', onKeyDown)
    return () => {
      document.removeEventListener('keydown', onKeyDown)
      opener?.focus()
    }
  }, [])

  return (
    <div className="fixed inset-0 z-50">
      <div aria-hidden="true" className="absolute inset-0 bg-ink/36" onClick={onClose} />
      <section
        ref={panel}
        role="dialog"
        aria-modal="true"
        aria-labelledby={labelledBy}
        tabIndex={-1}
        className={`absolute inset-x-0 bottom-0 flex ${tall ? 'h-[85dvh]' : 'max-h-[85dvh]'} flex-col gap-1 overflow-y-auto rounded-t-lg bg-surface pt-2 shadow-popup outline-none`}
        style={{
          paddingLeft: 'calc(12px + env(safe-area-inset-left))',
          paddingRight: 'calc(12px + env(safe-area-inset-right))',
          paddingBottom: 'max(28px, env(safe-area-inset-bottom))'
        }}
      >
        <span aria-hidden="true" className="mb-2 h-1 w-9 shrink-0 self-center rounded-xs bg-gray-300" />
        {children}
      </section>
    </div>
  )
}

/** The usual top of a sheet: its title, and a button that closes it. */
export function MobileSheetHeader({ id, title, onClose }: { id: string; title: string; onClose: () => void }) {
  const { t } = useLingui()
  return (
    <div className="flex items-center justify-between px-1">
      <h2 data-unreset id={id} className="m-0 text-subtitle font-semibold text-ink">
        {title}
      </h2>
      <button
        data-unreset
        type="button"
        aria-label={t`Close`}
        onClick={onClose}
        className="grid size-11 cursor-pointer place-items-center rounded-full border-0 bg-transparent text-ink-2 focus-visible:ring-2 focus-visible:ring-primary-500/18 focus-visible:outline-none"
      >
        <X size={20} aria-hidden="true" />
      </button>
    </div>
  )
}
