import { describe, expect, it } from 'vitest'
import { exploreRowToCsvValues, mergeComparisonRowsForCsv } from './csv'
import { buildExploreRows, mergeComparisonData } from './exploreRows'

describe('TimeScore in Explore and its CSV export', () => {
  it.each([
    { current: null, previous: '45.0', score: null, cells: ['', '', '45 s', ''], change: undefined },
    { current: '0.0', previous: '45.0', score: 0, cells: ['0 s', '0.00', '45 s', '-100.00'], change: -100 },
    { current: '12.0', previous: null, score: 12, cells: ['12 s', '12.00', '', ''], change: undefined }
  ])('compares $current with $previous', ({ current, previous, score, cells, change }) => {
    const now = [{ utm_source: 'search', sessions: 3, median_duration: current }]
    const before = [{ utm_source: 'search', sessions: 2, median_duration: previous }]
    const dimensions = ['utm_source']
    const merged = mergeComparisonData(now, before, 'utm_source')
    const [row] = buildExploreRows(merged, dimensions, 0, null, true)
    expect(row.median_duration).toBe(score)
    expect(row.median_duration_change).toBe(change)

    const [exported] = mergeComparisonRowsForCsv(now, before, dimensions)
    const values = exploreRowToCsvValues(exported, dimensions, 3, true, '(empty)')
    expect([...values.slice(3, 5), ...values.slice(9, 11)]).toEqual(cells)
  })
})
