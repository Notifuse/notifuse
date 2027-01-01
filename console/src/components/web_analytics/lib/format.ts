import { i18n } from '@lingui/core'
import { msg } from '@lingui/core/macro'
import dayjs from '../../../lib/dayjs'
import { DayjsRange } from './dates'
import { Granularity, ValueFormat } from './types'
import { formatDayRange, formatHour, formatMonthDay, formatMonthYear } from '../../../i18n/dateFormats'

/**
 * Measures come back from the analytics engine as numbers or, for anything
 * built on PostgreSQL numeric, as strings. Everything that reads a measure
 * goes through here.
 */
export function toNumber(value: unknown): number {
  if (typeof value === 'number') return Number.isFinite(value) ? value : 0
  if (typeof value === 'string') {
    const parsed = parseFloat(value)
    return Number.isFinite(parsed) ? parsed : 0
  }
  return 0
}

// A source with no human sessions has no TimeScore. A measured zero is valid.
export function metricValue(measure: string, raw: unknown): number | null {
  return measure === 'median_duration' && raw == null ? null : toNumber(raw)
}

// Ant reverses the comparator for descending order. Keep missing scores last either way.
export function compareTimeScores(a: unknown, b: unknown, order?: string | null): number {
  if (a == null || b == null) {
    return (Number(a == null) - Number(b == null)) * (order === 'descend' ? -1 : 1)
  }
  return toNumber(a) - toNumber(b)
}

// Every label here is in the console's language, not the browser's: the active Lingui locale.
const locale = (): string => i18n.locale || 'en'

/**
 * 999 → "999", 1234 → "1.2K", 1234567 → "1.2M" in English; "1,2 k" and "1,2 M" in French. Each
 * language abbreviates its own way (Japanese "1.2万" from ten thousand, German not below a million).
 */
export function formatNumber(value: number): string {
  if (!Number.isFinite(value)) return '0'
  // Rounded before the cutoff, so 999.6 reads "1K" like 1000 does, not "1,000". Halves go away
  // from zero, as Intl rounds them, so -999.5 reads "-1K" like 999.5 reads "1K".
  const rounded = Math.sign(value) * Math.round(Math.abs(value))
  if (Math.abs(rounded) < 1_000) {
    // The rounded value, its -0 made 0: -0.4 reads "0", not "-0"
    return new Intl.NumberFormat(locale(), { maximumFractionDigits: 0 }).format(rounded || 0)
  }
  // Grouping forced: compact notation leaves German and Japanese four-digit counts ungrouped
  // ("1234") where the rest of the console writes "1.234".
  return new Intl.NumberFormat(locale(), {
    notation: 'compact',
    maximumFractionDigits: 1,
    useGrouping: true
  }).format(Math.abs(value) < 1_000 ? rounded : value)
}

/**
 * A change between two percentages, in points, signed: 31.71 → "+31.7", -2 → "-2.0", 0 → "0.0".
 * A share moves in points: 14% to 32% is +18 points, which a relative change (+130%) would hide.
 */
export function formatPoints(value: number): string {
  return new Intl.NumberFormat(locale(), {
    minimumFractionDigits: 1,
    maximumFractionDigits: 1,
    signDisplay: 'exceptZero'
  }).format(Number.isFinite(value) ? value : 0)
}

/** A percentage given in percent: 12.5 → "12.5%" in English, "12,5 %" in French. */
export function formatPercent(value: number, decimals = 1, minimumDecimals = decimals): string {
  return new Intl.NumberFormat(locale(), {
    style: 'percent',
    minimumFractionDigits: minimumDecimals,
    maximumFractionDigits: decimals
  }).format(value / 100)
}

/**
 * Seconds in the words of the console's language: "45 s", "5 min 12 s", "5 min", "1 h 05 min",
 * "2 h". The same messages as a contact's visits (contacts/visits/duration.ts), plus the two
 * round forms.
 */
export function formatDuration(value: number): string {
  const total = Number.isFinite(value) && value > 0 ? Math.round(value) : 0
  if (total < 60) {
    const seconds = total
    return i18n._(msg`${seconds} s`)
  }
  if (total < 3600) {
    const minutes = Math.floor(total / 60)
    const seconds = total % 60
    return seconds > 0 ? i18n._(msg`${minutes} min ${seconds} s`) : i18n._(msg`${minutes} min`)
  }
  // Rounded to the minute from the value itself, not from its rounded seconds.
  const roundedMinutes = Math.round(value / 60)
  const hours = Math.floor(roundedMinutes / 60)
  const rest = roundedMinutes % 60
  if (rest === 0) return i18n._(msg`${hours} h`)
  const mm = String(rest).padStart(2, '0')
  return i18n._(msg`${hours} h ${mm} min`)
}

/**
 * Money, when the workspace has a currency configured. Without one the value
 * is still a quantity worth reading exactly, so it falls back to a plain
 * decimal rather than the abbreviated form used for counts.
 */
export function formatCurrency(value: number, currency?: string): string {
  // The console's language, not the browser's: "1 235" in French, "1,235" in English.
  const language = locale()
  const absolute = Math.abs(value)
  if (!currency) {
    return value.toLocaleString(language, { maximumFractionDigits: absolute >= 1000 ? 0 : 2 })
  }
  // From ten thousand, each language's own units ("$12.5K", "12,5 k €", "2,35 Mio. €"). Rounded
  // before the cutoff, so 9,999.5 reads "$10K" like 10,000; above it Intl picks the unit after
  // rounding, so 999,999 reads "$1M", never "$1,000K". Grouping forced, as in formatNumber:
  // Spanish writes thousands of millions ("2.345,68 M €") and Japanese 万 ("￥1,234.57万").
  const compact = Math.round(absolute) >= 10_000
  const formatter = new Intl.NumberFormat(language, {
    style: 'currency',
    currency,
    currencyDisplay: 'narrowSymbol',
    minimumFractionDigits: 0,
    maximumFractionDigits: !compact && absolute >= 1000 ? 0 : 2,
    ...(compact ? { notation: 'compact' as const, useGrouping: true } : {})
  })
  // A language with no unit for the amount (German below a million) writes it whole: without cents,
  // as below ten thousand, rather than "12.345,68 €"
  if (compact && !formatter.formatToParts(value).some((part) => part.type === 'compact')) {
    return new Intl.NumberFormat(language, {
      style: 'currency',
      currency,
      currencyDisplay: 'narrowSymbol',
      maximumFractionDigits: 0
    }).format(value)
  }
  return formatter.format(value)
}

export function formatValue(value: number | null, format: ValueFormat, currency?: string): string {
  if (value === null) return '—'
  switch (format) {
    case 'duration':
      return formatDuration(value)
    case 'percentage':
      return formatPercent(value)
    case 'currency':
      return formatCurrency(value, currency)
    default:
      return formatNumber(value)
  }
}

/** Shorter than formatValue: chart axes have no room for "5 min 12 s". */
export function formatAxisValue(value: number, format: ValueFormat): string {
  switch (format) {
    case 'duration': {
      if (Math.round(value) < 60) {
        const seconds = Math.round(value)
        return i18n._(msg`${seconds} s`)
      }
      const minutes = new Intl.NumberFormat(locale(), { maximumFractionDigits: 1 }).format(value / 60)
      return i18n._(msg`${minutes} min`)
    }
    case 'percentage':
      return formatPercent(value, 0)
    default:
      return formatNumber(value)
  }
}

/** Percentage change between two totals; 0 when there is nothing to compare. */
export function changePercent(current: number, previous: number): number
export function changePercent(current: number | null, previous: number | null): number | undefined
export function changePercent(current: number | null, previous: number | null): number | undefined {
  if (current === null || previous === null) return undefined
  if (!previous) return 0
  return ((current - previous) / previous) * 100
}

/** Chart series name for a range, e.g. "Dec 21 – 27" or "Nov 28 – Dec 4", in the console language. */
export function formatRangeSeriesName(range: DayjsRange): string {
  return formatDayRange(range.start, range.end)
}

/**
 * X axis tick for a bucket timestamp at the given granularity.
 *
 * Buckets are read as UTC on purpose. The engine truncates in the query's
 * timezone and hands back the resulting wall clock with a "Z" it did not earn,
 * so converting it again — which is what parsing it as an instant does —
 * shifts every label by the gap between the workspace's timezone and the
 * viewer's, labelling a whole day of traffic as the day before.
 */
export function formatXAxisLabel(
  timestamp: string,
  granularity: Granularity,
  options?: { withDate?: boolean }
): string {
  const parsed = dayjs.utc(timestamp)
  if (!parsed.isValid()) return timestamp
  switch (granularity) {
    case 'hour':
      // Over several days an hour alone repeats ("3:00 AM" once a day): the day goes with it.
      return options?.withDate ? `${formatMonthDay(parsed)} ${formatHour(parsed)}` : formatHour(parsed)
    case 'month':
      return formatMonthYear(parsed)
    case 'year':
      return parsed.format('YYYY')
    default:
      return formatMonthDay(parsed)
  }
}
