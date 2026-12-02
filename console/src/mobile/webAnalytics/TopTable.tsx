import { useId } from 'react'
import { useLingui } from '@lingui/react/macro'
import { useNumberFormat } from '../../components/layout/format'
import { Delta } from '../../components/web_analytics/Delta'
import { countryName } from '../../components/web_analytics/lib/isoCountries'
import type { DimensionRow, WebDimensionFilter } from '../../components/web_analytics/lib/types'
import { CARD } from '../ui'
import { useTopRows, type LiveWindow } from './useTopRows'

export interface TopTableProps {
  title: string
  dimension: string
  emptyText: string
  limit?: number
  filters?: WebDimensionFilter[]
  live?: LiveWindow
}

/** The first values of one dimension, each with its sessions and a bar scaled on the largest. */
export function TopTable({ title, dimension, emptyText, limit = 5, filters, live }: TopTableProps) {
  const { t, i18n } = useLingui()
  const { int } = useNumberFormat()
  const headingId = useId()
  const { rows, isLoading } = useTopRows(dimension, { limit, filters, live })
  // Scaled on the largest rather than the first row, so no bar overflows its card whatever the order.
  const lead = rows.reduce((max, row) => Math.max(max, Number(row.sessions ?? 0)), 0)
  const label = (row: DimensionRow) => {
    if (!row.dimension_value) return t`(empty)`
    // The SDK stores a country as its code ("FR").
    return dimension === 'country' ? countryName(row.dimension_value, i18n.locale) : row.dimension_value
  }

  return (
    <section aria-labelledby={headingId} className={CARD}>
      <div className="flex items-center justify-between gap-2">
        <h2 data-unreset id={headingId} className="m-0 text-base font-semibold text-ink">
          {title}
        </h2>
        <span className="text-xs text-ink-3">{t`Sessions`}</span>
      </div>
      {isLoading && rows.length === 0 ? (
        <div aria-busy="true" className="flex flex-col gap-2 py-1">
          {Array.from({ length: 3 }, (_, key) => (
            <span key={key} className="h-3 rounded-sm bg-fill" />
          ))}
        </div>
      ) : rows.length === 0 ? (
        <p data-unreset className="m-0 py-2 text-sm text-ink-3">
          {emptyText}
        </p>
      ) : (
        <ul data-unreset className="m-0 flex list-none flex-col gap-1.5 p-0">
          {rows.map((row) => {
            const sessions = Number(row.sessions ?? 0)
            const width = lead > 0 ? Math.max((sessions / lead) * 100, 2) : 0
            const change = typeof row.sessions_change === 'number' ? row.sessions_change : undefined
            return (
              <li key={row.dimension_value} className="flex flex-col gap-1">
                <span className="flex items-baseline justify-between gap-2 text-sm">
                  <span className="min-w-0 truncate text-ink" title={row.dimension_value}>
                    {label(row)}
                  </span>
                  <span className="flex shrink-0 items-center gap-1.5">
                    {live ? null : <Delta change={change} small />}
                    <span className="font-medium text-ink tabular-nums">{int(sessions)}</span>
                  </span>
                </span>
                <span aria-hidden="true" className="h-1.5 overflow-hidden rounded-full bg-fill">
                  <span data-bar className="block h-full rounded-full bg-primary-500" style={{ width: `${width}%` }} />
                </span>
              </li>
            )
          })}
        </ul>
      )}
    </section>
  )
}
