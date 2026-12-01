// The console draws with ECharts by parts: only the charts and components below are registered,
// about half the size of the whole package. A chart that needs another series type or component
// adds it here, or it does not draw (src/lib/echarts.test.ts and e2e/charts-render.spec.ts check
// the ones in use).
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
  SVGRenderer
])

export { echarts }
export const { format } = echarts
