import type { ReactNode } from 'react'
import { Lock } from 'lucide-react'
import { useLingui } from '@lingui/react/macro'
import { LICENSE_PRICING_URL } from '../../types/license'

export interface LicenceBlockProps {
  title: string
  description: ReactNode
  /** Optional extra line rendered below the description (e.g. a lapsed-grant hint). */
  extra?: ReactNode
  className?: string
}

/**
 * The one shape every licence notice in the console takes: a short title naming the capability
 * and plan, a line on what still works, and an external "See licences" link to the self-hosted
 * pricing page. Root still reaches Settings › Licence from the rail (Security › Licence).
 *
 * Presentational only: what to say, and whether to say it, is the caller's — LicenceGateNotice
 * for a locked control, SsoLicenceNotice for the one capability that has no control to lock.
 */
export function LicenceBlock({
  title,
  description,
  extra,
  className = 'mb-4'
}: LicenceBlockProps) {
  const { t } = useLingui()

  return (
    <div
      role="note"
      className={`flex items-start gap-2.5 rounded-md border border-primary-300 bg-primary-50 px-3.5 py-2.5 text-sm text-ink-2 ${className}`}
    >
      <Lock size={16} aria-hidden="true" className="mt-0.5 shrink-0 text-primary-500" />
      <div className="flex min-w-0 flex-col gap-0.5">
        <div className="font-semibold text-ink">{title}</div>
        <div>
          {description}{' '}
          <a
            href={LICENSE_PRICING_URL}
            target="_blank"
            rel="noopener noreferrer"
            data-plain-link
            className="font-medium text-primary-700 hover:underline"
          >
            {t`See licences`}
          </a>
        </div>
        {extra ? <div className="text-warning-fg">{extra}</div> : null}
      </div>
    </div>
  )
}
