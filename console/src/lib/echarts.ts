// The console draws with ECharts by parts: only the charts, components and features below are
// registered, well under the size of the whole package. A chart that needs another series type,
// component or feature adds it here, or it does not draw as intended: src/lib/echarts.test.ts
// draws one option per kind of chart in use, and e2e/charts-render.spec.ts the charts of three
// pages in a browser.
import * as echarts from 'echarts/core'
import { BarChart, EffectScatterChart, HeatmapChart, LineChart, MapChart } from 'echarts/charts'
import {
  GeoComponent,
  GridComponent,
  LegendComponent,
  MarkLineComponent,
  TooltipComponent,
  VisualMapComponent
} from 'echarts/components'
// grid.containLabel (MetricChart, AutomatedTrafficWidget) needs it since ECharts 6.
import { LegacyGridContainLabel } from 'echarts/features'
// Every chart asks for SVG (`opts={{ renderer: 'svg' }}`). Without this renderer registered, zrender
// would draw with whichever other renderer is registered, silently.
import { SVGRenderer } from 'echarts/renderers'

echarts.use([
  BarChart,
  EffectScatterChart,
  HeatmapChart,
  LineChart,
  MapChart,
  GeoComponent,
  GridComponent,
  LegendComponent,
  MarkLineComponent,
  TooltipComponent,
  VisualMapComponent,
  LegacyGridContainLabel,
  SVGRenderer
])

export { echarts }
export const { format } = echarts
