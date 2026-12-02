import { Link, useLocation, useParams } from '@tanstack/react-router'
import { useLingui } from '@lingui/react/macro'
import { Monitor } from 'lucide-react'
import { pageLabel } from '../layouts/app-shell/menuItems'

export interface MobileDesktopOnlyProps {
  /** Switches this device to the full console. */
  onFullConsole: () => void
}

/** What a phone shows for a page that has no mobile view: its name, and the way to the full console. */
export function MobileDesktopOnly({ onFullConsole }: MobileDesktopOnlyProps) {
  const { t, i18n } = useLingui()
  const { pathname } = useLocation()
  const { workspaceId } = useParams({ strict: false })

  return (
    <div className="flex flex-col gap-3">
      <h1 data-unreset className="m-0 text-title font-semibold text-ink">{pageLabel(pathname, i18n)}</h1>
      <section className="mt-18 flex flex-col items-center gap-3 rounded-lg border border-line bg-surface px-5 py-6 text-center">
        <span aria-hidden="true" className="grid size-12 place-items-center rounded-full bg-fill text-ink-2">
          <Monitor size={24} />
        </span>
        <h2 data-unreset className="m-0 text-subtitle font-semibold text-ink">{t`This page is available on a computer`}</h2>
        <p data-unreset className="m-0 text-base text-ink-2">
          {/* The mock-up lists the pages the mobile view shows; that list holds once every one of them has its view. */}
          {t`It has no mobile view yet. Open the full console to use it on this phone.`}
        </p>
        <button
          data-unreset
          type="button"
          onClick={onFullConsole}
          className="min-h-11 cursor-pointer rounded-md border-0 bg-primary-500 px-4 text-base font-semibold text-white focus-visible:ring-2 focus-visible:ring-primary-500/18 focus-visible:outline-none"
        >
          {t`Open the full console`}
        </button>
        {workspaceId ? (
          <Link
            to="/console/workspace/$workspaceId"
            params={{ workspaceId }}
            className="flex min-h-11 items-center text-base font-medium text-primary-700"
          >
            {t`Back to the dashboard`}
          </Link>
        ) : null}
      </section>
    </div>
  )
}
