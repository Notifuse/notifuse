import { useState, type ReactNode } from 'react'
import { useLingui } from '@lingui/react/macro'
import { X } from 'lucide-react'
import { useInstallStatus, type InstallState } from '../../components/web_analytics/lib/installStatus'
import { FOCUS_RING } from '../ui'

type Notice = Exclude<InstallState, 'loading' | 'ok'>

/**
 * What a phone shows when web analytics has nothing to show, from the desktop gate's states: the
 * feature is not set up, is off, or never received a visit (a notice in place of the page, and the
 * way to the full console, since the settings are on a computer); no visit for a day (the page, under
 * a notice the member can dismiss: the history is still theirs). Loading and ok show the page.
 */
export function MobileInstallGate({ onFullConsole, children }: { onFullConsole: () => void; children: ReactNode }) {
  const { t } = useLingui()
  const state = useInstallStatus({ checkTraffic: true })
  const [dismissed, setDismissed] = useState(false)

  const texts: Record<Notice, { title: string; detail: string }> = {
    not_configured: {
      title: t`Web analytics isn't installed`,
      detail: t`Install the tracking script on your site from a computer, then come back here to see your visitors.`
    },
    disabled: {
      title: t`Web analytics is turned off`,
      detail: t`Collection is off for this workspace. Turn it back on from a computer.`
    },
    never_received: {
      title: t`No visits received yet`,
      detail: t`The tracking script hasn't sent any visit yet. Check its installation from a computer.`
    },
    stalled: {
      title: t`No visits in the last 24 hours`,
      detail: t`Your site has sent visits before, but nothing since yesterday. Check the tracking script from a computer.`
    }
  }

  if (state === 'loading' || state === 'ok') return <>{children}</>
  const text = texts[state]

  if (state === 'stalled') {
    return (
      <>
        {dismissed ? null : (
          <section
            data-install-state={state}
            aria-label={text.title}
            className="flex items-start gap-2 rounded-lg border border-warning-fg/40 bg-warning-bg px-3.5 py-3"
          >
            <span className="flex min-w-0 flex-1 flex-col gap-0.5">
              <span className="text-sm font-semibold text-warning-fg">{text.title}</span>
              <span className="text-sm text-ink-2">{text.detail}</span>
            </span>
            <button
              data-unreset
              type="button"
              aria-label={t`Dismiss`}
              onClick={() => setDismissed(true)}
              className={`-mt-1.5 -mr-1.5 grid size-9 shrink-0 cursor-pointer place-items-center rounded-full border-0 bg-transparent text-ink-3 ${FOCUS_RING}`}
            >
              <X size={16} aria-hidden="true" />
            </button>
          </section>
        )}
        {children}
      </>
    )
  }

  return (
    <section
      data-install-state={state}
      className="mt-6 flex flex-col items-center gap-3 rounded-lg border border-line bg-surface px-5 py-6 text-center"
    >
      <h2 data-unreset className="m-0 text-subtitle font-semibold text-ink">
        {text.title}
      </h2>
      <p data-unreset className="m-0 text-base text-ink-2">
        {text.detail}
      </p>
      <button
        data-unreset
        type="button"
        onClick={onFullConsole}
        className={`min-h-11 cursor-pointer rounded-md border-0 bg-primary-500 px-4 text-base font-semibold text-white ${FOCUS_RING}`}
      >
        {t`Open the full console`}
      </button>
    </section>
  )
}
