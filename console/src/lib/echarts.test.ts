import { describe, it, expect, vi, afterEach } from 'vitest'
import { readFileSync, readdirSync, statSync } from 'fs'
import { join, relative } from 'path'
import { echarts } from './echarts'
import { buildChartOption } from '../components/broadcasts/detail/engagementChartOption'

const SRC = join(__dirname, '..')

function sourceFiles(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) return sourceFiles(path)
    return /\.(ts|tsx)$/.test(name) && !/\.test\.(ts|tsx)$/.test(name) ? [path] : []
  })
}

// The console registers only the charts and components it draws: the whole package is about
// twice the size. Anything imported from it directly would bring the whole package back.
describe('ECharts by parts', () => {
  it('is imported through lib/echarts only', () => {
    const allowed = ['lib/echarts.ts', 'lib/ReactECharts.tsx']
    const offenders = sourceFiles(SRC)
      .filter((path) => !allowed.includes(relative(SRC, path)))
      .filter((path) => /from ['"](echarts|echarts\/[^'"]*|echarts-for-react[^'"]*)['"]/.test(readFileSync(path, 'utf8')))
      .map((path) => relative(SRC, path))
    expect(offenders).toEqual([])
  })

  describe('drawing', () => {
    const charts: ReturnType<typeof echarts.init>[] = []
    afterEach(() => {
      charts.splice(0).forEach((chart) => chart.dispose())
      vi.restoreAllMocks()
    })

    const draw = (option: Parameters<ReturnType<typeof echarts.init>['setOption']>[0]) => {
      const warnings: string[] = []
      const record = (...args: unknown[]) => {
        const text = args.map(String).join(' ')
        if (text.includes('[ECharts]')) warnings.push(text)
      }
      // ECharts reports some missing parts through console.log (grid.containLabel, for one).
      vi.spyOn(console, 'log').mockImplementation(record)
      vi.spyOn(console, 'warn').mockImplementation(record)
      vi.spyOn(console, 'error').mockImplementation(record)
      const chart = echarts.init(document.createElement('div'), undefined, { renderer: 'svg', width: 600, height: 300 })
      charts.push(chart)
      chart.setOption(option)
      return { chart, warnings }
    }

    it('renders in SVG, as every chart of the console asks', () => {
      const { chart } = draw({ xAxis: { type: 'category', data: ['a'] }, yAxis: { type: 'value' }, series: [{ type: 'bar', data: [1] }] })
      expect(chart.getZr().painter.getType()).toBe('svg')
    })

    it('draws the broadcast engagement chart without a missing part', () => {
      const option = buildChartOption({
        opens: [
          { key: '2026-11-10T08:00:00Z', value: 3 },
          { key: '2026-11-10T09:00:00Z', value: 1 }
        ],
        clicks: [
          { key: '2026-11-10T08:00:00Z', value: 2 },
          { key: '2026-11-10T09:00:00Z', value: 0 }
        ],
        granularity: 'hour',
        markers: [{ key: '2026-11-10T09:00:00Z', label: 'Sent' } as never],
        labels: { opens: 'Opens', clicks: 'Clicks' },
        locale: 'en',
        formatCount: String,
        periodHours: 48
      })
      const { warnings } = draw(option as never)
      expect(warnings).toEqual([])
    })

    // One option per kind of chart the console draws, with the components each one uses.
    it.each([
      ['line, legend, tooltip with an axis pointer, mark line', {
        legend: { show: true },
        tooltip: { trigger: 'axis', axisPointer: { type: 'shadow' } },
        grid: {},
        xAxis: { type: 'category', data: ['a', 'b'] },
        yAxis: { type: 'value' },
        series: [{ type: 'line', data: [1, 2], markLine: { data: [{ xAxis: 'a' }] } }]
      }],
      ['bar', { xAxis: { type: 'category', data: ['a'] }, yAxis: { type: 'value' }, series: [{ type: 'bar', data: [1] }] }],
      // MetricChart and AutomatedTrafficWidget keep their axis labels inside the grid.
      ['bar in a grid that contains its labels', {
        grid: { containLabel: true },
        xAxis: { type: 'category', data: ['a'] },
        yAxis: { type: 'value' },
        series: [{ type: 'bar', data: [1] }]
      }],
      ['heatmap with a visual map', {
        xAxis: { type: 'category', data: ['a'] },
        yAxis: { type: 'category', data: ['b'] },
        visualMap: { min: 0, max: 1, show: false },
        series: [{ type: 'heatmap', data: [[0, 0, 1]] }]
      }],
      ['map and effect scatter on a geo', {
        geo: { map: 'test-world' },
        visualMap: { min: 0, max: 1, show: false },
        series: [
          { type: 'map', geoIndex: 0, data: [{ name: 'A', value: 1 }] },
          { type: 'effectScatter', coordinateSystem: 'geo', data: [[0.5, 0.5, 1]] }
        ]
      }]
    ])('draws a %s', (_, option) => {
      echarts.registerMap('test-world', {
        type: 'FeatureCollection',
        features: [{ type: 'Feature', properties: { name: 'A' }, geometry: { type: 'Polygon', coordinates: [[[0, 0], [1, 0], [1, 1], [0, 0]]] } }]
      } as never)
      const { warnings } = draw(option as never)
      expect(warnings).toEqual([])
    })
  })
})
