import type { ReactNode } from 'react'
import { TriangleAlert } from 'lucide-react'
import { Trans, useLingui } from '@lingui/react/macro'
import type {
  PermissionDescriptor,
  PermissionVerbDetail
} from '../../services/api/permissions'

// One verb's worth of details: the endpoints it gates, or the reason it gates none.
function PermissionVerbSection({
  heading,
  detail
}: {
  heading: ReactNode
  detail: PermissionVerbDetail
}) {
  const { i18n } = useLingui()

  return (
    <section className="mt-3">
      <h4
        data-unreset
        className="m-0 text-overline font-semibold uppercase tracking-wider text-ink-3"
      >
        {heading}
      </h4>
      {detail.endpoints.length > 0 ? (
        <ul data-unreset className="mt-1 mb-0 list-none space-y-1 pl-0">
          {detail.endpoints.map((entry) => (
            <li key={entry.endpoint} className="text-xs leading-snug text-ink-2">
              {/* The endpoint is an identifier, never translated — plain selectable text so it can
                  be copied straight out of the popover. */}
              <code className="rounded-xs bg-fill px-1 py-px font-mono break-words text-ink select-text">
                {entry.endpoint}
              </code>
              <span className="mx-1 text-ink-4">—</span>
              {i18n._(entry.action)}
            </li>
          ))}
        </ul>
      ) : (
        <p data-unreset className="mt-1 mb-0 text-xs leading-snug text-ink-3 italic">
          {detail.note ? (
            i18n._(detail.note)
          ) : (
            <Trans>This permission gates no endpoint today.</Trans>
          )}
        </p>
      )}
    </section>
  )
}

/** Permission details body: scope, Read/Write endpoints, and caveat, rendered inside each row's Popover. */
export function PermissionDetailsContent({ descriptor }: { descriptor: PermissionDescriptor }) {
  const { i18n } = useLingui()

  return (
    <div>
      <p data-unreset className="m-0 text-xs leading-snug text-ink-2">
        {i18n._(descriptor.scope)}
      </p>

      <PermissionVerbSection heading={<Trans>Read</Trans>} detail={descriptor.read} />
      <PermissionVerbSection heading={<Trans>Write</Trans>} detail={descriptor.write} />

      {descriptor.caveat ? (
        <div className="mt-3 rounded-md bg-warning-bg px-3 py-2">
          <h4
            data-unreset
            className="m-0 flex items-center gap-1.5 text-overline font-semibold uppercase tracking-wider text-warning-fg"
          >
            <TriangleAlert size={12} aria-hidden="true" className="shrink-0" />
            <Trans>Watch out</Trans>
          </h4>
          <p data-unreset className="mt-1 mb-0 text-xs leading-snug text-ink">
            {i18n._(descriptor.caveat)}
          </p>
        </div>
      ) : null}
    </div>
  )
}
